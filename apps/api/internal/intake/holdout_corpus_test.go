package intake

import (
	"encoding/json"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"
)

// Held-out corpus for the harder, real-world-style acceptance checks. Unlike
// gold_messages.json this corpus is not a set of templates: every message is a
// distinct piece of text in a different style. Labels state the true meaning of
// each message, never what the current matcher happens to produce.
type holdoutCandidate struct {
	ID               string `json:"id"`
	Company          string `json:"company"`
	Role             string `json:"role"`
	URL              string `json:"url"`
	JobID            string `json:"job_id"`
	ApplicationEmail string `json:"application_email"`
	AppliedOn        string `json:"applied_on"`
}

type holdoutMessage struct {
	ID         string `json:"id"`
	Content    string `json:"content"`
	SourceType string `json:"source_type"`
	WantEvent  string `json:"want_event"`
	WantApp    string `json:"want_app"`
	Uncertain  bool   `json:"uncertain"`
	WantDate   string `json:"want_date"`
	Note       string `json:"note"`
}

type holdoutCorpus struct {
	Candidates []holdoutCandidate `json:"candidates"`
	Messages   []holdoutMessage   `json:"messages"`
}

func loadHoldoutCorpus(t *testing.T) holdoutCorpus {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("testdata", "holdout_messages.json"))
	if err != nil {
		t.Fatalf("read held-out corpus: %v", err)
	}
	var corpus holdoutCorpus
	if err := json.Unmarshal(data, &corpus); err != nil {
		t.Fatalf("decode held-out corpus: %v", err)
	}
	if len(corpus.Messages) < 150 {
		t.Fatalf("held-out corpus has %d messages, want at least 150", len(corpus.Messages))
	}
	if len(corpus.Candidates) == 0 {
		t.Fatal("held-out corpus has no candidates")
	}
	knownEvents := map[string]bool{
		EventInterview: true, EventOffer: true, EventRejection: true,
		EventReschedule: true, EventCancellation: true, EventUpdate: true,
	}
	knownApps := make(map[string]bool, len(corpus.Candidates))
	for _, c := range corpus.Candidates {
		knownApps[c.ID] = true
	}
	ids := make(map[string]bool, len(corpus.Messages))
	contents := make(map[string]bool, len(corpus.Messages))
	for _, msg := range corpus.Messages {
		if ids[msg.ID] {
			t.Fatalf("duplicate message id %s", msg.ID)
		}
		ids[msg.ID] = true
		if contents[msg.Content] {
			t.Fatalf("duplicate message content at %s", msg.ID)
		}
		contents[msg.Content] = true
		if !knownEvents[msg.WantEvent] {
			t.Fatalf("%s: unknown want_event %q", msg.ID, msg.WantEvent)
		}
		if msg.Uncertain {
			if msg.WantApp != "" {
				t.Fatalf("%s: uncertain message names application %s", msg.ID, msg.WantApp)
			}
		} else if !knownApps[msg.WantApp] {
			t.Fatalf("%s: unknown want_app %q", msg.ID, msg.WantApp)
		}
		if msg.WantDate != "" {
			if _, err := time.Parse("2006-01-02", msg.WantDate); err != nil {
				t.Fatalf("%s: bad want_date %q: %v", msg.ID, msg.WantDate, err)
			}
		}
		if msg.SourceType != SourceTypePaste && msg.SourceType != SourceTypeUpload && msg.SourceType != SourceTypeForwarded {
			t.Fatalf("%s: unknown source_type %q", msg.ID, msg.SourceType)
		}
	}
	return corpus
}

type holdoutClassStats struct{ TP, FP, FN int }

func (s holdoutClassStats) precision() float64 {
	if s.TP+s.FP == 0 {
		return 1
	}
	return float64(s.TP) / float64(s.TP+s.FP)
}

func (s holdoutClassStats) recall() float64 {
	if s.TP+s.FN == 0 {
		return 1
	}
	return float64(s.TP) / float64(s.TP+s.FN)
}

var holdoutEventClasses = []string{
	EventInterview, EventOffer, EventRejection, EventReschedule, EventCancellation, EventUpdate,
}

