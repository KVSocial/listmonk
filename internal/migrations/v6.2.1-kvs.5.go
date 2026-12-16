package migrations

import (
	"log"

	"github.com/jmoiron/sqlx"
	"github.com/knadh/koanf/v2"
	"github.com/knadh/stuffbin"
)

// V6_2_1_KVS_5 adds the optional Gmail anti-promo text for campaigns and a
// small, generic background job queue that generates it.
//
//   - campaigns.anti_promo switches the hidden text on for a campaign, and
//     campaigns.anti_promo_ab sends it to only half the recipients (A/B test).
//   - campaign_anti_promo holds the generated text and its status.
//   - kvs_jobs is a generic job queue; anti-promo generation is its first job type.
func V6_2_1_KVS_5(db *sqlx.DB, fs stuffbin.FileSystem, ko *koanf.Koanf, lo *log.Logger) error {
	_, err := db.Exec(`
ALTER TABLE campaigns ADD COLUMN IF NOT EXISTS anti_promo BOOLEAN NOT NULL DEFAULT false;
ALTER TABLE campaigns ADD COLUMN IF NOT EXISTS anti_promo_ab BOOLEAN NOT NULL DEFAULT false;
` + kvsJobsSQL)
	return err
}

// kvsJobsSQL must stay identical to the same tables in schema.sql.
const kvsJobsSQL = `
CREATE TABLE IF NOT EXISTS campaign_anti_promo (
    campaign_id     INTEGER PRIMARY KEY REFERENCES campaigns(id) ON DELETE CASCADE ON UPDATE CASCADE,

    -- Status of the latest generation: pending, running, ready or failed.
    status          TEXT NOT NULL DEFAULT 'pending',

    -- The last successfully generated HTML. It is kept while a new one is
    -- generated and when a later generation fails.
    html            TEXT NOT NULL DEFAULT '',

    -- Hash of the subject and body the text was generated from, to tell when
    -- the campaign content has changed since.
    source_hash     TEXT NOT NULL DEFAULT '',
    stats           JSONB NOT NULL DEFAULT '{}',
    error           TEXT NOT NULL DEFAULT '',

    -- Progress of a running generation: {"step": "writing"|"rewriting", "done": n, "total": n}.
    progress        JSONB NOT NULL DEFAULT '{}',
    started_at      TIMESTAMP WITH TIME ZONE NULL,
    generated_at    TIMESTAMP WITH TIME ZONE NULL,
    created_at      TIMESTAMP WITH TIME ZONE NOT NULL DEFAULT NOW(),
    updated_at      TIMESTAMP WITH TIME ZONE NOT NULL DEFAULT NOW()
);

CREATE TABLE IF NOT EXISTS kvs_jobs (
    id              BIGSERIAL PRIMARY KEY,
    type            TEXT NOT NULL,
    ref_id          BIGINT NULL,
    payload         JSONB NOT NULL DEFAULT '{}',

    -- pending, running, done or failed.
    status          TEXT NOT NULL DEFAULT 'pending',
    attempts        INT NOT NULL DEFAULT 0,
    max_attempts    INT NOT NULL DEFAULT 3,
    error           TEXT NOT NULL DEFAULT '',
    run_after       TIMESTAMP WITH TIME ZONE NOT NULL DEFAULT NOW(),
    started_at      TIMESTAMP WITH TIME ZONE NULL,
    finished_at     TIMESTAMP WITH TIME ZONE NULL,
    created_at      TIMESTAMP WITH TIME ZONE NOT NULL DEFAULT NOW(),
    updated_at      TIMESTAMP WITH TIME ZONE NOT NULL DEFAULT NOW()
);
CREATE INDEX IF NOT EXISTS idx_kvs_jobs_queue ON kvs_jobs(status, run_after);

-- At most one unfinished job per type and reference.
CREATE UNIQUE INDEX IF NOT EXISTS idx_kvs_jobs_active ON kvs_jobs(type, ref_id) WHERE status IN ('pending', 'running');
`
