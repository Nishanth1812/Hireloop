package reminders

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"hireloop/api/internal/resend"
)

// Opt-in real-Postgres tests for the Resend wiring: set
// HIRELOOP_TEST_DATABASE_URL to run them; otherwise they skip. Every test
// writes only rows under its fresh random owner and deletes exactly those
// rows in cleanup (jobs, tasks, applications, notification settings, events).

// scriptedDispatcher returns the queued outcomes in order and records calls.
type scriptedDispatcher struct {
	mu       sync.Mutex
	outcomes []Outcome
	calls    []Notification
}

func (d *scriptedDispatcher) Send(_ context.Context, n Notification) Outcome {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.calls = append(d.calls, n)
	if len(d.outcomes) == 0 {
		return OutcomeFailed
	}
	outcome := d.outcomes[0]
	d.outcomes = d.outcomes[1:]
	return outcome
}

func (d *scriptedDispatcher) count() int {
	d.mu.Lock()
	defer d.mu.Unlock()
	return len(d.calls)
}

func TestWorkerTimeoutProducesUncertainAndRetries(t *testing.T) {
	store, db, owner := openStore(t)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	// Use a future true deadline so Schedule creates the advance reminder jobs.
	trueDeadline := time.Now().Add(48 * time.Hour)
	taskID := seedInstantTask(ctx, t, db, owner, trueDeadline)
	if err := store.Schedule(ctx, db, owner, taskID, trueDeadline); err != nil {
		t.Fatal(err)
	}
	// Get the 2h reminder job and set its due_at to the past so it's claimable.
	jobID := jobIDForTaskTiming(ctx, t, db, taskID, Timing2hBefore)
	if jobID == "" {
		t.Fatal("expected 2h job")
	}
	past := time.Now().Add(-time.Hour)
	setJobDueAt(ctx, t, db, jobID, past)

	disp := &scriptedDispatcher{outcomes: []Outcome{OutcomeUncertain, OutcomeAccepted}}
	w := NewWorker(store, Config{Dispatcher: disp, Scope: []string{owner}, BatchSize: 5})
	if _, err := w.poll(ctx, 5); err != nil {
		t.Fatal(err)
	}
	job, err := store.Get(ctx, owner, jobID)
	if err != nil || job.DeliveryState != StateUncertain || job.RetryAt == nil {
		t.Fatalf("job after ambiguous timeout = %+v, %v", job, err)
	}
	// The retry is not due yet: nothing dispatches.
	if _, err := w.poll(ctx, 5); err != nil || disp.count() != 1 {
		t.Fatalf("poll before retry: %v, dispatches = %d", err, disp.count())
	}
	// Push the retry into the past: the same job is re-claimed and, this
	// time, accepted.
	if _, err := db.ExecContext(ctx, `UPDATE reminder_jobs SET retry_at = $1 WHERE id = $2`, time.Now().Add(-time.Second), jobID); err != nil {
		t.Fatal(err)
	}
	if _, err := w.poll(ctx, 5); err != nil || disp.count() != 2 {
		t.Fatalf("poll after retry push: %v, dispatches = %d", err, disp.count())
	}
	job, err = store.Get(ctx, owner, jobID)
	if err != nil || job.DeliveryState != StateAccepted {
		t.Fatalf("job after retry = %+v, %v", job, err)
	}
	for _, n := range disp.calls {
		if n.ID != jobID {
			t.Fatalf("notification identity changed: %s", n.ID)
		}
	}
}

