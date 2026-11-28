package intake

import (
	"context"
	"database/sql"
	"strings"
	"sync"
	"testing"
	"time"
)

// These tests are opt-in through HIRELOOP_TEST_DATABASE_URL. They exercise the
// real unique index, owner advisory lock and retention cleanup against the
// embedded migrations, and remove exactly the rows they create.

func countEvidence(t *testing.T, db *sql.DB, ctx context.Context, owner string) int {
	t.Helper()
	var n int
	if err := db.QueryRowContext(ctx,
		`SELECT count(*) FROM public.intake_evidence WHERE user_id = $1`, owner).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func TestIntakeStoreRetryReturnsStoredRow(t *testing.T) {
	store, db, owner := openIntakeStore(t)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	in := Input{
		Content:    "Subject: Interview\r\nMessage-ID: <abc@example.test>\r\n\r\nPlease confirm the slot.",
		SourceType: SourceTypePaste,
	}
	first, err := store.Create(ctx, owner, in)
	if err != nil {
		t.Fatal(err)
	}

	// Simulate a review decision and a slightly older retention deadline without
	// changing the capture. A retry must return these stored values verbatim.
	if _, err := db.ExecContext(ctx, `
		UPDATE public.intake_evidence
		SET review_status = $2, retention_until = retention_until - interval '1 hour'
		WHERE user_id = $1 AND id = $3`, owner, ReviewDismissed, first.ID); err != nil {
		t.Fatal(err)
	}
	var wantRetention time.Time
	if err := db.QueryRowContext(ctx,
		`SELECT retention_until FROM public.intake_evidence WHERE id = $1`, first.ID).Scan(&wantRetention); err != nil {
		t.Fatal(err)
	}

	// A transport-only change (Date header, source type) must still dedupe.
	retryInput := Input{
		Content:    "Subject: Interview\nDate: Tue, 3 Jan 2026 10:00:00 +0000\nMessage-ID: <ABC@example.test>\n\nPlease confirm the slot.",
		SourceType: SourceTypeUpload,
		FileName:   "retry.eml",
	}
	retry, err := store.Create(ctx, owner, retryInput)
	if err != nil {
		t.Fatal(err)
	}
	if retry.ID != first.ID {
		t.Fatalf("retry created a second row: %q vs %q", retry.ID, first.ID)
	}
	if retry.ReviewStatus != ReviewDismissed {
		t.Fatalf("retry reset review status to %q", retry.ReviewStatus)
	}
	if got, err := time.Parse(time.RFC3339, retry.RetentionUntil); err != nil || !got.Equal(wantRetention) {
		t.Fatalf("retry reset retention to %q (want %v), err = %v", retry.RetentionUntil, wantRetention, err)
	}
	if n := countEvidence(t, db, ctx, owner); n != 1 {
		t.Fatalf("row count after retry = %d, want 1", n)
	}
}

func TestIntakeStoreConcurrentCaptureCreatesOneRow(t *testing.T) {
	store, db, owner := openIntakeStore(t)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	in := Input{Content: "Subject: Concurrent\n\nOne body.", SourceType: SourceTypePaste}
	const workers = 8
	results := make([]Evidence, workers)
	errs := make([]error, workers)
	var wg sync.WaitGroup
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			results[i], errs[i] = store.Create(ctx, owner, in)
		}(i)
	}
	wg.Wait()
	for i, err := range errs {
		if err != nil {
			t.Fatalf("worker %d: %v", i, err)
		}
		if results[i].ID != results[0].ID {
			t.Fatalf("worker %d got row %q, want %q", i, results[i].ID, results[0].ID)
		}
	}
	if n := countEvidence(t, db, ctx, owner); n != 1 {
		t.Fatalf("row count after %d concurrent captures = %d, want 1", workers, n)
	}
}

