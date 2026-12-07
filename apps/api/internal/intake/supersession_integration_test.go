package intake

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"testing"
	"time"

	"hireloop/api/internal/applications"
	"hireloop/api/internal/reminders"
	"hireloop/api/internal/tasks"
)

// Opt-in SQL proof for transactional supersession and stale-reminder
// suppression. It uses only the disposable database named by
// HIRELOOP_TEST_DATABASE_URL and removes every row it creates.
func openSupersessionStore(t *testing.T) (*PostgresStore, *sql.DB, string) {
	t.Helper()
	store, db, owner := openIntakeStore(t)
	store.Tasks = &tasks.PostgresStore{DB: db, Jobs: &reminders.Store{DB: db}}
	t.Cleanup(func() {
		cleanupCtx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		for _, statement := range []string{
			`DELETE FROM reminder_jobs WHERE user_id = $1`,
			`DELETE FROM tasks WHERE user_id = $1`,
			`DELETE FROM application_events WHERE user_id = $1`,
			`DELETE FROM applications WHERE user_id = $1`,
		} {
			if _, err := db.ExecContext(cleanupCtx, statement, owner); err != nil {
				t.Errorf("cleanup supersession rows: %v", err)
			}
		}
	})
	return store, db, owner
}

// confirmInstantProposal edits a captured date-only proposal to an exact,
// future instant so real reminder jobs are scheduled, then approves it.
func confirmInstantProposal(t *testing.T, ctx context.Context, store *PostgresStore, owner, evidenceID, local string) Proposal {
	t.Helper()
	proposal, err := store.Propose(ctx, owner, evidenceID)
	if err != nil {
		t.Fatal(err)
	}
	precision, zone := "instant", "UTC"
	proposal, err = store.EditProposal(ctx, owner, proposal.ID, ReviewInput{
		DuePrecision: &precision, DueLocal: &local, TimeZone: &zone,
	})
	if err != nil {
		t.Fatal(err)
	}
	approved, err := store.ApproveProposal(ctx, owner, proposal.ID)
	if err != nil {
		t.Fatal(err)
	}
	return approved
}

