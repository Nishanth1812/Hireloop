package reminders

import (
	"context"
	"crypto/rand"
	"errors"
	"log"
	"sync/atomic"
	"time"

	"hireloop/api/internal/monitoring"
)

// Worker claims due reminder jobs and dispatches them through the Dispatcher.
// Polling is the deployment unit: one worker claims a batch of due jobs with
// leases; the same worker recovers jobs whose lease expired when a previous
// worker stopped.
//
// The worker also runs periodic retention cleanup (reminder payloads, CSV
// operations and manual intake evidence) regardless of whether a dispatcher is
// configured, so stored PII is bounded even in no-send deployments.
type Worker struct {
	store      *Store
	dispatcher Dispatcher
	cfg        Config
	now        func() time.Time
	lastBeat   atomic.Int64
}

// Config holds the worker's bounds and its delivery-adapter boundary.
type Config struct {
	// PollInterval is the delay between polls while there is work (default 1s).
	PollInterval time.Duration
	// IdleMaxInterval caps how far the delay grows after empty or failed polls
	// (default 30s). Reminders fire 2h or more before a deadline, so a delay of
	// this size never makes one late in any way a user could notice.
	IdleMaxInterval time.Duration
	// LeaseTTL is how long a claim is held before another worker may recover
	// the job (default 30s).
	LeaseTTL time.Duration
	// MaxRetries is the number of failed attempts that may still be retried;
	// the failure that follows the retry limit moves the job to exhausted
	// (default 5).
	MaxRetries int
	// BackoffBase is the first retry delay; it doubles per retry, capped at
	// BackoffMax (default 30s).
	BackoffBase time.Duration
	// BackoffMax caps the retry delay (default 5m).
	BackoffMax time.Duration
	// BatchSize bounds claimed jobs per poll (default 25).
	BatchSize int
	// Dispatcher is the delivery adapter; nil means NullDispatcher.
	Dispatcher Dispatcher
	// Scope limits claims to these users; empty means every user. Production
	// workers leave this empty.
	Scope []string
	// Now is the clock; tests override it. Defaults to time.Now.
	Now func() time.Time
	// CleanupInterval runs retention cleanup periodically (default 1h).
	// Set to 0 to disable. Runs even when Dispatcher is nil so PII retention
	// bounds are enforced in no-send deployments.
	CleanupInterval time.Duration
	// DeletionRetryInterval retries pending Clerk deletions (default 1m). It is
	// independent of reminder polling and sending, so a provider outage does
	// not turn into a request every second for every pending account.
	DeletionRetryInterval time.Duration
	// DeletionRetry is independent of Dispatcher: a no-send deployment must
	// still finish deletion so tombstones remain safe and can be confirmed.
	DeletionRetry func(context.Context) (int, error)
}

func NewWorker(store *Store, cfg Config) *Worker {
	cfg.normalize()
	var dispatcher Dispatcher
	if cfg.Dispatcher != nil {
		dispatcher = cfg.Dispatcher
	}
	now := cfg.Now
	if now == nil {
		now = time.Now
	}
	return &Worker{store: store, dispatcher: dispatcher, cfg: cfg, now: now}
}

// Ready reports whether the worker has a delivery adapter. With no provider
// configured it idles instead of claiming jobs: a missing provider never
// leases, dispatches or exhausts work.
func (w *Worker) Ready() bool { return w.dispatcher != nil }

// Alive reports whether the poll loop emitted a recent heartbeat. A successful
// poll beats at least once per IdleMaxInterval; repeated poll failures stop the
// heartbeat, so the health check reports them.
func (w *Worker) Alive() bool {
	maxAge := 3 * w.cfg.IdleMaxInterval
	if maxAge < 15*time.Second {
		maxAge = 15 * time.Second
	}
	last := w.lastBeat.Load()
	return last != 0 && time.Since(time.Unix(0, last)) <= maxAge
}

func (w *Worker) heartbeat() {
	now := time.Now().UTC()
	w.lastBeat.Store(now.UnixNano())
	// Heartbeats are counters only: a log line per poll would flood the logs.
	monitoring.Heartbeat("reminder", now)
}

