package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"hireloop/api/internal/resume"
	"log"
	"net/http"
	"strings"
	"time"

	"hireloop/api/internal/applications"
)

type snapshotStore interface {
	CreateJobSnapshot(context.Context, string, string, string, bool) (resume.JobSnapshot, error)
	CreateFetchedJobSnapshot(context.Context, string, string, string, string, bool) (resume.JobSnapshot, error)
	GetJobSnapshot(context.Context, string, string) (resume.JobSnapshot, error)
}

type jobDescriptionFetcher interface {
	FetchForOwner(context.Context, string, string) (string, error)
	Enabled() bool
}

func writeJobSnapshotCreate(w http.ResponseWriter, r *http.Request, store snapshotStore, apps applicationReader, fetcher jobDescriptionFetcher, owner string) {
	if store == nil {
		resumeFailure(w, resume.ErrStoreUnavailable)
		return
	}
	var in struct {
		ApplicationID string `json:"application_id"`
		Source        string `json:"source"`
		Text          string `json:"text"`
		Confirm       bool   `json:"confirm"`
	}
	if !decodeResumeRequest(w, r, &in) {
		return
	}
	if !in.Confirm {
		resumeFailure(w, resume.ErrConfirmRequired)
		return
	}
	var s resume.JobSnapshot
	var err error
	switch in.Source {
	case "paste":
		s, err = store.CreateJobSnapshot(r.Context(), owner, in.ApplicationID, in.Text, in.Confirm)
	case "application_url":
		if in.Text != "" {
			resumeFailure(w, resume.ErrInvalid)
			return
		}
		if fetcher == nil || !fetcher.Enabled() {
			resumeFailure(w, resume.ErrJobFetchDisabled)
			return
		}
		if apps == nil {
			resumeFailure(w, resume.ErrStoreUnavailable)
			return
		}
		if !applications.ValidID(in.ApplicationID) {
			resumeFailure(w, resume.ErrInvalid)
			return
		}
		application, readErr := apps.Get(r.Context(), owner, in.ApplicationID)
		if readErr != nil {
			resumeFailure(w, readErr)
			return
		}
		if application.ID == "" {
			resumeFailure(w, resume.ErrNotFound)
			return
		}
		if strings.TrimSpace(application.URL) == "" {
			resumeFailure(w, resume.ErrInvalid)
			return
		}
		text, fetchErr := fetcher.FetchForOwner(r.Context(), owner, application.URL)
		if fetchErr != nil {
			if errors.Is(fetchErr, resume.ErrJobFetchRejected) {
				log.Printf("event=job_fetch_rejected reason=%q", resume.JobFetchFailureReason(fetchErr))
			}
			resumeFailure(w, fetchErr)
			return
		}
		s, err = store.CreateFetchedJobSnapshot(r.Context(), owner, in.ApplicationID, application.URL, text, in.Confirm)
	default:
		resumeFailure(w, resume.ErrInvalid)
		return
	}
	if err != nil {
		resumeFailure(w, err)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusCreated)
	_ = json.NewEncoder(w).Encode(s)
}
func writeJobSnapshotGet(w http.ResponseWriter, r *http.Request, store snapshotStore, owner, id string) {
	if store == nil {
		resumeFailure(w, resume.ErrStoreUnavailable)
		return
	}
	s, err := store.GetJobSnapshot(r.Context(), owner, id)
	if err != nil {
		resumeFailure(w, err)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	_ = json.NewEncoder(w).Encode(s)
}

type applicationReader interface {
	Get(context.Context, string, string) (applications.Application, error)
}

type tailoringProvidersResponse struct {
	Providers       []tailoringProviderInfo `json:"providers"`
	JobFetchEnabled bool                    `json:"job_fetch_enabled"`
}

type tailoringProviderInfo struct {
	ID         string                   `json:"id"`
	Model      string                   `json:"model"`
	Available  bool                     `json:"available"`
	Operations []tailoringOperationInfo `json:"operations"`
}

type tailoringOperationInfo struct {
	Operation resume.Operation `json:"operation"`
	Enabled   bool             `json:"enabled"`
}

func writeTailoringProviders(w http.ResponseWriter, r *http.Request, store resume.TailoringStore, provider resume.Provider, jobFetchEnabled bool, owner string) {
	if store == nil {
		resumeFailure(w, resume.ErrStoreUnavailable)
		return
	}
	consents, err := store.ListProviderConsents(r.Context(), owner)
	if err != nil {
		resumeFailure(w, err)
		return
	}
	enabled := make(map[resume.Operation]bool, len(consents))
	for _, consent := range consents {
		if consent.ProviderID == resume.MockProviderID {
			enabled[consent.Operation] = consent.Enabled
		}
	}
	model := resume.MockProviderModel
	if provider != nil {
		model = provider.Model()
	}
	operations := []tailoringOperationInfo{}
	for _, operation := range []resume.Operation{resume.OpTailorResume, resume.OpParseJob, resume.OpExtractEmail} {
		operations = append(operations, tailoringOperationInfo{Operation: operation, Enabled: enabled[operation]})
	}
	response := tailoringProvidersResponse{JobFetchEnabled: jobFetchEnabled, Providers: []tailoringProviderInfo{{
		ID: resume.MockProviderID, Model: model, Available: provider != nil,
		Operations: operations,
	}}}
	writeJSONNoStore(w, http.StatusOK, response)
}

func writeProviderConsent(w http.ResponseWriter, r *http.Request, store resume.TailoringStore, provider resume.Provider, owner, providerID, operation string) {
	if store == nil {
		resumeFailure(w, resume.ErrStoreUnavailable)
		return
	}
	var in struct {
		Enabled *bool `json:"enabled"`
	}
	if !decodeResumeRequest(w, r, &in) {
		return
	}
	if in.Enabled == nil {
		resumeFailure(w, resume.ErrInvalid)
		return
	}
	if *in.Enabled && (provider == nil || provider.ID() != providerID) {
		resumeFailure(w, resume.ErrProviderMissing)
		return
	}
	consent, err := store.SetProviderConsent(r.Context(), owner, providerID, resume.Operation(operation), *in.Enabled)
	if err != nil {
		resumeFailure(w, err)
		return
	}
	writeJSONNoStore(w, http.StatusOK, consent)
}

func writeAIBudgetGet(w http.ResponseWriter, r *http.Request, store resume.TailoringStore, owner string) {
	if store == nil {
		resumeFailure(w, resume.ErrStoreUnavailable)
		return
	}
	budget, err := store.AIBudget(r.Context(), owner, resume.CurrentBudgetMonth(time.Now()))
	if err != nil {
		resumeFailure(w, err)
		return
	}
	writeJSONNoStore(w, http.StatusOK, budget)
}

func writeAIBudgetSet(w http.ResponseWriter, r *http.Request, store resume.TailoringStore, owner string) {
	if store == nil {
		resumeFailure(w, resume.ErrStoreUnavailable)
		return
	}
	var in struct {
		Month      string `json:"month"`
		LimitUnits *int64 `json:"limit_units"`
	}
	if !decodeResumeRequest(w, r, &in) {
		return
	}
	if in.LimitUnits == nil || in.Month != resume.CurrentBudgetMonth(time.Now()) {
		resumeFailure(w, resume.ErrInvalid)
		return
	}
	budget, err := store.SetAIBudget(r.Context(), owner, in.Month, *in.LimitUnits)
	if err != nil {
		resumeFailure(w, err)
		return
	}
	writeJSONNoStore(w, http.StatusOK, budget)
}

func writeTailoringEstimate(w http.ResponseWriter, r *http.Request, store resume.TailoringStore, apps applicationReader, provider resume.Provider, owner string) {
	if store == nil {
		resumeFailure(w, resume.ErrStoreUnavailable)
		return
	}
	if provider == nil {
		resumeFailure(w, resume.ErrProviderMissing)
		return
	}
	var in struct {
		ApplicationID   string `json:"application_id"`
		SnapshotID      string `json:"snapshot_id"`
		MasterUpdatedAt string `json:"master_updated_at"`
	}
	if !decodeResumeRequest(w, r, &in) {
		return
	}
	if !applications.ValidID(in.ApplicationID) || !applications.ValidID(in.SnapshotID) || in.MasterUpdatedAt == "" {
		resumeFailure(w, resume.ErrInvalid)
		return
	}
	if !requireOwnedApplication(w, r, apps, owner, in.ApplicationID) {
		return
	}
	inputs, err := store.TailoringInputs(r.Context(), owner, in.ApplicationID, in.SnapshotID)
	if err != nil {
		resumeFailure(w, err)
		return
	}
	if inputs.Master.UpdatedAt != in.MasterUpdatedAt {
		resumeFailure(w, resume.ErrConflict)
		return
	}
	_, estimate, err := resume.NewTailoringEstimate(provider, inputs, in.ApplicationID)
	if err == nil {
		estimate, err = store.CreateTailoringEstimate(r.Context(), owner, estimate)
	}
	if err != nil {
		resumeFailure(w, err)
		return
	}
	writeJSONNoStore(w, http.StatusCreated, estimate)
}

func writeTailoringGenerate(w http.ResponseWriter, r *http.Request, store resume.TailoringStore, apps applicationReader, provider resume.Provider, owner string) {
	if store == nil {
		resumeFailure(w, resume.ErrStoreUnavailable)
		return
	}
	if provider == nil {
		resumeFailure(w, resume.ErrProviderMissing)
		return
	}
	var in struct {
		EstimateID    string `json:"estimate_id"`
		Consent       bool   `json:"consent"`
		ApplicationID string `json:"application_id"`
		SnapshotID    string `json:"snapshot_id"`
	}
	if !decodeResumeRequest(w, r, &in) {
		return
	}
	if !in.Consent {
		resumeFailure(w, resume.ErrConsentRequired)
		return
	}
	if !applications.ValidID(in.EstimateID) || !applications.ValidID(in.ApplicationID) || !applications.ValidID(in.SnapshotID) {
		resumeFailure(w, resume.ErrInvalid)
		return
	}
	estimate, err := store.GetTailoringEstimate(r.Context(), owner, in.EstimateID)
	if err != nil {
		resumeFailure(w, err)
		return
	}
	if estimate.ApplicationID != in.ApplicationID || estimate.SnapshotID != in.SnapshotID || estimate.ProviderID != provider.ID() {
		resumeFailure(w, resume.ErrNotFound)
		return
	}
	if !requireOwnedApplication(w, r, apps, owner, in.ApplicationID) {
		return
	}
	generation, err := store.BeginTailoringGeneration(r.Context(), owner, in.EstimateID, in.Consent)
	if err != nil {
		resumeFailure(w, err)
		return
	}
	response, providerErr := provider.Generate(r.Context(), generation.Prompt)
	if providerErr != nil {
		if _, err := finishTailoringGeneration(r, store, owner, generation, resume.ProviderResponse{}, resume.SuggestionBatch{Suggestions: []resume.Suggestion{}}, "failed"); err != nil {
			resumeFailure(w, err)
			return
		}
		resumeFailure(w, resume.ErrProviderFailure)
		return
	}
	validUsage := response.InputTokens >= 0 && response.OutputTokens >= 0 && response.InputTokens <= 1_000_000 && response.OutputTokens <= 1_000_000
	response, usageErr := validateProviderUsage(response, provider)
	if !validUsage {
		response.InputTokens, response.OutputTokens = 0, 0
	}
	if usageErr != nil || response.InputTokens != generation.Estimate.TokensIn || response.OutputTokens != generation.Estimate.TokensOut {
		_, err := finishTailoringGeneration(r, store, owner, generation, response, resume.SuggestionBatch{Suggestions: []resume.Suggestion{}}, "rejected")
		if err != nil {
			resumeFailure(w, err)
			return
		}
		resumeFailure(w, resume.ErrProviderFailure)
		return
	}
	evidence := generation.Evidence
	batch, err := resume.DecodeSuggestionBatch(response.Raw, generation.Master, evidence, generation.Job)
	if err != nil {
		_, finishErr := finishTailoringGeneration(r, store, owner, generation, response, resume.SuggestionBatch{Suggestions: []resume.Suggestion{}}, "rejected")
		if finishErr != nil {
			resumeFailure(w, finishErr)
			return
		}
		resumeFailure(w, resume.ErrProviderFailure)
		return
	}
	request, err := finishTailoringGeneration(r, store, owner, generation, response, batch, "succeeded")
	if err != nil {
		resumeFailure(w, err)
		return
	}
	writeJSONNoStore(w, http.StatusCreated, request)
}

func finishTailoringGeneration(r *http.Request, store resume.TailoringStore, owner string, generation resume.GenerationInput, response resume.ProviderResponse, batch resume.SuggestionBatch, outcome string) (resume.TailoringRequest, error) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), 5*time.Second)
	defer cancel()
	return store.FinishTailoringGeneration(ctx, owner, generation, response, batch, outcome)
}

