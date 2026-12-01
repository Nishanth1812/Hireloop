package resume

import (
	"context"
	"errors"
	"fmt"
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
			for _, table := range []string{"resume_suggestions", "resume_tailor_requests", "resume_ai_calls", "resume_ai_budgets", "resume_provider_consents"} {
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
	snapshot, err := store.CreateJobSnapshot(ctx, owner, applicationID, "Go engineer", true)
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
	if _, err := store.SaveMaster(ctx, owner, Sections{Summary: "Updated"}, master.UpdatedAt, true); err != nil {
		t.Fatal(err)
	}
	if _, err := store.BeginTailoringGeneration(ctx, owner, stale.ID, true); !errors.Is(err, ErrConflict) {
		t.Fatalf("stale master estimate = %v", err)
	}
	if _, err := store.SetAIBudget(ctx, owner, month, 0); err != nil {
		t.Fatal(err)
	}
	blocked := makeEstimate()
	if _, err := store.BeginTailoringGeneration(ctx, owner, blocked.ID, true); !errors.Is(err, ErrBudgetExceeded) {
		t.Fatalf("over-budget generation = %v", err)
	}
}
