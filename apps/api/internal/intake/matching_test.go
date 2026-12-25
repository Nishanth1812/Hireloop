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
		"please cancel the call":            EventCancellation,
		"can we reschedule Tuesday":         EventReschedule,
		"we are pleased to offer":           EventOffer,
		"unfortunately not proceeding":      EventRejection,
		"your interview slot":               EventInterview,
		"podemos reprogramar la entrevista": EventReschedule,
		"no avanzaremos con su solicitud":   EventRejection,
		"votre entretien est confirmé":      EventInterview,
		"notre entretien a été déplacé":     EventReschedule,
		"unser Gespräch wurde verschoben":   EventReschedule,
		"我们不会继续推进":                          EventRejection,
		"a quick note":                      EventUpdate,
	}
	for text, want := range cases {
		if got := detectEvent(strings.ToLower(text)); got != want {
			t.Errorf("%q: event = %q, want %q", text, got, want)
		}
	}
}

func TestOfferLanguageAndNegatedRejection(t *testing.T) {
	if got := detectEvent("we would like to offer you the support engineer position. this note is not a rejection."); got != EventOffer {
		t.Fatalf("event = %q, want offer", got)
	}
	evidence := matchEvidence("Your offer letter is ready in the candidate portal for requisition BY-10101. Sign in to review the terms.")
	evidence.Subject = "Good news"
	draft := BuildDraft(evidence, []Candidate{{ID: "by", Company: "Blue Yonder", Role: "Engineer", JobID: "BY-10101"}})
	if draft.EventType != EventOffer || draft.Confidence != ConfidenceHigh {
		t.Fatalf("routine offer portal was downgraded: %+v", draft)
	}
}

func TestReviewPanelDoesNotMeanInterview(t *testing.T) {
	if got := detectEvent("we will be in touch after the review panel meets next week"); got != EventUpdate {
		t.Fatalf("event = %q, want update", got)
	}
}

func TestBuildDraftUsesNewestMessageAndIgnoresLegalFooter(t *testing.T) {
	evidence := matchEvidence("Thanks for confirming. The interview is set for 2026-12-17. Req NW-2201.\n\n-----Original Message-----\nWe are pleased to offer the Backend Engineer role. Req NW-2202 on 2026-12-19.\n\nConfidentiality notice: cancel distribution if you received this in error.")
	evidence.Subject = "Update"
	draft := BuildDraft(evidence, []Candidate{{ID: "old", Company: "Northwind", Role: "Backend Engineer", JobID: "NW-2202"}})
	if draft.EventType != EventInterview {
		t.Fatalf("event = %q, want interview", draft.EventType)
	}
	if draft.Deadline != (Deadline{Precision: "date", Date: "2026-12-17"}) {
		t.Fatalf("deadline = %+v", draft.Deadline)
	}
	if len(draft.Matches) != 0 {
		t.Fatalf("quoted requisition produced matches: %+v", draft.Matches)
	}
}

func TestUntrustedMailNeverUsesRequisitionForHighConfidence(t *testing.T) {
	candidate := Candidate{ID: "northwind", Company: "Northwind", Role: "Backend Engineer", JobID: "NW-2201", URL: "https://jobs.northwind.test/backend"}
	cases := []Evidence{
		{Subject: "Verify your account", FromAddress: "hr@northwind.test.evil.test", Excerpt: "Confirm your identity and sign in to keep your interview active. Requisition NW-2201."},
		{Subject: "Weekly job alert", FromAddress: "jobs@newsletter.test", Excerpt: "New jobs matching your profile include Backend Engineer (NW-2201). Unsubscribe here."},
		{Subject: "Limited time offer", FromAddress: "sales@career-course.test", Excerpt: "Get interview-ready with our course. Use coupon NW-2201 at checkout."},
	}
	for _, evidence := range cases {
		draft := BuildDraft(evidence, []Candidate{candidate})
		if draft.EventType != EventUpdate {
			t.Errorf("untrusted message event = %q, want update", draft.EventType)
		}
		if draft.Confidence == ConfidenceHigh {
			t.Errorf("untrusted message was high confidence: %+v", draft)
		}
		for _, match := range draft.Matches {
			for _, signal := range match.Signals {
				if signal.Name == SignalRequisition {
					t.Errorf("untrusted requisition was trusted: %+v", match.Signals)
				}
			}
		}
	}
}

