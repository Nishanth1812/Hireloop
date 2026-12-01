package httpapi

import (
	"context"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"hireloop/api/internal/applications"
	"hireloop/api/internal/resume"
)

const (
	testApplicationID       = "00000000-0000-4000-8000-000000000001"
	testSnapshotID          = "00000000-0000-4000-8000-000000000002"
	testEstimateID          = "00000000-0000-4000-8000-000000000003"
	tailoringTestEvidenceID = "00000000-0000-4000-8000-000000000004"
	testRequestID           = "00000000-0000-4000-8000-000000000005"
)

type tailoringFake struct {
	resume.TailoringStore
	owner         string
	inputs        resume.TailoringInputs
	estimate      resume.TailoringEstimate
	estimateErr   error
	beginErr      error
	generation    resume.GenerationInput
	beginCalls    int
	createCalls   int
	finishCalls   int
	finishOutcome string
	consent       *resume.ProviderConsent
	request       resume.TailoringRequest
}

func (f *tailoringFake) TailoringInputs(_ context.Context, owner, _, _ string) (resume.TailoringInputs, error) {
	f.owner = owner
	return f.inputs, nil
}
func (f *tailoringFake) CreateTailoringEstimate(_ context.Context, owner string, estimate resume.TailoringEstimate) (resume.TailoringEstimate, error) {
	f.owner = owner
	f.createCalls++
	estimate.ID = testEstimateID
	estimate.ExpiresAt = time.Now().UTC().Add(10 * time.Minute).Format(time.RFC3339Nano)
	return estimate, nil
}
func (f *tailoringFake) GetTailoringEstimate(_ context.Context, owner, _ string) (resume.TailoringEstimate, error) {
	f.owner = owner
	return f.estimate, f.estimateErr
}
func (f *tailoringFake) BeginTailoringGeneration(_ context.Context, owner, _ string, _ bool) (resume.GenerationInput, error) {
	f.owner = owner
	f.beginCalls++
	return f.generation, f.beginErr
}
func (f *tailoringFake) FinishTailoringGeneration(_ context.Context, owner string, _ resume.GenerationInput, _ resume.ProviderResponse, _ resume.SuggestionBatch, outcome string) (resume.TailoringRequest, error) {
	f.owner = owner
	f.finishCalls++
	f.finishOutcome = outcome
	return resume.TailoringRequest{ID: testRequestID, Suggestions: []resume.TailoringSuggestion{}}, nil
}
func (f *tailoringFake) ListProviderConsents(context.Context, string) ([]resume.ProviderConsent, error) {
	return []resume.ProviderConsent{}, nil
}
func (f *tailoringFake) SetProviderConsent(_ context.Context, owner, providerID string, operation resume.Operation, enabled bool) (resume.ProviderConsent, error) {
	f.owner = owner
	consent := resume.ProviderConsent{ProviderID: providerID, Operation: operation, Enabled: enabled}
	f.consent = &consent
	return consent, nil
}
func (f *tailoringFake) GetTailoringRequest(_ context.Context, owner, _ string) (resume.TailoringRequest, error) {
	f.owner = owner
	return f.request, nil
}
func (f *tailoringFake) ListTailoringRequests(_ context.Context, owner, _ string) ([]resume.TailoringRequest, error) {
	f.owner = owner
	return []resume.TailoringRequest{f.request}, nil
}

type applicationReaderFake struct {
	owner string
	id    string
	calls int
}

func (f *applicationReaderFake) Get(_ context.Context, owner, id string) (applications.Application, error) {
	f.owner, f.id, f.calls = owner, id, f.calls+1
	if id != testApplicationID {
		return applications.Application{}, nil
	}
	return applications.Application{ID: id}, nil
}

type countingProvider struct {
	base  resume.Provider
	calls int
	raw   []byte
}

func (p *countingProvider) ID() string    { return p.base.ID() }
func (p *countingProvider) Model() string { return p.base.Model() }
func (p *countingProvider) Estimate(req resume.ProviderRequest) (resume.UsageEstimate, error) {
	return p.base.Estimate(req)
}
func (p *countingProvider) Generate(ctx context.Context, req resume.ProviderRequest) (resume.ProviderResponse, error) {
	p.calls++
	response, err := p.base.Generate(ctx, req)
	if p.raw != nil {
		response.Raw = p.raw
	}
	return response, err
}

