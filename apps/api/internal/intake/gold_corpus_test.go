package intake

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// Gold corpus for the Phase 2 acceptance checks. Labels describe what is truly
// correct for each message, not what the current classifier happens to output.
// The corpus is synthetic: only example.com domains and invented people/roles.
type goldCandidate struct {
	ID               string `json:"id"`
	Company          string `json:"company"`
	Role             string `json:"role"`
	URL              string `json:"url"`
	JobID            string `json:"job_id"`
	ApplicationEmail string `json:"application_email"`
	AppliedOn        string `json:"applied_on"`
}

type goldMessage struct {
	ID         string `json:"id"`
	Content    string `json:"content"`
	SourceType string `json:"source_type"`
	WantEvent  string `json:"want_event"`
	WantApp    string `json:"want_app"`
	Uncertain  bool   `json:"uncertain"`
}

type goldCorpus struct {
	Candidates []goldCandidate `json:"candidates"`
	Messages   []goldMessage   `json:"messages"`
}

func loadGoldCorpus(t *testing.T) goldCorpus {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("testdata", "gold_messages.json"))
	if err != nil {
		t.Fatalf("read gold corpus: %v", err)
	}
	var corpus goldCorpus
	if err := json.Unmarshal(data, &corpus); err != nil {
		t.Fatalf("decode gold corpus: %v", err)
	}
	if len(corpus.Messages) != 200 {
		t.Fatalf("gold corpus has %d messages, want 200", len(corpus.Messages))
	}
	if len(corpus.Candidates) == 0 {
		t.Fatal("gold corpus has no candidates")
	}
	return corpus
}

// TestGoldCorpusMeasurements checks the two Phase 2 matching gates:
//   - event-type accuracy >= 95%, with genuinely uncertain messages left as
//     generic "update" review items rather than a guessed specific type;
//   - zero high-confidence wrong application associations, and every
//     uncertain association left for review instead of auto-association.
func TestGoldCorpusMeasurements(t *testing.T) {
	corpus := loadGoldCorpus(t)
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

	// Far from the January applied dates so no message earns a weak temporal
	// signal just because of when the test happens to run.
	now := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)

	correctEvents, highConfidenceCorrect, uncertainToReview, highConfidenceWrong := 0, 0, 0, 0
	for _, msg := range corpus.Messages {
		evidence, err := Parse(Input{Content: msg.Content, SourceType: msg.SourceType}, now)
		if err != nil {
			t.Errorf("%s: Parse: %v", msg.ID, err)
			continue
		}
		draft := BuildDraft(evidence, candidates)

		if draft.EventType == msg.WantEvent {
			correctEvents++
		} else {
			t.Errorf("%s: event type = %q, want %q (message: %q)", msg.ID, draft.EventType, msg.WantEvent, msg.Content)
		}

		if msg.Uncertain {
			if draft.Confidence == ConfidenceHigh {
				highConfidenceWrong++
				t.Errorf("%s: uncertain message auto-associated with high confidence: %+v", msg.ID, draft.Matches)
			} else {
				uncertainToReview++
			}
			continue
		}

		if draft.Confidence != ConfidenceHigh {
			t.Errorf("%s: certain message not high confidence: %q (%s)", msg.ID, draft.Confidence, draft.Reason)
			continue
		}
		if len(draft.Matches) != 1 {
			t.Errorf("%s: high confidence with %d matches, want 1", msg.ID, len(draft.Matches))
			continue
		}
		if draft.Matches[0].ApplicationID != msg.WantApp {
			highConfidenceWrong++
			t.Errorf("%s: high-confidence association = %q, want %q", msg.ID, draft.Matches[0].ApplicationID, msg.WantApp)
			continue
		}
		highConfidenceCorrect++
	}

	accuracy := float64(correctEvents) / float64(len(corpus.Messages))
	t.Logf("event accuracy %.1f%% (%d/%d); high-confidence correct %d; uncertain to review %d; wrong high-confidence %d",
		accuracy*100, correctEvents, len(corpus.Messages), highConfidenceCorrect, uncertainToReview, highConfidenceWrong)
	if accuracy < 0.95 {
		t.Errorf("event type accuracy %.1f%% is below the 95%% gate", accuracy*100)
	}
	if highConfidenceWrong != 0 {
		t.Errorf("%d high-confidence wrong application associations, want 0", highConfidenceWrong)
	}
}
