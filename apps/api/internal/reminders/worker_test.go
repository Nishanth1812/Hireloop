package reminders

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"log"
	"strings"
	"testing"
	"time"

	"hireloop/api/internal/monitoring"

	_ "github.com/jackc/pgx/v5/stdlib"
)

func TestBackoffDoublesAndCaps(t *testing.T) {
	w := NewWorker(nil, Config{BackoffBase: 30 * time.Second, BackoffMax: 5 * time.Minute})
	want := []time.Duration{
		30 * time.Second, 60 * time.Second, 120 * time.Second, 240 * time.Second,
		5 * time.Minute, 5 * time.Minute,
	}
	for i, d := range want {
		if got := w.backoff(i + 1); got != d {
			t.Fatalf("backoff(%d) = %s, want %s", i+1, got, d)
		}
	}
}

func TestApplyOutcomeMapsDeliveryStates(t *testing.T) {
	w := NewWorker(nil, Config{MaxRetries: 2, BackoffBase: time.Minute})
	job := Job{RetryCount: 0}
	if tr := w.applyOutcome(job, OutcomeDelivered); tr.State != StateDelivered {
		t.Fatalf("delivered transition = %+v", tr)
	}
	if tr := w.applyOutcome(job, OutcomeAccepted); tr.State != StateAccepted {
		t.Fatalf("accepted transition = %+v", tr)
	}
	tr := w.applyOutcome(job, OutcomeUncertain)
	if tr.State != StateUncertain || tr.RetryCount != 1 || tr.RetryAt == nil {
		t.Fatalf("uncertain transition = %+v", tr)
	}
	tr = w.applyOutcome(job, OutcomeFailed)
	if tr.State != StateFailed || tr.RetryCount != 1 || tr.RetryAt == nil {
		t.Fatalf("failed transition = %+v", tr)
	}
	// The failure that follows the retry limit moves the job to exhausted.
	job.RetryCount = 2
	tr = w.applyOutcome(job, OutcomeFailed)
	if tr.State != StateExhausted || tr.RetryAt != nil {
		t.Fatalf("exhausted transition = %+v", tr)
	}
	// Unknown outcomes behave like failures: honest, and retryable.
	if tr := w.applyOutcome(Job{}, Outcome("mystery")); tr.State != StateFailed {
		t.Fatalf("unknown outcome = %+v", tr)
	}
}

func TestWorkerRetriesPendingDeletionsWithoutDispatcher(t *testing.T) {
	// Pending account deletions must be retried by the worker even when email
	// sending is disabled (no Dispatcher), because keeping Hireloop access
	// blocked depends on Clerk deletion completing.
	calls := 0
	w := NewWorker(nil, Config{
		DeletionRetry: func(context.Context) (int, error) {
			calls++
			if calls == 1 {
				return 0, errors.New("clerk unavailable")
			}
			return 1, nil
		},
	})
	w.RetryDeletionsOnce(context.Background())
	if calls != 1 {
		t.Fatalf("retry calls = %d", calls)
	}
	w.RetryDeletionsOnce(context.Background())
	if calls != 2 {
		t.Fatalf("retry calls after recovery = %d", calls)
	}
}

func TestWorkerEmitsRedactedAccountDeletionAlertEvent(t *testing.T) {
	var output bytes.Buffer
	previous := log.Writer()
	log.SetOutput(&output)
	t.Cleanup(func() { log.SetOutput(previous) })

	w := NewWorker(nil, Config{
		DeletionRetry: func(context.Context) (int, error) {
			return 0, errors.New("provider response contains sensitive details")
		},
	})
	w.RetryDeletionsOnce(context.Background())

	if got := output.String(); !strings.Contains(got, "event=account_deletion_retry_failed") {
		t.Fatalf("retry log %q does not contain the stable alert event", got)
	} else if strings.Contains(got, "sensitive details") {
		t.Fatalf("retry log leaked provider error details: %q", got)
	}
}

func TestWorkerHeartbeatTracksLivenessWithoutSensitiveFields(t *testing.T) {
	var output bytes.Buffer
	previous := log.Writer()
	log.SetOutput(&output)
	t.Cleanup(func() { log.SetOutput(previous) })
	before, _ := monitoring.Snapshot()
	worker := NewWorker(nil, Config{})
	if worker.Alive() {
		t.Fatal("worker is live before its first poll heartbeat")
	}
	worker.heartbeat()
	if !worker.Alive() {
		t.Fatal("worker is not live after a poll heartbeat")
	}
	if got := output.String(); got != "" {
		t.Fatalf("heartbeat must not log per poll: %q", got)
	}
	after, beats := monitoring.Snapshot()
	if after["reminder_heartbeat"] != before["reminder_heartbeat"]+1 || beats["reminder"].IsZero() {
		t.Fatalf("heartbeat state = %d at %v", after["reminder_heartbeat"], beats["reminder"])
	}
}

func TestWorkerRunEmitsHeartbeatAfterPoll(t *testing.T) {
	worker := NewWorker(nil, Config{PollInterval: time.Millisecond, CleanupInterval: time.Hour})
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	if err := worker.Run(ctx); err != nil {
		t.Fatalf("Run: %v", err)
	}
	if !worker.Alive() {
		t.Fatal("poll loop did not emit a live heartbeat")
	}
}

