package intake

import (
	"context"
	"database/sql"
	"errors"
	"testing"
	"time"

	"hireloop/api/internal/tasks"
)

func addApplication(t *testing.T, ctx context.Context, db *sql.DB, owner, company, jobID string) string {
	t.Helper()
	var id string
	if err := db.QueryRowContext(ctx, `INSERT INTO applications (user_id, company, role, status, job_id)
		VALUES ($1, $2, 'Engineer', 'applied', $3) RETURNING id::text`, owner, company, jobID).Scan(&id); err != nil {
		t.Fatal(err)
	}
	return id
}

func proposeText(t *testing.T, ctx context.Context, store *PostgresStore, owner, content string) Proposal {
	t.Helper()
	evidence, err := store.Create(ctx, owner, Input{Content: content, SourceType: SourceTypePaste})
	if err != nil {
		t.Fatal(err)
	}
	proposal, err := store.Propose(ctx, owner, evidence.ID)
	if err != nil {
		t.Fatal(err)
	}
	return proposal
}

func countRows(t *testing.T, ctx context.Context, db *sql.DB, query string, args ...any) int {
	t.Helper()
	var count int
	if err := db.QueryRowContext(ctx, query, args...).Scan(&count); err != nil {
		t.Fatal(err)
	}
	return count
}

// The evidence behind a confirmed interview is deleted after seven days. A
// reschedule or cancellation that arrives later must still find its task.
func TestLateRescheduleAndCancellationFindTheTaskAfterRetention(t *testing.T) {
	store, db, owner := openSupersessionStore(t)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	applicationID := addApplication(t, ctx, db, owner, "Acme", "REQ-910")
	first := proposeText(t, ctx, store, owner, "Subject: Interview\n\nREQ-910 interview on 2126-12-01.")
	first, err := store.ApproveProposal(ctx, owner, first.ID)
	if err != nil {
		t.Fatal(err)
	}
	expire := func() {
		if _, err := db.ExecContext(ctx, `UPDATE intake_evidence SET retention_until = now() - interval '1 minute' WHERE user_id = $1`, owner); err != nil {
			t.Fatal(err)
		}
		if _, err := db.ExecContext(ctx, `SELECT cleanup_intake_evidence_retention()`); err != nil {
			t.Fatal(err)
		}
	}
	expire()

	moved := proposeText(t, ctx, store, owner, "Subject: Moved\n\nREQ-910 reschedule from 2126-12-01 to 2126-12-20.")
	if moved.TaskID != first.TaskID || moved.SupersedesEventID != first.EventID {
		t.Fatalf("late reschedule = %+v, want task %s and event %s", moved, first.TaskID, first.EventID)
	}
	moved, err = store.ApproveProposal(ctx, owner, moved.ID)
	if err != nil || moved.TaskID != first.TaskID {
		t.Fatalf("approve late reschedule = %+v, %v", moved, err)
	}
	expire()

	cancelled := proposeText(t, ctx, store, owner, "Subject: Cancelled\n\nREQ-910 please cancel the interview.")
	if cancelled.SupersedesEventID != moved.EventID {
		t.Fatalf("late cancellation names event %q, want the latest %q", cancelled.SupersedesEventID, moved.EventID)
	}
	if _, err := store.ApproveProposal(ctx, owner, cancelled.ID); err != nil {
		t.Fatal(err)
	}
	if n := countRows(t, ctx, db, `SELECT count(*) FROM tasks WHERE user_id = $1 AND application_id = $2`, owner, applicationID); n != 1 {
		t.Fatalf("tasks = %d, want the original only", n)
	}
	if n := countRows(t, ctx, db, `SELECT count(*) FROM tasks WHERE user_id = $1 AND status = 'cancelled'`, owner); n != 1 {
		t.Fatalf("cancelled tasks = %d, want 1", n)
	}
}