func TestLookalikeDomainNeverHighConfidence(t *testing.T) {
	candidate := Candidate{ID: "acme", Company: "Acme", Role: "Backend Engineer", JobID: "REQ-12345", URL: "https://careers.acme.test/jobs/42", ApplicationEmail: "jobs@acme.test"}
	cases := []Evidence{
		// The candidate host is embedded as the leading labels of an impostor host.
		{Subject: "Offer document", FromAddress: "hr@acme.test", Excerpt: "Please review the offer document: https://careers.acme.test.evil.test/login. Requisition REQ-12345."},
		{Subject: "Offer", FromAddress: "hr@acme.test", Excerpt: "Your offer is ready at https://careers.acme.test.post/42/login. Requisition REQ-12345."},
		// The brand label sits on a different registrable domain.
		{Subject: "Offer", FromAddress: "hr@acme.test", Excerpt: "Your offer is ready: https://acme.evil.test/ready. Ref REQ-12345."},
		// The sender domain disagrees with the claimed company domain.
		{Subject: "Interview", FromAddress: "hr@acme.test.evil.test", Excerpt: "Your interview for REQ-12345 is confirmed for 2026-12-18."},
	}
	for _, evidence := range cases {
		draft := BuildDraft(evidence, []Candidate{candidate})
		if draft.EventType != EventUpdate {
			t.Errorf("lookalike-domain message event = %q, want update (%+v)", draft.EventType, evidence)
		}
		if draft.Confidence == ConfidenceHigh {
			t.Errorf("lookalike-domain message was high confidence: %+v", draft)
		}
		for _, match := range draft.Matches {
			for _, signal := range match.Signals {
				if signal.Name == SignalRequisition || signal.Name == SignalJobURL {
					t.Errorf("lookalike-domain strong signal was trusted: %+v", match.Signals)
				}
			}
		}
	}
}

func TestCredentialRequestNeverHighConfidence(t *testing.T) {
	candidate := Candidate{ID: "acme", Company: "Acme", Role: "Backend Engineer", JobID: "REQ-12345", URL: "https://careers.acme.test/jobs/42"}
	for _, excerpt := range []string{
		"Your interview is confirmed. Reply with your bank details for identity verification. REQ-12345.",
		"We are not proceeding with your application - verify your identity to appeal. REQ-12345.",
		"Please confirm your payment settings to keep your slot. REQ-12345.",
	} {
		evidence := matchEvidence(excerpt)
		draft := BuildDraft(evidence, []Candidate{candidate})
		if draft.Confidence == ConfidenceHigh || draft.EventType != EventUpdate {
			t.Errorf("credential/payment request was trusted: %+v (%q)", draft, excerpt)
		}
	}
}

func TestApplicationSolicitationNeverHighConfidence(t *testing.T) {
	candidate := Candidate{ID: "acme", Company: "Acme", Role: "Backend Engineer", JobID: "REQ-12345", URL: "https://careers.acme.test/jobs/42"}
	for _, excerpt := range []string{
		"Backend Engineer role, req REQ-12345 at Acme. Apply now and mention this mail.",
		"Apply to Acme with this link: https://careers.acme.test/jobs/42 - a recruiter will call you about the opening.",
		"New job alert: REQ-12345. To unsubscribe from this list, follow the link below.",
	} {
		evidence := matchEvidence(excerpt)
		draft := BuildDraft(evidence, []Candidate{candidate})
		if draft.Confidence == ConfidenceHigh || draft.EventType != EventUpdate {
			t.Errorf("application solicitation was trusted: %+v (%q)", draft, excerpt)
		}
		for _, match := range draft.Matches {
			for _, signal := range match.Signals {
				if signal.Name == SignalRequisition || signal.Name == SignalJobURL {
					t.Errorf("solicitation strong signal was trusted: %+v (%q)", match.Signals, excerpt)
				}
			}
		}
	}
}