func TestWorkerPermanentFailureIsTerminalAndBlocksCallbacks(t *testing.T) {
	store, db, owner := openStore(t)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	// Use a future true deadline so Schedule creates the advance reminder jobs.
	trueDeadline := time.Now().Add(48 * time.Hour)
	taskID := seedInstantTask(ctx, t, db, owner, trueDeadline)
	if err := store.Schedule(ctx, db, owner, taskID, trueDeadline); err != nil {
		t.Fatal(err)
	}
	// Get the 2h reminder job and set its due_at to the past so it's claimable.
	jobID := jobIDForTaskTiming(ctx, t, db, taskID, Timing2hBefore)
	if jobID == "" {
		t.Fatal("expected 2h job")
	}
	past := time.Now().Add(-time.Hour)
	setJobDueAt(ctx, t, db, jobID, past)

	disp := &scriptedDispatcher{outcomes: []Outcome{OutcomePermanent}}
	w := NewWorker(store, Config{Dispatcher: disp, Scope: []string{owner}, BatchSize: 5})
	if _, err := w.poll(ctx, 5); err != nil {
		t.Fatal(err)
	}
	job, err := store.Get(ctx, owner, jobID)
	if err != nil || job.DeliveryState != StatePermanentFailed {
		t.Fatalf("job after permanent failure = %+v, %v", job, err)
	}
	// A late provider callback cannot overwrite the terminal state.
	applied, err := store.RecordWebhookEvent(ctx, "evt-late", "email-perm", "email.delivered",
		Transition{State: StateDelivered, Note: "provider confirmed delivery"})
	if err != nil || applied {
		t.Fatalf("callback on terminal job = %v, %v", applied, err)
	}
}

func TestResendWebhookEventsApplyMonotonicallyAndClearOnReschedule(t *testing.T) {
	store, db, owner := openStore(t)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	// Use a future true deadline so Schedule creates the advance reminder jobs.
	trueDeadline := time.Now().Add(48 * time.Hour)
	taskID := seedInstantTask(ctx, t, db, owner, trueDeadline)
	if err := store.Schedule(ctx, db, owner, taskID, trueDeadline); err != nil {
		t.Fatal(err)
	}
	jobID := jobIDForTask(ctx, t, db, taskID)
	job, err := store.Get(ctx, owner, jobID)
	if err != nil {
		t.Fatal(err)
	}
	if job.DeliveryVersion != 1 {
		t.Fatalf("first schedule version = %d, want 1", job.DeliveryVersion)
	}
	if err := store.SetProviderEmailID(ctx, jobID, job.DeliveryVersion, "email-v1"); err != nil {
		t.Fatal(err)
	}

	// First event for version 1: delivery confirmed.
	applied, err := store.RecordWebhookEvent(ctx, "evt-1", "email-v1", "email.delivered",
		Transition{State: StateDelivered, Note: "provider confirmed delivery"})
	if err != nil || !applied {
		t.Fatalf("delivered event = %v, %v", applied, err)
	}
	job, err = store.Get(ctx, owner, jobID)
	if err != nil || job.DeliveryState != StateDelivered {
		t.Fatalf("job = %+v, %v", job, err)
	}

	// A replay of the same event is a no-op (persistent dedup).
	applied, err = store.RecordWebhookEvent(ctx, "evt-1", "email-v1", "email.delivered",
		Transition{State: StateDelivered, Note: "provider confirmed delivery"})
	if err != nil || applied {
		t.Fatalf("replay = %v, %v", applied, err)
	}
	// A weaker event cannot overwrite the stronger recorded state
	// (monotonic delivery evidence).
	applied, err = store.RecordWebhookEvent(ctx, "evt-2", "email-v1", "email.sent",
		Transition{State: StateAccepted, Note: "provider accepted the send request"})
	if err != nil || applied {
		t.Fatalf("weaker callback on delivered job = %v, %v", applied, err)
	}

	// Reschedule: the version bumps and the old provider email id is gone.
	newDeadline := trueDeadline.Add(time.Hour)
	if err := store.Schedule(ctx, db, owner, taskID, newDeadline); err != nil {
		t.Fatal(err)
	}
	job, err = store.Get(ctx, owner, jobID)
	if err != nil {
		t.Fatal(err)
	}
	if job.DeliveryVersion != 2 || job.ProviderEmailID != "" {
		t.Fatalf("job after reschedule = %+v", job)
	}
	if _, err := store.GetByProviderEmail(ctx, "email-v1"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("old provider email still correlates: %v", err)
	}
	// Old callbacks for the old email id cannot overwrite the rescheduled job.
	applied, err = store.RecordWebhookEvent(ctx, "evt-3", "email-v1", "email.delivered",
		Transition{State: StateDelivered, Note: "old delivered"})
	if err != nil || applied {
		t.Fatalf("stale callback on rescheduled job = %v, %v", applied, err)
	}
	// The new version maps its own provider email id.
	if err := store.SetProviderEmailID(ctx, jobID, job.DeliveryVersion, "email-v2"); err != nil {
		t.Fatal(err)
	}
	provJob, err := store.GetByProviderEmail(ctx, "email-v2")
	if err != nil || provJob.ID != jobID {
		t.Fatalf("new provider email = %+v, %v", provJob, err)
	}
	applied, err = store.RecordWebhookEvent(ctx, "evt-4", "email-v2", "email.delivered",
		Transition{State: StateDelivered, Note: "provider confirmed delivery"})
	if err != nil || !applied {
		t.Fatalf("delivered event for new version = %v, %v", applied, err)
	}
}

