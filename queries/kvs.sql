-- name: get-anti-promo
SELECT * FROM campaign_anti_promo WHERE campaign_id = $1;

-- name: queue-anti-promo
-- Marks a campaign's anti-promo text as waiting to be generated. A previously
-- generated text is kept until a new one is ready.
INSERT INTO campaign_anti_promo (campaign_id, status, error) VALUES ($1, 'pending', '')
    ON CONFLICT (campaign_id) DO UPDATE SET status = 'pending', error = '', updated_at = NOW();

-- name: set-anti-promo-status
-- Starting a run resets its progress and start time.
UPDATE campaign_anti_promo SET status = $2, error = $3, updated_at = NOW(),
    progress = CASE WHEN $2 = 'running' THEN '{}' ELSE progress END,
    started_at = CASE WHEN $2 = 'running' THEN NOW() ELSE started_at END
WHERE campaign_id = $1;

-- name: set-campaign-send-now
-- Schedules a draft for now, so it starts as soon as nothing holds it back.
UPDATE campaigns SET send_at = NOW(), updated_at = NOW() WHERE id = $1 AND send_at IS NULL;

-- name: set-anti-promo-progress
UPDATE campaign_anti_promo SET progress = $2, updated_at = NOW() WHERE campaign_id = $1 AND status = 'running';

-- name: save-anti-promo
UPDATE campaign_anti_promo SET status = 'ready', html = $2, source_hash = $3, stats = $4, error = '',
    generated_at = NOW(), updated_at = NOW()
    WHERE campaign_id = $1;

-- name: get-anti-promo-ab-stats
-- Results of an anti-promo A/B test per half. The split must match
-- models.AntiPromoVariant: a subscriber gets the text when
-- (subscriber_id + campaign_id) is even. Each count is distinct subscribers.
SELECT w.with_text,
    (SELECT COUNT(DISTINCT e.subscriber_id) FROM campaign_delivery_events e
        WHERE e.campaign_id = $1 AND e.event_type = 'delivered' AND e.subscriber_id IS NOT NULL
        AND ((e.subscriber_id + $1) % 2 = 0) = w.with_text) AS delivered,
    (SELECT COUNT(DISTINCT v.subscriber_id) FROM campaign_views v
        WHERE v.campaign_id = $1 AND v.subscriber_id IS NOT NULL
        AND ((v.subscriber_id + $1) % 2 = 0) = w.with_text) AS opens,
    (SELECT COUNT(DISTINCT k.subscriber_id) FROM link_clicks k
        WHERE k.campaign_id = $1 AND k.subscriber_id IS NOT NULL
        AND ((k.subscriber_id + $1) % 2 = 0) = w.with_text) AS clicks,
    (SELECT COUNT(DISTINCT b.subscriber_id) FROM bounces b
        WHERE b.campaign_id = $1 AND b.type != 'complaint'
        AND ((b.subscriber_id + $1) % 2 = 0) = w.with_text) AS bounces,
    (SELECT COUNT(DISTINCT x.subscriber_id) FROM (
        SELECT subscriber_id FROM bounces WHERE campaign_id = $1 AND type = 'complaint'
        UNION
        SELECT subscriber_id FROM campaign_delivery_events
            WHERE campaign_id = $1 AND event_type = 'spamreport' AND subscriber_id IS NOT NULL
    ) x WHERE ((x.subscriber_id + $1) % 2 = 0) = w.with_text) AS complaints
FROM (VALUES (true), (false)) AS w(with_text);

-- name: enqueue-job
-- Adds a job unless the same type and reference already has an unfinished one.
-- Returns no row in that case.
INSERT INTO kvs_jobs (type, ref_id, payload, max_attempts) VALUES ($1, $2, $3, $4)
    ON CONFLICT (type, ref_id) WHERE status IN ('pending', 'running') DO NOTHING
    RETURNING id;

-- name: claim-job
-- Takes the oldest due job of the given types. A job left running for longer
-- than $2 (its worker died) is taken again.
UPDATE kvs_jobs SET status = 'running', attempts = attempts + 1, started_at = NOW(), updated_at = NOW()
    WHERE id = (
        SELECT id FROM kvs_jobs
        WHERE type = ANY($1::TEXT[]) AND (
            (status = 'pending' AND run_after <= NOW()) OR
            (status = 'running' AND started_at < NOW() - $2::INTERVAL)
        )
        ORDER BY run_after, id
        FOR UPDATE SKIP LOCKED
        LIMIT 1
    )
    RETURNING *;

-- name: finish-job
UPDATE kvs_jobs SET status = 'done', error = '', finished_at = NOW(), updated_at = NOW() WHERE id = $1;

-- name: retry-job
UPDATE kvs_jobs SET status = 'pending', error = $2, run_after = NOW() + $3::INTERVAL, updated_at = NOW() WHERE id = $1;

-- name: release-job
-- A job interrupted by shutdown goes back to the queue at once, without using up an attempt.
UPDATE kvs_jobs SET status = 'pending', attempts = GREATEST(attempts - 1, 0), started_at = NULL,
    run_after = NOW(), updated_at = NOW()
WHERE id = $1 AND status = 'running';

-- name: fail-job
UPDATE kvs_jobs SET status = 'failed', error = $2, finished_at = NOW(), updated_at = NOW() WHERE id = $1;

-- name: delete-old-jobs
DELETE FROM kvs_jobs WHERE status IN ('done', 'failed') AND finished_at < NOW() - $1::INTERVAL;