func TestGenuineSubdomainStaysHighConfidence(t *testing.T) {
	candidate := Candidate{ID: "acme", Company: "Acme", Role: "Backend Engineer", JobID: "REQ-12345", URL: "https://acme.test/jobs/1", ApplicationEmail: "jobs@acme.test"}
	evidence := matchEvidence("Your interview for REQ-12345 is confirmed. Details: https://careers.acme.test/jobs/1")
	evidence.FromAddress = "Recruiter <jobs@acme.test>"
	draft := BuildDraft(evidence, []Candidate{candidate})
	if draft.Confidence != ConfidenceHigh {
		t.Fatalf("genuine subdomain link was downgraded: %+v", draft)
	}
}

func TestSpecificEvidenceDisambiguatesSiblingApplications(t *testing.T) {
	evidence := matchEvidence("Northwind would like to interview you for the Backend Engineer II role. Req NW-2202.")
	evidence.Subject = "Interview invitation"
	candidates := []Candidate{
		{ID: "old", Company: "Northwind", Role: "Backend Engineer", JobID: "NW-2201", URL: "https://jobs.northwind.test/old"},
		{ID: "new", Company: "Northwind", Role: "Backend Engineer II", JobID: "NW-2202", URL: "https://jobs.northwind.test/new"},
	}
	draft := BuildDraft(evidence, candidates)
	if draft.Confidence != ConfidenceHigh || len(draft.Matches) != 1 || draft.Matches[0].ApplicationID != "new" {
		t.Fatalf("exact requisition did not disambiguate siblings: %+v", draft)
	}

	evidence.Excerpt = "The team would like to interview you for the Backend Engineer II role."
	draft = BuildDraft(evidence, candidates)
	if draft.Confidence != ConfidenceHigh || len(draft.Matches) != 1 || draft.Matches[0].ApplicationID != "new" {
		t.Fatalf("specific role did not disambiguate siblings: %+v", draft)
	}
}