func writeTailoringRequestGet(w http.ResponseWriter, r *http.Request, store resume.TailoringStore, owner, id string) {
	if store == nil {
		resumeFailure(w, resume.ErrStoreUnavailable)
		return
	}
	request, err := store.GetTailoringRequest(r.Context(), owner, id)
	if err != nil {
		resumeFailure(w, err)
		return
	}
	writeJSONNoStore(w, http.StatusOK, request)
}

func writeTailoringRequestList(w http.ResponseWriter, r *http.Request, store resume.TailoringStore, apps applicationReader, owner string) {
	if store == nil {
		resumeFailure(w, resume.ErrStoreUnavailable)
		return
	}
	applicationID := r.URL.Query().Get("application_id")
	if !applications.ValidID(applicationID) {
		resumeFailure(w, resume.ErrInvalid)
		return
	}
	if !requireOwnedApplication(w, r, apps, owner, applicationID) {
		return
	}
	items, err := store.ListTailoringRequests(r.Context(), owner, applicationID)
	if err != nil {
		resumeFailure(w, err)
		return
	}
	writeJSONNoStore(w, http.StatusOK, struct {
		Items []resume.TailoringRequest `json:"items"`
		Count int                       `json:"count"`
	}{Items: items, Count: len(items)})
}

func writeSuggestionDecision(w http.ResponseWriter, r *http.Request, store resume.TailoringStore, owner, suggestionID string) {
	if store == nil {
		resumeFailure(w, resume.ErrStoreUnavailable)
		return
	}
	var in struct {
		Decision       string `json:"decision"`
		EditedProposed string `json:"edited_proposed"`
		Confirm        bool   `json:"confirm"`
	}
	if !decodeResumeRequest(w, r, &in) {
		return
	}
	item, err := store.SetSuggestionDecision(r.Context(), owner, suggestionID, in.Decision, in.EditedProposed, in.Confirm)
	if err != nil {
		resumeFailure(w, err)
		return
	}
	writeJSONNoStore(w, http.StatusCreated, item)
}

