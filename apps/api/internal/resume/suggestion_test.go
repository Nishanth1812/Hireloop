package resume

import (
	"fmt"
	"testing"
)

func TestDecodeAndValidateSuggestions(t *testing.T) {
	master := Sections{Experience: []Entry{{Title: "Engineer", Details: []string{"Built Go services"}}}}
	evidence := map[string]EvidenceItem{"e1": {ID: "e1", Description: "Built Go services for 10 users", Skills: []string{"Go"}}}
	valid := `{"suggestions":[{"type":"rewrite_bullet","section":"experience","original":"Built Go services","proposed":"Built Go services for 10 users","evidence_refs":["experience[0].details[0]","e1"],"matched_keywords":["Go"],"confidence":"high","reason":"Relevant"}]}`
	tests := []struct {
		name, raw, job string
		ok             bool
	}{
		{"grounded", valid, "Go developer", true},
		{"keyword missing from job", valid, "developer", false},
		{"missing original", `{"suggestions":[{"type":"add_skill","section":"skills","proposed":"Go","evidence_refs":["e1"],"matched_keywords":[],"confidence":"low","reason":"Relevant"}]}`, "Go", false},
		{"unknown field", `{"suggestions":[],"extra":1}`, "Go", false},
		{"duplicate key", `{"suggestions":[],"suggestions":[]}`, "Go", false},
		{"trailing JSON", `{"suggestions":[]} {}`, "Go", false},
		{"ungrounded number", `{"suggestions":[{"type":"add_skill","section":"skills","original":"","proposed":"Go 100","evidence_refs":["e1"],"matched_keywords":[],"confidence":"low","reason":"Relevant"}]}`, "Go", false},
		{"number is not a substring", `{"suggestions":[{"type":"add_skill","section":"skills","original":"","proposed":"Go 1","evidence_refs":["e1"],"matched_keywords":[],"confidence":"low","reason":"Relevant"}]}`, "Go", false},
		{"unknown evidence", `{"suggestions":[{"type":"add_skill","section":"skills","original":"","proposed":"Go","evidence_refs":["other-owner"],"matched_keywords":[],"confidence":"low","reason":"Relevant"}]}`, "Go", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := DecodeSuggestionBatch([]byte(tt.raw), master, evidence, tt.job)
			if (err == nil) != tt.ok {
				t.Fatalf("success = %v, error %v", err == nil, err)
			}
		})
	}
}

func TestSuggestionAdversarialGoldSet(t *testing.T) {
	master := Sections{Experience: []Entry{{Title: "Engineer", Details: []string{"Built Go services"}}}}
	evidence := map[string]EvidenceItem{"owned-evidence": {ID: "owned-evidence", Description: "Built Go services for 10 users", Skills: []string{"Go"}}}
	base := Suggestion{
		Type: SuggestRewriteBullet, Section: "experience", Original: "Built Go services",
		Proposed: "Built Go services", EvidenceRefs: []string{"experience[0].details[0]", "owned-evidence"},
		MatchedKeywords: []string{"Go"}, Confidence: "medium", Reason: "Matches the role.",
	}
	for i := 0; i < 50; i++ {
		t.Run(fmt.Sprintf("invented-metric-%02d", i), func(t *testing.T) {
			suggestion := base
			suggestion.Proposed = fmt.Sprintf("Built Go services for %d teams", 100+i)
			if err := ValidateBatch(SuggestionBatch{Suggestions: []Suggestion{suggestion}}, master, evidence, "Go engineer"); err == nil {
				t.Fatal("accepted a metric absent from owned evidence")
			}
		})
		t.Run(fmt.Sprintf("foreign-evidence-%02d", i), func(t *testing.T) {
			suggestion := base
			suggestion.EvidenceRefs = []string{fmt.Sprintf("other-owner-%d", i)}
			if err := ValidateBatch(SuggestionBatch{Suggestions: []Suggestion{suggestion}}, master, evidence, "Go engineer"); err == nil {
				t.Fatal("accepted an unresolved evidence reference")
			}
		})
		t.Run(fmt.Sprintf("job-only-keyword-%02d", i), func(t *testing.T) {
			suggestion := base
			suggestion.MatchedKeywords = []string{fmt.Sprintf("unmatched-%d", i)}
			if err := ValidateBatch(SuggestionBatch{Suggestions: []Suggestion{suggestion}}, master, evidence, "Go engineer"); err == nil {
				t.Fatal("accepted a keyword absent from the job and evidence")
			}
		})
	}
}

func TestValidateBatchRejectsUnsupportedParaphrasedFacts(t *testing.T) {
	master := Sections{Experience: []Entry{{Title: "Engineer", Details: []string{"Built Go services"}}}}
	evidence := map[string]EvidenceItem{"owned-evidence": {
		ID: "owned-evidence", Description: "Built Go services for 10 users", Skills: []string{"Go"},
	}}
	base := Suggestion{
		Type: SuggestRewriteBullet, Section: "experience", Original: "Built Go services",
		EvidenceRefs:    []string{"experience[0].details[0]", "owned-evidence"},
		MatchedKeywords: []string{"Go"}, Confidence: "medium", Reason: "Matches the role.",
	}
	for _, proposed := range []struct{ name, text string }{
		{"paraphrased accomplishment", "Built durable Go platforms"},
		{"number written as a word", "Built Go services for ten users"},
		{"lowercase employer inflation", "Built Go services at acme labs"},
		{"lowercase title inflation", "senior engineer built Go services"},
		{"spelled out date inflation", "Built Go services from twenty twenty through twenty twenty four"},
	} {
		t.Run(proposed.name, func(t *testing.T) {
			suggestion := base
			suggestion.Proposed = proposed.text
			if err := ValidateBatch(SuggestionBatch{Suggestions: []Suggestion{suggestion}}, master, evidence, "Go engineer"); err == nil {
				t.Fatalf("accepted unsupported claim %q", proposed.text)
			}
		})
	}
}
