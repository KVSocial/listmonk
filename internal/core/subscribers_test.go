package core

import (
	"fmt"
	"io"
	"log"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jmoiron/sqlx"
	"github.com/jmoiron/sqlx/types"
	"github.com/knadh/listmonk/internal/throttle"
	"github.com/knadh/listmonk/models"
)

// newSchemaTestDB returns a DB with the shipping schema in a throwaway Postgres schema.
func newSchemaTestDB(t *testing.T) *sqlx.DB {
	t.Helper()

	dsn := os.Getenv("LISTMONK_TEST_DB_DSN")
	if dsn == "" {
		t.Skip("LISTMONK_TEST_DB_DSN is not set")
	}
	schema := fmt.Sprintf("subscribers_test_%d", time.Now().UnixNano())
	if strings.Contains(dsn, "://") {
		u, err := url.Parse(dsn)
		if err != nil {
			t.Fatal(err)
		}
		q := u.Query()
		q.Set("search_path", schema)
		u.RawQuery = q.Encode()
		dsn = u.String()
	} else {
		dsn += " search_path=" + schema
	}

	db, err := sqlx.Connect("postgres", dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = db.Exec("DROP SCHEMA IF EXISTS " + schema + " CASCADE")
		_ = db.Close()
	})

	ddl, err := os.ReadFile(filepath.Join("..", "..", "schema.sql"))
	if err != nil {
		t.Fatal(err)
	}
	db.MustExec("CREATE SCHEMA " + schema)
	db.MustExec(string(ddl))
	return db
}

func TestBulkSubscriberQueryTables(t *testing.T) {
	db := newSchemaTestDB(t)
	db.MustExec(`INSERT INTO subscribers (uuid, email, name) VALUES
		(gen_random_uuid(), 'a@example.invalid', 'A'), (gen_random_uuid(), 'b@example.invalid', 'B')`)

	c := &Core{db: db, log: log.New(io.Discard, "", 0), q: &models.Queries{
		QuerySubscribersTpl:         loadNamedTestQuery(t, "subscribers.sql", "query-subscribers-template"),
		BlocklistSubscribersByQuery: loadNamedTestQuery(t, "subscribers.sql", "blocklist-subscribers-by-query"),
	}}
	run := func(exp string) error {
		return c.execSubQueryTpl("", exp, c.q.BlocklistSubscribersByQuery, nil, "")
	}
	blocklisted := func() (n int) {
		if err := db.Get(&n, "SELECT COUNT(*) FROM subscribers WHERE status = 'blocklisted'"); err != nil {
			t.Fatal(err)
		}
		return n
	}

	for _, exp := range []string{
		"EXISTS (SELECT 1 FROM users)",
		"(SELECT value::TEXT FROM settings LIMIT 1) IS NULL",
		"subscribers.id IN (SELECT id FROM sessions_does_not_exist)",
	} {
		if err := run(exp); err == nil || blocklisted() != 0 {
			t.Fatalf("%q: err=%v, blocklisted=%d", exp, err, blocklisted())
		}
	}

	if err := run("subscribers.email = 'a@example.invalid' AND NOT EXISTS (SELECT 1 FROM bounces b WHERE b.subscriber_id = subscribers.id)"); err != nil {
		t.Fatal(err)
	}
	if n := blocklisted(); n != 1 {
		t.Fatalf("blocklisted %d subscribers, want 1", n)
	}
	if err := run(""); err != nil || blocklisted() != 2 {
		t.Fatalf("empty expression: err=%v, blocklisted=%d", err, blocklisted())
	}
}

func TestOptinConfirmationThrottle(t *testing.T) {
	var sent [][]int
	c := &Core{
		optinThrottle: throttle.New(time.Minute, 10),
		h: &Hooks{SendOptinConfirmation: func(_ models.Subscriber, ids []int) (int, error) {
			sent = append(sent, ids)
			return len(ids), nil
		}},
	}
	sub := func(lists string) models.Subscriber {
		return models.Subscriber{Email: "A@example.invalid", Lists: types.JSONText(lists)}
	}
	const (
		one = `[{"id":7,"optin":"double","subscription_status":"unconfirmed"},{"id":8,"optin":"single","subscription_status":"unconfirmed"},{"id":9,"optin":"double","subscription_status":"confirmed"}]`
		two = `[{"id":7,"optin":"double","subscription_status":"unconfirmed"},{"id":3,"optin":"double","subscription_status":"unconfirmed"}]`
	)
	check := func(lists string, public bool, wantNum int, wantSent string) {
		t.Helper()
		num, err := c.sendOptinConfirmation(sub(lists), nil, public)
		if err != nil || num != wantNum || fmt.Sprint(sent) != wantSent {
			t.Fatalf("got %d, %v, sent %v; want %d, sent %s", num, err, sent, wantNum, wantSent)
		}
	}

	check(one, true, 1, "[[7]]")
	check(one, true, 1, "[[7]]")           // A repeat sends nothing.
	check(two, true, 2, "[[7] [3 7]]")     // A new list does.
	check(`[]`, true, 0, "[[7] [3 7]]")    // Nothing to confirm.
	check(one, false, 0, "[[7] [3 7] []]") // Admin actions aren't throttled.
}
