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

// Gates are set just below the SEALED (odd-indexed) numbers measured after the
// development-split tuning (2026-12-04), raised again after the phishing/bulk
// downgrades (lookalike domains, credential/payment requests, application
// solicitations): sealed event accuracy 0.768, association accuracy 0.968,
// deadline accuracy 0.794, wrong high-confidence associations 3. The
// development split is tuned on, so it is not a fair estimate; the sealed
// split is reported as the honest result. A drop below any gate means the
// matcher got worse on unseen styles.
var holdoutMinEventAccuracy = 0.76
var holdoutMinEventPrecision = map[string]float64{
	EventInterview:    0.64,
	EventOffer:        0.73,
	EventRejection:    0.85,
	EventReschedule:   0.99,
	EventCancellation: 0.99,
	EventUpdate:       0.86,
}
var holdoutMinEventRecall = map[string]float64{
	EventInterview:    0.89,
	EventOffer:        0.99,
	EventRejection:    0.99,
	EventReschedule:   0.59,
	EventCancellation: 0.66,
	EventUpdate:       0.61,
}
var holdoutMinAssociationPrecision = map[string]float64{
	"app-h01": 0.71, "app-h02": 0.99, "app-h03": 0.99, "app-h04": 0.87,
	"app-h05": 0.99, "app-h06": 0.99, "app-h07": 0.99, "app-h08": 0.99,
	"app-h09": 0.99, "app-h10": 0.99, "app-h11": 0.99, "app-h12": 0.99,
	"review": 0.99,
}
var holdoutMinAssociationRecall = map[string]float64{
	"app-h01": 0.99, "app-h02": 0.99, "app-h03": 0.99, "app-h04": 0.99,
	"app-h05": 0.99, "app-h06": 0.99, "app-h07": 0.99, "app-h08": 0.99,
	"app-h09": 0.99, "app-h10": 0.99, "app-h11": 0.99, "app-h12": 0.99,
}
var holdoutMinAssociationOverall = 0.96
var holdoutMaxWrongHigh = 4
var holdoutMinDateAccuracy = 0.79

func TestHoldoutDevelopmentMeasurements(t *testing.T) {
	testHoldoutMeasurements(t, 0)
}

func TestHoldoutSealedMeasurements(t *testing.T) {
	testHoldoutMeasurements(t, 1)
}

func TestHoldoutSplitUsesStableIndexParity(t *testing.T) {
	messages := []holdoutMessage{{ID: "a"}, {ID: "b"}, {ID: "c"}, {ID: "d"}}
	dev, sealed := splitHoldoutMessages(messages)
	if len(dev) != 2 || dev[0].ID != "a" || dev[1].ID != "c" {
		t.Fatalf("development split = %+v", dev)
	}
	if len(sealed) != 2 || sealed[0].ID != "b" || sealed[1].ID != "d" {
		t.Fatalf("sealed split = %+v", sealed)
	}
}

func splitHoldoutMessages(messages []holdoutMessage) (dev, sealed []holdoutMessage) {
	for index, message := range messages {
		if index%2 == 0 {
			dev = append(dev, message)
		} else {
			sealed = append(sealed, message)
		}
	}
	return dev, sealed
}

func testHoldoutMeasurements(t *testing.T, parity int) {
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
	messages := corpus.Messages
	if parity == 0 {
		messages, _ = splitHoldoutMessages(corpus.Messages)
	} else {
		_, messages = splitHoldoutMessages(corpus.Messages)
	}
	label := "SEALED"
	if parity == 0 {
		label = "DEV"
	}
	for _, msg := range messages {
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
			if parity == 0 {
				t.Logf("DEV event %s predicted %s want %s: %s", msg.ID, draft.EventType, msg.WantEvent, msg.Content)
			}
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
			if parity == 0 {
				t.Logf("DEV association %s predicted %s want %s uncertain=%t: %s", msg.ID, predicted, truth, msg.Uncertain, msg.Content)
			}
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

	eventAccuracy := float64(correctEvents) / float64(len(messages))
	t.Logf("HOLDOUT %s event accuracy %.1f%% (%d/%d)", label, eventAccuracy*100, correctEvents, len(messages))
	for _, class := range holdoutEventClasses {
		s := events[class]
		p, r := s.precision(), s.recall()
		t.Logf("HOLDOUT %s event %-13s precision %.3f recall %.3f (tp=%d fp=%d fn=%d)", label, class, p, r, s.TP, s.FP, s.FN)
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
	t.Logf("HOLDOUT %s association accuracy %.1f%% (%d/%d)", label, associationAccuracy*100, associationTP, associationTotalCorrect)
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
		t.Logf("HOLDOUT %s wrong-high group %s: %d", label, group, wrongHighByGroup[group])
	}
	t.Logf("HOLDOUT %s wrong high confidence: wrong app %d, uncertain auto-associated %d, high with multiple matches %d, total %d",
		label,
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
	t.Logf("HOLDOUT %s deadline accuracy %.1f%% (%d/%d measured)", label, dateAccuracy*100, correctDates, measuredDates)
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
