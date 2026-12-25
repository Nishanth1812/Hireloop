// Package reminders implements Hireloop's durable reminder core: owner-scoped
// PostgreSQL scheduling of reminder jobs for confirmed instant deadlines, plus
// a worker that claims due jobs with leases and dispatches them through a
// Dispatcher adapter.
//
// Delivery-state machine (explicit; only set by evidence). 'leased' is the
// transient claim a worker takes on a due job; outcomes must be strictly
// stronger than the current state (stateRank), so terminal states cannot be
// overwritten by weaker transitions and the inherent suppress/send race
// resolves in favor of recorded evidence: a suppress that lands after the
// worker started a dispatch cannot recall the email, but nothing weaker may
// then overwrite the recorded outcome.
//
//	scheduled   due_at reached; waiting for a worker to pick it up
//	leased      a worker holds the lease (lease_token, lease_until) and is
//	            dispatching
//	accepted    the adapter accepted the send request; delivery unconfirmed
//	delivered   the adapter confirmed delivery
//	uncertain   ambiguous timeout: the send may or may not have happened
//	failed      retryable failure; retry_at carries the backoff schedule
//	exhausted   retry limit reached; terminal until the task is rescheduled
//	suppressed  stale or disabled: the reminder must not fire
//	permanent_failed
//	            a permanent provider error (for example Resend rejecting the
//	            recipient); terminal until the task is rescheduled
//
// Identity and retries: the job id is the notification identity the provider
// sees; retries keep the same job row, so every dispatch uses the same
// notification id.
//
// Versioning and provider correlation (migration 009): delivery_version
// bumps on every Schedule reactivation; provider_email_id and
// provider_version map the provider's email id to that version and are
// cleared on reactivation and suppression, so old callbacks cannot
// overwrite rescheduled jobs. The worker's idempotency key is
// "job:<id>:v<version>" and the payload is byte-stable per version, so
// Resend's 24-hour idempotency key retention returns the original result
// for same-version retries while a rescheduled job gets a fresh key and a
// fresh provider email id.
//
// Event dedup and recovery (migration 010): reminder_email_events persists
// every verified provider event by its svix-id (the provider's replay
// identity); the unique provider_event_id is the persistent dedup, robust
// across reschedules. The ledger row and the job transition commit in one
// transaction, so a crash cannot lose an event by making its retry look like
// a replay. An event that beats the provider-email write is kept pending and
// reconciled when that write lands; a late event for a suppressed/rescheduled
// job is recorded as evidence through reminder_provider_emails and never
// revives the job.
//
// Retry and duplicate policy (documented, not assumed): a failed or uncertain
// dispatch is retried with exponential backoff while the failure count is at
// most MaxRetries; the failure that follows the retry limit moves the job to
// exhausted. Uncertain jobs may produce duplicate sends within the retry
// window because delivery was not confirmed. No delivery is implied:
// 'delivered' is set only by an adapter that confirms delivery.
package reminders

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"hireloop/api/internal/resend"

	// The browser-zone offset used by approximate reminders must resolve on
	// hosts (including Windows) with no system tzdata installed.
	_ "time/tzdata"
)

// Delivery states.
const (
	StateScheduled  = "scheduled"
	StateLeased     = "leased"
	StateAccepted   = "accepted"
	StateDelivered  = "delivered"
	StateUncertain  = "uncertain"
	StateFailed     = "failed"
	StateExhausted  = "exhausted"
	StateSuppressed = "suppressed"
	// StatePermanentFailed is terminal: a permanent provider error (for
	// example Resend rejecting the recipient) that retrying cannot fix.
	StatePermanentFailed = "permanent_failed"
)

const defaultMaxRetries = 5

// stateRank orders the states by the strength of the outcome they record.
// Transitions are monotonic when the target rank is strictly greater than
// the current rank, with one explicit exception: a provider-reported failure
// after acceptance moves the job back to failed (with a new delivery_version)
// so it can be re-sent safely within attempt limits.
func stateRank(state string) int {
	switch state {
	case StateScheduled:
		return 0
	case StateLeased:
		return 1
	case StateFailed:
		return 2
	case StateUncertain:
		return 3
	case StateAccepted:
		return 4
	case StateExhausted:
		return 5
	case StateSuppressed:
		return 6
	case StatePermanentFailed:
		return 7
	case StateDelivered:
		return 8
	}
	return -1
}

func isTerminal(state string) bool {
	switch state {
	case StateDelivered, StateExhausted, StateSuppressed, StatePermanentFailed:
		return true
	}
	return false
}

// transitionAllowed reports whether applying target after current preserves
// delivery evidence. 'leased' is the transient claim a worker takes on a due
// job; 'accepted' may transition to 'failed' (retry with new version) or
// 'suppressed' (terminal); 'suppressed' and 'delivered' are terminal.
func transitionAllowed(current, target string) bool {
	if target == StateLeased {
		return current != StateDelivered && !isTerminal(current)
	}
	if current == StateSuppressed {
		return false
	}
	if current == StateAccepted && target == StateFailed {
		return true
	}
	return stateRank(target) > stateRank(current)
}

// stateRankSQL mirrors stateRank for guarded SQL updates. permanent_failed is
// included: leaving it out would make its CASE value -1 and allow an
// equal-rank transition to overwrite a terminal permanent failure.
const stateRankSQL = `CASE delivery_state
	WHEN 'scheduled' THEN 0 WHEN 'leased' THEN 1 WHEN 'failed' THEN 2
	WHEN 'uncertain' THEN 3 WHEN 'accepted' THEN 4 WHEN 'exhausted' THEN 5
	WHEN 'suppressed' THEN 6 WHEN 'permanent_failed' THEN 7
	WHEN 'delivered' THEN 8 ELSE -1 END`

// providerRetryBackoff is the bounded delay used when a provider event
// schedules a retry. It uses the documented worker defaults (30s, doubling,
// capped at 5m) so a webhook can never shorten the retry window.
func providerRetryBackoff(attempt int) time.Duration {
	d := 30 * time.Second
	for shift := 1; shift < attempt && d < 5*time.Minute; shift++ {
		d *= 2
	}
	if d > 5*time.Minute {
		d = 5 * time.Minute
	}
	return d
}

// ReminderTiming identifies when an advance reminder fires relative to
// the true deadline.
type ReminderTiming string

const (
	Timing24hBefore ReminderTiming = "24h_before"
	Timing2hBefore  ReminderTiming = "2h_before"
	// Approximate reminders for a date-only deadline. They are nudges at a
	// chosen local hour, not assertions about a cutoff the user never gave.
	TimingDayBeforeApprox ReminderTiming = "day_before_approx"
	TimingMorningOfApprox ReminderTiming = "morning_of_approx"
	// TimingAtDeadline is the legacy single-job behavior: the reminder
	// fires at the exact deadline. Kept for forward-compatible migration
	// of existing jobs; new scheduling never creates this timing.
	TimingAtDeadline ReminderTiming = "at_deadline"
)