func TestApproveRescheduleSupersedesTaskAndJobs(t *testing.T) {
	store, db, owner := openSupersessionStore(t)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	if _, err := db.ExecContext(ctx, `INSERT INTO applications
		(user_id, company, role, status, job_id) VALUES ($1, 'Acme', 'Engineer', 'applied', 'REQ-901')`, owner); err != nil {
		t.Fatal(err)
	}
	firstEvidence, err := store.Create(ctx, owner, Input{
		Content: "Subject: Interview\n\nREQ-901 interview on 2126-12-01.", SourceType: SourceTypePaste,
	})
	if err != nil {
		t.Fatal(err)
	}
	first := confirmInstantProposal(t, ctx, store, owner, firstEvidence.ID, "2126-12-01T10:00")
	if first.EventID == "" || first.TaskID == "" {
		t.Fatalf("first approval = %+v", first)
	}
	var initialJobs int
	if err := db.QueryRowContext(ctx, `SELECT count(*) FROM reminder_jobs WHERE user_id = $1 AND task_id = $2`,
		owner, first.TaskID).Scan(&initialJobs); err != nil || initialJobs != 2 {
		t.Fatalf("initial jobs = %d, err = %v", initialJobs, err)
	}

	secondEvidence, err := store.Create(ctx, owner, Input{
		Content: "Subject: Moved\n\nREQ-901 reschedule from 2126-12-01 to 2126-12-20.", SourceType: SourceTypePaste,
	})
	if err != nil {
		t.Fatal(err)
	}
	proposal, err := store.Propose(ctx, owner, secondEvidence.ID)
	if err != nil {
		t.Fatal(err)
	}
	if proposal.EventType != EventReschedule || proposal.SupersedesEventID != first.EventID {
		t.Fatalf("proposal event/link = %q/%q, want %q", proposal.EventType, proposal.SupersedesEventID, first.EventID)
	}
	precision, moved, zone := "instant", "2126-12-20T10:00", "UTC"
	proposal, err = store.EditProposal(ctx, owner, proposal.ID, ReviewInput{
		DuePrecision: &precision, DueLocal: &moved, TimeZone: &zone,
	})
	if err != nil {
		t.Fatal(err)
	}
	// Simulate a worker that already leased a stale job. Suppression must clear
	// that lease so the old dispatch cannot be recorded.
	if _, err := db.ExecContext(ctx, `UPDATE reminder_jobs SET delivery_state = 'leased',
		lease_token = 'old-worker', lease_until = now() + interval '30 seconds'
		WHERE user_id = $1 AND task_id = $2`, owner, first.TaskID); err != nil {
		t.Fatal(err)
	}
	approved, err := store.ApproveProposal(ctx, owner, proposal.ID)
	if err != nil {
		t.Fatal(err)
	}
	if approved.TaskID != first.TaskID {
		t.Fatalf("reschedule created a second task: %q vs %q", approved.TaskID, first.TaskID)
	}
	var link string
	if err := db.QueryRowContext(ctx, `SELECT supersedes_event_id::text FROM application_events WHERE id = $1`,
		approved.EventID).Scan(&link); err != nil || link != first.EventID {
		t.Fatalf("event link = %q, err = %v", link, err)
	}
	var oldNote string
	if err := db.QueryRowContext(ctx, `SELECT note FROM application_events WHERE id = $1`,
		first.EventID).Scan(&oldNote); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(oldNote, "interview") {
		t.Fatalf("prior event history was rewritten: %q", oldNote)
	}
	task, err := store.Tasks.Get(ctx, owner, first.TaskID)
	if err != nil || task.DuePrecision != "instant" || task.DueLocal != moved {
		t.Fatalf("rescheduled task = %+v, err = %v", task, err)
	}
	var stale, leased, fresh int
	// A reschedule first suppresses the old jobs (clearing any lease) and then
	// reactivates the same job identities for the new deadline. No job may be
	// left scheduled or leased for the superseded instant.
	if err := db.QueryRowContext(ctx, `SELECT count(*) FROM reminder_jobs
		WHERE user_id = $1 AND task_id = $2 AND delivery_state = 'scheduled'
		  AND true_deadline = '2126-12-01 10:00:00+00'`, owner, first.TaskID).Scan(&stale); err != nil || stale != 0 {
		t.Fatalf("stale scheduled jobs = %d, err = %v", stale, err)
	}
	if err := db.QueryRowContext(ctx, `SELECT count(*) FROM reminder_jobs
		WHERE user_id = $1 AND task_id = $2 AND delivery_state = 'leased'`, owner, first.TaskID).Scan(&leased); err != nil || leased != 0 {
		t.Fatalf("leased jobs left behind = %d, err = %v", leased, err)
	}
	if err := db.QueryRowContext(ctx, `SELECT count(*) FROM reminder_jobs
		WHERE user_id = $1 AND task_id = $2 AND delivery_state = 'scheduled'
		  AND true_deadline = '2126-12-20 10:00:00+00' AND delivery_version > 1`, owner, first.TaskID).Scan(&fresh); err != nil || fresh != 2 {
		t.Fatalf("fresh jobs = %d, err = %v", fresh, err)
	}
	if initialJobs != 2 {
		t.Fatalf("initial jobs = %d", initialJobs)
	}
	if _, err := store.ApproveProposal(ctx, owner, proposal.ID); !errors.Is(err, ErrProposalDecided) {
		t.Fatalf("second approval err = %v, want ErrProposalDecided", err)
	}
	appStore := applications.PostgresStore{DB: db}
	history, err := appStore.Events(ctx, owner, task.ApplicationID, applications.EventQuery{PageSize: 25})
	if err != nil || len(history.Items) != 2 {
		t.Fatalf("history = %+v, err = %v", history, err)
	}
	// Newest first: the replacement points back, the earlier row is labelled.
	if history.Items[0].SupersedesEventID != first.EventID || !history.Items[1].Superseded {
		t.Fatalf("history labels = %+v / %+v", history.Items[0], history.Items[1])
	}
}

