package resume

import "testing"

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
