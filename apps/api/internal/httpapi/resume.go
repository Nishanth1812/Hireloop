package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strconv"

	"hireloop/api/internal/applications"
	"hireloop/api/internal/resume"
)

// The JSON envelope is bounded before parsing. Extract content is bounded
// again, in bytes, by resume.Extract; escaping can expand a byte to six JSON
// characters, so the envelope leaves headroom over the 1 MiB content bound.
const resumeJSONBodyLimit = 2 << 20

// resumeStore is the résumé surface used by these routes. A server wired
// without it keeps its existing routes unchanged and fails these ones closed.
type resumeStore interface {
	Master(context.Context, string) (resume.Master, error)
	SaveMaster(context.Context, string, resume.Sections, string, bool) (resume.Master, error)
	CreateEvidence(context.Context, string, resume.EvidenceInput) (resume.EvidenceItem, error)
	ListEvidence(context.Context, string, int) ([]resume.EvidenceItem, error)
	GetEvidence(context.Context, string, string) (resume.EvidenceItem, error)
	UpdateEvidence(context.Context, string, string, resume.EvidencePatch) (resume.EvidenceItem, error)
	DeleteEvidence(context.Context, string, string) (bool, error)
}

func decodeResumeRequest(w http.ResponseWriter, r *http.Request, target any) bool {
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, resumeJSONBodyLimit))
	decoder.DisallowUnknownFields()
	if decoder.Decode(target) != nil || decoder.Decode(&struct{}{}) != io.EOF {
		http.Error(w, "invalid résumé request", http.StatusBadRequest)
		return false
	}
	return true
}

func resumeFailure(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, resume.ErrNotFound):
		http.Error(w, "résumé record not found", http.StatusNotFound)
	case errors.Is(err, resume.ErrConflict):
		http.Error(w, "résumé state changed; reload the latest version", http.StatusConflict)
	case errors.Is(err, resume.ErrEstimateUsed), errors.Is(err, resume.ErrBudgetExceeded):
		http.Error(w, "estimate unavailable or budget exceeded", http.StatusConflict)
	case errors.Is(err, resume.ErrProviderFailure):
		http.Error(w, "tailoring output could not be validated", http.StatusBadGateway)
	case errors.Is(err, resume.ErrJobFetchBusy):
		http.Error(w, "job fetch is busy; try again later", http.StatusTooManyRequests)
	case errors.Is(err, resume.ErrInvalid), errors.Is(err, resume.ErrTooLarge),
		errors.Is(err, resume.ErrConfirmRequired), errors.Is(err, resume.ErrConsentRequired),
		errors.Is(err, resume.ErrJobFetchRejected):
		http.Error(w, "invalid résumé input", http.StatusBadRequest)
	default:
		http.Error(w, "résumé unavailable", http.StatusServiceUnavailable)
	}
}