func TestApproveCancellationCancelsTaskAndSuppressesJobs(t *testing.T) {
	store, db, owner := openSupersessionStore(t)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	if _, err := db.ExecContext(ctx, `INSERT INTO applications
		(user_id, company, role, status, job_id) VALUES ($1, 'Beta', 'Engineer', 'applied', 'REQ-902')`, owner); err != nil {
		t.Fatal(err)
	}
	firstEvidence, err := store.Create(ctx, owner, Input{
		Content: "Subject: Interview\n\nREQ-902 interview on 2126-12-01.", SourceType: SourceTypePaste,
	})
	if err != nil {
		t.Fatal(err)
	}
	first := confirmInstantProposal(t, ctx, store, owner, firstEvidence.ID, "2126-12-01T10:00")

	cancelEvidence, err := store.Create(ctx, owner, Input{
		Content: "Subject: Cancelled\n\nREQ-902 please cancel the interview.", SourceType: SourceTypePaste,
	})
	if err != nil {
		t.Fatal(err)
	}
	proposal, err := store.Propose(ctx, owner, cancelEvidence.ID)
	if err != nil {
		t.Fatal(err)
	}
	if proposal.EventType != EventCancellation || proposal.SupersedesEventID != first.EventID ||
		proposal.Deadline.Precision != "none" {
		t.Fatalf("cancellation proposal = %+v", proposal)
	}
	if _, err := db.ExecContext(ctx, `UPDATE reminder_jobs SET delivery_state = 'leased',
		lease_token = 'old-worker', lease_until = now() + interval '30 seconds'
		WHERE user_id = $1 AND task_id = $2`, owner, first.TaskID); err != nil {
		t.Fatal(err)
	}
	approved, err := store.ApproveProposal(ctx, owner, proposal.ID)
	if err != nil {
		t.Fatal(err)
	}
	var status string
	if err := db.QueryRowContext(ctx, `SELECT status FROM tasks WHERE user_id = $1 AND id = $2`,
		owner, first.TaskID).Scan(&status); err != nil || status != tasks.StatusCancelled {
		t.Fatalf("task status = %q, err = %v", status, err)
	}
	var jobs, tasksCount int
	if err := db.QueryRowContext(ctx, `SELECT count(*) FROM reminder_jobs WHERE user_id = $1 AND task_id = $2
		AND delivery_state = 'suppressed' AND suppress_reason = 'cancelled' AND lease_token IS NULL`,
		owner, first.TaskID).Scan(&jobs); err != nil || jobs != 2 {
		t.Fatalf("suppressed jobs = %d, err = %v", jobs, err)
	}
	if err := db.QueryRowContext(ctx, `SELECT count(*) FROM tasks WHERE user_id = $1 AND application_id = $2`,
		owner, first.ApplicationID).Scan(&tasksCount); err != nil || tasksCount != 1 {
		t.Fatalf("tasks after cancellation = %d, err = %v", tasksCount, err)
	}
	var link string
	if err := db.QueryRowContext(ctx, `SELECT supersedes_event_id::text FROM application_events WHERE id = $1`,
		approved.EventID).Scan(&link); err != nil || link != first.EventID {
		t.Fatalf("cancellation event link = %q, err = %v", link, err)
	}
}

// A reschedule that names only the old date must never be approved into an
// empty deadline: that would silently drop a confirmed deadline and suppress
// its reminders. The reviewer has to edit in an explicit new date first.
func TestRescheduleWithoutNewDateCannotClearDeadline(t *testing.T) {
	store, db, owner := openSupersessionStore(t)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	if _, err := db.ExecContext(ctx, `INSERT INTO applications
		(user_id, company, role, status, job_id) VALUES ($1, 'Gamma', 'Engineer', 'applied', 'REQ-903')`, owner); err != nil {
		t.Fatal(err)
	}
	firstEvidence, err := store.Create(ctx, owner, Input{
		Content: "Subject: Interview\n\nREQ-903 interview on 2126-12-01.", SourceType: SourceTypePaste,
	})
	if err != nil {
		t.Fatal(err)
	}
	first := confirmInstantProposal(t, ctx, store, owner, firstEvidence.ID, "2126-12-01T10:00")

	secondEvidence, err := store.Create(ctx, owner, Input{
		Content: "Subject: Moved\n\nREQ-903 please reschedule from 2126-12-01.", SourceType: SourceTypePaste,
	})
	if err != nil {
		t.Fatal(err)
	}
	proposal, err := store.Propose(ctx, owner, secondEvidence.ID)
	if err != nil {
		t.Fatal(err)
	}
	if proposal.Deadline.Precision != "none" || !strings.Contains(proposal.Reason, "choose the new deadline explicitly") {
		t.Fatalf("proposal = %+v, want no new deadline and an explicit-edit reason", proposal)
	}
	if _, err := store.ApproveProposal(ctx, owner, proposal.ID); !errors.Is(err, ErrInvalidReview) {
		t.Fatalf("approval err = %v, want ErrInvalidReview", err)
	}
	var status, precision string
	if err := db.QueryRowContext(ctx, `SELECT status, due_precision FROM tasks
		WHERE user_id = $1 AND id = $2`, owner, first.TaskID).Scan(&status, &precision); err != nil {
		t.Fatal(err)
	}
	if status != "open" || precision != "instant" {
		t.Fatalf("task after rejected approval = %q/%q", status, precision)
	}
	var jobs int
	if err := db.QueryRowContext(ctx, `SELECT count(*) FROM reminder_jobs
		WHERE user_id = $1 AND task_id = $2 AND delivery_state = 'scheduled'`, owner, first.TaskID).Scan(&jobs); err != nil || jobs != 2 {
		t.Fatalf("jobs after rejected approval = %d, err = %v", jobs, err)
	}
}