func (c *Config) normalize() {
	if c.PollInterval <= 0 {
		c.PollInterval = time.Second
	}
	if c.IdleMaxInterval <= 0 {
		c.IdleMaxInterval = 30 * time.Second
	}
	if c.IdleMaxInterval < c.PollInterval {
		c.IdleMaxInterval = c.PollInterval
	}
	if c.LeaseTTL <= 0 {
		c.LeaseTTL = 30 * time.Second
	}
	if c.MaxRetries < 0 {
		c.MaxRetries = 0
	} else if c.MaxRetries == 0 {
		c.MaxRetries = defaultMaxRetries
	}
	if c.BackoffBase <= 0 {
		c.BackoffBase = 30 * time.Second
	}
	if c.BackoffMax <= 0 {
		c.BackoffMax = 5 * time.Minute
	}
	if c.BatchSize <= 0 {
		c.BatchSize = 25
	}
	if c.CleanupInterval <= 0 {
		c.CleanupInterval = time.Hour
	}
	if c.DeletionRetryInterval <= 0 {
		c.DeletionRetryInterval = time.Minute
	}
}

// Run polls until ctx is canceled; it returns nil on cancellation.
//
// A failed poll never stops the worker: a database blip or a pooler restart is
// logged, counted and retried with backoff, so reminders, retention cleanup
// and deletion retries keep running. Jobs claimed by a failed batch keep their
// lease and are recovered when it expires. Empty polls back off up to
// IdleMaxInterval so an idle database is not queried every second.
func (w *Worker) Run(ctx context.Context) error {
	delay := w.cfg.PollInterval
	pollTimer := time.NewTimer(delay)
	defer pollTimer.Stop()

	cleanupTicker := time.NewTicker(w.cfg.CleanupInterval)
	defer cleanupTicker.Stop()
	deletionTicker := time.NewTicker(w.cfg.DeletionRetryInterval)
	defer deletionTicker.Stop()

	// Run cleanup and pending-deletion retry once at startup (errors logged,
	// not fatal).
	w.runCleanup(ctx)
	w.RetryDeletionsOnce(ctx)

	failures := 0
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-pollTimer.C:
			claimed, err := w.poll(ctx, w.cfg.BatchSize)
			if ctx.Err() != nil {
				return nil
			}
			if err != nil {
				failures++
				monitoring.Count("reminder_poll_failed")
				// The error text can carry connection details; the event is
				// enough to alert on and the counter shows the rate.
				log.Printf("event=reminder_poll_failed consecutive=%d", failures)
			} else {
				failures = 0
				w.heartbeat()
			}
			delay = nextPollDelay(delay, claimed, err != nil, w.cfg)
			pollTimer.Reset(delay)
		case <-cleanupTicker.C:
			w.runCleanup(ctx)
		case <-deletionTicker.C:
			w.RetryDeletionsOnce(ctx)
		}
	}
}

// nextPollDelay picks the wait before the next poll. A full batch means more
// work is waiting, so the next poll runs at once; any claimed job returns to
// the normal interval; an empty or failed poll doubles the wait up to the cap.
func nextPollDelay(current time.Duration, claimed int, failed bool, cfg Config) time.Duration {
	switch {
	case !failed && claimed >= cfg.BatchSize:
		return 0
	case !failed && claimed > 0:
		return cfg.PollInterval
	}
	next := current * 2
	if next < cfg.PollInterval {
		next = cfg.PollInterval
	}
	if next > cfg.IdleMaxInterval {
		next = cfg.IdleMaxInterval
	}
	return next
}

