package resume

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"
)

func TestPostgresTailoringEstimateConsentBudgetAndGeneration(t *testing.T) {
	store, db, owner, other := openResumeStore(t)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	var applicationID string
	if err := db.QueryRowContext(ctx, `INSERT INTO public.applications (user_id, company, role, status) VALUES ($1,'Tailoring test','Engineer','saved') RETURNING id::text`, owner).Scan(&applicationID); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		cleanupCtx, cleanupCancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cleanupCancel()
		for _, id := range []string{owner, other} {
			for _, table := range []string{"resume_tailored_versions", "resume_suggestion_decisions", "resume_suggestions", "resume_tailor_requests", "resume_ai_calls", "resume_ai_budgets", "resume_provider_consents"} {
				if _, err := db.ExecContext(cleanupCtx, fmt.Sprintf(`DELETE FROM public.%s WHERE user_id=$1`, table), id); err != nil {
					t.Errorf("cleanup %s: %v", table, err)
				}
			}
			if _, err := db.ExecContext(cleanupCtx, `DELETE FROM public.applications WHERE user_id=$1`, id); err != nil {
				t.Errorf("cleanup application: %v", err)
			}
		}
	})
	master, err := store.SaveMaster(ctx, owner, Sections{Summary: "Engineer", Experience: []Entry{{Title: "Engineer", Details: []string{"Built Go services"}}}}, "", true)
	if err != nil {
		t.Fatal(err)
	}
	evidence, err := store.CreateEvidence(ctx, owner, EvidenceInput{Type: EvidenceTypeProject, Title: "Project", Description: "Built Go services for 10 users", Skills: []string{"Go"}})
	if err != nil {
		t.Fatal(err)
	}
	snapshot, err := store.CreateJobSnapshot(ctx, owner, applicationID, "Go engineer services", true)
	if err != nil {
		t.Fatal(err)
	}
	inputs, err := store.TailoringInputs(ctx, owner, applicationID, snapshot.ID)
	if err != nil || inputs.Master.UpdatedAt != master.UpdatedAt || len(inputs.Evidence) != 1 || inputs.Evidence[0].ID != evidence.ID {
		t.Fatalf("owner inputs = %+v, err=%v", inputs, err)
	}
	if _, err := store.TailoringInputs(ctx, other, applicationID, snapshot.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("other owner loaded tailoring inputs: %v", err)
	}
	provider := MockProvider{}
	makeEstimate := func() TailoringEstimate {
		t.Helper()
		inputs, err := store.TailoringInputs(ctx, owner, applicationID, snapshot.ID)
		if err != nil {
			t.Fatal(err)
		}
		req, estimate, err := NewTailoringEstimate(provider, inputs, applicationID)
		if err != nil {
			t.Fatal(err)
		}
		_ = req
		created, err := store.CreateTailoringEstimate(ctx, owner, estimate)
		if err != nil {
			t.Fatal(err)
		}
		return created
	}
	month := CurrentBudgetMonth(time.Now())
	if _, err := store.SetAIBudget(ctx, owner, month, 100000); err != nil {
		t.Fatal(err)
	}
	estimate := makeEstimate()
	if _, err := store.BeginTailoringGeneration(ctx, owner, estimate.ID, true); !errors.Is(err, ErrConsentRequired) {
		t.Fatalf("generation without recorded consent = %v", err)
	}
	if _, err := store.SetProviderConsent(ctx, owner, provider.ID(), OpTailorResume, true); err != nil {
		t.Fatal(err)
	}
	generation, err := store.BeginTailoringGeneration(ctx, owner, estimate.ID, true)
	if err != nil {
		t.Fatal(err)
	}
	response, err := provider.Generate(ctx, generation.Prompt)
	if err != nil {
		t.Fatal(err)
	}
	batch, err := DecodeSuggestionBatch(response.Raw, generation.Master, generation.Evidence, generation.Job)
	if err != nil || len(batch.Suggestions) == 0 {
		t.Fatalf("mock batch = %+v, err=%v", batch, err)
	}
	request, err := store.FinishTailoringGeneration(ctx, owner, generation, response, batch, "succeeded")
	if err != nil || len(request.Suggestions) == 0 {
		t.Fatalf("saved request = %+v, err=%v", request, err)
	}

	decisionIDs := []string{request.Suggestions[0].ID}
	payload, err := json.Marshal(request.Suggestions[0].Suggestion)
	if err != nil {
		t.Fatal(err)
	}
	for position := 1; position < 3; position++ {
		var id string
		if err := db.QueryRowContext(ctx, `INSERT INTO public.resume_suggestions (user_id, request_id, position, payload) VALUES ($1,$2,$3,$4::jsonb) RETURNING id::text`, owner, request.ID, position, string(payload)).Scan(&id); err != nil {
			t.Fatal(err)
		}
		decisionIDs = append(decisionIDs, id)
	}
	if _, err := store.SetSuggestionDecision(ctx, owner, decisionIDs[0], "accepted", "", false); !errors.Is(err, ErrConfirmRequired) {
		t.Fatalf("decision without explicit confirmation = %v", err)
	}
	accepted, err := store.SetSuggestionDecision(ctx, owner, decisionIDs[0], "accepted", "", true)
	if err != nil || accepted.CreatedAt == "" || accepted.Decision == nil || accepted.Decision.Decision != "accepted" || accepted.Decision.CreatedAt == "" {
		t.Fatalf("accept suggestion = %+v, err=%v", accepted, err)
	}
	if _, err := store.SetSuggestionDecision(ctx, owner, decisionIDs[0], "accepted", "", true); !errors.Is(err, ErrConflict) {
		t.Fatalf("second decision for suggestion = %v", err)
	}
	if _, err := store.SetSuggestionDecision(ctx, other, decisionIDs[1], "rejected", "", true); !errors.Is(err, ErrNotFound) {
		t.Fatalf("other owner decided suggestion = %v", err)
	}
	if _, err := store.SetSuggestionDecision(ctx, owner, decisionIDs[1], "rejected", "", true); err != nil {
		t.Fatalf("reject suggestion: %v", err)
	}
	edited, err := store.SetSuggestionDecision(ctx, owner, decisionIDs[2], "edited", "Go services", true)
	if err != nil || edited.Decision == nil || edited.Decision.EditedProposed != "Go services" {
		t.Fatalf("edit suggestion = %+v, err=%v", edited, err)
	}
	if _, err := store.CreateTailoredVersion(ctx, owner, request.ID, false); !errors.Is(err, ErrConfirmRequired) {
		t.Fatalf("version without explicit confirmation = %v", err)
	}
	version, err := store.CreateTailoredVersion(ctx, owner, request.ID, true)
	if err != nil || !containsString(version.Sections.Skills, "Go") || !containsString(version.Sections.Skills, "Go services") {
		t.Fatalf("tailored version = %+v, err=%v", version, err)
	}
	masterAfter, err := store.Master(ctx, owner)
	if err != nil || masterAfter.UpdatedAt != master.UpdatedAt || masterAfter.Sections.Summary != master.Sections.Summary || len(masterAfter.Sections.Skills) != 0 {
		t.Fatalf("tailoring changed master: before=%+v after=%+v err=%v", master, masterAfter, err)
	}
	if _, err := store.GetTailoredVersion(ctx, other, version.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("other owner read tailored version = %v", err)
	}
	versions, err := store.ListTailoredVersions(ctx, owner, applicationID)
	if err != nil || len(versions) != 1 || versions[0].ID != version.ID {
		t.Fatalf("tailored versions = %+v, err=%v", versions, err)
	}
	markdown, err := RenderTailoredMarkdown(version.Sections)
	if err != nil || !strings.Contains(markdown, "- Go services") {
		t.Fatalf("tailored markdown = %q, err=%v", markdown, err)
	}
	if _, err := db.ExecContext(ctx, `UPDATE public.resume_tailored_versions SET model='changed' WHERE user_id=$1 AND id=$2`, owner, version.ID); err == nil {
		t.Fatal("tailored version update succeeded")
	}
	if _, err := store.CreateTailoredVersion(ctx, owner, request.ID, true); !errors.Is(err, ErrConflict) {
		t.Fatalf("second version for request = %v", err)
	}
	loaded, err := store.GetTailoringRequest(ctx, owner, request.ID)
	if err != nil || len(loaded.Suggestions) != 3 || loaded.Suggestions[0].Decision == nil || loaded.Suggestions[1].Decision == nil || loaded.Suggestions[2].Decision == nil {
		t.Fatalf("request decisions = %+v, err=%v", loaded, err)
	}
	if _, err := store.BeginTailoringGeneration(ctx, owner, estimate.ID, true); !errors.Is(err, ErrEstimateUsed) {
		t.Fatalf("estimate replay = %v", err)
	}
	if _, err := store.GetTailoringRequest(ctx, other, request.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("other owner read tailoring request: %v", err)
	}
	budget, err := store.AIBudget(ctx, owner, month)
	if err != nil || budget.SpentUnits != estimate.Units || budget.SpentUnits == 0 {
		t.Fatalf("budget after generation = %+v, err=%v", budget, err)
	}

	stale := makeEstimate()
	staleGeneration, err := store.BeginTailoringGeneration(ctx, owner, stale.ID, true)
	if err != nil {
		t.Fatal(err)
	}
	staleResponse, err := provider.Generate(ctx, staleGeneration.Prompt)
	if err != nil {
		t.Fatal(err)
	}
	staleBatch, err := DecodeSuggestionBatch(staleResponse.Raw, staleGeneration.Master, staleGeneration.Evidence, staleGeneration.Job)
	if err != nil {
		t.Fatal(err)
	}
	staleRequest, err := store.FinishTailoringGeneration(ctx, owner, staleGeneration, staleResponse, staleBatch, "succeeded")
	if err != nil {
		t.Fatal(err)
	}
	staleEstimate := makeEstimate()
	if _, err := store.SaveMaster(ctx, owner, Sections{Summary: "Updated"}, master.UpdatedAt, true); err != nil {
		t.Fatal(err)
	}
	if len(staleRequest.Suggestions) == 0 {
		t.Fatal("stale request has no suggestion to decide")
	}
	if _, err := store.SetSuggestionDecision(ctx, owner, staleRequest.Suggestions[0].ID, "accepted", "", true); !errors.Is(err, ErrConflict) {
		t.Fatalf("stale suggestion decision = %v", err)
	}
	if _, err := store.CreateTailoredVersion(ctx, owner, staleRequest.ID, true); !errors.Is(err, ErrConflict) {
		t.Fatalf("stale tailored version = %v", err)
	}
	if _, err := store.BeginTailoringGeneration(ctx, owner, staleEstimate.ID, true); !errors.Is(err, ErrConflict) {
		t.Fatalf("stale master estimate = %v", err)
	}
	listed, err := store.ListTailoringRequests(ctx, owner, applicationID)
	if err != nil || len(listed) != 2 || listed[0].ID != staleRequest.ID || len(listed[0].Suggestions) != len(staleRequest.Suggestions) || len(listed[1].Suggestions) != 3 {
		t.Fatalf("listed requests = %+v, err=%v", listed, err)
	}

	// A process that dies between Begin and Finish must not keep its units.
	dead := makeEstimate()
	before, err := store.AIBudget(ctx, owner, month)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.SetAIBudget(ctx, owner, month, before.SpentUnits+dead.Units); err != nil {
		t.Fatal(err)
	}
	deadGeneration, err := store.BeginTailoringGeneration(ctx, owner, dead.ID, true)
	if err != nil {
		t.Fatal(err)
	}
	if held, err := store.AIBudget(ctx, owner, month); err != nil || held.SpentUnits != before.SpentUnits+dead.Units {
		t.Fatalf("a running generation must keep its reservation: %+v, err=%v", held, err)
	}
	age := func() {
		t.Helper()
		if _, err := db.ExecContext(ctx, `UPDATE public.resume_ai_calls SET used_at=now()-interval '1 hour' WHERE user_id=$1 AND outcome='pending'`, owner); err != nil {
			t.Fatal(err)
		}
	}
	age()
	next := makeEstimate()
	if _, err := store.BeginTailoringGeneration(ctx, owner, next.ID, true); err != nil {
		t.Fatalf("begin after a dead reservation: %v", err)
	}
	if _, err := store.FinishTailoringGeneration(ctx, owner, deadGeneration, ProviderResponse{}, SuggestionBatch{}, "failed"); !errors.Is(err, ErrConflict) {
		t.Fatalf("finishing an expired reservation = %v", err)
	}
	age()
	if freed, err := store.AIBudget(ctx, owner, month); err != nil || freed.SpentUnits != before.SpentUnits {
		t.Fatalf("budget read must expire the reservation: %+v, err=%v", freed, err)
	}

	// A database failure while reading consent is not "consent required".
	unconsented := makeEstimate()
	if _, err := db.ExecContext(ctx, `ALTER TABLE public.resume_provider_consents RENAME COLUMN enabled TO enabled_off`); err != nil {
		t.Fatal(err)
	}
	_, beginErr := store.BeginTailoringGeneration(ctx, owner, unconsented.ID, true)
	if _, err := db.ExecContext(ctx, `ALTER TABLE public.resume_provider_consents RENAME COLUMN enabled_off TO enabled`); err != nil {
		t.Fatal(err)
	}
	if beginErr == nil || errors.Is(beginErr, ErrConsentRequired) {
		t.Fatalf("database failure = %v", beginErr)
	}

	if _, err := store.SetAIBudget(ctx, owner, month, 0); err != nil {
		t.Fatal(err)
	}
	blocked := makeEstimate()
	if _, err := store.BeginTailoringGeneration(ctx, owner, blocked.ID, true); !errors.Is(err, ErrBudgetExceeded) {
		t.Fatalf("over-budget generation = %v", err)
	}
}