// Local hours chosen for the two approximate date-only reminders. They are
// deliberately ordinary working hours: a day-before nudge in the evening and
// a morning-of nudge before the day gets busy. They are documented product
// choices, not a cutoff inferred from the task's date.
const (
	ApproxDayBeforeLocalHour = 18
	ApproxMorningLocalHour   = 9
)

// Suppression reasons recorded on a job when it must not fire.
const (
	SuppressCompleted      = "completed"
	SuppressCancelled      = "cancelled"
	SuppressDeleted        = "deleted"
	SuppressRescheduled    = "rescheduled"
	SuppressDisabled       = "disabled"
	SuppressDeadlinePassed = "deadline_passed"
)

var ErrNotFound = errors.New("reminder job not found")

// Executor is the write surface of the store: the transaction a caller's own
// write lives in (the tasks and applications modules pass their tx so job
// changes commit with the task change), or the store's *sql.DB in tests.
type Executor interface {
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
}

// Job is the stored entity. The job id is the stable notification identity
// the provider sees on every dispatch.
type Job struct {
	ID     string
	UserID string
	TaskID string
	// DueAt is the reminder time (when this advance reminder should fire).
	// For 24h_before: true_deadline - 24h. For 2h_before: true_deadline - 2h.
	// For legacy at_deadline: equals true_deadline.
	DueAt time.Time
	// TrueDeadline is the task's actual instant deadline. Used for the
	// dispatch guard (never send past deadline) and rendered in the email.
	TrueDeadline time.Time
	// ReminderTiming identifies which advance reminder this job is.
	ReminderTiming ReminderTiming
	// DueDay and ReminderZone are set only for approximate date-only
	// reminders. They drive a calendar-day dispatch guard and the email label;
	// TrueDeadline stays zero because no exact cutoff was ever stored.
	DueDay         string
	ReminderZone   string
	DeliveryState  string
	SuppressReason string
	LeaseToken     string
	LeaseUntil     time.Time
	RetryCount     int
	RetryAt        *time.Time
	CallbackKey    string
	DeliveryNote   string
	// DeliveryVersion is bumped by Schedule on every reactivation. Together
	// with ProviderEmailID it identifies one logical send.
	DeliveryVersion int
	// ProviderEmailID is the Resend email id the worker received for the
	// current version; ProviderVersion is the delivery version it belongs
	// to. Both are cleared on reactivation and suppression.
	ProviderEmailID string
	ProviderVersion int
	UpdatedAt       time.Time
}

// Transition is the atomic write applied to a job: target state, suppression
// reason, retry bookkeeping and the adapter note.
type Transition struct {
	State      string
	Reason     string
	Note       string
	RetryCount int
	RetryAt    *time.Time
	// ScheduleRetry asks the store to compute a bounded backoff from the
	// job's existing retry count instead of replacing retry bookkeeping with
	// zero/nil. Provider 'email.failed' events use it so a webhook cannot
	// reset retries and put the worker into a hot dispatch loop.
	ScheduleRetry bool
}

// Store reads and writes reminder_jobs and user_notification_settings.
type Store struct{ DB *sql.DB }

// JobSpec is one reminder to activate for a task. Exact-instant specs carry a
// TrueDeadline and no DueDay/Zone; approximate specs carry a DueDay and Zone
// and leave TrueDeadline zero, because no exact cutoff was ever stored.
type JobSpec struct {
	Timing       ReminderTiming
	DueAt        time.Time
	TrueDeadline time.Time
	DueDay       string
	Zone         string
}

// ApproxSlot is a computed approximate reminder for a date-only deadline.
type ApproxSlot struct {
	Timing ReminderTiming
	DueAt  time.Time
	DueDay string
	Zone   string
}

// Reschedule replaces every unsent job for a task with specs. Existing jobs
// are suppressed first (handling reschedules, precision changes and
// precision switches); each spec is then inserted or reactivated by timing.
// Every reactivation bumps delivery_version and clears the provider mapping
// and callback bookkeeping, so the next dispatch uses a fresh per-version
// idempotency key and old provider events for previous versions cannot
// overwrite the reactivated job. Terminal jobs are left alone by the
// suppression and become a new logical send if their timing is reactivated.
func (s *Store) Reschedule(ctx context.Context, w Executor, userID, taskID string, specs []JobSpec) error {
	_, err := w.ExecContext(ctx, `UPDATE reminder_jobs
		SET delivery_state = '`+StateSuppressed+`', suppress_reason = '`+SuppressRescheduled+`',
			lease_token = NULL, lease_until = NULL, retry_at = NULL,
			provider_email_id = NULL, provider_version = NULL, updated_at = now()
		WHERE user_id = $1 AND task_id = $2 AND delivery_state IN ('scheduled','leased','failed','uncertain')`,
		userID, taskID)
	if err != nil {
		return err
	}
	for _, spec := range specs {
		if err := s.scheduleOne(ctx, w, userID, taskID, spec); err != nil {
			return err
		}
	}
	return nil
}

// Schedule activates or reactivates the two advance reminder jobs for an
// exact-instant deadline: one at 24h and one at 2h before it. Only future
// slots are scheduled. Date-only deadlines never get a job here; callers use
// ScheduleApprox for those.
func (s *Store) Schedule(ctx context.Context, w Executor, userID, taskID string, trueDeadline time.Time) error {
	now := time.Now()
	specs := []JobSpec{}
	if d24 := trueDeadline.Add(-24 * time.Hour); d24.After(now) {
		specs = append(specs, JobSpec{Timing: Timing24hBefore, DueAt: d24, TrueDeadline: trueDeadline})
	}
	if d2 := trueDeadline.Add(-2 * time.Hour); d2.After(now) {
		specs = append(specs, JobSpec{Timing: Timing2hBefore, DueAt: d2, TrueDeadline: trueDeadline})
	}
	return s.Reschedule(ctx, w, userID, taskID, specs)
}

// ScheduleApprox activates or reactivates the approximate day-before and
// morning-of jobs computed for a date-only deadline. Passing no slots
// suppresses any previous jobs, which is how a cleared or changed deadline
// retires stale reminders.
func (s *Store) ScheduleApprox(ctx context.Context, w Executor, userID, taskID string, slots []ApproxSlot) error {
	specs := make([]JobSpec, 0, len(slots))
	for _, slot := range slots {
		specs = append(specs, JobSpec{
			Timing: slot.Timing, DueAt: slot.DueAt,
			DueDay: slot.DueDay, Zone: slot.Zone,
		})
	}
	return s.Reschedule(ctx, w, userID, taskID, specs)
}

