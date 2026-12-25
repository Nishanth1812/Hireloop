package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strconv"

	"hireloop/api/internal/applications"
	"hireloop/api/internal/intake"
)

// intakeReviewStore is the review surface of the intake domain. The capture
// interface deliberately stays small; a server wired without the review store
// fails closed with 503 instead of pretending to accept a decision.
type intakeReviewStore interface {
	Propose(context.Context, string, string) (intake.Proposal, error)
	ListProposals(context.Context, string, intake.ProposalFilter) (intake.ProposalPage, error)
	EditProposal(context.Context, string, string, intake.ReviewInput) (intake.Proposal, error)
	ApproveProposal(context.Context, string, string) (intake.Proposal, error)
	DismissProposal(context.Context, string, string) (intake.Proposal, error)
}

func proposalFailure(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, intake.ErrEvidenceNotFound), errors.Is(err, intake.ErrProposalNotFound), errors.Is(err, intake.ErrApplicationMissing):
		http.Error(w, "review record not found", http.StatusNotFound)
	case errors.Is(err, intake.ErrEvidenceReviewed), errors.Is(err, intake.ErrProposalDecided):
		http.Error(w, "this update was already reviewed", http.StatusConflict)
	case errors.Is(err, intake.ErrNeedsApplication), errors.Is(err, intake.ErrInvalidReview):
		http.Error(w, "invalid review", http.StatusBadRequest)
	default:
		http.Error(w, "review unavailable", http.StatusServiceUnavailable)
	}
}

func decodeReviewRequest(w http.ResponseWriter, r *http.Request, target any) bool {
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, intakeJSONBodyLimit))
	decoder.DisallowUnknownFields()
	if decoder.Decode(target) != nil || decoder.Decode(&struct{}{}) != io.EOF {
		http.Error(w, "invalid review request", http.StatusBadRequest)
		return false
	}
	return true
}

// writePropose never trusts an owner in the body. The evidence id names a row
// inside the verified owner's scope; the store enforces that again in SQL.
func writePropose(w http.ResponseWriter, r *http.Request, store intakeReviewStore, owner string, limiter *intakeLimiter) {
	if store == nil {
		http.Error(w, "review unavailable", http.StatusServiceUnavailable)
		return
	}
	if limiter != nil {
		allowed, err := limiter.allowRequest(r.Context(), owner, nil)
		if err != nil {
			recordIntakeRejection("rate_limit_unavailable")
			http.Error(w, "review unavailable", http.StatusServiceUnavailable)
			return
		}
		if !allowed {
			w.Header().Set("Retry-After", strconv.Itoa(int(limiter.window.Seconds())))
			http.Error(w, "too many intake requests; try again later", http.StatusTooManyRequests)
			return
		}
	}
	var in struct {
		EvidenceID string `json:"evidence_id"`
	}
	if !decodeReviewRequest(w, r, &in) {
		return
	}
	if !applications.ValidID(in.EvidenceID) {
		http.Error(w, "invalid evidence id", http.StatusBadRequest)
		return
	}
	proposal, err := store.Propose(r.Context(), owner, in.EvidenceID)
	if err != nil {
		proposalFailure(w, err)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(proposal)
}

func writeProposalList(w http.ResponseWriter, r *http.Request, store intakeReviewStore, owner string) {
	if store == nil {
		http.Error(w, "review unavailable", http.StatusServiceUnavailable)
		return
	}
	filter, err := intake.ParseProposalQuery(r.URL.Query())
	if err != nil {
		http.Error(w, "invalid proposal query", http.StatusBadRequest)
		return
	}
	page, err := store.ListProposals(r.Context(), owner, filter)
	if err != nil {
		proposalFailure(w, err)
		return
	}
	var nextCursor *string
	if page.NextCursor != "" {
		cursor := page.NextCursor
		nextCursor = &cursor
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(struct {
		Items      []intake.Proposal `json:"items"`
		PageSize   int               `json:"page_size"`
		NextCursor *string           `json:"next_cursor"`
	}{Items: page.Items, PageSize: page.PageSize, NextCursor: nextCursor})
}

func writeProposalEdit(w http.ResponseWriter, r *http.Request, store intakeReviewStore, owner, id string) {
	if store == nil {
		http.Error(w, "review unavailable", http.StatusServiceUnavailable)
		return
	}
	if !applications.ValidID(id) {
		http.Error(w, "invalid proposal id", http.StatusBadRequest)
		return
	}
	var in intake.ReviewInput
	if !decodeReviewRequest(w, r, &in) {
		return
	}
	if in.ApplicationID == nil && in.TaskID == nil && in.EventType == nil && in.Title == nil && in.DuePrecision == nil &&
		in.DueDate == nil && in.DueLocal == nil && in.TimeZone == nil && in.ReminderZone == nil &&
		in.NewCompany == nil && in.NewRole == nil {
		http.Error(w, "no review fields to change", http.StatusBadRequest)
		return
	}
	proposal, err := store.EditProposal(r.Context(), owner, id, in)
	if err != nil {
		proposalFailure(w, err)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(proposal)
}

// writeDecision handles approve and dismiss. Both require {"confirm":true}: a
// stray POST or an accidental click cannot commit an event, deadline or status.
func writeDecision(w http.ResponseWriter, r *http.Request, store intakeReviewStore, owner, id string, approve bool) {
	if store == nil {
		http.Error(w, "review unavailable", http.StatusServiceUnavailable)
		return
	}
	if !applications.ValidID(id) {
		http.Error(w, "invalid proposal id", http.StatusBadRequest)
		return
	}
	var in intake.ConfirmInput
	if !decodeReviewRequest(w, r, &in) {
		return
	}
	if !in.Confirm {
		http.Error(w, "explicit confirmation is required", http.StatusBadRequest)
		return
	}
	var proposal intake.Proposal
	var err error
	if approve {
		proposal, err = store.ApproveProposal(r.Context(), owner, id)
	} else {
		proposal, err = store.DismissProposal(r.Context(), owner, id)
	}
	if err != nil {
		proposalFailure(w, err)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(proposal)
}