func TestResendWebhookEventConcurrentDedup(t *testing.T) {
	store, db, owner := openStore(t)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	// Use a future true deadline so Schedule creates the advance reminder jobs.
	trueDeadline := time.Now().Add(48 * time.Hour)
	taskID := seedInstantTask(ctx, t, db, owner, trueDeadline)
	if err := store.Schedule(ctx, db, owner, taskID, trueDeadline); err != nil {
		t.Fatal(err)
	}
	jobID := jobIDForTask(ctx, t, db, taskID)
	job, err := store.Get(ctx, owner, jobID)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.SetProviderEmailID(ctx, jobID, job.DeliveryVersion, "email-concurrent"); err != nil {
		t.Fatal(err)
	}

	const attempts = 8
	applied := make([]bool, attempts)
	var wg sync.WaitGroup
	for i := range attempts {
		wg.Add(1)
		go func() {
			defer wg.Done()
			ok, err := store.RecordWebhookEvent(ctx, "evt-concurrent", "email-concurrent", "email.delivered",
				Transition{State: StateDelivered, Note: "provider confirmed delivery"})
			if err != nil {
				t.Errorf("record event: %v", err)
			}
			applied[i] = ok
		}()
	}
	wg.Wait()
	var wins int
	for _, ok := range applied {
		if ok {
			wins++
		}
	}
	if wins != 1 {
		t.Fatalf("concurrent dedup applied %d times, want 1", wins)
	}
	var ledger int
	if err := db.QueryRowContext(ctx, `SELECT count(*) FROM reminder_email_events WHERE provider_event_id = 'evt-concurrent'`).Scan(&ledger); err != nil {
		t.Fatal(err)
	}
	if ledger != 1 {
		t.Fatalf("ledger rows = %d, want 1", ledger)
	}
}