// scheduleOne inserts or reactivates a single reminder job. The delivery
// version bump and provider mapping clear ensure a fresh idempotency key.
// Terminal states are not excluded: a delivered/exhausted/permanent_failed
// job from an old deadline becomes a new logical send for the new deadline.
func (s *Store) scheduleOne(ctx context.Context, w Executor, userID, taskID string, spec JobSpec) error {
	var trueDeadline, dueDay, zone any
	if !spec.TrueDeadline.IsZero() {
		trueDeadline = spec.TrueDeadline
	}
	if spec.DueDay != "" {
		dueDay = spec.DueDay
	}
	if spec.Zone != "" {
		zone = spec.Zone
	}
	res, err := w.ExecContext(ctx, `INSERT INTO reminder_jobs
		(user_id, task_id, due_at, true_deadline, reminder_timing, due_day, reminder_zone, delivery_version)
		VALUES ($1, $2, $3, $4, $5, $6, $7, 1)
		ON CONFLICT (task_id, reminder_timing) DO UPDATE SET
			delivery_state = '`+StateScheduled+`',
			due_at = $3,
			true_deadline = $4,
			due_day = $6,
			reminder_zone = $7,
			delivery_version = reminder_jobs.delivery_version + 1,
			lease_token = NULL, lease_until = NULL,
			retry_count = 0, retry_at = NULL, callback_key = NULL,
			delivery_note = NULL, suppress_reason = NULL,
			provider_email_id = NULL, provider_version = NULL,
			updated_at = now()
		WHERE reminder_jobs.user_id = $8`, userID, taskID, spec.DueAt, trueDeadline, spec.Timing, dueDay, zone, userID)
	if err != nil {
		return err
	}
	affected, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if affected == 0 {
		return errors.New("reminders: task id belongs to another owner")
	}
	return nil
}

// DateApproxSlots computes the two approximate reminders for a date-only
// deadline in the browser zone captured at creation. Both use calendar-day
// arithmetic, not a 24-hour offset, so they stay on the intended local day
// across DST changes. A slot whose instant is not in the future is omitted:
// past deadlines never get a reminder. An unusable day or zone yields no
// slots rather than an invented time.
func DateApproxSlots(dueDay, zone string, now time.Time) []ApproxSlot {
	day, err := time.Parse("2006-01-02", dueDay)
	if err != nil || day.Format("2006-01-02") != dueDay || !validApproxZone(zone) {
		return nil
	}
	loc, err := time.LoadLocation(zone)
	if err != nil {
		return nil
	}
	candidates := []struct {
		timing ReminderTiming
		day    time.Time
		hour   int
	}{
		{TimingDayBeforeApprox, day.AddDate(0, 0, -1), ApproxDayBeforeLocalHour},
		{TimingMorningOfApprox, day, ApproxMorningLocalHour},
	}
	slots := []ApproxSlot{}
	for _, candidate := range candidates {
		at := approxLocalInstant(candidate.day, candidate.hour, loc)
		if !at.After(now) {
			continue
		}
		slots = append(slots, ApproxSlot{
			Timing: candidate.timing, DueAt: at, DueDay: dueDay, Zone: zone,
		})
	}
	return slots
}

// approxLocalInstant resolves a local hour on a calendar day to one instant.
// It uses the zone's offset at local noon, so a DST transition earlier that
// day cannot make two offsets produce two different reminders. The result is
// an approximate nudge, not an exact wall-time promise; callers label it as
// such and never store it as the task's cutoff.
func approxLocalInstant(day time.Time, hour int, loc *time.Location) time.Time {
	noon := time.Date(day.Year(), day.Month(), day.Day(), 12, 0, 0, 0, loc)
	_, offset := noon.Zone()
	naive := time.Date(day.Year(), day.Month(), day.Day(), hour, 0, 0, 0, time.UTC)
	return naive.Add(-time.Duration(offset) * time.Second).UTC()
}

func validApproxZone(zone string) bool {
	if zone == "" || len(zone) > 64 || strings.ContainsRune(zone, 0) || zone == "Local" {
		return false
	}
	_, err := time.LoadLocation(zone)
	return err == nil
}

// Suppress marks a job for a task as suppressed with the given reason, but
// only while it is still an unsent state: a delivered or exhausted job has
// already had its effect and is left alone.
func (s *Store) Suppress(ctx context.Context, w Executor, userID, taskID, reason string) error {
	_, err := w.ExecContext(ctx, `UPDATE reminder_jobs
		SET delivery_state = '`+StateSuppressed+`', suppress_reason = $3,
			lease_token = NULL, lease_until = NULL, retry_at = NULL,
			provider_email_id = NULL, provider_version = NULL, updated_at = now()
		WHERE user_id = $1 AND task_id = $2 AND delivery_state IN ('scheduled','leased','failed','uncertain')`,
		userID, taskID, reason)
	return err
}

// SuppressByApplication marks the jobs of every open task in the application
// as suppressed with the given reason (the applications module uses it for
// application deletion).
func (s *Store) SuppressByApplication(ctx context.Context, w Executor, userID, appID, reason string) error {
	_, err := w.ExecContext(ctx, `UPDATE reminder_jobs
		SET delivery_state = '`+StateSuppressed+`', suppress_reason = $3,
			lease_token = NULL, lease_until = NULL, retry_at = NULL,
			provider_email_id = NULL, provider_version = NULL, updated_at = now()
		WHERE user_id = $1 AND delivery_state IN ('scheduled','leased','failed','uncertain')
			AND task_id IN (SELECT id FROM tasks WHERE application_id = $2 AND user_id = $1)`,
		userID, appID, reason)
	return err
}