// writeResumeExtract is deliberately store-free and offline. It returns
// sections for review only; nothing is saved and no owner field is accepted.
func writeResumeExtract(w http.ResponseWriter, r *http.Request) {
	var in resume.ExtractInput
	if !decodeResumeRequest(w, r, &in) {
		return
	}
	sections, err := resume.Extract(in)
	if err != nil {
		resumeFailure(w, err)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(sections)
}

func writeResumeMasterGet(w http.ResponseWriter, r *http.Request, store resumeStore, owner string) {
	if store == nil {
		http.Error(w, "résumé unavailable", http.StatusServiceUnavailable)
		return
	}
	master, err := store.Master(r.Context(), owner)
	if err != nil {
		resumeFailure(w, err)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(master)
}

// writeResumeMasterSave implements get/create-or-replace after review. The
// body must carry confirm=true and the updated_at from the preceding GET; a
// missing or stale stamp is rejected instead of silently overwriting reviewed
// work. Owner is never a request field.
func writeResumeMasterSave(w http.ResponseWriter, r *http.Request, store resumeStore, owner string) {
	if store == nil {
		http.Error(w, "résumé unavailable", http.StatusServiceUnavailable)
		return
	}
	var in struct {
		Sections          resume.Sections `json:"sections"`
		Confirm           bool            `json:"confirm"`
		ExpectedUpdatedAt string          `json:"expected_updated_at"`
	}
	if !decodeResumeRequest(w, r, &in) {
		return
	}
	master, err := store.SaveMaster(r.Context(), owner, in.Sections, in.ExpectedUpdatedAt, in.Confirm)
	if err != nil {
		resumeFailure(w, err)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(master)
}

func writeResumeEvidenceCreate(w http.ResponseWriter, r *http.Request, store resumeStore, owner string) {
	if store == nil {
		http.Error(w, "résumé unavailable", http.StatusServiceUnavailable)
		return
	}
	var in resume.EvidenceInput
	if !decodeResumeRequest(w, r, &in) {
		return
	}
	item, err := store.CreateEvidence(r.Context(), owner, in)
	if err != nil {
		resumeFailure(w, err)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusCreated)
	_ = json.NewEncoder(w).Encode(item)
}

func writeResumeEvidenceList(w http.ResponseWriter, r *http.Request, store resumeStore, owner string) {
	if store == nil {
		http.Error(w, "résumé unavailable", http.StatusServiceUnavailable)
		return
	}
	limit := resume.DefaultEvidenceLimit
	if raw := r.URL.Query().Get("limit"); raw != "" {
		parsed, err := strconv.Atoi(raw)
		if err != nil || parsed < 1 || parsed > resume.MaxEvidenceLimit {
			http.Error(w, "invalid limit", http.StatusBadRequest)
			return
		}
		limit = parsed
	}
	items, err := store.ListEvidence(r.Context(), owner, limit)
	if err != nil {
		resumeFailure(w, err)
		return
	}
	if items == nil {
		items = []resume.EvidenceItem{}
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(struct {
		Items []resume.EvidenceItem `json:"items"`
		Count int                   `json:"count"`
	}{Items: items, Count: len(items)})
}

func writeResumeEvidenceGet(w http.ResponseWriter, r *http.Request, store resumeStore, owner, id string) {
	if store == nil {
		http.Error(w, "résumé unavailable", http.StatusServiceUnavailable)
		return
	}
	if !applications.ValidID(id) {
		http.Error(w, "invalid evidence id", http.StatusBadRequest)
		return
	}
	item, err := store.GetEvidence(r.Context(), owner, id)
	if err != nil {
		resumeFailure(w, err)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(item)
}

func writeResumeEvidencePatch(w http.ResponseWriter, r *http.Request, store resumeStore, owner, id string) {
	if store == nil {
		http.Error(w, "résumé unavailable", http.StatusServiceUnavailable)
		return
	}
	if !applications.ValidID(id) {
		http.Error(w, "invalid evidence id", http.StatusBadRequest)
		return
	}
	var patch resume.EvidencePatch
	if !decodeResumeRequest(w, r, &patch) {
		return
	}
	if patch.Type == nil && patch.Title == nil && patch.Description == nil && patch.Dates == nil &&
		patch.Skills == nil && patch.Link == nil && patch.Attachment == nil {
		http.Error(w, "no evidence fields to change", http.StatusBadRequest)
		return
	}
	item, err := store.UpdateEvidence(r.Context(), owner, id, patch)
	if err != nil {
		resumeFailure(w, err)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(item)
}

func writeResumeEvidenceDelete(w http.ResponseWriter, r *http.Request, store resumeStore, owner, id string) {
	if store == nil {
		http.Error(w, "résumé unavailable", http.StatusServiceUnavailable)
		return
	}
	if !applications.ValidID(id) {
		http.Error(w, "invalid evidence id", http.StatusBadRequest)
		return
	}
	found, err := store.DeleteEvidence(r.Context(), owner, id)
	if err != nil {
		resumeFailure(w, err)
		return
	}
	if !found {
		http.Error(w, "résumé record not found", http.StatusNotFound)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