func TestResendDispatcherWithRealStore(t *testing.T) {
	store, db, owner := openStore(t)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	// Use a future true deadline so Schedule creates the advance reminder jobs.
	trueDeadline := time.Now().Add(48 * time.Hour)
	taskID := seedInstantTask(ctx, t, db, owner, trueDeadline)
	if err := store.Schedule(ctx, db, owner, taskID, trueDeadline); err != nil {
		t.Fatal(err)
	}
	// Get the 2h reminder job and set its due_at to the past so it's claimable.
	jobID := jobIDForTaskTiming(ctx, t, db, taskID, Timing2hBefore)
	if jobID == "" {
		t.Fatal("expected 2h job")
	}
	past := time.Now().Add(-time.Hour)
	setJobDueAt(ctx, t, db, jobID, past)

	sender := &captureSender{queue: []captureSenderEntry{{result: resend.Result{Status: resend.StatusAccepted, MessageID: "email-e2e"}}}}
	dispatcher := NewResendDispatcher(store, sender, "hireloop@example.com",
		func(_ context.Context, ownerID string) (string, error) {
			if ownerID != owner {
				t.Errorf("resolver owner = %q, want %q", ownerID, owner)
			}
			return "student@example.com", nil
		})
	w := NewWorker(store, Config{Dispatcher: dispatcher, Scope: []string{owner}, BatchSize: 5})
	if _, err := w.poll(ctx, 5); err != nil {
		t.Fatal(err)
	}
	job, err := store.Get(ctx, owner, jobID)
	if err != nil || job.DeliveryState != StateAccepted {
		t.Fatalf("job after dispatch = %+v, %v", job, err)
	}
	if sender.calls() != 1 || sender.keys[0] != fmt.Sprintf("job:%s:v%d", jobID, job.DeliveryVersion) {
		t.Fatalf("sender calls = %d, keys = %v", sender.calls(), sender.keys)
	}
	// The provider email id persisted through the real store correlates to
	// the job, so a provider callback can now be applied.
	provJob, err := store.GetByProviderEmail(ctx, "email-e2e")
	if err != nil || provJob.ID != jobID {
		t.Fatalf("provider email = %+v, %v", provJob, err)
	}
	applied, err := store.RecordWebhookEvent(ctx, "evt-e2e", "email-e2e", "email.delivered",
		Transition{State: StateDelivered, Note: "provider confirmed delivery"})
	if err != nil || !applied {
		t.Fatalf("callback = %v, %v", applied, err)
	}
	job, err = store.Get(ctx, owner, jobID)
	if err != nil || job.DeliveryState != StateDelivered {
		t.Fatalf("job after callback = %+v, %v", job, err)
	}
}

func TestWorkerDefaultNoSendWithoutDispatcher(t *testing.T) {
	store, db, owner := openStore(t)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	// Use a future true deadline so Schedule creates the advance reminder jobs.
	trueDeadline := time.Now().Add(48 * time.Hour)
	taskID := seedInstantTask(ctx, t, db, owner, trueDeadline)
	if err := store.Schedule(ctx, db, owner, taskID, trueDeadline); err != nil {
		t.Fatal(err)
	}
	// Get the 2h reminder job and set its due_at to the past so it's claimable.
	jobID := jobIDForTaskTiming(ctx, t, db, taskID, Timing2hBefore)
	if jobID == "" {
		t.Fatal("expected 2h job")
	}
	past := time.Now().Add(-time.Hour)
	setJobDueAt(ctx, t, db, jobID, past)

	w := NewWorker(store, Config{Scope: []string{owner}, BatchSize: 5})
	if w.Ready() {
		t.Fatal("worker must not be ready without a dispatcher")
	}
	if n, err := w.poll(ctx, 5); err != nil || n != 0 {
		t.Fatalf("poll = %d, %v; a missing provider must not lease or exhaust jobs", n, err)
	}
	job, err := store.Get(ctx, owner, jobID)
	if err != nil || job.DeliveryState != StateScheduled || job.LeaseToken != "" || job.RetryCount != 0 {
		t.Fatalf("job = %+v, %v", job, err)
	}
	// Even with the job due, a missing provider still leases nothing and
	// never exhausts it.
	if _, err := db.ExecContext(ctx, `UPDATE reminder_jobs SET due_at = $1 WHERE id = $2`, past.Add(-time.Hour), jobID); err != nil {
		t.Fatal(err)
	}
	if n, err := w.poll(ctx, 5); err != nil || n != 0 {
		t.Fatalf("poll = %d, %v", n, err)
	}
	job, err = store.Get(ctx, owner, jobID)
	if err != nil || job.DeliveryState != StateScheduled {
		t.Fatalf("job = %+v, %v", job, err)
	}
}