func writeTailoredVersionCreate(w http.ResponseWriter, r *http.Request, store resume.TailoringStore, owner string) {
	if store == nil {
		resumeFailure(w, resume.ErrStoreUnavailable)
		return
	}
	var in struct {
		RequestID string `json:"request_id"`
		Confirm   bool   `json:"confirm"`
	}
	if !decodeResumeRequest(w, r, &in) {
		return
	}
	version, err := store.CreateTailoredVersion(r.Context(), owner, in.RequestID, in.Confirm)
	if err != nil {
		resumeFailure(w, err)
		return
	}
	writeJSONNoStore(w, http.StatusCreated, version)
}

func writeTailoredVersionList(w http.ResponseWriter, r *http.Request, store resume.TailoringStore, apps applicationReader, owner string) {
	if store == nil {
		resumeFailure(w, resume.ErrStoreUnavailable)
		return
	}
	applicationID := r.URL.Query().Get("application_id")
	if !applications.ValidID(applicationID) {
		resumeFailure(w, resume.ErrInvalid)
		return
	}
	if !requireOwnedApplication(w, r, apps, owner, applicationID) {
		return
	}
	items, err := store.ListTailoredVersions(r.Context(), owner, applicationID)
	if err != nil {
		resumeFailure(w, err)
		return
	}
	writeJSONNoStore(w, http.StatusOK, struct {
		Items []resume.TailoredVersion `json:"items"`
		Count int                      `json:"count"`
	}{Items: items, Count: len(items)})
}