// Get reads one job, scoped to the owner: another owner sees not-found.
func (s *Store) Get(ctx context.Context, userID, id string) (Job, error) {
	var job Job
	var suppress, leaseToken, callbackKey, note, providerEmailID sql.NullString
	var leaseUntil, retryAt sql.NullTime
	var providerVersion sql.NullInt64
	var reminderTiming, trueDeadline sql.NullString
	err := s.DB.QueryRowContext(ctx, `SELECT id, user_id, task_id, due_at, true_deadline, reminder_timing,
			COALESCE(to_char(due_day, 'YYYY-MM-DD'), ''), COALESCE(reminder_zone, ''), delivery_state,
			suppress_reason, lease_token, lease_until, retry_count, retry_at, callback_key,
			delivery_note, delivery_version, provider_email_id, provider_version, updated_at
		FROM reminder_jobs WHERE user_id = $1 AND id = $2`, userID, id).
		Scan(&job.ID, &job.UserID, &job.TaskID, &job.DueAt, &trueDeadline, &reminderTiming,
			&job.DueDay, &job.ReminderZone, &job.DeliveryState,
			&suppress, &leaseToken, &leaseUntil, &job.RetryCount, &retryAt,
			&callbackKey, &note, &job.DeliveryVersion, &providerEmailID,
			&providerVersion, &job.UpdatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return Job{}, ErrNotFound
	}
	if err != nil {
		return Job{}, err
	}
	job.SuppressReason = suppress.String
	job.LeaseToken = leaseToken.String
	job.CallbackKey = callbackKey.String
	job.DeliveryNote = note.String
	job.ProviderEmailID = providerEmailID.String
	job.ProviderVersion = int(providerVersion.Int64)
	if leaseUntil.Valid {
		job.LeaseUntil = leaseUntil.Time
	}
	if retryAt.Valid {
		at := retryAt.Time
		job.RetryAt = &at
	}
	if trueDeadline.Valid {
		if parsed, err := time.Parse(time.RFC3339Nano, trueDeadline.String); err == nil {
			job.TrueDeadline = parsed
		}
	}
	job.ReminderTiming = ReminderTiming(reminderTiming.String)
	return job, nil
}

// dispatchSnapshot holds the pre-send safety re-check read in one round trip:
// the fresh job row, task existence/title, owner notification preference, and
// any frozen payload for the current delivery_version.
type dispatchSnapshot struct {
	job              Job
	taskFound        bool
	taskTitle        string
	remindersEnabled bool
	hasPayload       bool
	payload          Payload
	payloadCreatedAt time.Time
}

// GetForDispatch reads the job row together with its task title, owner
// notification setting, and any persisted first-attempt payload in one query.
func (s *Store) GetForDispatch(ctx context.Context, userID, id string) (dispatchSnapshot, error) {
	var snap dispatchSnapshot
	var job Job
	var suppress, leaseToken, callbackKey, note, providerEmailID sql.NullString
	var leaseUntil, retryAt sql.NullTime
	var providerVersion sql.NullInt64
	var reminderTiming, trueDeadline sql.NullString
	var taskTitle, payloadRecipient, payloadSubject, payloadText sql.NullString
	var payloadCreatedAt sql.NullTime
	err := s.DB.QueryRowContext(ctx, `SELECT rj.id, rj.user_id, rj.task_id, rj.due_at, rj.true_deadline, rj.reminder_timing,
			COALESCE(to_char(rj.due_day, 'YYYY-MM-DD'), ''), COALESCE(rj.reminder_zone, ''), rj.delivery_state,
			rj.suppress_reason, rj.lease_token, rj.lease_until, rj.retry_count, rj.retry_at, rj.callback_key,
			rj.delivery_note, rj.delivery_version, rj.provider_email_id, rj.provider_version, rj.updated_at,
			t.title,
			COALESCE(s.reminders_enabled, true),
			p.recipient, p.subject, p.text_body, p.created_at
		FROM reminder_jobs rj
		LEFT JOIN tasks t ON t.id = rj.task_id AND t.user_id = rj.user_id
		LEFT JOIN user_notification_settings s ON s.user_id = rj.user_id
		LEFT JOIN reminder_delivery_payloads p ON p.job_id = rj.id AND p.delivery_version = rj.delivery_version
		WHERE rj.user_id = $1 AND rj.id = $2`, userID, id).
		Scan(&job.ID, &job.UserID, &job.TaskID, &job.DueAt, &trueDeadline, &reminderTiming,
			&job.DueDay, &job.ReminderZone, &job.DeliveryState,
			&suppress, &leaseToken, &leaseUntil, &job.RetryCount, &retryAt,
			&callbackKey, &note, &job.DeliveryVersion, &providerEmailID,
			&providerVersion, &job.UpdatedAt,
			&taskTitle, &snap.remindersEnabled,
			&payloadRecipient, &payloadSubject, &payloadText, &payloadCreatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return dispatchSnapshot{}, ErrNotFound
	}
	if err != nil {
		return dispatchSnapshot{}, err
	}
	job.SuppressReason = suppress.String
	job.LeaseToken = leaseToken.String
	job.CallbackKey = callbackKey.String
	job.DeliveryNote = note.String
	job.ProviderEmailID = providerEmailID.String
	job.ProviderVersion = int(providerVersion.Int64)
	if leaseUntil.Valid {
		job.LeaseUntil = leaseUntil.Time
	}
	if retryAt.Valid {
		at := retryAt.Time
		job.RetryAt = &at
	}
	if trueDeadline.Valid {
		if parsed, err := time.Parse(time.RFC3339Nano, trueDeadline.String); err == nil {
			job.TrueDeadline = parsed
		}
	}
	job.ReminderTiming = ReminderTiming(reminderTiming.String)
	snap.job = job
	snap.taskFound = taskTitle.Valid
	snap.taskTitle = taskTitle.String
	if payloadRecipient.Valid && payloadCreatedAt.Valid {
		snap.hasPayload = true
		snap.payload = Payload{
			Recipient: payloadRecipient.String,
			Subject:   payloadSubject.String,
			Text:      payloadText.String,
		}
		snap.payloadCreatedAt = payloadCreatedAt.Time
	}
	return snap, nil
}