func TestWebhookEventsRespectOwner(t *testing.T) {
	store, db, owner := openStore(t)
	ownerB := randomOwner(t)
	registerCleanup(t, db, ownerB)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	// Use a future true deadline so Schedule creates the advance reminder jobs.
	trueDeadline := time.Now().Add(48 * time.Hour)
	taskID := seedInstantTask(ctx, t, db, owner, trueDeadline)
	if err := store.Schedule(ctx, db, owner, taskID, trueDeadline); err != nil {
		t.Fatal(err)
	}
	jobID := jobIDForTask(ctx, t, db, taskID)
	job, err := store.Get(ctx, owner, jobID)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.SetProviderEmailID(ctx, jobID, job.DeliveryVersion, "email-owner"); err != nil {
		t.Fatal(err)
	}

	applied, err := store.RecordWebhookEvent(ctx, "evt-owner", "email-owner", "email.delivered",
		Transition{State: StateDelivered, Note: "provider confirmed delivery"})
	if err != nil || !applied {
		t.Fatalf("delivered event = %v, %v", applied, err)
	}
	// The job belongs to the owner: another owner sees not-found and cannot
	// act on it through the worker's owner-scoped callback path.
	if _, err := store.Get(ctx, ownerB, jobID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("other owner Get = %v", err)
	}
	w := NewWorker(store, Config{Scope: []string{owner}})
	if applied, err := w.RecordCallback(ctx, ownerB, jobID, OutcomeFailed); err != nil || applied {
		t.Fatalf("other owner callback = %v, %v", applied, err)
	}
	job, err = store.Get(ctx, owner, jobID)
	if err != nil || job.DeliveryState != StateDelivered {
		t.Fatalf("job = %+v, %v", job, err)
	}
}

