package intake

import (
	"strings"
	"testing"
)

func rescheduleEvidence(text string) Evidence {
	evidence := matchEvidence(text)
	evidence.Subject = "Interview update"
	return evidence
}

func TestRescheduleDraftStatesOldAndNewExplicitDates(t *testing.T) {
	text := "REQ-12345: please move my interview from 2026-12-01 to 2026-12-15."
	draft := BuildDraft(rescheduleEvidence(text), []Candidate{
		{ID: "a", Company: "Acme", Role: "Engineer", JobID: "REQ-12345"},
	})
	if draft.EventType != EventReschedule {
		t.Fatalf("event type = %q", draft.EventType)
	}
	if draft.Deadline.Precision != "date" || draft.Deadline.Date != "2026-12-15" {
		t.Fatalf("deadline = %+v, want the date after \"to\"", draft.Deadline)
	}
	if draft.UpdateOldDate != "2026-12-01" {
		t.Fatalf("old date = %q", draft.UpdateOldDate)
	}
	for _, want := range []string{"2026-12-01", "2026-12-15", "move from"} {
		if !strings.Contains(draft.Reason, want) {
			t.Errorf("reason %q does not state %q", draft.Reason, want)
		}
	}
	if draft.Deadline.Local != "" || draft.Deadline.TimeZone != "" {
		t.Fatalf("invented a time or zone: %+v", draft.Deadline)
	}
}

func TestRescheduleWithTwoUnorderedDatesStaysUncommitted(t *testing.T) {
	text := "REQ-12345: reschedule the interview, 2026-12-01 or 2026-12-15 would work."
	draft := BuildDraft(rescheduleEvidence(text), []Candidate{
		{ID: "a", Company: "Acme", Role: "Engineer", JobID: "REQ-12345"},
	})
	if draft.EventType != EventReschedule || draft.Deadline.Precision != "none" {
		t.Fatalf("event/deadline = %q/%+v", draft.EventType, draft.Deadline)
	}
	if draft.UpdateOldDate != "" {
		t.Fatalf("old date = %q, want none", draft.UpdateOldDate)
	}
	if !strings.Contains(draft.Reason, "choose the new deadline explicitly") {
		t.Fatalf("reason = %q", draft.Reason)
	}
}

func TestRescheduleDoesNotTreatOldDateAsNewDeadline(t *testing.T) {
	text := "REQ-12345: reschedule the interview from 2026-12-01."
	draft := BuildDraft(rescheduleEvidence(text), []Candidate{
		{ID: "a", Company: "Acme", Role: "Engineer", JobID: "REQ-12345"},
	})
	if draft.EventType != EventReschedule || draft.Deadline.Precision != "none" {
		t.Fatalf("event/deadline = %q/%+v", draft.EventType, draft.Deadline)
	}
	if !strings.Contains(draft.Reason, "choose the new deadline explicitly") {
		t.Fatalf("reason = %q", draft.Reason)
	}
}

func TestCancellationNeverCreatesADeadline(t *testing.T) {
	text := "REQ-12345: please cancel the interview scheduled for 2026-12-05."
	draft := BuildDraft(rescheduleEvidence(text), []Candidate{
		{ID: "a", Company: "Acme", Role: "Engineer", JobID: "REQ-12345"},
	})
	if draft.EventType != EventCancellation || draft.Deadline.Precision != "none" {
		t.Fatalf("event/deadline = %q/%+v", draft.EventType, draft.Deadline)
	}
	if !strings.Contains(draft.Reason, "no new deadline") {
		t.Fatalf("reason = %q", draft.Reason)
	}
}

func TestAmbiguousRescheduleSelectsNoApplicationOrEvent(t *testing.T) {
	text := "Backend engineer reschedule from 2026-12-01 to 2026-12-15."
	draft := BuildDraft(rescheduleEvidence(text), []Candidate{
		{ID: "a", Company: "Alpha", Role: "Backend engineer"},
		{ID: "b", Company: "Beta", Role: "Backend engineer"},
	})
	if draft.Confidence != ConfidenceAmbiguous || len(draft.Matches) != 2 {
		t.Fatalf("confidence/matches = %q/%+v", draft.Confidence, draft.Matches)
	}
	if !strings.Contains(draft.Reason, "choose explicitly") {
		t.Fatalf("reason = %q", draft.Reason)
	}
}

func TestReassigningProposalDropsStaleSupersessionLink(t *testing.T) {
	original := "11111111-1111-4111-8111-111111111111"
	replacement := "22222222-2222-4222-8222-222222222222"
	proposal := Proposal{ApplicationID: original, SupersedesEventID: "33333333-3333-4333-8333-333333333333"}
	input := ReviewInput{ApplicationID: &replacement}
	if err := applyReviewInput(&proposal, input); err != nil {
		t.Fatal(err)
	}
	if proposal.SupersedesEventID != "" {
		t.Fatalf("stale supersession link survived reassign: %q", proposal.SupersedesEventID)
	}
	// Keeping the application keeps the link so the reviewer can still see the
	// event the confirmed decision would supersede.
	if err := applyReviewInput(&proposal, ReviewInput{Title: strPtr("Reviewed")}); err != nil {
		t.Fatal(err)
	}
}

func TestDeadlinePatchOnlyCarriesFieldsForItsPrecision(t *testing.T) {
	date := deadlinePatch(Deadline{Precision: "date", Date: "2026-12-15"})
	if date.DuePrecision == nil || *date.DuePrecision != "date" || date.DueDate == nil || *date.DueDate != "2026-12-15" {
		t.Fatalf("date patch = %+v", date)
	}
	if date.DueLocal != nil || date.TimeZone != nil {
		t.Fatalf("date patch leaked instant fields: %+v", date)
	}
	instant := deadlinePatch(Deadline{Precision: "instant", Local: "2026-12-15T10:00", TimeZone: "UTC"})
	if instant.DueDate != nil || instant.ReminderZone != nil || instant.DueLocal == nil || instant.TimeZone == nil {
		t.Fatalf("instant patch = %+v", instant)
	}
	none := deadlinePatch(Deadline{Precision: "none"})
	if none.DueDate != nil || none.DueLocal != nil || none.TimeZone != nil || none.ReminderZone != nil {
		t.Fatalf("none patch = %+v", none)
	}
}

func strPtr(value string) *string { return &value }
