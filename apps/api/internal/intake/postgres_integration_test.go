package intake

import (
	"context"
	"crypto/rand"
	"database/sql"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"hireloop/api/db/migrations"

	_ "github.com/jackc/pgx/v5/stdlib"
)

// These tests exercise the real Postgres store against the embedded migrations.
// They are opt-in: set HIRELOOP_TEST_DATABASE_URL to a test database to run them.
// Every write uses a fresh random owner and removes exactly those rows.

func randomIntakeOwner(t *testing.T) string {
	t.Helper()
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		t.Fatal(err)
	}
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16])
}

func openIntakeStore(t *testing.T) (*PostgresStore, *sql.DB, string) {
	t.Helper()
	databaseURL := os.Getenv("HIRELOOP_TEST_DATABASE_URL")
	if databaseURL == "" {
		t.Skip("set HIRELOOP_TEST_DATABASE_URL to run SQL-backed tests")
	}
	db, err := sql.Open("pgx", databaseURL)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	db.SetMaxOpenConns(4)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if err := db.PingContext(ctx); err != nil {
		t.Fatal(err)
	}
	if err := migrations.Apply(db); err != nil {
		t.Fatal(err)
	}
	owner := randomIntakeOwner(t)
	other := randomIntakeOwner(t)
	t.Cleanup(func() {
		cleanupCtx, cleanupCancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cleanupCancel()
		for _, id := range []string{owner, other} {
			if _, err := db.ExecContext(cleanupCtx, `DELETE FROM intake_request_events WHERE user_id = $1`, id); err != nil {
				t.Errorf("cleanup request guard events: %v", err)
			}
			if _, err := db.ExecContext(cleanupCtx, `DELETE FROM intake_evidence WHERE user_id = $1`, id); err != nil {
				t.Errorf("cleanup test owner: %v", err)
			}
		}
	})
	return &PostgresStore{DB: db}, db, owner
}

func TestIntakeStoreOwnerIsolationAndRoundTrip(t *testing.T) {
	store, _, owner := openIntakeStore(t)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	created, err := store.Create(ctx, owner, Input{
		Content: "Subject: Hello\r\n\r\nPlease confirm the interview.", SourceType: SourceTypePaste,
	})
	if err != nil {
		t.Fatal(err)
	}
	if created.ID == "" || created.Excerpt != "Please confirm the interview." {
		t.Fatalf("created = %+v", created)
	}
	if len(created.ContentHash) != 64 || created.Metadata.SourceKind != SourceKindEmail {
		t.Fatalf("hash/kind = %q/%q", created.ContentHash, created.Metadata.SourceKind)
	}

	items, err := store.List(ctx, owner, 10)
	if err != nil || len(items) != 1 || items[0].ID != created.ID {
		t.Fatalf("owner list = %d items, err = %v", len(items), err)
	}
	other := randomIntakeOwner(t)
	items, err = store.List(ctx, other, 10)
	if err != nil || len(items) != 0 {
		t.Fatalf("other owner saw %d items, err = %v", len(items), err)
	}
}

func TestIntakeStoreRetentionAndCleanup(t *testing.T) {
	store, db, owner := openIntakeStore(t)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	if _, err := store.Create(ctx, owner, Input{Content: "fresh capture", SourceType: SourceTypePaste}); err != nil {
		t.Fatal(err)
	}
	// Seed an already-expired row directly; the API always writes now + 7 days.
	if _, err := db.ExecContext(ctx, `
		INSERT INTO intake_evidence (user_id, source_type, excerpt, content_hash, metadata, retention_until)
		VALUES ($1, 'paste', 'expired capture', repeat('a', 64), '{"source_kind":"text"}'::jsonb, now() - interval '1 minute')`, owner); err != nil {
		t.Fatal(err)
	}
	items, err := store.List(ctx, owner, 10)
	if err != nil || len(items) != 1 || strings.Contains(items[0].Excerpt, "expired") {
		t.Fatalf("list included expired evidence: %+v, err = %v", items, err)
	}

	var deleted int
	if err := db.QueryRowContext(ctx, `SELECT cleanup_intake_evidence_retention()`).Scan(&deleted); err != nil {
		t.Fatal(err)
	}
	if deleted < 1 {
		t.Fatalf("cleanup deleted %d rows", deleted)
	}
	var remaining int
	if err := db.QueryRowContext(ctx, `SELECT count(*) FROM intake_evidence WHERE user_id = $1`, owner).Scan(&remaining); err != nil || remaining != 1 {
		t.Fatalf("remaining = %d, err = %v", remaining, err)
	}
}