func TestReminderDispatchFailureEventIsRedactedAndCounted(t *testing.T) {
	var output bytes.Buffer
	previous := log.Writer()
	log.SetOutput(&output)
	t.Cleanup(func() { log.SetOutput(previous) })
	before, _ := monitoring.Snapshot()
	job := Job{
		ID: "private-job-id", UserID: "private-owner-id", TaskID: "private-task-id",
		ReminderTiming: Timing24hBefore, RetryCount: 2,
	}
	recordDispatchFailure(job, OutcomeFailed)
	got := output.String()
	if !strings.Contains(got, "event=reminder_dispatch_failed outcome=failed timing=24h_before attempt=3") {
		t.Fatalf("dispatch failure event missing: %q", got)
	}
	for _, sensitive := range []string{"private-job-id", "private-owner-id", "private-task-id", "email@example.test", "resume text", "alias-token", "verification-code"} {
		if strings.Contains(got, sensitive) {
			t.Fatalf("dispatch event leaked %q: %q", sensitive, got)
		}
	}
	after, _ := monitoring.Snapshot()
	if after["reminder_dispatch_failed"] != before["reminder_dispatch_failed"]+1 {
		t.Fatalf("dispatch failure counter = %d", after["reminder_dispatch_failed"])
	}
}

func TestWorkerDoesNotRetryPendingDeletionsOnEveryPollTick(t *testing.T) {
	calls := 0
	w := NewWorker(nil, Config{
		PollInterval:          time.Millisecond,
		DeletionRetryInterval: time.Second,
		DeletionRetry: func(context.Context) (int, error) {
			calls++
			return 0, errors.New("clerk unavailable")
		},
	})
	ctx, cancel := context.WithTimeout(context.Background(), 40*time.Millisecond)
	defer cancel()
	if err := w.Run(ctx); err != nil {
		t.Fatalf("Run: %v", err)
	}
	if calls != 1 {
		t.Fatalf("deletion retries = %d, want only the startup attempt during rapid polling", calls)
	}
}

func TestWorkerWithoutDispatcherIsNotReady(t *testing.T) {
	// A missing provider: the worker idles instead of leasing or
	// exhausting jobs.
	if (NewWorker(nil, Config{})).Ready() {
		t.Fatal("worker without a dispatcher must not be ready")
	}
	if !(NewWorker(nil, Config{Dispatcher: &fakeDispatcher{}})).Ready() {
		t.Fatal("worker with a dispatcher must be ready")
	}
}

func TestConfigNormalizesDefaults(t *testing.T) {
	cfg := Config{}
	cfg.normalize()
	if cfg.PollInterval != time.Second || cfg.LeaseTTL != 30*time.Second ||
		cfg.MaxRetries != 5 || cfg.BackoffBase != 30*time.Second ||
		cfg.BackoffMax != 5*time.Minute || cfg.BatchSize != 25 {
		t.Fatalf("normalized config = %+v", cfg)
	}
}

func TestNextPollDelayBacksOffWhenIdleAndResetsOnWork(t *testing.T) {
	cfg := Config{PollInterval: time.Second, IdleMaxInterval: 8 * time.Second, BatchSize: 25}
	steps := []struct {
		current time.Duration
		claimed int
		failed  bool
		want    time.Duration
	}{
		{time.Second, 0, false, 2 * time.Second},
		{2 * time.Second, 0, false, 4 * time.Second},
		{4 * time.Second, 0, false, 8 * time.Second},
		{8 * time.Second, 0, false, 8 * time.Second},
		{8 * time.Second, 3, false, time.Second},
		{time.Second, 25, false, 0},
		{0, 0, false, time.Second},
		{time.Second, 25, true, 2 * time.Second},
	}
	for i, step := range steps {
		if got := nextPollDelay(step.current, step.claimed, step.failed, cfg); got != step.want {
			t.Errorf("step %d: nextPollDelay(%v, %d, %v) = %v, want %v", i, step.current, step.claimed, step.failed, got, step.want)
		}
	}
}

func TestWorkerKeepsRunningWhenPollsFail(t *testing.T) {
	// Port 1 refuses connections, so every claim fails like a database outage.
	db, err := sql.Open("pgx", "postgres://postgres@127.0.0.1:1/none?sslmode=disable&connect_timeout=1")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	var output bytes.Buffer
	previous := log.Writer()
	log.SetOutput(&output)
	t.Cleanup(func() { log.SetOutput(previous) })
	before, _ := monitoring.Snapshot()
	w := NewWorker(&Store{DB: db}, Config{
		Dispatcher:      &fakeDispatcher{},
		PollInterval:    time.Millisecond,
		IdleMaxInterval: 20 * time.Millisecond,
		CleanupInterval: time.Hour,
		DeletionRetry:   func(context.Context) (int, error) { return 0, nil },
	})
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	if err := w.Run(ctx); err != nil {
		t.Fatalf("Run returned %v; a failed poll must not stop the worker", err)
	}
	after, _ := monitoring.Snapshot()
	if failed := after["reminder_poll_failed"] - before["reminder_poll_failed"]; failed < 2 {
		t.Fatalf("poll failures counted = %d, want repeated retries", failed)
	}
	if w.Alive() {
		t.Fatal("a worker whose polls all fail must not report itself alive")
	}
	if strings.Contains(output.String(), "127.0.0.1") {
		t.Fatalf("poll failure log leaked connection details: %q", output.String())
	}
}