func writeTailoredVersionGet(w http.ResponseWriter, r *http.Request, store resume.TailoringStore, owner, id string) {
	if store == nil {
		resumeFailure(w, resume.ErrStoreUnavailable)
		return
	}
	version, err := store.GetTailoredVersion(r.Context(), owner, id)
	if err != nil {
		resumeFailure(w, err)
		return
	}
	writeJSONNoStore(w, http.StatusOK, version)
}

func writeTailoredVersionMarkdown(w http.ResponseWriter, r *http.Request, store resume.TailoringStore, owner, id string) {
	if store == nil {
		resumeFailure(w, resume.ErrStoreUnavailable)
		return
	}
	version, err := store.GetTailoredVersion(r.Context(), owner, id)
	if err != nil {
		resumeFailure(w, err)
		return
	}
	markdown, err := resume.RenderTailoredMarkdown(version.Sections)
	if err != nil {
		resumeFailure(w, err)
		return
	}
	w.Header().Set("Content-Type", "text/markdown; charset=utf-8")
	w.Header().Set("Content-Disposition", `attachment; filename="tailored-resume.md"`)
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write([]byte(markdown))
}

func writeTailoredVersionPDF(w http.ResponseWriter, r *http.Request, store resume.TailoringStore, owner, id string) {
	if store == nil {
		resumeFailure(w, resume.ErrStoreUnavailable)
		return
	}
	version, err := store.GetTailoredVersion(r.Context(), owner, id)
	if err != nil {
		resumeFailure(w, err)
		return
	}
	pdf, err := resume.RenderTailoredPDF(version.Sections)
	if err != nil {
		resumeFailure(w, err)
		return
	}
	w.Header().Set("Content-Type", "application/pdf")
	w.Header().Set("Content-Disposition", `attachment; filename="tailored-resume.pdf"`)
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(pdf)
}

func requireOwnedApplication(w http.ResponseWriter, r *http.Request, store applicationReader, owner, id string) bool {
	if store == nil {
		resumeFailure(w, resume.ErrStoreUnavailable)
		return false
	}
	application, err := store.Get(r.Context(), owner, id)
	if err != nil {
		resumeFailure(w, err)
		return false
	}
	if application.ID == "" {
		http.Error(w, "application not found", http.StatusNotFound)
		return false
	}
	return true
}

func writeJSONNoStore(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(value)
}

func validateProviderUsage(response resume.ProviderResponse, provider resume.Provider) (resume.ProviderResponse, error) {
	if provider == nil || response.Model != provider.Model() || response.InputTokens < 0 || response.OutputTokens < 0 || len(response.Raw) > resume.MaxProviderOutputBytes {
		return response, errors.New("invalid provider response")
	}
	return response, nil
}