// Thresholds are set just below the values measured on this corpus when it was
// introduced (2026-12-04: event 56.8%, association 84.7%, deadline 63.2%, 18
// wrong high-confidence associations). They are regression gates, not targets:
// a drop means the matcher got worse on styles it was never tuned against.
var holdoutMinEventAccuracy = 0.55
var holdoutMinEventPrecision = map[string]float64{
	EventInterview:    0.54,
	EventOffer:        0.51,
	EventRejection:    0.63,
	EventReschedule:   0.86,
	EventCancellation: 0.27,
	EventUpdate:       0.56,
}
var holdoutMinEventRecall = map[string]float64{
	EventInterview:    0.62,
	EventOffer:        0.83,
	EventRejection:    0.76,
	EventReschedule:   0.48,
	EventCancellation: 0.83,
	EventUpdate:       0.35,
}
var holdoutMinAssociationPrecision = map[string]float64{
	"app-h01": 0.85, "app-h02": 0.83, "app-h03": 0.76, "app-h04": 0.79,
	"app-h05": 0.97, "app-h06": 0.81, "app-h07": 0.70, "app-h08": 0.89,
	"app-h09": 0.85, "app-h10": 0.75, "app-h11": 0.86, "app-h12": 0.87,
	"review": 0.81,
}
var holdoutMinAssociationRecall = map[string]float64{
	"app-h01": 0.56, "app-h02": 0.58, "app-h03": 0.97, "app-h04": 0.97,
	"app-h05": 0.90, "app-h06": 0.97, "app-h07": 0.86, "app-h08": 0.97,
	"app-h09": 0.97, "app-h10": 0.97, "app-h11": 0.97, "app-h12": 0.97,
}
var holdoutMinAssociationOverall = 0.82
var holdoutMaxWrongHigh = 20
var holdoutMinDateAccuracy = 0.60