// ClaimDue atomically leases due jobs and returns them: state 'leased' with
// the caller's lease token. Jobs are claimable while due_at is at or past
// now, not retry-pending, and either unscoped or within the given scope;
// expired-lease jobs are re-claimed so a crashed worker's jobs are recovered
// by another worker with the same notification identity.
//
// To avoid AB-BA deadlocks with account_deletion_guard (which takes per-owner
// advisory locks on UPDATE while API/deletion transactions take owner locks
// before row locks), ClaimDue acquires non-blocking owner advisory locks in
// deterministic order before locking any reminder_jobs rows and skips busy
// owners.
func (s *Store) ClaimDue(ctx context.Context, now time.Time, limit int, token string, leaseUntil time.Time, scope []string) ([]Job, error) {
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()

	candLimit := limit * 2
	if candLimit < 50 {
		candLimit = 50
	}
	candQuery := `SELECT u, pg_try_advisory_xact_lock(hashtext(u)::bigint)
		FROM (
			SELECT DISTINCT user_id AS u
			FROM (
				SELECT user_id FROM reminder_jobs
				WHERE delivery_state IN ('scheduled', 'leased', 'failed', 'uncertain')
					AND due_at <= $1
					AND (retry_at IS NULL OR retry_at <= $1)
					AND (delivery_state <> 'leased' OR lease_until IS NULL OR lease_until <= $1)`
	candArgs := []any{now}
	if len(scope) > 0 {
		candArgs = append(candArgs, scope)
		candQuery += fmt.Sprintf(` AND user_id = ANY($%d::text[])`, len(candArgs))
	}
	candArgs = append(candArgs, candLimit)
	candQuery += fmt.Sprintf(`
				ORDER BY due_at ASC, id ASC LIMIT $%d
			) c
			ORDER BY user_id ASC
		) owners`, len(candArgs))

	candRows, err := tx.QueryContext(ctx, candQuery, candArgs...)
	if err != nil {
		return nil, err
	}
	lockedOwners := make([]string, 0)
	for candRows.Next() {
		var owner string
		var locked bool
		if err := candRows.Scan(&owner, &locked); err != nil {
			_ = candRows.Close()
			return nil, err
		}
		if locked {
			lockedOwners = append(lockedOwners, owner)
		}
	}
	if err := candRows.Err(); err != nil {
		_ = candRows.Close()
		return nil, err
	}
	if err := candRows.Close(); err != nil {
		return nil, err
	}
	if len(lockedOwners) == 0 {
		return []Job{}, nil
	}

	query := `UPDATE reminder_jobs
		SET delivery_state = '` + StateLeased + `', lease_token = $2, lease_until = $3, updated_at = now()
		WHERE id IN (
			SELECT id FROM reminder_jobs
			WHERE delivery_state IN ('scheduled', 'leased', 'failed', 'uncertain')
				AND due_at <= $1
				AND (retry_at IS NULL OR retry_at <= $1)
				AND (delivery_state <> 'leased' OR lease_until IS NULL OR lease_until <= $1)
				AND user_id = ANY($4::text[])
			ORDER BY due_at ASC, id ASC LIMIT $5 FOR UPDATE SKIP LOCKED)
		RETURNING id, user_id, task_id, due_at, lease_token, lease_until`
	rows, err := tx.QueryContext(ctx, query, now, token, leaseUntil, lockedOwners, limit)
	if err != nil {
		return nil, err
	}
	jobs := []Job{}
	for rows.Next() {
		var job Job
		if err := rows.Scan(&job.ID, &job.UserID, &job.TaskID, &job.DueAt, &job.LeaseToken, &job.LeaseUntil); err != nil {
			_ = rows.Close()
			return nil, err
		}
		jobs = append(jobs, job)
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return nil, err
	}
	if err := rows.Close(); err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return jobs, nil
}

// RenewLease extends lease_until for still-active jobs held by token so a
// serial batch cannot outlive its lease. Already-expired or taken-over leases
// are never renewed, and busy owners are skipped non-blockingly.
func (s *Store) RenewLease(ctx context.Context, jobs []Job, token string, now, leaseUntil time.Time) error {
	if len(jobs) == 0 || token == "" {
		return nil
	}
	ownerSet := make(map[string]struct{}, len(jobs))
	owners := make([]string, 0, len(jobs))
	jobIDs := make([]string, 0, len(jobs))
	for _, j := range jobs {
		jobIDs = append(jobIDs, j.ID)
		if _, ok := ownerSet[j.UserID]; !ok {
			ownerSet[j.UserID] = struct{}{}
			owners = append(owners, j.UserID)
		}
	}
	sort.Strings(owners)

	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()

	lockedOwners := make([]string, 0, len(owners))
	for _, owner := range owners {
		var locked bool
		if err := tx.QueryRowContext(ctx, `SELECT pg_try_advisory_xact_lock(hashtext($1)::bigint)`, owner).Scan(&locked); err != nil {
			return err
		}
		if locked {
			lockedOwners = append(lockedOwners, owner)
		}
	}
	if len(lockedOwners) == 0 {
		return nil
	}
	if _, err := tx.ExecContext(ctx, `UPDATE reminder_jobs
		SET lease_until = $1, updated_at = now()
		WHERE id = ANY($2::uuid[])
			AND user_id = ANY($3::text[])
			AND delivery_state = '`+StateLeased+`'
			AND lease_token = $4
			AND lease_until > $5`,
		leaseUntil, jobIDs, lockedOwners, token, now); err != nil {
		return err
	}
	return tx.Commit()
}

// RecordDelivery applies a dispatch outcome to a job whose lease is still
// ours (delivery_state = 'leased'). When the job was suppressed or re-claimed
// in the meantime, nothing is written.
func (s *Store) RecordDelivery(ctx context.Context, jobID, token string, tr Transition) error {
	var userID string
	err := s.DB.QueryRowContext(ctx, `SELECT user_id FROM reminder_jobs WHERE id = $1`, jobID).Scan(&userID)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	return s.recordDeliveryForOwner(ctx, userID, jobID, token, tr)
}

