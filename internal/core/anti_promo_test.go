package core

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/jmoiron/sqlx"
	"github.com/knadh/listmonk/models"
	"github.com/lib/pq"
)

// Exercise the anti-promo and job queue SQL through the shipping schema: the
// generated text is only joined into sending campaigns that have it switched
// on, the A/B results split subscribers like models.AntiPromoVariant, and the
// job queue keeps one unfinished job per reference, retries and reclaims.
func TestAntiPromoAndJobsSQL(t *testing.T) {
	dsn := os.Getenv("LISTMONK_TEST_DB_DSN")
	if dsn == "" {
		t.Skip("LISTMONK_TEST_DB_DSN is not set")
	}
	db, err := sqlx.Connect("postgres", dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	tx := db.MustBegin()
	defer tx.Rollback()
	schema := fmt.Sprintf("anti_promo_test_%d", time.Now().UnixNano())
	tx.MustExec("CREATE SCHEMA " + schema)
	tx.MustExec("SET LOCAL search_path TO " + schema)
	ddl, err := os.ReadFile(filepath.Join("..", "..", "schema.sql"))
	if err != nil {
		t.Fatal(err)
	}
	tx.MustExec(string(ddl))

	q := func(name string) string { return loadNamedTestQuery(t, "kvs.sql", name) }

	// Campaign 1 has the text switched on (A/B), campaign 2 has a text but
	// the switch off. Both are running.
	tx.MustExec(`
		INSERT INTO lists (uuid,name,type,optin) VALUES (gen_random_uuid(),'Regular','private','single');
		INSERT INTO subscribers (uuid,email,name) SELECT gen_random_uuid(), i||'@example.invalid','Test' FROM generate_series(1,6) i;
		INSERT INTO subscriber_lists (subscriber_id,list_id,status) SELECT id,1,'confirmed' FROM subscribers;
		INSERT INTO campaigns (uuid,name,subject,from_email,body,messenger,status,anti_promo,anti_promo_ab)
			VALUES (gen_random_uuid(),'On','Test','test@example.invalid','Body','email','running',true,true),
			       (gen_random_uuid(),'Off','Test','test@example.invalid','Body','email','running',false,false);
		INSERT INTO campaigns (uuid,name,subject,from_email,body,messenger,status,send_at,anti_promo)
			VALUES (gen_random_uuid(),'Scheduled','Test','test@example.invalid','Body','email','scheduled',NOW() - INTERVAL '1 minute',true);
		INSERT INTO campaign_lists(campaign_id,list_id) VALUES(1,1),(2,1),(3,1);
	`)

	// Queue, then save a text for both campaigns.
	for _, id := range []int{1, 2} {
		tx.MustExec(q("queue-anti-promo"), id)
		tx.MustExec(q("save-anti-promo"), id, fmt.Sprintf("<p>text %d</p>", id), "hash", `{"words": 5}`)
	}
	var ap models.AntiPromo
	if err := tx.Get(&ap, q("get-anti-promo"), 1); err != nil || ap.Status != "ready" || ap.HTML != "<p>text 1</p>" {
		t.Fatalf("get-anti-promo: %+v, %v", ap, err)
	}

	// Queuing again keeps the previous text until a new one is saved.
	tx.MustExec(q("queue-anti-promo"), 1)
	tx.MustExec(q("set-anti-promo-status"), 1, "failed", "boom")
	if err := tx.Get(&ap, q("get-anti-promo"), 1); err != nil || ap.Status != "failed" || ap.HTML != "<p>text 1</p>" || ap.Error != "boom" {
		t.Fatalf("after a failed regeneration: %+v, %v", ap, err)
	}

	// Starting a run resets its progress and records when it started.
	tx.MustExec(q("set-anti-promo-progress"), 1, `{"step": "writing"}`)
	tx.MustExec(q("set-anti-promo-status"), 1, "running", "")
	tx.MustExec(q("set-anti-promo-progress"), 1, `{"step": "rewriting", "done": 25, "total": 55}`)
	if err := tx.Get(&ap, q("get-anti-promo"), 1); err != nil || !ap.StartedAt.Valid || ap.Progress["done"] != float64(25) {
		t.Fatalf("progress of a running generation: %+v, %v", ap, err)
	}
	tx.MustExec(q("set-anti-promo-status"), 1, "failed", "boom")

	next := func() map[int]string {
		t.Helper()
		rows, err := tx.Unsafe().Queryx(loadNamedTestQuery(t, "campaigns.sql", "next-campaigns"), pq.Array([]int{}), pq.Array([]int{}))
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		got := map[int]string{}
		for rows.Next() {
			var c models.Campaign
			if err := rows.StructScan(&c); err != nil {
				t.Fatal(err)
			}
			got[c.ID] = c.AntiPromoHTML
		}
		return got
	}

	// Campaigns 1 (text failed) and 3 (scheduled, no text yet) are held back
	// until their text is ready; campaign 2 has the switch off.
	if got := next(); len(got) != 1 || got[2] != "" {
		t.Fatalf("next-campaigns with texts not ready = %v, want only campaign 2", got)
	}
	tx.MustExec(q("set-anti-promo-status"), 1, "ready", "")
	tx.MustExec(q("queue-anti-promo"), 3)
	tx.MustExec(q("save-anti-promo"), 3, "<p>text 3</p>", "hash", `{}`)

	// Once ready, they start, and the text is joined in only where the switch is on.
	got := next()
	if got[1] != "<p>text 1</p>" || got[2] != "" || got[3] != "<p>text 3</p>" || len(got) != 3 {
		t.Fatalf("next-campaigns anti_promo_html = %v", got)
	}

	// A campaign that has started isn't held, even if its text fails later.
	tx.MustExec(q("set-anti-promo-status"), 1, "failed", "boom")
	if got := next(); got[1] != "<p>text 1</p>" {
		t.Fatalf("a started campaign was held back: %v", got)
	}

	// Starting a draft before its text is ready schedules it for now; a set
	// send time is kept.
	tx.MustExec(`INSERT INTO campaigns (uuid,name,subject,from_email,body,messenger,status,send_at)
		VALUES (gen_random_uuid(),'Draft','Test','test@example.invalid','Body','email','draft',NULL),
		       (gen_random_uuid(),'Draft with time','Test','test@example.invalid','Body','email','draft','2099-01-01')`)
	tx.MustExec(q("set-campaign-send-now"), 4)
	tx.MustExec(q("set-campaign-send-now"), 5)
	var sendNow, sendLater bool
	if err := tx.Get(&sendNow, "SELECT send_at > NOW() - INTERVAL '1 minute' FROM campaigns WHERE id = 4"); err != nil || !sendNow {
		t.Fatalf("set-campaign-send-now: %v, %v", sendNow, err)
	}
	if err := tx.Get(&sendLater, "SELECT send_at = '2099-01-01' FROM campaigns WHERE id = 5"); err != nil || !sendLater {
		t.Fatalf("set-campaign-send-now changed a set send time: %v, %v", sendLater, err)
	}

	// A/B results. For campaign 1 the half with the text is
	// (subscriber_id + 1) % 2 = 0, i.e. subscribers 1, 3 and 5.
	tx.MustExec(`
		INSERT INTO campaign_delivery_events (campaign_id,subscriber_id,provider,provider_event_id,event_type,occurred_at)
			SELECT 1, i, 'sendgrid', 'd'||i, 'delivered', NOW() FROM generate_series(1,6) i;
		INSERT INTO campaign_delivery_events (campaign_id,subscriber_id,provider,provider_event_id,event_type,occurred_at)
			VALUES (1, 2, 'sendgrid', 's2', 'spamreport', NOW());
		INSERT INTO campaign_views (campaign_id,subscriber_id) VALUES (1,1),(1,1),(1,3),(1,2);
		INSERT INTO links (uuid,url) VALUES (gen_random_uuid(),'https://example.invalid');
		INSERT INTO link_clicks (campaign_id,link_id,subscriber_id) VALUES (1,1,5);
		INSERT INTO bounces (subscriber_id,campaign_id,type) VALUES (4,1,'hard'),(6,1,'complaint');
	`)
	var ab []models.AntiPromoVariantStats
	if err := tx.Select(&ab, q("get-anti-promo-ab-stats"), 1); err != nil {
		t.Fatal(err)
	}
	want := []models.AntiPromoVariantStats{
		{WithText: true, Delivered: 3, Opens: 2, Clicks: 1, Bounces: 0, Complaints: 0},
		{WithText: false, Delivered: 3, Opens: 1, Clicks: 0, Bounces: 1, Complaints: 2},
	}
	if fmt.Sprint(ab) != fmt.Sprint(want) {
		t.Fatalf("ab stats = %+v, want %+v", ab, want)
	}
	for sub := 1; sub <= 6; sub++ {
		if models.AntiPromoVariant(1, sub) != (sub%2 == 1) {
			t.Fatalf("AntiPromoVariant(1, %d) disagrees with the SQL split", sub)
		}
	}

	// Job queue: one unfinished job per type and reference.
	var id int64
	if err := tx.Get(&id, q("enqueue-job"), "t", 1, `{}`, 2); err != nil {
		t.Fatal(err)
	}
	if err := tx.Get(new(int64), q("enqueue-job"), "t", 1, `{}`, 2); err == nil {
		t.Fatal("enqueued a second unfinished job for the same reference")
	}

	type job struct {
		ID       int64  `db:"id"`
		Status   string `db:"status"`
		Attempts int    `db:"attempts"`
	}
	claim := func() (job, error) {
		var j struct{ job }
		row := tx.QueryRowx(q("claim-job"), pq.Array([]string{"t"}), "900 seconds")
		m := map[string]any{}
		if err := row.MapScan(m); err != nil {
			return job{}, err
		}
		j.ID, j.Status, j.Attempts = m["id"].(int64), m["status"].(string), int(m["attempts"].(int64))
		return j.job, nil
	}

	j, err := claim()
	if err != nil || j.ID != id || j.Status != "running" || j.Attempts != 1 {
		t.Fatalf("claim: %+v, %v", j, err)
	}
	if _, err := claim(); err == nil {
		t.Fatal("claimed a running job that isn't stale")
	}

	// A retry is not due until its delay has passed.
	tx.MustExec(q("retry-job"), id, "oops", "60 seconds")
	if _, err := claim(); err == nil {
		t.Fatal("claimed a job before its retry delay")
	}
	tx.MustExec("UPDATE kvs_jobs SET run_after = NOW() - INTERVAL '1 second'")
	if j, err = claim(); err != nil || j.Attempts != 2 {
		t.Fatalf("claim after retry delay: %+v, %v", j, err)
	}

	// A job interrupted by shutdown is queued again at once and gets its attempt back.
	tx.MustExec(q("release-job"), id)
	if j, err = claim(); err != nil || j.Attempts != 2 {
		t.Fatalf("claim after release: %+v, %v", j, err)
	}

	// A running job whose worker died is claimed again.
	tx.MustExec("UPDATE kvs_jobs SET started_at = NOW() - INTERVAL '1 hour'")
	if j, err = claim(); err != nil || j.Attempts != 3 {
		t.Fatalf("reclaim stale job: %+v, %v", j, err)
	}

	// Once finished, a new job for the same reference can be queued, and old
	// finished jobs are cleaned up.
	tx.MustExec(q("finish-job"), id)
	if err := tx.Get(new(int64), q("enqueue-job"), "t", 1, `{}`, 2); err != nil {
		t.Fatalf("enqueue after finishing: %v", err)
	}
	tx.MustExec("UPDATE kvs_jobs SET finished_at = NOW() - INTERVAL '40 days' WHERE id = $1", id)
	tx.MustExec(q("delete-old-jobs"), "2592000 seconds")
	var n int
	if err := tx.Get(&n, "SELECT COUNT(*) FROM kvs_jobs"); err != nil || n != 1 {
		t.Fatalf("jobs left after cleanup: %d, %v", n, err)
	}
}
