package httpapi

import (
	"context"
	"encoding/json"
	"hireloop/api/internal/resume"
	"net/http"
)

type snapshotStore interface {
	CreateJobSnapshot(context.Context, string, string, string, bool) (resume.JobSnapshot, error)
	GetJobSnapshot(context.Context, string, string) (resume.JobSnapshot, error)
}

func writeJobSnapshotCreate(w http.ResponseWriter, r *http.Request, store snapshotStore, owner string) {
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
	if !in.Confirm || in.Source != "paste" {
		resumeFailure(w, resume.ErrInvalid)
		return
	}
	s, err := store.CreateJobSnapshot(r.Context(), owner, in.ApplicationID, in.Text, in.Confirm)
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