func (s *Store) recordDeliveryForOwner(ctx context.Context, userID, jobID, token string, tr Transition) error {
	var suppress, retryAt any
	if tr.Reason != "" {
		suppress = tr.Reason
	}
	if tr.RetryAt != nil {
		retryAt = *tr.RetryAt
	}
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := lockReminderOwner(ctx, tx, userID); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE reminder_jobs
		SET delivery_state = $2, suppress_reason = $5, retry_count = $3, retry_at = $4,
			delivery_note = $6, lease_token = NULL, lease_until = NULL, updated_at = now()
		WHERE id = $1 AND lease_token = $7 AND delivery_state = '`+StateLeased+`'`,
		jobID, tr.State, tr.RetryCount, retryAt, suppress, tr.Note, token); err != nil {
		return err
	}
	return tx.Commit()
}

// SetProviderEmailID persists the provider email id the worker received from
// the provider for the job's current version. The live mapping is guarded by
// the version and by a still-claimable state, so a stale dispatch cannot
// overwrite a newer one. In
// the same transaction it records a durable email-history entry and reconciles
// webhooks that arrived before this mapping existed. A failure rolls the whole
// write back and is returned to the caller: the worker retries the send under
// the same idempotency key instead of silently losing the mapping or an event.
func (s *Store) SetProviderEmailID(ctx context.Context, jobID string, version int, emailID string) error {
	if strings.TrimSpace(emailID) == "" {
		return errors.New("reminders: provider email id required")
	}
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	// Acquire the owner and provider locks before locking reminder_jobs rows,
	// matching processWebhookEvent and account deletion lock order.
	var ownerID string
	err = tx.QueryRowContext(ctx, `SELECT user_id FROM reminder_jobs WHERE id = $1`, jobID).Scan(&ownerID)
	if errors.Is(err, sql.ErrNoRows) {
		return fmt.Errorf("reminders: provider mapping rejected: job %s is not claimable at version %d", jobID, version)
	}
	if err != nil {
		return err
	}
	if err := lockReminderOwner(ctx, tx, ownerID); err != nil {
		return err
	}
	if err := lockProviderEmail(ctx, tx, emailID); err != nil {
		return err
	}
	var userID string
	err = tx.QueryRowContext(ctx, `UPDATE reminder_jobs
		SET provider_email_id = $2, provider_version = $3
		WHERE id = $1 AND delivery_version = $4 AND delivery_state IN ('scheduled','leased')
		RETURNING user_id`, jobID, emailID, version, version).Scan(&userID)
	if errors.Is(err, sql.ErrNoRows) {
		return fmt.Errorf("reminders: provider mapping rejected: job %s is not claimable at version %d", jobID, version)
	}
	if err != nil {
		return err
	}
	// A provider email id belongs to exactly one send. If an existing row
	// points at another job, the write fails and the caller retries.
	var mappedJobID string
	err = tx.QueryRowContext(ctx, `INSERT INTO reminder_provider_emails
		(provider_email_id, job_id, user_id, delivery_version)
		VALUES ($1, $2, $3, $4)
		ON CONFLICT (provider_email_id) DO UPDATE SET job_id = EXCLUDED.job_id
		WHERE reminder_provider_emails.job_id = EXCLUDED.job_id
		RETURNING job_id`, emailID, jobID, userID, version).Scan(&mappedJobID)
	if err != nil {
		return err
	}
	if err := reconcilePendingEvents(ctx, tx, emailID); err != nil {
		return err
	}
	return tx.Commit()
}

// GetDeliveryPayload returns the immutable first-attempt payload for a
// (job, version), if one was persisted.
func (s *Store) GetDeliveryPayload(ctx context.Context, jobID string, version int) (Payload, bool, error) {
	p, _, ok, err := s.GetDeliveryPayloadWithTimestamp(ctx, jobID, version)
	return p, ok, err
}

// GetDeliveryPayloadWithTimestamp returns the payload and its creation
// timestamp for a (job, version), if one was persisted. The timestamp is
// used to detect when the first attempt was made, for idempotency key
// expiry checks (Resend retains keys for 24h).
func (s *Store) GetDeliveryPayloadWithTimestamp(ctx context.Context, jobID string, version int) (Payload, time.Time, bool, error) {
	var p Payload
	var createdAt time.Time
	err := s.DB.QueryRowContext(ctx,
		`SELECT recipient, subject, text_body, created_at FROM reminder_delivery_payloads
		 WHERE job_id = $1 AND delivery_version = $2`, jobID, version).
		Scan(&p.Recipient, &p.Subject, &p.Text, &createdAt)
	if errors.Is(err, sql.ErrNoRows) {
		return Payload{}, time.Time{}, false, nil
	}
	if err != nil {
		return Payload{}, time.Time{}, false, err
	}
	return p, createdAt, true, nil
}

// SaveDeliveryPayload persists p as the first-attempt payload of a
// (job, version). Concurrent attempts race on the primary key: the first
// insert wins and every caller receives the winning row in one round trip, so
// retries can never send a different body under the same idempotency key.
func (s *Store) SaveDeliveryPayload(ctx context.Context, jobID string, version int, p Payload) (Payload, error) {
	var winner Payload
	err := s.DB.QueryRowContext(ctx, `WITH ins AS (
			INSERT INTO reminder_delivery_payloads (job_id, delivery_version, recipient, subject, text_body)
			VALUES ($1, $2, $3, $4, $5)
			ON CONFLICT (job_id, delivery_version) DO NOTHING
			RETURNING recipient, subject, text_body
		)
		SELECT recipient, subject, text_body FROM ins
		UNION ALL
		SELECT recipient, subject, text_body FROM reminder_delivery_payloads
		WHERE job_id = $1 AND delivery_version = $2
		LIMIT 1`,
		jobID, version, p.Recipient, p.Subject, p.Text).
		Scan(&winner.Recipient, &winner.Subject, &winner.Text)
	if errors.Is(err, sql.ErrNoRows) {
		return Payload{}, errors.New("reminders: delivery payload disappeared after insert")
	}
	if err != nil {
		return Payload{}, err
	}
	return winner, nil
}

// GetByProviderEmail returns the job whose current provider email id matches
// emailID. Provider callbacks and the webhook route use it to correlate
// events to the job that produced the email.
func (s *Store) GetByProviderEmail(ctx context.Context, emailID string) (Job, error) {
	if strings.TrimSpace(emailID) == "" {
		return Job{}, ErrNotFound
	}
	var job Job
	err := s.DB.QueryRowContext(ctx,
		`SELECT id, user_id FROM reminder_jobs WHERE provider_email_id = $1`, emailID).
		Scan(&job.ID, &job.UserID)
	if errors.Is(err, sql.ErrNoRows) {
		return Job{}, ErrNotFound
	}
	return job, err
}

// RecordCallback applies an asynchronous provider callback to a job and
// reports whether it was applied. The callback must carry the job's current
// provider email id: when the job was reactivated or suppressed after the
// event arrived, the email id is gone or replaced, so old callbacks are
// ignored and cannot overwrite the rescheduled job. The target state must be
// strictly stronger than the job's current state (monotonic delivery
// evidence); repeated or reordered callbacks with equal or weaker targets
// are ignored.
func (s *Store) RecordCallback(ctx context.Context, jobID, eventEmailID string, tr Transition) (bool, error) {
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	var ownerID string
	err = tx.QueryRowContext(ctx, `SELECT user_id FROM reminder_jobs WHERE id = $1`, jobID).Scan(&ownerID)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if err := lockReminderOwner(ctx, tx, ownerID); err != nil {
		return false, err
	}
	applied, err := applyCallback(ctx, tx, jobID, eventEmailID, tr)
	if err != nil {
		return false, err
	}
	if err := tx.Commit(); err != nil {
		return false, err
	}
	return applied, nil
}

// callbackState is the read half of the guarded callback write.
type callbackState struct {
	state           string
	retryCount      int
	providerEmailID sql.NullString
}

// applyCallback applies tr only when the event's email id is still the job's
// current mapping and the target strictly strengthens the recorded evidence.
// ScheduleRetry transitions derive a bounded backoff from the job's existing
// retry count; they never reset it to zero or clear retry_at into a hot loop.
func applyCallback(ctx context.Context, q Executor, jobID, eventEmailID string, tr Transition) (bool, error) {
	var current callbackState
	err := q.QueryRowContext(ctx,
		`SELECT delivery_state, retry_count, provider_email_id FROM reminder_jobs WHERE id = $1`, jobID).
		Scan(&current.state, &current.retryCount, &current.providerEmailID)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return applyCallbackWithState(ctx, q, jobID, eventEmailID, tr, current)
}

// applyCallbackWithState is the write half of applyCallback; the webhook path
// passes the state it already read while correlating the event, avoiding a
// second round trip inside the transaction.
func applyCallbackWithState(ctx context.Context, q Executor, jobID, eventEmailID string, tr Transition, current callbackState) (bool, error) {
	targetState := strings.TrimSpace(tr.State)
	if stateRank(targetState) < 0 || targetState == "" {
		return false, errors.New("callback transition state required")
	}
	if current.providerEmailID.String != eventEmailID {
		return false, nil
	}
	retryCount := tr.RetryCount
	var retryAt any
	note := tr.Note
	if tr.ScheduleRetry {
		retryCount = current.retryCount + 1
		if retryCount > defaultMaxRetries {
			targetState = StateExhausted
			note = strings.TrimSpace(note + "; retry limit reached")
		} else {
			at := time.Now().Add(providerRetryBackoff(retryCount))
			retryAt = at
		}
	} else if tr.RetryAt != nil {
		retryAt = *tr.RetryAt
	}
	if !transitionAllowed(current.state, targetState) {
		return false, nil
	}
	target := stateRank(targetState)
	var reason any
	if tr.Reason != "" {
		reason = tr.Reason
	}
	// A provider email that failed after acceptance already consumed its
	// version's idempotency key (retained 24h) and history slot, so a retry
	// must advance delivery_version and detach the failed email id.
	bumpVersion := targetState == StateFailed && current.providerEmailID.Valid && current.providerEmailID.String != ""
	clearProvider := bumpVersion || targetState == StateSuppressed
	res, err := q.ExecContext(ctx, `UPDATE reminder_jobs
		SET delivery_state = $2, delivery_note = $3, retry_count = $4, retry_at = $5,
			suppress_reason = $6, callback_key = $7, lease_token = NULL, lease_until = NULL,
			delivery_version = CASE WHEN $10 THEN delivery_version + 1 ELSE delivery_version END,
			provider_email_id = CASE WHEN $11 THEN NULL ELSE provider_email_id END,
			provider_version = CASE WHEN $11 THEN NULL ELSE provider_version END,
			updated_at = now()
		WHERE id = $1 AND COALESCE(provider_email_id, '') = $8
			AND (
				(delivery_state <> 'suppressed' AND `+stateRankSQL+` < $9)
				OR (delivery_state = 'accepted' AND $2 = 'failed')
			)`,
		jobID, targetState, note, retryCount, retryAt, reason, eventEmailID, eventEmailID, target, bumpVersion, clearProvider)
	if err != nil {
		return false, err
	}
	rows, err := res.RowsAffected()
	return rows > 0, err
}

// RecordWebhookEvent persists a verified provider event and applies its
// transition to the correlated job in ONE transaction; it reports whether the
// transition was applied. The svix-id is the provider's replay identity: the
// ledger insert is the persistent dedup, and an exact replay is a no-op.
//
// The insert and the job update commit together, so a crash or a failed update
// rolls the ledger insert back and a retry can reprocess the event instead of
// losing it. An event that arrives before the provider mapping is recorded
// stays pending in the ledger and is reconciled by SetProviderEmailID; an
// event for a suppressed or rescheduled job is recorded as evidence through
// the durable email history and never revives that job.
func (s *Store) RecordWebhookEvent(ctx context.Context, eventID, eventEmailID, eventType string, tr Transition) (bool, error) {
	if strings.TrimSpace(eventID) == "" || strings.TrimSpace(eventEmailID) == "" || strings.TrimSpace(tr.State) == "" {
		return false, errors.New("webhook event requires an id, an email id and a transition state")
	}
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	applied, err := processWebhookEvent(ctx, tx, eventID, eventEmailID, eventType, tr)
	if err != nil {
		return false, err
	}
	if err := tx.Commit(); err != nil {
		return false, err
	}
	return applied, nil
}

// eventContext is the correlation result for an email id: the job and version
// that sent it, whether that mapping is still live, and the state needed to
// apply a callback without a second read.
type eventContext struct {
	jobID   string
	version int
	live    bool
	ownerID string
	state   callbackState
}

// resolveEvent finds the job an email id belongs to. The live mapping is
// preferred; when it was cleared by suppression or rescheduling, the durable
// history still identifies the job and version that actually sent the email,
// so late evidence can be attributed without reviving the job.
func resolveEvent(ctx context.Context, q Executor, emailID string) (eventContext, error) {
	var ec eventContext
	var version sql.NullInt64
	err := q.QueryRowContext(ctx,
		`SELECT id, COALESCE(provider_version, delivery_version), delivery_state, retry_count, provider_email_id, user_id
		 FROM reminder_jobs WHERE provider_email_id = $1`, emailID).
		Scan(&ec.jobID, &version, &ec.state.state, &ec.state.retryCount, &ec.state.providerEmailID, &ec.ownerID)
	if err == nil {
		ec.version = int(version.Int64)
		ec.live = true
		return ec, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return eventContext{}, err
	}
	var historyJobID string
	var historyVersion int
	err = q.QueryRowContext(ctx,
		`SELECT h.job_id, h.delivery_version, j.user_id
		 FROM reminder_provider_emails h JOIN reminder_jobs j ON j.id = h.job_id
		 WHERE h.provider_email_id = $1`, emailID).
		Scan(&historyJobID, &historyVersion, &ec.ownerID)
	if err == nil {
		return eventContext{jobID: historyJobID, version: historyVersion, ownerID: ec.ownerID}, nil
	}
	if errors.Is(err, sql.ErrNoRows) {
		return eventContext{}, nil
	}
	return eventContext{}, err
}

// processWebhookEvent inserts the durable dedup row and resolves it in one
// transaction. A replay that was already resolved is a no-op; a replay that is
// still pending is retried, because the mapping may have appeared since it was
// recorded. Any error leaves the insert uncommitted for a future retry.
func processWebhookEvent(ctx context.Context, tx *sql.Tx, eventID, emailID, eventType string, tr Transition) (bool, error) {
	ec, err := resolveEvent(ctx, tx, emailID)
	if err != nil {
		return false, err
	}
	if ec.ownerID != "" {
		if err := lockReminderOwner(ctx, tx, ec.ownerID); err != nil {
			return false, err
		}
	}
	if err := lockProviderEmail(ctx, tx, emailID); err != nil {
		return false, err
	}
	// Re-read after acquiring the same owner/provider locks as deletion. If
	// deletion won the race, its fingerprint is visible and no event is added.
	lockedEC, err := resolveEvent(ctx, tx, emailID)
	if err != nil {
		return false, err
	}
	if ec.ownerID != lockedEC.ownerID && lockedEC.ownerID != "" {
		return false, errors.New("webhook provider mapping changed while locking")
	}
	ec = lockedEC
	digest := sha256.Sum256([]byte(emailID))
	var deleted bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS (
		SELECT 1 FROM account_deletion_provider_hashes WHERE provider_email_hash = $1
	)`, hex.EncodeToString(digest[:])).Scan(&deleted); err != nil {
		return false, err
	}
	if deleted {
		return false, nil
	}
	var jobValue, versionValue any
	if ec.jobID != "" {
		jobValue = ec.jobID
	}
	if ec.version > 0 {
		versionValue = ec.version
	}
	res, err := tx.ExecContext(ctx, `INSERT INTO reminder_email_events
		(provider_event_id, provider_email_id, job_id, event_type, target_state, delivery_version, resolution, received_at)
		VALUES ($1, $2, $3, $4, $5, $6, 'pending', now())
		ON CONFLICT (provider_event_id) DO NOTHING`,
		eventID, emailID, jobValue, eventType, tr.State, versionValue)
	if err != nil {
		return false, err
	}
	rows, err := res.RowsAffected()
	if err != nil {
		return false, err
	}
	if rows == 0 {
		var resolution string
		if err := tx.QueryRowContext(ctx,
			`SELECT resolution FROM reminder_email_events WHERE provider_event_id = $1`, eventID).Scan(&resolution); err != nil {
			return false, err
		}
		if resolution != "pending" {
			return false, nil
		}
	}
	return resolveWebhookEvent(ctx, tx, eventID, emailID, tr, ec)
}

