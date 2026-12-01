package intake

import (
	"strings"
	"testing"
	"time"
)

func matchEvidence(text string) Evidence {
	return Evidence{
		ID:           "22222222-2222-4222-8222-222222222222",
		Subject:      "Interview update",
		Excerpt:      text,
		FromAddress:  "Recruiter <recruiter@acme.test>",
		DateHeader:   "Mon, 2 Jan 2026 10:00:00 +0000",
		CreatedAt:    time.Date(2026, 1, 2, 10, 0, 0, 0, time.UTC).Format(time.RFC3339),
		ReviewStatus: ReviewCaptured,
	}
}

func TestExactRequisitionIsHighConfidence(t *testing.T) {
	draft := BuildDraft(matchEvidence("Your application for REQ-12345 moved forward."), []Candidate{
		{ID: "a", Company: "Acme", Role: "Engineer", JobID: "REQ-12345"},
		{ID: "b", Company: "Other", Role: "Designer", JobID: "REQ-999"},
	})
	if draft.Kind != KindMatch || draft.Confidence != ConfidenceHigh {
		t.Fatalf("kind/confidence = %q/%q", draft.Kind, draft.Confidence)
	}
	if len(draft.Matches) != 1 || draft.Matches[0].ApplicationID != "a" {
		t.Fatalf("matches = %+v", draft.Matches)
	}
	if draft.Matches[0].Signals[0].Name != SignalRequisition {
		t.Fatalf("signals = %+v", draft.Matches[0].Signals)
	}
}

func TestNormalizedJobURLIsHighConfidence(t *testing.T) {
	candidate := Candidate{ID: "a", Company: "Acme", Role: "Engineer",
		URL: "https://careers.acme.test/jobs/42"}
	evidence := matchEvidence("See https://www.careers.acme.test/jobs/42/?utm_source=mail for details.")
	draft := BuildDraft(evidence, []Candidate{candidate})
	if draft.Confidence != ConfidenceHigh || len(draft.Matches) != 1 {
		t.Fatalf("draft = %+v", draft)
	}
	if draft.Matches[0].Signals[0].Name != SignalJobURL {
		t.Fatalf("signals = %+v", draft.Matches[0].Signals)
	}
}

func TestTwoPlausibleMatchesAreAmbiguousAndOrdered(t *testing.T) {
	candidates := []Candidate{
		{ID: "b", Company: "Beta", Role: "Backend engineer"},
		{ID: "a", Company: "Alpha", Role: "Backend engineer"},
	}
	draft := BuildDraft(matchEvidence("Backend engineer role at Alpha and Beta is moving."), candidates)
	if draft.Confidence != ConfidenceAmbiguous || draft.Kind != KindMatch {
		t.Fatalf("kind/confidence = %q/%q", draft.Kind, draft.Confidence)
	}
	if len(draft.Matches) != 2 || draft.Matches[0].ApplicationID != "a" || draft.Matches[1].ApplicationID != "b" {
		t.Fatalf("matches = %+v", draft.Matches)
	}
	if !strings.Contains(draft.Reason, "choose explicitly") {
		t.Fatalf("reason = %q", draft.Reason)
	}
}

func TestNoMatchProposesNewWithoutInventingFacts(t *testing.T) {
	draft := BuildDraft(matchEvidence("Please confirm your interview slot."), []Candidate{
		{ID: "a", Company: "Unrelated", Role: "Designer"},
	})
	if draft.Kind != KindNew || draft.Confidence != ConfidenceNone || len(draft.Matches) != 0 {
		t.Fatalf("draft = %+v", draft)
	}
	if draft.Deadline.Precision != "none" {
		t.Fatalf("deadline = %+v", draft.Deadline)
	}
	if draft.EventType != EventInterview {
		t.Fatalf("event type = %q", draft.EventType)
	}
}

func TestCompanyDomainIsAWeakSignal(t *testing.T) {
	draft := BuildDraft(matchEvidence("The team will be in touch."), []Candidate{
		{ID: "a", Company: "Other name", Role: "Engineer", URL: "https://acme.test/careers/1"},
	})
	if len(draft.Matches) != 1 || draft.Confidence != ConfidenceAmbiguous {
		t.Fatalf("draft = %+v", draft)
	}
	if draft.Matches[0].Signals[0].Name != SignalCompanyDomain {
		t.Fatalf("signals = %+v", draft.Matches[0].Signals)
	}
}

func TestDeadlineOnlyFromExplicitSingleDate(t *testing.T) {
	cases := []struct {
		name, text, want string
	}{
		{"iso date", "The interview is on 2026-12-05.", "2026-12-05"},
		{"month name", "We can meet on December 5, 2026.", "2026-12-05"},
		{"relative", "Confirm the interview tomorrow.", ""},
		{"two dates", "First 2026-12-05 then 2026-12-10.", ""},
		{"header is ignored", "No body date here.", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			deadline := detectDeadline(strings.ToLower(tc.text))
			if deadline.Precision != func() string {
				if tc.want == "" {
					return "none"
				}
				return "date"
			}() || deadline.Date != tc.want {
				t.Fatalf("deadline = %+v, want date %q", deadline, tc.want)
			}
			if deadline.Local != "" || deadline.TimeZone != "" {
				t.Fatalf("invented an instant: %+v", deadline)
			}
		})
	}
}

func TestEventTypeRules(t *testing.T) {
	cases := map[string]string{
		"please cancel the call":     EventCancellation,
		"can we reschedule Tuesday":  EventReschedule,
		"we are pleased to offer":    EventOffer,
		"unfortunately not proceeding": EventRejection,
		"your interview slot":        EventInterview,
		"a quick note":               EventUpdate,
	}
	for text, want := range cases {
		if got := detectEvent(strings.ToLower(text)); got != want {
			t.Errorf("%q: event = %q, want %q", text, got, want)
		}
	}
}

func TestSameInputsProduceSameDraft(t *testing.T) {
	evidence := matchEvidence("REQ-77 interview on 2026-12-05")
	candidates := []Candidate{{ID: "a", Company: "Acme", Role: "Engineer", JobID: "REQ-77"}}
	first, second := BuildDraft(evidence, candidates), BuildDraft(evidence, candidates)
	if first.Confidence != second.Confidence || first.Deadline != second.Deadline || first.Reason != second.Reason {
		t.Fatalf("non-deterministic: %+v vs %+v", first, second)
	}
}

func TestStoredJobURLKeepsTrailingPunctuation(t *testing.T) {
	if normalizeJobURL("https://example.com/jobs?id=a!") == normalizeJobURL("https://example.com/jobs?id=a") {
		t.Fatal("distinct stored job URLs collapsed")
	}
}