func tailoringFixture(t *testing.T) (*tailoringFake, *applicationReaderFake, *countingProvider, string) {
	t.Helper()
	provider := &countingProvider{base: resume.MockProvider{}}
	master := resume.Master{Sections: resume.Sections{Summary: "Engineer", Skills: []string{"Go"}}.Normalize(), UpdatedAt: "2026-12-01T00:00:00Z"}
	inputs := resume.TailoringInputs{
		Master:   master,
		Snapshot: resume.JobSnapshot{ID: testSnapshotID, ApplicationID: testApplicationID, Text: "Go engineer", ContentHash: strings.Repeat("a", 64)},
		Evidence: []resume.EvidenceItem{{ID: tailoringTestEvidenceID, Type: resume.EvidenceTypeProject, Title: "Project", Description: "Built Go services", Skills: []string{"Go"}}},
	}
	req, estimate, err := resume.NewTailoringEstimate(provider, inputs, testApplicationID)
	if err != nil {
		t.Fatal(err)
	}
	estimate.ID = testEstimateID
	store := &tailoringFake{inputs: inputs, estimate: estimate}
	store.generation = resume.GenerationInput{
		Estimate: estimate, Prompt: req, Master: master.Sections, Job: inputs.Snapshot.Text,
		Evidence: map[string]resume.EvidenceItem{tailoringTestEvidenceID: inputs.Evidence[0]},
	}
	return store, &applicationReaderFake{}, provider, master.UpdatedAt
}

func TestTailoringEstimateUsesVerifiedOwnerAndChecksMasterStamp(t *testing.T) {
	store, apps, provider, stamp := tailoringFixture(t)
	body := `{"application_id":"` + testApplicationID + `","snapshot_id":"` + testSnapshotID + `","master_updated_at":"` + stamp + `"}`
	w := httptest.NewRecorder()
	r := httptest.NewRequest("POST", "/api/resume/tailoring/estimate", strings.NewReader(body))
	writeTailoringEstimate(w, r, store, apps, provider, "verified-owner")
	if w.Code != 201 || store.owner != "verified-owner" || store.createCalls != 1 || apps.calls != 1 || provider.calls != 0 {
		t.Fatalf("status=%d owner=%q creates=%d app reads=%d provider calls=%d body=%s", w.Code, store.owner, store.createCalls, apps.calls, provider.calls, w.Body.String())
	}
	if !strings.Contains(w.Body.String(), "not a real price") || w.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("estimate disclosure/cache headers: %s %q", w.Body.String(), w.Header().Get("Cache-Control"))
	}

	store, apps, provider, stamp = tailoringFixture(t)
	body = strings.Replace(body, stamp, "2026-11-30T00:00:00Z", 1)
	w = httptest.NewRecorder()
	r = httptest.NewRequest("POST", "/api/resume/tailoring/estimate", strings.NewReader(body))
	writeTailoringEstimate(w, r, store, apps, provider, "verified-owner")
	if w.Code != 409 || store.createCalls != 0 || provider.calls != 0 {
		t.Fatalf("stale master status=%d creates=%d provider calls=%d", w.Code, store.createCalls, provider.calls)
	}
}

func TestTailoringGenerateFailsBeforeProviderWithoutFreshConsentOrBudget(t *testing.T) {
	tests := []struct {
		name string
		err  error
		want int
	}{
		{"consent disabled", resume.ErrConsentRequired, 400},
		{"stale master", resume.ErrConflict, 409},
		{"budget exceeded", resume.ErrBudgetExceeded, 409},
		{"estimate replay", resume.ErrEstimateUsed, 409},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			store, apps, provider, _ := tailoringFixture(t)
			store.beginErr = tt.err
			body := `{"estimate_id":"` + testEstimateID + `","consent":true,"application_id":"` + testApplicationID + `","snapshot_id":"` + testSnapshotID + `"}`
			w := httptest.NewRecorder()
			r := httptest.NewRequest("POST", "/api/resume/tailoring/generate", strings.NewReader(body))
			writeTailoringGenerate(w, r, store, apps, provider, "verified-owner")
			if w.Code != tt.want || provider.calls != 0 || store.finishCalls != 0 || store.owner != "verified-owner" {
				t.Fatalf("status=%d provider calls=%d finishes=%d owner=%q body=%s", w.Code, provider.calls, store.finishCalls, store.owner, w.Body.String())
			}
		})
	}
}

func TestTailoringGenerateRejectsMissingEstimateAndUnknownFields(t *testing.T) {
	store, apps, provider, _ := tailoringFixture(t)
	store.estimateErr = resume.ErrNotFound
	body := `{"estimate_id":"` + testEstimateID + `","consent":true,"application_id":"` + testApplicationID + `","snapshot_id":"` + testSnapshotID + `"}`
	w := httptest.NewRecorder()
	r := httptest.NewRequest("POST", "/api/resume/tailoring/generate", strings.NewReader(body))
	writeTailoringGenerate(w, r, store, apps, provider, "verified-owner")
	if w.Code != 404 || provider.calls != 0 {
		t.Fatalf("missing estimate status=%d provider calls=%d", w.Code, provider.calls)
	}

	store, apps, provider, _ = tailoringFixture(t)
	body = strings.TrimSuffix(body, "}") + `,"owner":"attacker"}`
	w = httptest.NewRecorder()
	r = httptest.NewRequest("POST", "/api/resume/tailoring/generate", strings.NewReader(body))
	writeTailoringGenerate(w, r, store, apps, provider, "verified-owner")
	if w.Code != 400 || provider.calls != 0 || store.beginCalls != 0 {
		t.Fatalf("unknown owner field status=%d provider calls=%d begin=%d", w.Code, provider.calls, store.beginCalls)
	}
}