func TestIntakeStoreRecaptureAfterRetentionCleanup(t *testing.T) {
	store, db, owner := openIntakeStore(t)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	in := Input{Content: "Subject: Stale\n\nExpired body.", SourceType: SourceTypePaste}
	first, err := store.Create(ctx, owner, in)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, `
		UPDATE public.intake_evidence
		SET retention_until = now() - interval '1 minute' WHERE id = $1`, first.ID); err != nil {
		t.Fatal(err)
	}
	var deleted int
	if err := db.QueryRowContext(ctx, `SELECT cleanup_intake_evidence_retention()`).Scan(&deleted); err != nil {
		t.Fatal(err)
	}
	if deleted < 1 {
		t.Fatalf("cleanup deleted %d rows", deleted)
	}
	if n := countEvidence(t, db, ctx, owner); n != 0 {
		t.Fatalf("row count after cleanup = %d, want 0", n)
	}

	// The unique index holds only physical rows: once the expired row is gone,
	// the same evidence can be captured again with a fresh retention window.
	fresh, err := store.Create(ctx, owner, in)
	if err != nil {
		t.Fatalf("fresh capture after cleanup: %v", err)
	}
	if fresh.ID == first.ID {
		t.Fatal("fresh capture reused the deleted row id")
	}
	if n := countEvidence(t, db, ctx, owner); n != 1 {
		t.Fatalf("row count after recapture = %d, want 1", n)
	}
}

func TestIntakeStoreDedupeIsOwnerScoped(t *testing.T) {
	store, db, owner := openIntakeStore(t)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	other := randomIntakeOwner(t)
	t.Cleanup(func() {
		cleanupCtx, cleanupCancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cleanupCancel()
		if _, err := db.ExecContext(cleanupCtx,
			`DELETE FROM public.intake_evidence WHERE user_id = $1`, other); err != nil {
			t.Errorf("cleanup other owner: %v", err)
		}
	})

	in := Input{Content: "Subject: Shared\n\nSame body.", SourceType: SourceTypePaste}
	first, err := store.Create(ctx, owner, in)
	if err != nil {
		t.Fatal(err)
	}
	second, err := store.Create(ctx, other, in)
	if err != nil {
		t.Fatal(err)
	}
	var firstKey, secondKey string
	if err := db.QueryRowContext(ctx,
		`SELECT dedupe_key FROM public.intake_evidence WHERE id = $1`, first.ID).Scan(&firstKey); err != nil {
		t.Fatal(err)
	}
	if err := db.QueryRowContext(ctx,
		`SELECT dedupe_key FROM public.intake_evidence WHERE id = $1`, second.ID).Scan(&secondKey); err != nil {
		t.Fatal(err)
	}
	if firstKey != secondKey {
		t.Fatalf("identical text produced different keys: %q vs %q", firstKey, secondKey)
	}
	if first.ID == second.ID {
		t.Fatal("dedupe crossed owner boundaries")
	}
	if n := countEvidence(t, db, ctx, owner); n != 1 {
		t.Fatalf("owner row count = %d, want 1", n)
	}
	if n := countEvidence(t, db, ctx, other); n != 1 {
		t.Fatalf("other owner row count = %d, want 1", n)
	}
}

func TestIntakeStoreNoMessageIDDedupesOnHeadersAndContent(t *testing.T) {
	store, db, owner := openIntakeStore(t)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	first, err := store.Create(ctx, owner, Input{
		Content: "Subject: Interview\nFrom: recruiter@example.test\n\nBody.", SourceType: SourceTypePaste,
	})
	if err != nil {
		t.Fatal(err)
	}
	// Same subject/from/body, different transport headers and file name.
	retry, err := store.Create(ctx, owner, Input{
		Content:    "Subject: Interview\nFrom: recruiter@example.test\nDate: Wed, 4 Jan 2026\n\nBody.",
		SourceType: SourceTypeUpload, FileName: "forward.eml",
	})
	if err != nil {
		t.Fatal(err)
	}
	if retry.ID != first.ID {
		t.Fatalf("fallback dedupe failed: %q vs %q", retry.ID, first.ID)
	}
	if strings.Contains(retry.ContentHash, " ") || len(retry.ContentHash) != 64 {
		t.Fatalf("content hash = %q", retry.ContentHash)
	}
	if n := countEvidence(t, db, ctx, owner); n != 1 {
		t.Fatalf("row count = %d, want 1", n)
	}
}
