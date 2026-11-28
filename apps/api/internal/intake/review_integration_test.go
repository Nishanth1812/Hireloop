package intake

import (
	"context"
	"database/sql"
	"errors"
	"testing"
	"time"

	"hireloop/api/internal/tasks"
)

// Opt-in SQL proof for the review lifecycle, using the same disposable-database
// convention as the rest of the intake store tests. No database is contacted
// unless HIRELOOP_TEST_DATABASE_URL is set.
func openReviewStore(t *testing.T) (*PostgresStore, *sql.DB, string) {
	t.Helper()
	store, db, owner := openIntakeStore(t)
	store.Tasks = &tasks.PostgresStore{DB: db}
	t.Cleanup(func() {
		cleanupCtx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		if _, err := db.ExecContext(cleanupCtx, `DELETE FROM applications WHERE user_id = $1`, owner); err != nil {
			t.Errorf("cleanup review applications: %v", err)
		}
	})
	return store, db, owner
}

func TestReviewProposalLifecycleIsAtomicAndOwnerScoped(t *testing.T) {
	store, db, owner := openReviewStore(t)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	evidence, err := store.Create(ctx, owner, Input{
		Content:    "Subject: Interview\n\nREQ-123 interview on 2026-12-05.",
		SourceType: SourceTypePaste,
	})
	if err != nil {
		t.Fatal(err)
	}
	var applicationID string
	if err := db.QueryRowContext(ctx, `INSERT INTO applications
		(user_id, company, role, status, job_id) VALUES ($1, 'Acme', 'Engineer', 'applied', 'REQ-123')
		RETURNING id::text`, owner).Scan(&applicationID); err != nil {
		t.Fatal(err)
	}

	proposal, err := store.Propose(ctx, owner, evidence.ID)
	if err != nil {
		t.Fatal(err)
	}
	if proposal.Confidence != ConfidenceHigh || len(proposal.Matches) != 1 || proposal.Matches[0].ApplicationID != applicationID {
		t.Fatalf("proposal = %+v", proposal)
	}
	if proposal.Deadline.Precision != "date" || proposal.Deadline.Date != "2026-12-05" {
		t.Fatalf("deadline = %+v", proposal.Deadline)
	}
	// Preparing twice returns the same stored record instead of overwriting it.
	again, err := store.Propose(ctx, owner, evidence.ID)
	if err != nil || again.ID != proposal.ID {
		t.Fatalf("repeat propose = %+v, err = %v", again, err)
	}

	approved, err := store.ApproveProposal(ctx, owner, proposal.ID)
	if err != nil {
		t.Fatal(err)
	}
	if approved.Status != ProposalApproved || approved.EventID == "" || approved.TaskID == "" || approved.ApplicationID != applicationID {
		t.Fatalf("approved = %+v", approved)
	}
	var events, taskCount int
	if err := db.QueryRowContext(ctx, `SELECT count(*) FROM application_events
		WHERE user_id = $1 AND event_type = 'evidence_confirmed'`, owner).Scan(&events); err != nil || events != 1 {
		t.Fatalf("events = %d, err = %v", events, err)
	}
	if err := db.QueryRowContext(ctx, `SELECT count(*) FROM tasks
		WHERE user_id = $1 AND application_id = $2`, owner, applicationID).Scan(&taskCount); err != nil || taskCount != 1 {
		t.Fatalf("tasks = %d, err = %v", taskCount, err)
	}
	var reviewStatus string
	if err := db.QueryRowContext(ctx, `SELECT review_status FROM intake_evidence WHERE user_id = $1 AND id = $2`,
		owner, evidence.ID).Scan(&reviewStatus); err != nil || reviewStatus != ReviewVerified {
		t.Fatalf("review status = %q, err = %v", reviewStatus, err)
	}
	if _, err := store.ApproveProposal(ctx, owner, proposal.ID); !errors.Is(err, ErrProposalDecided) {
		t.Fatalf("second approve err = %v, want ErrProposalDecided", err)
	}
	if _, err := store.Propose(ctx, owner, evidence.ID); !errors.Is(err, ErrEvidenceReviewed) {
		t.Fatalf("propose after review err = %v, want ErrEvidenceReviewed", err)
	}

	other := randomIntakeOwner(t)
	if _, err := store.Propose(ctx, other, evidence.ID); !errors.Is(err, ErrEvidenceNotFound) {
		t.Fatalf("cross-owner propose err = %v, want ErrEvidenceNotFound", err)
	}
	if _, err := store.ApproveProposal(ctx, other, proposal.ID); !errors.Is(err, ErrProposalNotFound) {
		t.Fatalf("cross-owner approve err = %v, want ErrProposalNotFound", err)
	}
}

func TestDismissProposalChangesNoApplicationState(t *testing.T) {
	store, db, owner := openReviewStore(t)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	evidence, err := store.Create(ctx, owner, Input{Content: "A plain update with no matching role.", SourceType: SourceTypePaste})
	if err != nil {
		t.Fatal(err)
	}
	proposal, err := store.Propose(ctx, owner, evidence.ID)
	if err != nil {
		t.Fatal(err)
	}
	if proposal.Kind != KindNew || proposal.Confidence != ConfidenceNone {
		t.Fatalf("proposal = %+v", proposal)
	}
	dismissed, err := store.DismissProposal(ctx, owner, proposal.ID)
	if err != nil || dismissed.Status != ProposalDismissed {
		t.Fatalf("dismiss = %+v, err = %v", dismissed, err)
	}
	var events, taskCount int
	if err := db.QueryRowContext(ctx, `SELECT count(*) FROM application_events WHERE user_id = $1`, owner).Scan(&events); err != nil || events != 0 {
		t.Fatalf("events after dismiss = %d, err = %v", events, err)
	}
	if err := db.QueryRowContext(ctx, `SELECT count(*) FROM tasks WHERE user_id = $1`, owner).Scan(&taskCount); err != nil || taskCount != 0 {
		t.Fatalf("tasks after dismiss = %d, err = %v", taskCount, err)
	}
	var reviewStatus string
	if err := db.QueryRowContext(ctx, `SELECT review_status FROM intake_evidence WHERE user_id = $1 AND id = $2`,
		owner, evidence.ID).Scan(&reviewStatus); err != nil || reviewStatus != ReviewDismissed {
		t.Fatalf("review status = %q, err = %v", reviewStatus, err)
	}
}