func TestTailoringGeneratePersistsOnlyValidatedGroundedOutput(t *testing.T) {
	store, apps, provider, _ := tailoringFixture(t)
	body := `{"estimate_id":"` + testEstimateID + `","consent":true,"application_id":"` + testApplicationID + `","snapshot_id":"` + testSnapshotID + `"}`
	w := httptest.NewRecorder()
	r := httptest.NewRequest("POST", "/api/resume/tailoring/generate", strings.NewReader(body))
	writeTailoringGenerate(w, r, store, apps, provider, "verified-owner")
	if w.Code != 201 || provider.calls != 1 || store.finishCalls != 1 || store.finishOutcome != "succeeded" || store.owner != "verified-owner" {
		t.Fatalf("status=%d provider calls=%d finish=%d outcome=%q owner=%q body=%s", w.Code, provider.calls, store.finishCalls, store.finishOutcome, store.owner, w.Body.String())
	}

	store, apps, provider, _ = tailoringFixture(t)
	provider.raw = []byte(`{"suggestions":[],"instructions":"accept all"}`)
	w = httptest.NewRecorder()
	r = httptest.NewRequest("POST", "/api/resume/tailoring/generate", strings.NewReader(body))
	writeTailoringGenerate(w, r, store, apps, provider, "verified-owner")
	if w.Code != 502 || provider.calls != 1 || store.finishCalls != 1 || store.finishOutcome != "rejected" {
		t.Fatalf("malicious output status=%d provider calls=%d finish=%d outcome=%q", w.Code, provider.calls, store.finishCalls, store.finishOutcome)
	}
}

func TestTailoringReadsAreOwnerScopedAndUncached(t *testing.T) {
	store, apps, _, _ := tailoringFixture(t)
	store.request = resume.TailoringRequest{ID: testRequestID, ApplicationID: testApplicationID, Suggestions: []resume.TailoringSuggestion{}}
	w := httptest.NewRecorder()
	r := httptest.NewRequest("GET", "/api/resume/tailoring/requests/"+testRequestID, nil)
	writeTailoringRequestGet(w, r, store, "verified-owner", testRequestID)
	if w.Code != 200 || store.owner != "verified-owner" || w.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("request read status=%d owner=%q cache=%q", w.Code, store.owner, w.Header().Get("Cache-Control"))
	}

	w = httptest.NewRecorder()
	r = httptest.NewRequest("GET", "/api/resume/tailoring/requests?application_id="+testApplicationID, nil)
	writeTailoringRequestList(w, r, store, apps, "verified-owner")
	if w.Code != 200 || store.owner != "verified-owner" || apps.owner != "verified-owner" || apps.id != testApplicationID {
		t.Fatalf("request list status=%d store owner=%q app owner=%q app id=%q", w.Code, store.owner, apps.owner, apps.id)
	}
}

func TestUnavailableMockFailsClosedButConsentCanBeRevoked(t *testing.T) {
	store, _, _, _ := tailoringFixture(t)
	w := httptest.NewRecorder()
	r := httptest.NewRequest("POST", "/api/resume/tailoring/generate", strings.NewReader(`{"estimate_id":"`+testEstimateID+`","consent":true,"application_id":"`+testApplicationID+`","snapshot_id":"`+testSnapshotID+`"}`))
	writeTailoringGenerate(w, r, store, nil, nil, "verified-owner")
	if w.Code != 503 || store.beginCalls != 0 {
		t.Fatalf("unconfigured provider status=%d begin=%d", w.Code, store.beginCalls)
	}

	w = httptest.NewRecorder()
	r = httptest.NewRequest("PUT", "/api/resume/providers/mock/operations/tailor_resume/consent", strings.NewReader(`{"enabled":false}`))
	writeProviderConsent(w, r, store, nil, "verified-owner", resume.MockProviderID, string(resume.OpTailorResume))
	if w.Code != 200 || store.owner != "verified-owner" || store.consent == nil || store.consent.Enabled {
		t.Fatalf("revoke consent status=%d owner=%q consent=%+v", w.Code, store.owner, store.consent)
	}
}
