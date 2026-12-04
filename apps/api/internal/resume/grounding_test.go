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