func TestAcceptedThenFailedWebhookResendsWithNewVersionAndExhaustsAtLimit(t *testing.T) {
	store, db, owner := openStore(t)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	trueDeadline := time.Now().Add(48 * time.Hour)
	taskID := seedInstantTask(ctx, t, db, owner, trueDeadline)
	if err := store.Schedule(ctx, db, owner, taskID, trueDeadline); err != nil {
		t.Fatal(err)
	}
	jobID := jobIDForTaskTiming(ctx, t, db, taskID, Timing2hBefore)
	past := time.Now().Add(-time.Hour)
	setJobDueAt(ctx, t, db, jobID, past)

	sender := &captureSender{queue: []captureSenderEntry{
		{result: resend.Result{Status: resend.StatusAccepted, MessageID: "email-v1-fail"}},
		{result: resend.Result{Status: resend.StatusAccepted, MessageID: "email-v2-ok"}},
	}}
	dispatcher := NewResendDispatcher(store, sender, "hireloop@example.com",
		func(_ context.Context, _ string) (string, error) { return "student@example.com", nil })
	w := NewWorker(store, Config{Dispatcher: dispatcher, Scope: []string{owner}, BatchSize: 5})

	// First send accepted at v1.
	if _, err := w.poll(ctx, 5); err != nil {
		t.Fatal(err)
	}
	job, err := store.Get(ctx, owner, jobID)
	if err != nil || job.DeliveryState != StateAccepted || job.DeliveryVersion != 1 || job.ProviderEmailID != "email-v1-fail" {
		t.Fatalf("after first dispatch = %+v, %v", job, err)
	}

	// Resend reports email.failed after acceptance: job must move to failed,
	// bump delivery_version, clear live provider mapping, and schedule retry.
	trFail, ok := TransitionForEvent(resend.EventFailed)
	if !ok {
		t.Fatal("missing failed transition")
	}
	applied, err := store.RecordWebhookEvent(ctx, "evt-af-1", "email-v1-fail", string(resend.EventFailed), trFail)
	if err != nil || !applied {
		t.Fatalf("email.failed after accepted = %v, %v", applied, err)
	}
	job, err = store.Get(ctx, owner, jobID)
	if err != nil || job.DeliveryState != StateFailed || job.DeliveryVersion != 2 || job.ProviderEmailID != "" || job.RetryCount != 1 || job.RetryAt == nil {
		t.Fatalf("after email.failed = %+v, %v", job, err)
	}

	// Duplicate or late webhooks for the failed v1 email must not disturb v2.
	if applied, err := store.RecordWebhookEvent(ctx, "evt-af-1-dup", "email-v1-fail", string(resend.EventFailed), trFail); err != nil || applied {
		t.Fatalf("duplicate v1 failed = %v, %v", applied, err)
	}
	if applied, err := store.RecordWebhookEvent(ctx, "evt-af-1-sent", "email-v1-fail", string(resend.EventSent), Transition{State: StateAccepted}); err != nil || applied {
		t.Fatalf("late v1 sent = %v, %v", applied, err)
	}

	// Make retry due and poll again: must send with new idempotency key v2.
	if _, err := db.ExecContext(ctx, `UPDATE reminder_jobs SET retry_at = $1 WHERE id = $2`, time.Now().Add(-time.Second), jobID); err != nil {
		t.Fatal(err)
	}
	if _, err := w.poll(ctx, 5); err != nil {
		t.Fatal(err)
	}
	if sender.calls() != 2 {
		t.Fatalf("sender calls = %d, want 2", sender.calls())
	}
	if sender.keys[0] != fmt.Sprintf("job:%s:v1", jobID) || sender.keys[1] != fmt.Sprintf("job:%s:v2", jobID) {
		t.Fatalf("idempotency keys = %v, want v1 then v2", sender.keys)
	}
	job, err = store.Get(ctx, owner, jobID)
	if err != nil || job.DeliveryState != StateAccepted || job.DeliveryVersion != 2 || job.ProviderEmailID != "email-v2-ok" {
		t.Fatalf("after v2 resend = %+v, %v", job, err)
	}

	// Confirm delivery on v2; a subsequent late failure must never overwrite delivered.
	if applied, err := store.RecordWebhookEvent(ctx, "evt-af-2-del", "email-v2-ok", string(resend.EventDelivered), Transition{State: StateDelivered}); err != nil || !applied {
		t.Fatalf("v2 delivered = %v, %v", applied, err)
	}
	if applied, err := store.RecordWebhookEvent(ctx, "evt-af-2-late-fail", "email-v2-ok", string(resend.EventFailed), trFail); err != nil || applied {
		t.Fatalf("late fail after delivered = %v, %v", applied, err)
	}
	job, err = store.Get(ctx, owner, jobID)
	if err != nil || job.DeliveryState != StateDelivered || job.DeliveryVersion != 2 {
		t.Fatalf("after late fail on delivered = %+v, %v", job, err)
	}

	// Attempts exhausted on accepted -> email.failed transitions to exhausted (terminal).
	task2 := seedInstantTask(ctx, t, db, owner, trueDeadline)
	if err := store.Schedule(ctx, db, owner, task2, trueDeadline); err != nil {
		t.Fatal(err)
	}
	jobID2 := jobIDForTaskTiming(ctx, t, db, task2, Timing2hBefore)
	if err := store.SetProviderEmailID(ctx, jobID2, 1, "email-exhaust-limit"); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, `UPDATE reminder_jobs SET delivery_state = 'accepted', retry_count = $1 WHERE id = $2`, 5, jobID2); err != nil {
		t.Fatal(err)
	}
	if applied, err := store.RecordWebhookEvent(ctx, "evt-af-exhaust", "email-exhaust-limit", string(resend.EventFailed), trFail); err != nil || !applied {
		t.Fatalf("failed at retry limit = %v, %v", applied, err)
	}
	job2, err := store.Get(ctx, owner, jobID2)
	if err != nil || job2.DeliveryState != StateExhausted || job2.RetryAt != nil || job2.DeliveryVersion != 1 {
		t.Fatalf("exhausted job = %+v, %v", job2, err)
	}
}

