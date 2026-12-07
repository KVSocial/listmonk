package core

import (
	"fmt"
	"io"
	"log"
	"os"
	"testing"
	"time"

	"github.com/jmoiron/sqlx"
	"github.com/knadh/listmonk/models"
)

const queryBouncesTestSchema = `
CREATE TYPE bounce_type AS ENUM ('soft', 'hard', 'complaint');
CREATE TABLE campaigns (
	id SERIAL PRIMARY KEY,
	name TEXT NOT NULL
);
CREATE TABLE subscribers (
	id SERIAL PRIMARY KEY,
	uuid UUID NOT NULL UNIQUE,
	email TEXT NOT NULL UNIQUE,
	status TEXT NOT NULL
);
CREATE TABLE bounces (
	id SERIAL PRIMARY KEY,
	subscriber_id INTEGER NOT NULL REFERENCES subscribers(id),
	campaign_id INTEGER NULL REFERENCES campaigns(id),
	type bounce_type NOT NULL,
	source TEXT NOT NULL,
	meta JSONB NOT NULL DEFAULT '{}',
	created_at TIMESTAMP WITH TIME ZONE NOT NULL DEFAULT NOW()
);`

func newQueryBouncesTestCore(t *testing.T) (*Core, *sqlx.DB) {
	t.Helper()

	dsn := os.Getenv("LISTMONK_TEST_DB_DSN")
	if dsn == "" {
		t.Skip("LISTMONK_TEST_DB_DSN is not set")
	}

	db, err := sqlx.Connect("postgres", dsn)
	if err != nil {
		t.Fatalf("connect to test PostgreSQL: %v", err)
	}
	db.SetMaxOpenConns(1)

	schema := fmt.Sprintf("query_bounces_test_%d", time.Now().UnixNano())
	if _, err := db.Exec(`CREATE SCHEMA ` + schema); err != nil {
		db.Close()
		t.Fatalf("create test schema: %v", err)
	}
	if _, err := db.Exec(`SET search_path TO ` + schema); err != nil {
		db.Close()
		t.Fatalf("select test schema: %v", err)
	}
	t.Cleanup(func() {
		_, _ = db.Exec(`DROP SCHEMA IF EXISTS ` + schema + ` CASCADE`)
		_ = db.Close()
	})

	if _, err := db.Exec(queryBouncesTestSchema); err != nil {
		t.Fatalf("create query bounces test tables: %v", err)
	}

	co := New(&Opt{
		DB:      db,
		Queries: &models.Queries{QueryBounces: loadNamedTestQuery(t, "bounces.sql", "query-bounces")},
		Log:     log.New(io.Discard, "", 0),
	}, &Hooks{})

	return co, db
}

func TestQueryBouncesFiltersByType(t *testing.T) {
	co, db := newQueryBouncesTestCore(t)

	if _, err := db.Exec(`
		INSERT INTO campaigns (name) VALUES ('Webinar invite');
		INSERT INTO subscribers (uuid, email, status) VALUES
			('00000000-0000-0000-0000-000000000001', 'hard@example.com', 'blocklisted'),
			('00000000-0000-0000-0000-000000000002', 'soft@example.com', 'enabled'),
			('00000000-0000-0000-0000-000000000003', 'complaint@example.com', 'blocklisted'),
			('00000000-0000-0000-0000-000000000004', 'complaint2@example.com', 'blocklisted');
		INSERT INTO bounces (subscriber_id, campaign_id, type, source) VALUES
			(1, 1, 'hard', 'sendgrid'),
			(2, 1, 'soft', 'sendgrid'),
			(3, 1, 'complaint', 'sendgrid'),
			(4, NULL, 'complaint', 'postmark');
	`); err != nil {
		t.Fatalf("insert test data: %v", err)
	}

	tests := []struct {
		name       string
		source     string
		bounceType string
		want       []string
	}{
		{name: "all types", want: []string{"complaint2@example.com", "complaint@example.com", "hard@example.com", "soft@example.com"}},
		{name: "complaints", bounceType: models.BounceTypeComplaint, want: []string{"complaint2@example.com", "complaint@example.com"}},
		{name: "hard", bounceType: models.BounceTypeHard, want: []string{"hard@example.com"}},
		{name: "type and source", source: "sendgrid", bounceType: models.BounceTypeComplaint, want: []string{"complaint@example.com"}},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			out, total, err := co.QueryBounces(0, 0, tc.source, tc.bounceType, "email", SortAsc, 0, 20)
			if err != nil {
				t.Fatalf("QueryBounces: %v", err)
			}
			if total != len(tc.want) || len(out) != len(tc.want) {
				t.Fatalf("got %d rows (total %d), want %d", len(out), total, len(tc.want))
			}
			for i, b := range out {
				if b.Email != tc.want[i] {
					t.Fatalf("row %d = %q, want %q", i, b.Email, tc.want[i])
				}
				if tc.bounceType != "" && b.Type != tc.bounceType {
					t.Fatalf("row %d type = %q, want %q", i, b.Type, tc.bounceType)
				}
			}
		})
	}

	// Fetching a single bounce still works with the extra parameter.
	b, err := co.GetBounce(hardBounceID(t, db))
	if err != nil {
		t.Fatalf("GetBounce: %v", err)
	}
	if b.Email != "hard@example.com" {
		t.Fatalf("GetBounce email = %q, want hard@example.com", b.Email)
	}
}

func hardBounceID(t *testing.T, db *sqlx.DB) int {
	t.Helper()
	var id int
	if err := db.Get(&id, `SELECT id FROM bounces WHERE type = 'hard'`); err != nil {
		t.Fatalf("get hard bounce id: %v", err)
	}
	return id
}