// runCleanup executes the retention cleanup functions. It runs regardless of
// whether a dispatcher is configured, so PII retention bounds are enforced
// even in no-send deployments. Errors are logged but do not stop the worker;
// transient cleanup failures (e.g., deadlock, lock timeout) are retried on the
// next interval.
func (w *Worker) runCleanup(ctx context.Context) {
	if w.store == nil || w.store.DB == nil {
		return
	}
	var deletedPayloads, deletedEvents int
	err := w.store.DB.QueryRowContext(ctx, `SELECT * FROM cleanup_reminder_retention()`).Scan(&deletedPayloads, &deletedEvents)
	if err != nil {
		w.logCleanupFailure("reminders")
	} else if deletedPayloads > 0 || deletedEvents > 0 {
		log.Printf("retention cleanup: deleted %d payloads, %d pending events", deletedPayloads, deletedEvents)
	}

	// CSV import operation records are retained only for the bounded replay
	// window. A failure here is harmless to delivery work and retried next
	// interval; it must never stop the worker.
	var deletedOperations int
	if err := w.store.DB.QueryRowContext(ctx, `SELECT cleanup_csv_import_operations()`).Scan(&deletedOperations); err != nil {
		w.logCleanupFailure("csv_imports")
	} else if deletedOperations > 0 {
		log.Printf("csv import retention cleanup: deleted %d operation records", deletedOperations)
	}

	// Manual intake evidence is retained for seven days. The cleanup function
	// deletes only expired rows and takes the same owner lock as capture and
	// deletion; failures are logged without text and retried next interval.
	var deletedEvidence int
	if err := w.store.DB.QueryRowContext(ctx, `SELECT cleanup_intake_evidence_retention()`).Scan(&deletedEvidence); err != nil {
		w.logCleanupFailure("intake_evidence")
	} else if deletedEvidence > 0 {
		log.Printf("intake evidence retention cleanup: deleted %d expired captures", deletedEvidence)
	}
	var deletedRequestEvents int
	if err := w.store.DB.QueryRowContext(ctx, `SELECT cleanup_intake_request_events()`).Scan(&deletedRequestEvents); err != nil {
		w.logCleanupFailure("intake_request_events")
	} else if deletedRequestEvents > 0 {
		log.Printf("event=intake_request_cleanup_completed count=%d", deletedRequestEvents)
	}
}

func (w *Worker) logCleanupFailure(name string) {
	monitoring.Count("retention_cleanup_failed_" + name)
	log.Printf("event=retention_cleanup_failed cleanup=%s", name)
}

// RetryDeletionsOnce attempts one bounded batch of eligible account deletions.
// Errors are logged and swallowed: a provider outage must not stop reminder
// work, and later ticks retry. It runs even with no dispatcher configured.
func (w *Worker) RetryDeletionsOnce(ctx context.Context) {
	if w.cfg.DeletionRetry == nil {
		return
	}
	completed, err := w.cfg.DeletionRetry(ctx)
	if err != nil {
		// Use a stable, redacted event for log-based alerting; the underlying
		// error may contain provider or database details.
		log.Printf("event=account_deletion_retry_failed retry=next_interval")
		monitoring.Count("account_deletion_retry_failed")
		return
	}
	if completed > 0 {
		log.Printf("event=account_deletion_retry_completed count=%d", completed)
	}
}

// poll claims due jobs (within Config.Scope when set) and dispatches each one.
// The re-read in dispatchOne means suppression that lands between the claim
// and the dispatch takes effect.
func (w *Worker) poll(ctx context.Context, limit int) (int, error) {
	if !w.Ready() {
		return 0, nil
	}
	now := w.now()
	leaseToken := rand.Text()
	leaseUntil := now.Add(w.cfg.LeaseTTL)
	jobs, err := w.store.ClaimDue(ctx, now, limit, leaseToken, leaseUntil, w.cfg.Scope)
	if err != nil {
		return 0, err
	}
	renewAt := now.Add(w.cfg.LeaseTTL / 2)
	n := 0
	for i, job := range jobs {
		cur := w.now()
		if !cur.Before(renewAt) {
			if err := w.store.RenewLease(ctx, jobs[i:], leaseToken, cur, cur.Add(w.cfg.LeaseTTL)); err != nil {
				return n, err
			}
			renewAt = cur.Add(w.cfg.LeaseTTL / 2)
		}
		if err := w.dispatchOne(ctx, job); err != nil {
			return n, err
		}
		w.heartbeat()
		n++
	}
	return n, nil
}