func TestRescheduleSelectsNewDateWithOtherDatesPresent(t *testing.T) {
	text := "The first panel was 2026-11-20. Move the interview from 2026-12-05 to 2026-12-19. A prior reminder mentions 2026-11-30."
	deadline, oldDate := detectReschedule(text)
	if deadline != (Deadline{Precision: "date", Date: "2026-12-19"}) || oldDate != "2026-12-05" {
		t.Fatalf("reschedule = %+v old date %q", deadline, oldDate)
	}

	text = "The interview on 2026-12-03 was canceled, but they asked to rebook for 2026-12-10."
	if got := detectEvent(text); got != EventReschedule {
		t.Fatalf("event = %q, want reschedule", got)
	}
	deadline, oldDate = detectReschedule(text)
	if deadline != (Deadline{Precision: "date", Date: "2026-12-10"}) || oldDate != "2026-12-03" {
		t.Fatalf("rebook date = %+v old date %q", deadline, oldDate)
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

func forwardedEvidence(t *testing.T, content string) Evidence {
	t.Helper()
	evidence, err := Parse(Input{Content: content, SourceType: SourceTypeForwarded}, time.Date(2026, 12, 25, 0, 0, 0, 0, time.UTC))
	if err != nil {
		t.Fatal(err)
	}
	return evidence
}

func TestManuallyForwardedMessageIsTheEvidence(t *testing.T) {
	candidates := []Candidate{{ID: "a1", Company: "Acme Robotics", Role: "Backend Engineer", JobID: "REQ-4471", URL: "https://jobs.acme.com/4471", AppliedOn: "2026-12-01"}}
	body := "Hi, your interview for REQ-4471 at Acme Robotics is on 2027-01-10. See https://jobs.acme.com/4471"
	for name, content := range map[string]string{
		"gmail":        "Subject: Fwd: Interview\nFrom: me@gmail.com\n\n---------- Forwarded message ---------\nFrom: Recruiter <hr@acme.com>\nDate: Fri, 25 Dec 2026 at 10:00\nSubject: Interview\nTo: <me@gmail.com>\n\n" + body,
		"gmail + note": "Subject: Fwd: Interview\nFrom: me@gmail.com\n\nSent from my phone\n\n---------- Forwarded message ---------\nFrom: hr@acme.com <hr@acme.com>\nDate: 24 December 2026\nSubject: Interview\n\n" + body,
		"apple":        "Subject: Fwd: Interview\nFrom: me@icloud.com\n\nBegin forwarded message:\n\nFrom: Recruiter <hr@acme.com>\nSubject: Interview\nDate: 24 December 2026 at 10:00:00 GMT\nTo: me@icloud.com\n\n" + body,
		"outlook":      "Subject: FW: Interview\nFrom: me@outlook.com\n\nFrom: Recruiter <hr@acme.com>\nSent: 24 December 2026 10:00\nTo: me@outlook.com\nSubject: Interview\n\n" + body,
		"french gmail": "Subject: Fwd: Interview\nFrom: me@gmail.com\n\n---------- Message transféré ---------\nDe : Recruiter <hr@acme.com>\nDate: 24 December 2026\nObjet : Interview\n\n" + body,
	} {
		draft := BuildDraft(forwardedEvidence(t, content), candidates)
		if draft.Confidence != ConfidenceHigh || draft.EventType != EventInterview || draft.Deadline.Date != "2027-01-10" {
			t.Errorf("%s: draft = %+v", name, draft)
		}
	}
}

func TestForwardedMessageKeepsNewestTextRules(t *testing.T) {
	candidates := []Candidate{{ID: "a1", Company: "Acme Robotics", Role: "Backend Engineer", JobID: "REQ-4471", URL: "https://jobs.acme.com/4471"}}
	// What the user wrote above the forward still wins over the old message.
	draft := BuildDraft(forwardedEvidence(t, "Subject: Fwd: x\nFrom: me@gmail.com\n\nREQ-4471 interview is on 2027-01-12.\n\n---------- Forwarded message ---------\nFrom: hr@acme.com\n\nREQ-4471 interview is on 2027-01-10."), candidates)
	if draft.Deadline.Date != "2027-01-12" {
		t.Errorf("own text lost to the forward: %+v", draft)
	}
	// A reply's quoted history is not a forward.
	draft = BuildDraft(forwardedEvidence(t, "Subject: Re: x\nFrom: hr@acme.com\n\nThanks, noted.\n\n-----Original Message-----\nFrom: me@gmail.com\n\nREQ-4471 interview is on 2027-01-10."), candidates)
	if draft.Deadline.Precision != "none" || len(draft.Matches) != 0 {
		t.Errorf("quoted reply history was used: %+v", draft)
	}
	// The forwarded sender is checked for lookalikes, not the user's address.
	draft = BuildDraft(forwardedEvidence(t, "Subject: Fwd: x\nFrom: me@gmail.com\n\n---------- Forwarded message ---------\nFrom: HR <hr@jobs.acme.com.evil.test>\n\nREQ-4471 interview is on 2027-01-10."), candidates)
	if draft.Confidence == ConfidenceHigh {
		t.Errorf("lookalike forwarded sender reached high confidence: %+v", draft)
	}
}

func TestNearbyDateAloneIsNotAMatch(t *testing.T) {
	evidence := matchEvidence("Thanks for applying to Initech. We will be in touch.")
	evidence.DateHeader = "Fri, 25 Dec 2026 10:00:00 +0000"
	draft := BuildDraft(evidence, []Candidate{{ID: "a1", Company: "Acme Robotics", Role: "Backend Engineer", AppliedOn: "2026-12-20"}})
	if draft.Kind != KindNew || len(draft.Matches) != 0 {
		t.Fatalf("draft = %+v", draft)
	}
}

func TestEventWordsDoNotMatchInsideOtherWords(t *testing.T) {
	for text, want := range map[string]string{
		"your application for the reporter position":            EventUpdate,
		"we review applications locally":                        EventUpdate,
		"our offerings are described here":                      EventUpdate,
		"nous devons reporter l'entretien":                      EventReschedule,
		"we are pleased to offer you the role":                  EventOffer,
		"can we schedule a call":                                EventInterview,
		"you have been offered the position":                    EventOffer,
		"reporter role: your interview is confirmed for monday": EventInterview,
	} {
		if got := detectEvent(text); got != want {
			t.Errorf("detectEvent(%q) = %q, want %q", text, got, want)
		}
	}
}
