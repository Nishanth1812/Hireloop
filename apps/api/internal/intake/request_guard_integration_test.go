package intake

import (
	"context"
	"crypto/sha256"
	"sync"
	"testing"
	"time"
)

func TestPostgresRequestGuardSharesLimitsAndReplayClaims(t *testing.T) {
	first, db, owner := openIntakeStore(t)
	second := &PostgresStore{DB: db}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	allowed, err := first.AllowIntakeRequest(ctx, owner, "manual_capture", nil, 1, time.Minute)
	if err != nil || !allowed {
		t.Fatalf("first limit request = %v, %v", allowed, err)
	}
	allowed, err = second.AllowIntakeRequest(ctx, owner, "manual_capture", nil, 1, time.Minute)
	if err != nil || allowed {
		t.Fatalf("second store bypassed shared limit: %v, %v", allowed, err)
	}

	var wg sync.WaitGroup
	results := make(chan bool, 12)
	for i := 0; i < cap(results); i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			store := first
			if i%2 == 1 {
				store = second
			}
			ok, err := store.AllowIntakeRequest(ctx, owner, "forwarded_mail", []byte("shared-key"), 3, time.Minute)
			if err != nil {
				t.Errorf("concurrent limit request: %v", err)
				return
			}
			results <- ok
		}(i)
	}
	wg.Wait()
	close(results)
	accepted := 0
	for ok := range results {
		if ok {
			accepted++
		}
	}
	if accepted != 3 {
		t.Fatalf("concurrent stores accepted %d requests, want 3", accepted)
	}

	digest := sha256.Sum256([]byte("signed request contents stay hashed"))
	claimed, err := first.ClaimSignedRequest(ctx, owner, digest[:])
	if err != nil || !claimed {
		t.Fatalf("first replay claim = %v, %v", claimed, err)
	}
	claimed, err = second.ClaimSignedRequest(ctx, owner, digest[:])
	if err != nil || claimed {
		t.Fatalf("second store accepted replay: %v, %v", claimed, err)
	}
	if err := second.ReleaseSignedRequest(ctx, owner, digest[:]); err != nil {
		t.Fatalf("release replay claim: %v", err)
	}
	claimed, err = first.ClaimSignedRequest(ctx, owner, digest[:])
	if err != nil || !claimed {
		t.Fatalf("claim after release = %v, %v", claimed, err)
	}

	if _, err := db.ExecContext(ctx, `UPDATE public.intake_request_events SET created_at = now() - interval '2 hours' WHERE user_id = $1`, owner); err != nil {
		t.Fatal(err)
	}
	var deleted int
	if err := db.QueryRowContext(ctx, `SELECT cleanup_intake_request_events()`).Scan(&deleted); err != nil {
		t.Fatal(err)
	}
	if deleted != 5 {
		t.Fatalf("cleanup deleted %d rows, want 5", deleted)
	}
}