// dispatchOne dispatches one claimed job through the adapter and records the
// outcome atomically on the worker's lease.
func (w *Worker) dispatchOne(ctx context.Context, job Job) error {
	snap, err := w.store.GetForDispatch(ctx, job.UserID, job.ID)
	if errors.Is(err, ErrNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	current := snap.job
	now := w.now()
	// Suppression, takeover after lease expiry, or an expired lease: never dispatch.
	if current.DeliveryState != StateLeased || current.SuppressReason != "" ||
		job.LeaseToken == "" || current.LeaseToken != job.LeaseToken ||
		current.LeaseUntil.IsZero() || !current.LeaseUntil.After(now) {
		return nil
	}
	// Privacy guard: the task must still exist. Application deletion cascades
	// task deletion, so the worker re-checks here and marks the job
	// suppressed instead of dispatching a reminder for a deleted account.
	if !snap.taskFound {
		return w.store.recordDeliveryForOwner(ctx, current.UserID, current.ID, job.LeaseToken, Transition{
			State: StateSuppressed, Reason: SuppressDeleted, Note: "task deleted",
		})
	}
	if !snap.remindersEnabled {
		return w.store.recordDeliveryForOwner(ctx, current.UserID, current.ID, job.LeaseToken, Transition{
			State: StateSuppressed, Reason: SuppressDisabled, Note: "reminders disabled",
		})
	}
	// Deadline guard: never send a reminder past its deadline. Exact jobs
	// compare against the stored instant; approximate jobs compare the local
	// calendar day, because their date-only task has no true cutoff instant.
	if deadlinePassed(current, now) {
		return w.store.recordDeliveryForOwner(ctx, current.UserID, current.ID, job.LeaseToken, Transition{
			State: StateSuppressed, Reason: SuppressDeadlinePassed, Note: "deadline passed before dispatch",
		})
	}
	n := Notification{
		ID:              current.ID,
		UserID:          current.UserID,
		TaskID:          current.TaskID,
		DueAt:           current.DueAt,
		TrueDeadline:    current.TrueDeadline,
		DueDay:          current.DueDay,
		ReminderZone:    current.ReminderZone,
		ReminderTiming:  current.ReminderTiming,
		Title:           snap.taskTitle,
		Version:         current.DeliveryVersion,
		verifiedVersion: true,
	}
	if snap.hasPayload {
		p := snap.payload
		n.cachedPayload = &p
		n.payloadCreatedAt = snap.payloadCreatedAt
	}
	var outcome Outcome
	var retryAfter time.Duration
	if dd, ok := w.dispatcher.(interface {
		SendWithResult(context.Context, Notification) DispatchResult
	}); ok {
		res := dd.SendWithResult(ctx, n)
		outcome, retryAfter = res.Outcome, res.RetryAfter
	} else {
		outcome = w.dispatcher.Send(ctx, n)
	}
	recordDispatchFailure(current, outcome)
	return w.store.recordDeliveryForOwner(ctx, current.UserID, current.ID, job.LeaseToken,
		w.applyOutcomeWithDelay(current, outcome, retryAfter))
}

func recordDispatchFailure(job Job, outcome Outcome) {
	label := "unknown"
	switch outcome {
	case OutcomeDelivered, OutcomeAccepted:
		return
	case OutcomeFailed:
		label = "failed"
	case OutcomeUncertain:
		label = "uncertain"
	case OutcomePermanent:
		label = "permanent"
	}
	timing := "unknown"
	switch job.ReminderTiming {
	case TimingAtDeadline:
		timing = "at_deadline"
	case Timing2hBefore:
		timing = "2h_before"
	case Timing24hBefore:
		timing = "24h_before"
	case TimingDayBeforeApprox:
		timing = "day_before_approx"
	case TimingMorningOfApprox:
		timing = "morning_of_approx"
	}
	monitoring.Count("reminder_dispatch_failed")
	log.Printf("event=reminder_dispatch_failed outcome=%s timing=%s attempt=%d", label, timing, job.RetryCount+1)
}

// RecordCallback applies an asynchronous provider callback to the job and
// reports whether it was applied. The store deduplicates replays by the
// provider event id, correlates by the job's current provider email id, and
// applies only strictly stronger transitions, so old callbacks cannot
// overwrite rescheduled or terminal jobs.
func (w *Worker) RecordCallback(ctx context.Context, userID, notificationID string, outcome Outcome) (bool, error) {
	job, err := w.store.Get(ctx, userID, notificationID)
	if errors.Is(err, ErrNotFound) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return w.store.RecordCallback(ctx, job.ID, job.ProviderEmailID, w.applyOutcome(job, outcome))
}

// applyOutcome maps a dispatcher outcome to an atomic transition: only a
// confirming adapter sets 'delivered' or 'accepted'; failures, ambiguous
// timeouts and permanent provider errors schedule retries or move the job to
// the terminal state.
func (w *Worker) applyOutcome(job Job, outcome Outcome) Transition {
	return w.applyOutcomeWithDelay(job, outcome, 0)
}

func (w *Worker) applyOutcomeWithDelay(job Job, outcome Outcome, minDelay time.Duration) Transition {
	now := w.now()
	switch outcome {
	case OutcomeDelivered:
		return Transition{State: StateDelivered, Note: "delivered"}
	case OutcomeAccepted:
		return Transition{State: StateAccepted, Note: "accepted"}
	case OutcomeUncertain:
		return w.retryTransition(job, now, StateUncertain,
			"dispatch timed out or returned an ambiguous result; delivery may or may not have happened", minDelay)
	case OutcomePermanent:
		return Transition{State: StatePermanentFailed, Note: "permanent provider failure; not retried"}
	default:
		return w.retryTransition(job, now, StateFailed, "dispatch failed", minDelay)
	}
}

// retryTransition applies the retry limit: the failure that follows the
// limit moves the job to exhausted; otherwise the retry delay is recorded,
// honoring minDelay (e.g. provider Retry-After) as a floor.
func (w *Worker) retryTransition(job Job, now time.Time, state, note string, minDelay time.Duration) Transition {
	if attempts := job.RetryCount + 1; attempts > w.cfg.MaxRetries {
		return Transition{State: StateExhausted, RetryCount: attempts, Note: note + "; retry limit reached"}
	} else {
		delay := w.backoff(attempts)
		if minDelay > delay {
			delay = minDelay
		}
		at := now.Add(delay)
		return Transition{State: state, RetryCount: attempts, RetryAt: &at, Note: note}
	}
}

// deadlinePassed reports whether a claimed job is now past the deadline it
// reminds about. Exact jobs use their stored instant (legacy at_deadline jobs
// have due_at == true_deadline). Approximate jobs have no true instant, so
// they use the captured zone to compare calendar days: a reminder on the due
// day is still eligible, one on a later local day is not. A missing or
// unusable day/zone fails closed and suppresses rather than sending a
// reminder whose deadline cannot be verified.
func deadlinePassed(job Job, now time.Time) bool {
	if job.DueDay != "" {
		day, err := time.Parse("2006-01-02", job.DueDay)
		if err != nil || day.Format("2006-01-02") != job.DueDay || !validApproxZone(job.ReminderZone) {
			return true
		}
		loc, err := time.LoadLocation(job.ReminderZone)
		if err != nil {
			return true
		}
		local := now.In(loc)
		localDay := time.Date(local.Year(), local.Month(), local.Day(), 0, 0, 0, 0, time.UTC)
		return localDay.After(day)
	}
	return !job.TrueDeadline.IsZero() && now.After(job.TrueDeadline)
}

// backoff doubles the base delay per attempt, capped at BackoffMax.
func (w *Worker) backoff(attempt int) time.Duration {
	d := w.cfg.BackoffBase
	for shift := 1; shift < attempt && d < w.cfg.BackoffMax; shift++ {
		d *= 2
	}
	if d > w.cfg.BackoffMax {
		d = w.cfg.BackoffMax
	}
	return d
}