func lockReminderOwner(ctx context.Context, tx *sql.Tx, owner string) error {
	var one int
	return tx.QueryRowContext(ctx,
		`SELECT 1 FROM (SELECT pg_advisory_xact_lock(hashtext($1)::bigint)) AS l`, owner).Scan(&one)
}

func lockProviderEmail(ctx context.Context, tx *sql.Tx, emailID string) error {
	var one int
	return tx.QueryRowContext(ctx,
		`SELECT 1 FROM (SELECT pg_advisory_xact_lock(hashtext('provider:' || $1)::bigint)) AS l`, emailID).Scan(&one)
}

// resolveWebhookEvent applies an event when the live mapping still points at
// its job and the transition strengthens the recorded evidence. A history-only
// mapping records honest evidence with its original job/version but never
// reactivates a suppressed or rescheduled job. With no mapping at all the
// event remains pending for reconciliation.
func resolveWebhookEvent(ctx context.Context, q Executor, eventID, emailID string, tr Transition, ec eventContext) (bool, error) {
	if ec.jobID == "" {
		return false, nil
	}
	applied := false
	if ec.live {
		var err error
		applied, err = applyCallbackWithState(ctx, q, ec.jobID, emailID, tr, ec.state)
		if err != nil {
			return false, err
		}
	}
	resolution := "ignored"
	if applied {
		resolution = "applied"
	}
	_, err := q.ExecContext(ctx, `UPDATE reminder_email_events
		SET job_id = $2, delivery_version = $3, resolution = $4, resolved_at = now()
		WHERE provider_event_id = $1 AND resolution = 'pending'`,
		eventID, ec.jobID, ec.version, resolution)
	if err != nil {
		return false, err
	}
	return applied, nil
}

