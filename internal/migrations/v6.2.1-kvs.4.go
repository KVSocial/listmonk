package migrations

import (
	"log"

	"github.com/jmoiron/sqlx"
	"github.com/knadh/koanf/v2"
	"github.com/knadh/stuffbin"
)

// V6_2_1_KVS_4 adds the optional per-campaign exclusion of unengaged subscribers.
// A subscriber is unengaged when they have received at least N campaigns more
// than 48 hours ago and have no recorded open or click since the oldest of
// those last N deliveries.
func V6_2_1_KVS_4(db *sqlx.DB, fs stuffbin.FileSystem, ko *koanf.Koanf, lo *log.Logger) error {
	_, err := db.Exec(`
ALTER TABLE campaigns ADD COLUMN IF NOT EXISTS exclude_unengaged INT NOT NULL DEFAULT 0;

CREATE INDEX IF NOT EXISTS idx_views_sub_date ON campaign_views(subscriber_id, created_at);
CREATE INDEX IF NOT EXISTS idx_clicks_sub_date ON link_clicks(subscriber_id, created_at);

` + unengagedFunctionSQL + `

CREATE OR REPLACE VIEW campaign_eligible_subscribers AS
    SELECT cl.campaign_id, sl.subscriber_id
    FROM campaign_lists cl
    JOIN campaigns c ON c.id = cl.campaign_id
    JOIN lists l ON l.id = cl.list_id
    JOIN subscriber_lists sl ON sl.list_id = l.id
    JOIN subscribers s ON s.id = sl.subscriber_id
    WHERE s.status != 'blocklisted' AND CASE
        WHEN c.type = 'optin' THEN l.optin = 'double' AND sl.status = 'unconfirmed'
        WHEN l.optin = 'double' THEN sl.status = 'confirmed'
        ELSE sl.status != 'unsubscribed' END
    AND NOT (c.type = 'regular' AND c.exclude_unengaged > 0
        AND kvs_subscriber_unengaged(s.id, c.exclude_unengaged));
`)
	return err
}

// unengagedFunctionSQL must stay identical to the function in schema.sql.
const unengagedFunctionSQL = `
CREATE OR REPLACE FUNCTION kvs_subscriber_unengaged(sub_id INT, n INT) RETURNS BOOLEAN
LANGUAGE sql STABLE AS $$
    WITH recent AS (
        SELECT campaign_id, MIN(occurred_at) AS delivered_at FROM campaign_delivery_events
        WHERE subscriber_id = sub_id AND event_type = 'delivered' AND campaign_id IS NOT NULL
            AND occurred_at < NOW() - INTERVAL '48 hours'
        GROUP BY campaign_id
        ORDER BY delivered_at DESC
        LIMIT n
    ),
    win AS (SELECT COUNT(*) AS num, MIN(delivered_at) AS since FROM recent)
    SELECT n > 0 AND win.num = n
        AND NOT EXISTS (SELECT 1 FROM campaign_views v WHERE v.subscriber_id = sub_id AND v.created_at >= win.since)
        AND NOT EXISTS (SELECT 1 FROM link_clicks k WHERE k.subscriber_id = sub_id AND k.created_at >= win.since)
    FROM win;
$$;`