func TestHoldoutCorpusMeasurements(t *testing.T) {
	corpus := loadHoldoutCorpus(t)
	candidates := make([]Candidate, 0, len(corpus.Candidates))
	for _, c := range corpus.Candidates {
		candidates = append(candidates, Candidate{
			ID:               c.ID,
			Company:          c.Company,
			Role:             c.Role,
			URL:              c.URL,
			JobID:            c.JobID,
			ApplicationEmail: c.ApplicationEmail,
			AppliedOn:        c.AppliedOn,
		})
	}

	// Fixed capture time, far from every applied-on date, keeps temporal
	// proximity out of the association result unless a message supplies a
	// Date header near the application itself.
	now := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)

	events := make(map[string]holdoutClassStats, len(holdoutEventClasses))
	for _, class := range holdoutEventClasses {
		events[class] = holdoutClassStats{}
	}
	associations := map[string]holdoutClassStats{"review": {}}
	for _, c := range candidates {
		associations[c.ID] = holdoutClassStats{}
	}

	correctEvents, correctDates, measuredDates := 0, 0, 0
	wrongAppHigh, uncertainAutoHigh, highWithMultiple := 0, 0, 0
	wrongHighByGroup := map[string]int{}
	for _, msg := range corpus.Messages {
		evidence, err := Parse(Input{Content: msg.Content, SourceType: msg.SourceType}, now)
		if err != nil {
			t.Errorf("%s: Parse: %v", msg.ID, err)
			continue
		}
		draft := BuildDraft(evidence, candidates)

		// Event classification.
		if draft.EventType == msg.WantEvent {
			correctEvents++
			stats := events[draft.EventType]
			stats.TP++
			events[draft.EventType] = stats
		} else {
			stats := events[msg.WantEvent]
			stats.FN++
			events[msg.WantEvent] = stats
			if _, ok := events[draft.EventType]; ok {
				stats = events[draft.EventType]
				stats.FP++
				events[draft.EventType] = stats
			} else {
				t.Errorf("%s: unknown predicted event %q", msg.ID, draft.EventType)
			}
		}

		// Association: only an exact, confident application ID counts as a
		// prediction. Ambiguous and no-match drafts both mean "leave for review".
		truth := "review"
		if !msg.Uncertain {
			truth = msg.WantApp
		}
		predicted := "review"
		if draft.Confidence == ConfidenceHigh {
			if len(draft.Matches) == 1 {
				predicted = draft.Matches[0].ApplicationID
			} else {
				highWithMultiple++
			}
			if msg.Uncertain {
				uncertainAutoHigh++
				wrongHighByGroup[groupOf(msg.ID)]++
			} else if len(draft.Matches) == 1 && draft.Matches[0].ApplicationID != msg.WantApp {
				wrongAppHigh++
				wrongHighByGroup[groupOf(msg.ID)]++
			}
		}
		if predicted == truth {
			stats := associations[truth]
			stats.TP++
			associations[truth] = stats
		} else {
			stats := associations[truth]
			stats.FN++
			associations[truth] = stats
			stats = associations[predicted]
			stats.FP++
			associations[predicted] = stats
		}

		// Deadline: only messages whose true meaning names one new date.
		if msg.WantDate != "" {
			measuredDates++
			got := ""
			if draft.Deadline.Precision == "date" {
				got = draft.Deadline.Date
			}
			if got == msg.WantDate {
				correctDates++
			} else {
				t.Logf("%s: deadline = %q, want %q", msg.ID, got, msg.WantDate)
			}
		}
	}

	eventAccuracy := float64(correctEvents) / float64(len(corpus.Messages))
	t.Logf("HOLDOUT event accuracy %.1f%% (%d/%d)", eventAccuracy*100, correctEvents, len(corpus.Messages))
	for _, class := range holdoutEventClasses {
		s := events[class]
		p, r := s.precision(), s.recall()
		t.Logf("HOLDOUT event %-13s precision %.3f recall %.3f (tp=%d fp=%d fn=%d)", class, p, r, s.TP, s.FP, s.FN)
		if p < holdoutMinEventPrecision[class] {
			t.Errorf("event %s precision %.3f below gate %.3f", class, p, holdoutMinEventPrecision[class])
		}
		if r < holdoutMinEventRecall[class] {
			t.Errorf("event %s recall %.3f below gate %.3f", class, r, holdoutMinEventRecall[class])
		}
	}
	if eventAccuracy < holdoutMinEventAccuracy {
		t.Errorf("event accuracy %.3f below gate %.3f", eventAccuracy, holdoutMinEventAccuracy)
	}

	associationTP, associationTotalCorrect := 0, 0
	for _, s := range associations {
		associationTP += s.TP
		associationTotalCorrect += s.TP + s.FN
	}
	associationAccuracy := float64(associationTP) / float64(associationTotalCorrect)
	classes := make([]string, 0, len(associations))
	for class := range associations {
		classes = append(classes, class)
	}
	sort.Strings(classes)
	for _, class := range classes {
		s := associations[class]
		t.Logf("HOLDOUT app %-10s precision %.3f recall %.3f (tp=%d fp=%d fn=%d)", class, s.precision(), s.recall(), s.TP, s.FP, s.FN)
		if floor := holdoutMinAssociationPrecision[class]; s.precision() < floor {
			t.Errorf("association %s precision %.3f below gate %.3f", class, s.precision(), floor)
		}
		if class == "review" {
			continue
		}
		if floor := holdoutMinAssociationRecall[class]; s.recall() < floor {
			t.Errorf("association %s recall %.3f below gate %.3f", class, s.recall(), floor)
		}
	}
	t.Logf("HOLDOUT association accuracy %.1f%% (%d/%d)", associationAccuracy*100, associationTP, associationTotalCorrect)
	if associationAccuracy < holdoutMinAssociationOverall {
		t.Errorf("association accuracy %.3f below gate %.3f", associationAccuracy, holdoutMinAssociationOverall)
	}

	wrongHigh := wrongAppHigh + uncertainAutoHigh
	groupNames := make([]string, 0, len(wrongHighByGroup))
	for group := range wrongHighByGroup {
		groupNames = append(groupNames, group)
	}
	sort.Strings(groupNames)
	for _, group := range groupNames {
		t.Logf("HOLDOUT wrong-high group %s: %d", group, wrongHighByGroup[group])
	}
	t.Logf("HOLDOUT wrong high confidence: wrong app %d, uncertain auto-associated %d, high with multiple matches %d, total %d",
		wrongAppHigh, uncertainAutoHigh, highWithMultiple, wrongHigh)
	if wrongHigh > holdoutMaxWrongHigh {
		t.Errorf("%d wrong high-confidence associations exceeds gate %d", wrongHigh, holdoutMaxWrongHigh)
	}
	if highWithMultiple != 0 {
		t.Errorf("%d high-confidence drafts named multiple applications", highWithMultiple)
	}

	dateAccuracy := 1.0
	if measuredDates > 0 {
		dateAccuracy = float64(correctDates) / float64(measuredDates)
	}
	t.Logf("HOLDOUT deadline accuracy %.1f%% (%d/%d measured)", dateAccuracy*100, correctDates, measuredDates)
	if dateAccuracy < holdoutMinDateAccuracy {
		t.Errorf("deadline accuracy %.3f below gate %.3f", dateAccuracy, holdoutMinDateAccuracy)
	}
}

func groupOf(id string) string {
	id = strings.TrimPrefix(id, "hold-")
	if id == "" {
		return "?"
	}
	return string(id[0])
}
