package resume

import "testing"

// TestValidateBatchGroundingRejectsInflatedClaims pins the grounding rules for
// paraphrase, number, date, employer, title and number-binding inflation.
func TestValidateBatchGroundingRejectsInflatedClaims(t *testing.T) {
	const original = "Managed 5 engineers and 10 services at Acme"
	master := Sections{Experience: []Entry{{Title: "Engineer", Subtitle: "Acme", Dates: "2019-2021", Details: []string{original}}}}
	base := Suggestion{
		Type: SuggestRewriteBullet, Section: "experience", Original: original,
		EvidenceRefs:    []string{"experience[0].details[0]"},
		MatchedKeywords: []string{"engineers"}, Confidence: "medium", Reason: "Matches the role.",
	}
	rejected := map[string]string{
		"paraphrased verb":            "Led 5 engineers and 10 services at Acme",
		"inflated team size":          "Managed 50 engineers and 10 services at Acme",
		"number moved to other noun":  "Managed 10 engineers and 5 services at Acme",
		"invented duration":           "Managed 5 engineers and 10 services at Acme for 2 years",
		"date inflation":              "Managed 5 engineers and 10 services at Acme from 2018",
		"employer inflation":          "Managed 5 engineers and 10 services at Globex",
		"title inflation":             "Senior Engineer managed 5 engineers and 10 services at Acme",
		"negated claim":               "Did not manage 5 engineers and 10 services at Acme",
		"number without any neighbor": "Managed 5 engineers and 10 services at Acme 2020 7",
	}
	for name, proposed := range rejected {
		t.Run(name, func(t *testing.T) {
			suggestion := base
			suggestion.Proposed = proposed
			if err := ValidateBatch(SuggestionBatch{Suggestions: []Suggestion{suggestion}}, master, nil, "Engineers wanted"); err == nil {
				t.Fatalf("accepted inflated claim %q", proposed)
			}
		})
	}

	accepted := map[string]string{
		"verbatim":           original,
		"reordered grounded": "Managed 10 services and 5 engineers at Acme",
	}
	for name, proposed := range accepted {
		t.Run(name, func(t *testing.T) {
			suggestion := base
			suggestion.Proposed = proposed
			if err := ValidateBatch(SuggestionBatch{Suggestions: []Suggestion{suggestion}}, master, nil, "Engineers wanted"); err != nil {
				t.Fatalf("rejected grounded claim %q: %v", proposed, err)
			}
		})
	}
}

// TestValidateBatchRejectsCrossRecordSplices pins that a claim may not combine
// facts from different source records (roles, sections, or evidence items),
// even when every word appears somewhere in the pooled references.
func TestValidateBatchRejectsCrossRecordSplices(t *testing.T) {
	master := Sections{
		Summary: "Engineer who builds services",
		Experience: []Entry{
			{Title: "Engineer", Subtitle: "Acme", Dates: "2019-2021", Details: []string{"Built Go services for 10 users", "Led migration to Python"}},
			{Title: "Senior Engineer", Subtitle: "Globex", Dates: "2022-2024", Details: []string{"Built Java services for 20 users", "Mentored 5 engineers"}},
		},
		Skills: []string{"Go", "Kubernetes"},
	}
	evidence := map[string]EvidenceItem{
		"acme-evidence":   {ID: "acme-evidence", Title: "Acme service", Description: "Built Go services for 10 users", Dates: "2020", Skills: []string{"Go"}},
		"globex-evidence": {ID: "globex-evidence", Title: "Globex service", Description: "Built Java services for 20 users", Dates: "2023", Skills: []string{"Java"}},
	}
	const job = "services users engineers Go Java Kubernetes"
	const acmeBullet = "Built Go services for 10 users"

	tests := []struct {
		name       string
		suggestion Suggestion
		ok         bool
	}{
		{
			name: "employer and metric from another role",
			suggestion: Suggestion{
				Type: SuggestRewriteBullet, Section: "experience", Original: acmeBullet,
				Proposed:        "Built Go services for 20 users at Globex",
				EvidenceRefs:    []string{"experience[0].details[0]", "experience[1].details[0]", "experience[1].subtitle"},
				MatchedKeywords: []string{"services"}, Confidence: "medium", Reason: "Matches the role.",
			},
		},
		{
			name: "title from another role",
			suggestion: Suggestion{
				Type: SuggestRewriteBullet, Section: "experience", Original: acmeBullet,
				Proposed:        "Senior Engineer built Go services for 10 users",
				EvidenceRefs:    []string{"experience[0].details[0]", "experience[1].title"},
				MatchedKeywords: []string{"services"}, Confidence: "medium", Reason: "Matches the role.",
			},
		},
		{
			name: "skill from another section tied to a role",
			suggestion: Suggestion{
				Type: SuggestRewriteBullet, Section: "experience", Original: acmeBullet,
				Proposed:        "Built Go services for 10 users with Kubernetes",
				EvidenceRefs:    []string{"experience[0].details[0]", "skills[1]"},
				MatchedKeywords: []string{"services"}, Confidence: "medium", Reason: "Matches the role.",
			},
		},
		{
			name: "metric from another evidence record",
			suggestion: Suggestion{
				Type: SuggestAddBullet, Section: "experience", Original: "",
				Proposed:        "Built Go services for 20 users",
				EvidenceRefs:    []string{"acme-evidence", "globex-evidence"},
				MatchedKeywords: []string{"services"}, Confidence: "medium", Reason: "Matches the role.",
			},
		},
		{
			name: "single master detail",
			suggestion: Suggestion{
				Type: SuggestRewriteBullet, Section: "experience", Original: acmeBullet,
				Proposed:        acmeBullet,
				EvidenceRefs:    []string{"experience[0].details[0]"},
				MatchedKeywords: []string{"services"}, Confidence: "medium", Reason: "Matches the role.",
			},
			ok: true,
		},
		{
			name: "single role header and detail",
			suggestion: Suggestion{
				Type: SuggestRewriteBullet, Section: "experience", Original: acmeBullet,
				Proposed:        "Engineer at Acme built Go services for 10 users",
				EvidenceRefs:    []string{"experience[0].title", "experience[0].subtitle", "experience[0].details[0]"},
				MatchedKeywords: []string{"services"}, Confidence: "medium", Reason: "Matches the role.",
			},
			ok: true,
		},
		{
			name: "single evidence record",
			suggestion: Suggestion{
				Type: SuggestAddBullet, Section: "experience", Original: "",
				Proposed:        acmeBullet,
				EvidenceRefs:    []string{"acme-evidence"},
				MatchedKeywords: []string{"services"}, Confidence: "medium", Reason: "Matches the role.",
			},
			ok: true,
		},
		{
			name: "single skill record",
			suggestion: Suggestion{
				Type: SuggestAddSkill, Section: "skills", Original: "",
				Proposed:        "Kubernetes",
				EvidenceRefs:    []string{"skills[1]"},
				MatchedKeywords: []string{"Kubernetes"}, Confidence: "low", Reason: "Matches the role.",
			},
			ok: true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := ValidateBatch(SuggestionBatch{Suggestions: []Suggestion{tt.suggestion}}, master, evidence, job)
			if (err == nil) != tt.ok {
				t.Fatalf("accepted = %v, want %v (error: %v)", err == nil, tt.ok, err)
			}
		})
	}
}
