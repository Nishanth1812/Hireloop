package discovery

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"testing"
	"time"

	"hireloop/api/db/migrations"

	_ "github.com/jackc/pgx/v5/stdlib"
)

func discoveryDB(t *testing.T) *sql.DB {
	t.Helper()
	databaseURL := os.Getenv("HIRELOOP_DISCOVERY_TEST_DATABASE_URL")
	if databaseURL == "" {
		t.Skip("set HIRELOOP_DISCOVERY_TEST_DATABASE_URL to a disposable PostgreSQL database")
	}
	db, err := sql.Open("pgx", databaseURL)
	if err != nil {
		t.Fatalf("open disposable database: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if err := db.PingContext(ctx); err != nil {
		t.Fatalf("connect to disposable database: %v", err)
	}
	if err := migrations.Apply(db); err != nil {
		t.Fatalf("apply migrations: %v", err)
	}
	return db
}

func discoveryOwner(t *testing.T) string {
	t.Helper()
	return fmt.Sprintf("discovery_%d", time.Now().UTC().UnixNano())
}

func cleanupDiscoverySource(t *testing.T, db *sql.DB, owner, sourceID string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if _, err := db.ExecContext(ctx, `DELETE FROM discovery_saved_listings WHERE user_id=$1`, owner); err != nil {
		t.Errorf("cleanup discovery saves: %v", err)
	}
	if _, err := db.ExecContext(ctx, `DELETE FROM application_events WHERE user_id=$1`, owner); err != nil {
		t.Errorf("cleanup application events: %v", err)
	}
	if _, err := db.ExecContext(ctx, `DELETE FROM applications WHERE user_id=$1`, owner); err != nil {
		t.Errorf("cleanup applications: %v", err)
	}
	if _, err := db.ExecContext(ctx, `DELETE FROM discovery_preferences WHERE user_id=$1`, owner); err != nil {
		t.Errorf("cleanup discovery preferences: %v", err)
	}
	if _, err := db.ExecContext(ctx, `DELETE FROM discovery_listings WHERE source_id=$1`, sourceID); err != nil {
		t.Errorf("cleanup discovery listings: %v", err)
	}
	if _, err := db.ExecContext(ctx, `DELETE FROM discovery_sources WHERE id=$1`, sourceID); err != nil {
		t.Errorf("cleanup discovery source: %v", err)
	}
}

func TestPostgresPreferenceWritesUseStampAndOwnerScope(t *testing.T) {
	db := discoveryDB(t)
	owner, sourceID := discoveryOwner(t), "fixture_"+discoveryOwner(t)
	t.Cleanup(func() { cleanupDiscoverySource(t, db, owner, sourceID) })
	store := PostgresStore{DB: db}
	ctx := context.Background()
	initial, err := store.GetPreferences(ctx, owner)
	if err != nil {
		t.Fatal(err)
	}
	updated, err := store.SavePreferences(ctx, owner, initial.Stamp, Preferences{RoleKeywords: []string{"Go"}, HiddenSources: []string{sourceID}})
	if err != nil {
		t.Fatal(err)
	}
	if updated.Stamp == "" || len(updated.RoleKeywords) != 1 {
		t.Fatalf("saved preferences = %+v", updated)
	}
	if _, err := store.SavePreferences(ctx, owner, initial.Stamp, Preferences{RoleKeywords: []string{"Java"}}); !errors.Is(err, ErrStalePreferences) {
		t.Fatalf("stale preference write error = %v", err)
	}
	other, err := store.GetPreferences(ctx, owner+"_other")
	if err != nil || len(other.RoleKeywords) != 0 || other.Stamp != "" {
		t.Fatalf("other owner preferences = %+v, err %v", other, err)
	}
}

func TestPostgresListLabelsFreshnessAndHidesDegradedSources(t *testing.T) {
	db := discoveryDB(t)
	owner, sourceID := discoveryOwner(t), "fixture_"+discoveryOwner(t)
	t.Cleanup(func() { cleanupDiscoverySource(t, db, owner, sourceID) })
	store := PostgresStore{DB: db}
	config := compliantSource(sourceID)
	now := time.Now().UTC().Truncate(time.Second)
	items := []Listing{
		{Title: "Fresh engineer", Company: "Acme", Location: "Remote", ListingURL: "https://jobs.example.test/fresh", FetchedAt: now, FreshnessAt: now, Keywords: []string{"Go"}},
		{Title: "Expired engineer", Company: "Acme", Location: "Remote", ListingURL: "https://jobs.example.test/old", FetchedAt: now.Add(-96 * time.Hour), FreshnessAt: now.Add(-96 * time.Hour)},
	}
	if err := store.Publish(ctxBackground(), config, items); err != nil {
		t.Fatal(err)
	}
	page, err := store.List(ctxBackground(), owner, now)
	if err != nil {
		t.Fatal(err)
	}
	if len(page.Items) != 2 || page.NoSourcesConfigured || page.Items[0].Freshness != FreshnessFresh || page.Items[1].Freshness != FreshnessStale {
		t.Fatalf("list page = %+v", page)
	}
	if err := store.SetHealth(ctxBackground(), sourceID, "degraded"); err != nil {
		t.Fatal(err)
	}
	degraded, err := store.List(ctxBackground(), owner, now)
	if err != nil {
		t.Fatal(err)
	}
	if len(degraded.Items) != 0 || len(degraded.DegradedSources) != 1 {
		t.Fatalf("degraded page = %+v", degraded)
	}
}

func TestPostgresSaveToTrackerIsAtomicAndIdempotent(t *testing.T) {
	db := discoveryDB(t)
	owner, sourceID := discoveryOwner(t), "fixture_"+discoveryOwner(t)
	t.Cleanup(func() { cleanupDiscoverySource(t, db, owner, sourceID) })
	store := PostgresStore{DB: db}
	config := compliantSource(sourceID)
	item := Listing{Title: "Engineer", Company: "Acme", Location: "Remote", ListingURL: "https://jobs.example.test/42", FetchedAt: time.Now().UTC(), FreshnessAt: time.Now().UTC()}
	if err := store.Publish(ctxBackground(), config, []Listing{item}); err != nil {
		t.Fatal(err)
	}
	var listingID string
	if err := db.QueryRow(`SELECT id FROM discovery_listings WHERE source_id=$1`, sourceID).Scan(&listingID); err != nil {
		t.Fatal(err)
	}
	first, err := store.SaveToTracker(ctxBackground(), owner, listingID)
	if err != nil {
		t.Fatal(err)
	}
	second, err := store.SaveToTracker(ctxBackground(), owner, listingID)
	if err != nil {
		t.Fatal(err)
	}
	if first.Application.ID == "" || first.Application.ID != second.Application.ID || first.AlreadySaved || !second.AlreadySaved {
		t.Fatalf("save results = first %+v, second %+v", first, second)
	}
	var applications, events, refs int
	if err := db.QueryRow(`SELECT count(*) FROM applications WHERE user_id=$1 AND id=$2 AND status='saved'`, owner, first.Application.ID).Scan(&applications); err != nil {
		t.Fatal(err)
	}
	if err := db.QueryRow(`SELECT count(*) FROM application_events WHERE user_id=$1 AND application_id=$2 AND event_type='created' AND to_status='saved'`, owner, first.Application.ID).Scan(&events); err != nil {
		t.Fatal(err)
	}
	if err := db.QueryRow(`SELECT count(*) FROM discovery_saved_listings WHERE user_id=$1 AND listing_id=$2`, owner, listingID).Scan(&refs); err != nil {
		t.Fatal(err)
	}
	if applications != 1 || events != 1 || refs != 1 {
		t.Fatalf("saved rows: applications=%d events=%d refs=%d", applications, events, refs)
	}
}

func ctxBackground() context.Context { return context.Background() }