// A newer task of the same application must not steal an update meant for the
// task a confirmed interview created, and the inbox names the chosen task.
func TestUpdateTargetsTheConfirmedTaskNotTheNewestOne(t *testing.T) {
	store, db, owner := openSupersessionStore(t)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	applicationID := addApplication(t, ctx, db, owner, "Acme", "REQ-930")
	first := proposeText(t, ctx, store, owner, "Subject: Interview\n\nREQ-930 interview on 2126-12-01.")
	first, err := store.ApproveProposal(ctx, owner, first.ID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.Tasks.Create(ctx, owner, tasks.Input{ApplicationID: applicationID, Title: "Prepare portfolio", DuePrecision: "date", DueDate: "2126-12-05"}); err != nil {
		t.Fatal(err)
	}
	cancelled := proposeText(t, ctx, store, owner, "Subject: Cancelled\n\nREQ-930 please cancel the interview.")
	if cancelled.TaskID != first.TaskID || cancelled.SupersedesEventID != first.EventID {
		t.Fatalf("cancellation = %+v, want task %s", cancelled, first.TaskID)
	}
	page, err := store.ListProposals(ctx, owner, ProposalFilter{})
	if err != nil || len(page.Items) != 1 {
		t.Fatalf("list = %+v, %v", page, err)
	}
	if got := page.Items[0]; got.TaskTitle != first.Title || got.TaskDue != "2126-12-01" {
		t.Fatalf("task named %q due %q, want %q due 2126-12-01", got.TaskTitle, got.TaskDue, first.Title)
	}
}

// Ambiguous, reassigned and hand-made task cases: the reviewer names the
// application or task, and nothing outside their own account can be named.
func TestReviewerChoosesTheTaskToChange(t *testing.T) {
	store, db, owner := openSupersessionStore(t)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	firstApp := addApplication(t, ctx, db, owner, "Acme", "REQ-920")
	secondApp := addApplication(t, ctx, db, owner, "Beta", "REQ-921")
	newTask := func(application, title, date string) tasks.Task {
		task, err := store.Tasks.Create(ctx, owner, tasks.Input{ApplicationID: application, Title: title, DuePrecision: "date", DueDate: date})
		if err != nil {
			t.Fatal(err)
		}
		return task
	}
	first := newTask(firstApp, "Interview at Acme", "2126-12-01")
	interview := newTask(secondApp, "Interview at Beta", "2126-12-02")
	newTask(secondApp, "Send references", "2126-12-03")

	proposal := proposeText(t, ctx, store, owner, "Subject: Cancelled\n\nREQ-920 please cancel the interview.")
	if proposal.TaskID != first.ID || proposal.SupersedesEventID != "" {
		t.Fatalf("hand-made task was not offered: %+v", proposal)
	}
	proposal, err := store.EditProposal(ctx, owner, proposal.ID, ReviewInput{ApplicationID: &secondApp})
	if err != nil || proposal.TaskID != "" {
		t.Fatalf("reassigned = %+v, %v; want no task, two could be meant", proposal, err)
	}
	if _, err := store.ApproveProposal(ctx, owner, proposal.ID); !errors.Is(err, ErrInvalidReview) {
		t.Fatalf("approved a cancellation with no task chosen: %v", err)
	}
	if len(proposal.Matches) == 0 {
		t.Error("edit response lost its matches")
	}
	for name, id := range map[string]string{"other application": first.ID, "unknown": "99999999-9999-4999-8999-999999999999", "malformed": "nope"} {
		if _, err := store.EditProposal(ctx, owner, proposal.ID, ReviewInput{TaskID: &id}); !errors.Is(err, ErrInvalidReview) {
			t.Errorf("%s task err = %v, want ErrInvalidReview", name, err)
		}
	}
	if proposal, err = store.EditProposal(ctx, owner, proposal.ID, ReviewInput{TaskID: &interview.ID}); err != nil || proposal.TaskID != interview.ID {
		t.Fatalf("picked task = %+v, %v", proposal, err)
	}
	// An unrelated later edit keeps the reviewer's pick.
	title := "Interview cancelled"
	if proposal, err = store.EditProposal(ctx, owner, proposal.ID, ReviewInput{Title: &title}); err != nil || proposal.TaskID != interview.ID {
		t.Fatalf("title edit = %+v, %v", proposal, err)
	}
	approved, err := store.ApproveProposal(ctx, owner, proposal.ID)
	if err != nil || approved.TaskID != interview.ID || len(approved.Matches) == 0 {
		t.Fatalf("approved = %+v, %v", approved, err)
	}
	if n := countRows(t, ctx, db, `SELECT count(*) FROM tasks WHERE user_id = $1 AND status = 'open'`, owner); n != 2 {
		t.Fatalf("open tasks = %d, want the two untouched ones", n)
	}
	// A cancellation with no task to close still fails closed.
	none := proposeText(t, ctx, store, owner, "Subject: Cancelled\n\nREQ-921 the call is cancelled, sorry.")
	empty := ""
	if none, err = store.EditProposal(ctx, owner, none.ID, ReviewInput{TaskID: &empty}); err != nil || none.TaskID != "" {
		t.Fatalf("cleared task = %+v, %v", none, err)
	}
	if _, err := store.ApproveProposal(ctx, owner, none.ID); !errors.Is(err, ErrInvalidReview) {
		t.Fatalf("cancellation without a task err = %v", err)
	}
}

func TestLateUpdateRespectsFinishedTasks(t *testing.T) {
	store, db, owner := openSupersessionStore(t)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	addApplication(t, ctx, db, owner, "Acme", "REQ-930")
	first := confirmInstantProposal(t, ctx, store, owner, func() string {
		evidence, err := store.Create(ctx, owner, Input{Content: "Subject: Interview\n\nREQ-930 interview on 2126-12-01.", SourceType: SourceTypePaste})
		if err != nil {
			t.Fatal(err)
		}
		return evidence.ID
	}(), "2126-12-01T10:00")
	finish := func() {
		done := tasks.StatusDone
		if _, err := store.Tasks.Patch(ctx, owner, first.TaskID, tasks.PatchInput{Status: &done}); err != nil {
			t.Fatal(err)
		}
	}
	statusOf := func() string {
		task, err := store.Tasks.Get(ctx, owner, first.TaskID)
		if err != nil {
			t.Fatal(err)
		}
		return task.Status
	}

	cancellation := proposeText(t, ctx, store, owner, "Subject: Cancelled\n\nREQ-930 please cancel the interview.")
	finish()
	if _, err := store.ApproveProposal(ctx, owner, cancellation.ID); err != nil {
		t.Fatal(err)
	}
	if got := statusOf(); got != tasks.StatusDone {
		t.Fatalf("finished task became %q", got)
	}

	open := tasks.StatusOpen
	if _, err := store.Tasks.Patch(ctx, owner, first.TaskID, tasks.PatchInput{Status: &open}); err != nil {
		t.Fatal(err)
	}
	scheduled := `SELECT count(*) FROM reminder_jobs WHERE user_id = $1 AND delivery_state = 'scheduled'`
	if n := countRows(t, ctx, db, scheduled, owner); n != 2 {
		t.Fatalf("reminders after reopening = %d, want 2", n)
	}
	reschedule := proposeText(t, ctx, store, owner, "Subject: Moved\n\nREQ-930 reschedule from 2126-12-01 to 2126-12-20.")
	precision, local, zone := "instant", "2126-12-20T10:00", "UTC"
	if _, err := store.EditProposal(ctx, owner, reschedule.ID, ReviewInput{DuePrecision: &precision, DueLocal: &local, TimeZone: &zone}); err != nil {
		t.Fatal(err)
	}
	finish()
	if _, err := store.ApproveProposal(ctx, owner, reschedule.ID); err != nil {
		t.Fatal(err)
	}
	if got := statusOf(); got != tasks.StatusOpen {
		t.Fatalf("rescheduled task stayed %q", got)
	}
	if n := countRows(t, ctx, db, scheduled+` AND true_deadline = '2126-12-20 10:00:00+00'`, owner); n != 2 {
		t.Fatalf("reminders for the new date = %d, want 2", n)
	}
}

func TestExpiredEvidenceIsHiddenAndCanBeCapturedAgain(t *testing.T) {
	store, db, owner := openSupersessionStore(t)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	content := "Subject: Interview\n\nREQ-940 interview on 2126-12-01."
	old := proposeText(t, ctx, store, owner, content)
	if _, err := db.ExecContext(ctx, `UPDATE intake_evidence SET retention_until = now() - interval '1 minute' WHERE user_id = $1`, owner); err != nil {
		t.Fatal(err)
	}
	page, err := store.ListProposals(ctx, owner, ProposalFilter{PageSize: 10})
	if err != nil || len(page.Items) != 0 {
		t.Fatalf("expired proposals listed: %+v, %v", page.Items, err)
	}
	again := proposeText(t, ctx, store, owner, content)
	if again.EvidenceID == old.EvidenceID {
		t.Fatal("a repeat capture returned the expired row")
	}
}