func TestAcceptedThenSuppressedWebhookIsTerminal(t *testing.T) {
	store, db, owner := openStore(t)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	trueDeadline := time.Now().Add(48 * time.Hour)
	taskID := seedInstantTask(ctx, t, db, owner, trueDeadline)
	if err := store.Schedule(ctx, db, owner, taskID, trueDeadline); err != nil {
		t.Fatal(err)
	}
	jobID := jobIDForTaskTiming(ctx, t, db, taskID, Timing2hBefore)
	if err := store.SetProviderEmailID(ctx, jobID, 1, "email-sup-1"); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, `UPDATE reminder_jobs SET delivery_state = 'accepted' WHERE id = $1`, jobID); err != nil {
		t.Fatal(err)
	}

	trSup, ok := TransitionForEvent(resend.EventSuppressed)
	if !ok {
		t.Fatal("missing suppressed transition")
	}
	if applied, err := store.RecordWebhookEvent(ctx, "evt-sup-1", "email-sup-1", string(resend.EventSuppressed), trSup); err != nil || !applied {
		t.Fatalf("suppressed after accepted = %v, %v", applied, err)
	}
	job, err := store.Get(ctx, owner, jobID)
	if err != nil || job.DeliveryState != StateSuppressed || job.ProviderEmailID != "" {
		t.Fatalf("job after suppressed = %+v, %v", job, err)
	}
	// Late events cannot revive or overwrite a suppressed job.
	if applied, err := store.RecordWebhookEvent(ctx, "evt-sup-2", "email-sup-1", string(resend.EventSent), Transition{State: StateAccepted}); err != nil || applied {
		t.Fatalf("late sent after suppressed = %v, %v", applied, err)
	}
	if applied, err := store.RecordWebhookEvent(ctx, "evt-sup-3", "email-sup-1", string(resend.EventDelivered), Transition{State: StateDelivered}); err != nil || applied {
		t.Fatalf("late delivered after suppressed = %v, %v", applied, err)
	}
}

func TestWorkerHonorsRetryAfterMinimumDelayOn429(t *testing.T) {
	store, db, owner := openStore(t)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	now := time.Now().UTC().Truncate(time.Second)
	trueDeadline := now.Add(48 * time.Hour)
	taskID := seedInstantTask(ctx, t, db, owner, trueDeadline)
	if err := store.Schedule(ctx, db, owner, taskID, trueDeadline); err != nil {
		t.Fatal(err)
	}
	jobID := jobIDForTaskTiming(ctx, t, db, taskID, Timing2hBefore)
	setJobDueAt(ctx, t, db, jobID, now.Add(-time.Hour))

	sender := &captureSender{queue: []captureSenderEntry{
		{result: resend.Result{Status: resend.StatusRetryable, RetryAfter: 2 * time.Minute}},
		{result: resend.Result{Status: resend.StatusRetryable, RetryAfter: 10 * time.Second}},
	}}
	dispatcher := NewResendDispatcher(store, sender, "hireloop@example.com",
		func(_ context.Context, _ string) (string, error) { return "student@example.com", nil })
	w := NewWorker(store, Config{
		Dispatcher:  dispatcher,
		Scope:       []string{owner},
		BatchSize:   5,
		BackoffBase: 30 * time.Second,
		BackoffMax:  5 * time.Minute,
		Now:         func() time.Time { return now },
	})

	// Retry-After (2m) > backoff (30s): must wait at least 2m.
	if _, err := w.poll(ctx, 5); err != nil {
		t.Fatal(err)
	}
	job, err := store.Get(ctx, owner, jobID)
	if err != nil || job.DeliveryState != StateFailed || job.RetryAt == nil {
		t.Fatalf("after 429 = %+v, %v", job, err)
	}
	if delay := job.RetryAt.Sub(now); delay < 2*time.Minute {
		t.Fatalf("retry delay = %v, want >= 2m from Retry-After", delay)
	}

	// Retry-After (10s) < backoff (60s for attempt 2): keep larger backoff.
	if _, err := db.ExecContext(ctx, `UPDATE reminder_jobs SET retry_at = $1 WHERE id = $2`, now.Add(-time.Second), jobID); err != nil {
		t.Fatal(err)
	}
	if _, err := w.poll(ctx, 5); err != nil {
		t.Fatal(err)
	}
	job, err = store.Get(ctx, owner, jobID)
	if err != nil || job.DeliveryState != StateFailed || job.RetryAt == nil {
		t.Fatalf("after second 429 = %+v, %v", job, err)
	}
	if delay := job.RetryAt.Sub(now); delay < time.Minute {
		t.Fatalf("retry delay = %v, want >= 1m backoff when Retry-After is smaller", delay)
	}
}