// reconcilePendingEvents applies webhooks that arrived before SetProviderEmailID
// persisted the mapping. It runs inside the mapping transaction, so a failure
// rolls back both writes and the next send attempt retries the whole batch.
func reconcilePendingEvents(ctx context.Context, tx *sql.Tx, emailID string) error {
	if err := lockProviderEmail(ctx, tx, emailID); err != nil {
		return err
	}
	rows, err := tx.QueryContext(ctx, `SELECT provider_event_id, target_state
		FROM reminder_email_events
		WHERE provider_email_id = $1 AND resolution = 'pending'
		ORDER BY CASE target_state WHEN 'delivered' THEN 0 ELSE 1 END, received_at ASC, provider_event_id ASC`, emailID)
	if err != nil {
		return err
	}
	type pending struct{ id, state string }
	items := []pending{}
	for rows.Next() {
		var p pending
		var state sql.NullString
		if err := rows.Scan(&p.id, &state); err != nil {
			_ = rows.Close()
			return err
		}
		if !state.Valid {
			// A ledger row written before recovery metadata existed has no
			// transition to replay; it is historical evidence only.
			continue
		}
		p.state = state.String
		items = append(items, p)
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return err
	}
	_ = rows.Close()
	for _, p := range items {
		tr := Transition{State: p.state, Note: "reconciled from a webhook that arrived before the provider mapping"}
		if p.state == StateFailed {
			tr.ScheduleRetry = true
		}
		ec, err := resolveEvent(ctx, tx, emailID)
		if err != nil {
			return err
		}
		if ec.jobID == "" {
			continue
		}
		if _, err := resolveWebhookEvent(ctx, tx, p.id, emailID, tr, ec); err != nil {
			return err
		}
	}
	return nil
}

// TransitionForEvent maps a verified Resend event type to the transition the
// worker records for the job. ok is false for events that do not change
// delivery state (scheduled, opened, clicked, received).
func TransitionForEvent(eventType resend.EventType) (Transition, bool) {
	switch eventType {
	case resend.EventSent:
		return Transition{State: StateAccepted, Note: "provider accepted the send request"}, true
	case resend.EventDelivered:
		return Transition{State: StateDelivered, Note: "provider confirmed delivery"}, true
	case resend.EventDeliverySlow:
		return Transition{State: StateAccepted, Note: "provider accepted the send; delivery is delayed"}, true
	case resend.EventFailed:
		return Transition{State: StateFailed, Note: "provider reported a send failure", ScheduleRetry: true}, true
	case resend.EventBounced:
		return Transition{State: StatePermanentFailed, Note: "provider reported a permanent failure: recipient bounce"}, true
	case resend.EventComplained:
		return Transition{State: StateDelivered, Note: "provider confirmed delivery; recipient complained"}, true
	case resend.EventSuppressed:
		return Transition{State: StateSuppressed, Note: "provider suppressed the send"}, true
	case resend.EventScheduled, resend.EventOpened, resend.EventClicked, resend.EventReceived:
		return Transition{}, false
	}
	return Transition{}, false
}

// RemindersEnabled reports the user's notification preference; a missing
// settings row means the default: enabled.
func (s *Store) RemindersEnabled(ctx context.Context, userID string) (bool, error) {
	var enabled bool
	err := s.DB.QueryRowContext(ctx, `SELECT COALESCE((SELECT reminders_enabled FROM user_notification_settings WHERE user_id = $1), true)`, userID).Scan(&enabled)
	return enabled, err
}

// SetRemindersEnabled upserts the user's notification preference.
func (s *Store) SetRemindersEnabled(ctx context.Context, userID string, enabled bool) error {
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := lockReminderOwner(ctx, tx, userID); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO user_notification_settings (user_id, reminders_enabled, updated_at)
		VALUES ($1, $2, now())
		ON CONFLICT (user_id) DO UPDATE SET reminders_enabled = $2, updated_at = now()`, userID, enabled); err != nil {
		return err
	}
	return tx.Commit()
}
