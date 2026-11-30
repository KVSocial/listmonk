package core

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/jmoiron/sqlx"
	"github.com/lib/pq"
)

// Exercise the unengaged exclusion through the shipping schema: the rule itself,
// the audience snapshot, the final claim check and the estimate query.
func TestCampaignExcludeUnengaged(t *testing.T) {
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
	schema := fmt.Sprintf("campaign_unengaged_test_%d", time.Now().UnixNano())
	tx.MustExec("CREATE SCHEMA " + schema)
	tx.MustExec("SET LOCAL search_path TO " + schema)
	ddl, err := os.ReadFile(filepath.Join("..", "..", "schema.sql"))
	if err != nil {
		t.Fatal(err)
	}
	tx.MustExec(string(ddl))

	// Campaigns 1-3 were delivered 10, 5 and 3 days ago, campaign 4 an hour ago
	// (inside the 48 hour grace period). Campaign 5 is the one being sent.
	tx.MustExec(`
		INSERT INTO lists (uuid,name,type,optin) VALUES (gen_random_uuid(),'Regular','private','single'),
			(gen_random_uuid(),'Double','private','double');
		INSERT INTO subscribers (uuid,email,name) SELECT gen_random_uuid(), i||'@example.invalid','Test' FROM generate_series(1,9) i;
		INSERT INTO subscriber_lists (subscriber_id,list_id,status) SELECT id,1,'confirmed' FROM subscribers;
		INSERT INTO campaigns (uuid,name,subject,from_email,body,messenger,status)
			SELECT gen_random_uuid(),'Past '||i,'Test','test@example.invalid','Body','email','finished' FROM generate_series(1,4) i;
		INSERT INTO campaigns (uuid,name,subject,from_email,body,messenger,status,exclude_unengaged)
			VALUES (gen_random_uuid(),'Now','Test','test@example.invalid','Body','email','running',2);
		INSERT INTO campaign_lists(campaign_id,list_id) VALUES(5,1);
		REFRESH MATERIALIZED VIEW mat_list_subscriber_stats;

		CREATE TEMP TABLE camp_age (campaign_id INT, age INTERVAL);
		INSERT INTO camp_age VALUES (1,'10 days'),(2,'5 days'),(3,'3 days'),(4,'1 hour');
		CREATE TEMP TABLE deliveries (subscriber_id INT, campaign_id INT);
		INSERT INTO deliveries VALUES
			(1,1),(1,2),(1,3),  -- opened campaign 3: engaged
			(2,2),(2,3),        -- no opens: unengaged
			(3,3),              -- only one delivery: kept
			(4,1),(4,2),(4,3),  -- opened only campaign 1, before the window: unengaged
			(5,2),(5,3),        -- clicked campaign 2: engaged
			(6,1),(6,2),(6,4),  -- opened campaign 4 an hour ago: engaged
			(7,1),(7,2),(7,4),  -- campaign 4 is not counted yet: unengaged
			(8,2),(8,3),        -- opened campaign 2 late, after campaign 3 arrived: engaged
			(9,1),(9,2),(9,3);  -- unengaged, but unsubscribed below
		INSERT INTO campaign_delivery_events (campaign_id,subscriber_id,provider,provider_event_id,event_type,occurred_at)
			SELECT d.campaign_id, d.subscriber_id, 'sendgrid', d.subscriber_id||'-'||d.campaign_id, 'delivered', NOW()-a.age
			FROM deliveries d JOIN camp_age a USING (campaign_id);
		-- Other event types never count as a delivery.
		INSERT INTO campaign_delivery_events (campaign_id,subscriber_id,provider,provider_event_id,event_type,occurred_at)
			VALUES (1,3,'sendgrid','3-1-processed','processed',NOW()-INTERVAL '10 days');
		INSERT INTO campaign_views (campaign_id,subscriber_id,created_at) VALUES
			(3,1,NOW()-INTERVAL '2 days'),(1,4,NOW()-INTERVAL '9 days'),(4,6,NOW()-INTERVAL '30 minutes'),
			(2,8,NOW()-INTERVAL '2 days');
		INSERT INTO links (uuid,url) VALUES (gen_random_uuid(),'https://example.invalid');
		INSERT INTO link_clicks (campaign_id,link_id,subscriber_id,created_at) VALUES (2,1,5,NOW()-INTERVAL '4 days');
		UPDATE subscriber_lists SET status='unsubscribed' WHERE subscriber_id=9;
	`)

	var unengaged []int
	if err := tx.Select(&unengaged, `SELECT id FROM subscribers WHERE kvs_subscriber_unengaged(id, 2) ORDER BY id`); err != nil {
		t.Fatal(err)
	}
	if got := fmt.Sprint(unengaged); got != "[2 4 7 9]" {
		t.Fatalf("unengaged (n=2) %s, want [2 4 7 9]", got)
	}
	if err := tx.Select(&unengaged, `SELECT id FROM subscribers WHERE kvs_subscriber_unengaged(id, 3) ORDER BY id`); err != nil {
		t.Fatal(err)
	}
	if got := fmt.Sprint(unengaged); got != "[9]" {
		t.Fatalf("unengaged (n=3) %s, want [9]", got)
	}
	var off bool
	if err := tx.Get(&off, `SELECT kvs_subscriber_unengaged(2, 0)`); err != nil || off {
		t.Fatalf("n=0 must never exclude: %v, %v", off, err)
	}

	// The estimate counts distinct sendable subscribers that would be skipped.
	estimate := loadNamedTestQuery(t, "campaigns.sql", "get-unengaged-estimate")
	var excluded int
	if err := tx.Get(&excluded, estimate, pq.Array([]int{1}), 2, true, pq.Array([]int{})); err != nil || excluded != 3 {
		t.Fatalf("unengaged estimate: %d, %v (want 3)", excluded, err)
	}
	if err := tx.Get(&excluded, estimate, pq.Array([]int{1}), 2, false, pq.Array([]int{2})); err != nil || excluded != 0 {
		t.Fatalf("estimate outside permitted lists: %d, %v (want 0)", excluded, err)
	}

	// The audience snapshot leaves out the unengaged subscribers.
	if _, err := tx.Exec(loadNamedTestQuery(t, "campaigns.sql", "next-campaigns"), pq.Array([]int{}), pq.Array([]int{})); err != nil {
		t.Fatal(err)
	}
	var pending []int
	if err := tx.Select(&pending, "SELECT subscriber_id FROM campaign_pending_recipients WHERE campaign_id=5 ORDER BY subscriber_id"); err != nil {
		t.Fatal(err)
	}
	if got := fmt.Sprint(pending); got != "[1 3 5 6 8]" {
		t.Fatalf("pending recipients %s, want [1 3 5 6 8]", got)
	}
	var toSend int
	if err := tx.Get(&toSend, "SELECT to_send FROM campaigns WHERE id=5"); err != nil || toSend != 5 {
		t.Fatalf("to_send %d, %v (want 5)", toSend, err)
	}

	// The final check runs the rule again, so a subscriber who became unengaged
	// after the snapshot is skipped, and one still engaged is attempted.
	tx.MustExec(`DELETE FROM campaign_views WHERE subscriber_id=1`)
	claimSQL := loadNamedTestQuery(t, "campaigns.sql", "claim-campaign-recipient")
	for _, c := range []struct {
		sub  int
		want string
	}{{1, "skip"}, {3, "attempt"}} {
		var got string
		if err := tx.Get(&got, claimSQL, 5, c.sub); err != nil || got != c.want {
			t.Fatalf("claim %d: %q, %v (want %q)", c.sub, got, err, c.want)
		}
	}

	// Opt-in campaigns and campaigns with the option off are unaffected.
	tx.MustExec(`
		INSERT INTO campaigns (uuid,name,subject,from_email,body,messenger,status,exclude_unengaged)
			VALUES (gen_random_uuid(),'Off','Test','test@example.invalid','Body','email','draft',0);
		INSERT INTO campaigns (uuid,name,subject,from_email,body,messenger,status,type,exclude_unengaged)
			VALUES (gen_random_uuid(),'Optin','Test','test@example.invalid','Body','email','draft','optin',2);
		INSERT INTO campaign_lists(campaign_id,list_id) VALUES(6,1),(7,2);
		INSERT INTO subscriber_lists (subscriber_id,list_id,status) VALUES (2,2,'unconfirmed');
	`)
	var n int
	if err := tx.Get(&n, "SELECT COUNT(DISTINCT subscriber_id) FROM campaign_eligible_subscribers WHERE campaign_id=6"); err != nil || n != 8 {
		t.Fatalf("option off: %d eligible, %v (want 8)", n, err)
	}
	if err := tx.Get(&n, "SELECT COUNT(*) FROM campaign_eligible_subscribers WHERE campaign_id=7 AND subscriber_id=2"); err != nil || n != 1 {
		t.Fatalf("opt-in campaign must not exclude: %d, %v", n, err)
	}
}
