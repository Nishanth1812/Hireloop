package httpapi

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"hireloop/api/internal/intake"
)

const testProposalID = "33333333-3333-4333-8333-333333333333"
const testEvidenceID = "44444444-4444-4444-8444-444444444444"

// fakeReviewStore embeds the capture fake so the same handler can serve both
// surfaces, exactly as the production PostgresStore does.
type fakeReviewStore struct {
	fakeIntakeStore
	owner      string
	evidenceID string
	proposalID string
	filter     intake.ProposalFilter
	input      intake.ReviewInput
	err        error
	edits      int
	approves   int
	dismisses  int
}

func (f *fakeReviewStore) Propose(_ context.Context, owner, evidenceID string) (intake.Proposal, error) {
	f.owner, f.evidenceID = owner, evidenceID
	if f.err != nil {
		return intake.Proposal{}, f.err
	}
	return intake.Proposal{ID: testProposalID, EvidenceID: evidenceID, Status: intake.ProposalProposed,
		Matches: []intake.Match{}}, nil
}

func (f *fakeReviewStore) ListProposals(_ context.Context, owner string, filter intake.ProposalFilter) (intake.ProposalPage, error) {
	f.owner, f.filter = owner, filter
	if f.err != nil {
		return intake.ProposalPage{}, f.err
	}
	return intake.ProposalPage{Items: []intake.Proposal{}, PageSize: filter.PageSize}, nil
}

func (f *fakeReviewStore) EditProposal(_ context.Context, owner, id string, in intake.ReviewInput) (intake.Proposal, error) {
	f.owner, f.proposalID, f.input = owner, id, in
	f.edits++
	if f.err != nil {
		return intake.Proposal{}, f.err
	}
	return intake.Proposal{ID: id, Status: intake.ProposalProposed}, nil
}

func (f *fakeReviewStore) ApproveProposal(_ context.Context, owner, id string) (intake.Proposal, error) {
	f.owner, f.proposalID = owner, id
	f.approves++
	if f.err != nil {
		return intake.Proposal{}, f.err
	}
	return intake.Proposal{ID: id, Status: intake.ProposalApproved}, nil
}

func (f *fakeReviewStore) DismissProposal(_ context.Context, owner, id string) (intake.Proposal, error) {
	f.owner, f.proposalID = owner, id
	f.dismisses++
	if f.err != nil {
		return intake.Proposal{}, f.err
	}
	return intake.Proposal{ID: id, Status: intake.ProposalDismissed}, nil
}

func TestProposalApproveRequiresExplicitConfirm(t *testing.T) {
	store := &fakeReviewStore{}
	handler, token, _ := intakeTestHandler(t, store)
	path := "/api/intake/proposals/" + testProposalID + "/approve"

	response := httptest.NewRecorder()
	handler.ServeHTTP(response, intakeRequest(http.MethodPost, path, token, `{}`))
	if response.Code != http.StatusBadRequest {
		t.Fatalf("status without confirm = %d, want 400", response.Code)
	}
	if store.approves != 0 {
		t.Fatal("approval was attempted without confirmation")
	}

	response = httptest.NewRecorder()
	handler.ServeHTTP(response, intakeRequest(http.MethodPost, path, token, `{"confirm":true}`))
	if response.Code != http.StatusOK {
		t.Fatalf("status with confirm = %d: %s", response.Code, response.Body.String())
	}
	if store.approves != 1 || store.owner != "owner-a" || store.proposalID != testProposalID {
		t.Fatalf("approve call = %d/%q/%q", store.approves, store.owner, store.proposalID)
	}
}

func TestProposalBodyCannotNameAnOwner(t *testing.T) {
	store := &fakeReviewStore{}
	handler, token, _ := intakeTestHandler(t, store)
	for _, body := range []string{
		`{"evidence_id":"` + testEvidenceID + `","user_id":"owner-b"}`,
		`{"evidence_id":"` + testEvidenceID + `","owner":"owner-b"}`,
	} {
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, intakeRequest(http.MethodPost, "/api/intake/proposals", token, body))
		if response.Code != http.StatusBadRequest {
			t.Errorf("body %s: status = %d, want 400", body, response.Code)
		}
	}
	if store.evidenceID != "" {
		t.Fatalf("propose was called with body-supplied data: %q", store.evidenceID)
	}
}

func TestProposalProposeUsesSessionOwner(t *testing.T) {
	store := &fakeReviewStore{}
	handler, tokenA, tokenB := intakeTestHandler(t, store)
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, intakeRequest(http.MethodPost, "/api/intake/proposals", tokenA,
		`{"evidence_id":"`+testEvidenceID+`"}`))
	if response.Code != http.StatusOK || store.owner != "owner-a" || store.evidenceID != testEvidenceID {
		t.Fatalf("status=%d owner=%q evidence=%q", response.Code, store.owner, store.evidenceID)
	}
	response = httptest.NewRecorder()
	handler.ServeHTTP(response, intakeRequest(http.MethodPost, "/api/intake/proposals", tokenB,
		`{"evidence_id":"`+testEvidenceID+`"}`))
	if store.owner != "owner-b" {
		t.Fatalf("second owner = %q", store.owner)
	}
}

func TestProposalDecisionErrorMapping(t *testing.T) {
	for _, tc := range []struct {
		err  error
		want int
	}{
		{intake.ErrProposalDecided, http.StatusConflict},
		{intake.ErrEvidenceReviewed, http.StatusConflict},
		{intake.ErrProposalNotFound, http.StatusNotFound},
		{intake.ErrNeedsApplication, http.StatusBadRequest},
	} {
		store := &fakeReviewStore{err: tc.err}
		handler, token, _ := intakeTestHandler(t, store)
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, intakeRequest(http.MethodPost,
			"/api/intake/proposals/"+testProposalID+"/approve", token, `{"confirm":true}`))
		if response.Code != tc.want {
			t.Errorf("%v: status = %d, want %d", tc.err, response.Code, tc.want)
		}
	}
}

func TestProposalListQueryIsValidated(t *testing.T) {
	store := &fakeReviewStore{}
	handler, token, _ := intakeTestHandler(t, store)
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, intakeRequest(http.MethodGet,
		"/api/intake/proposals?status=approved&page_size=2", token, ""))
	if response.Code != http.StatusOK || store.filter.Status != "approved" || store.filter.PageSize != 2 || store.owner != "owner-a" {
		t.Fatalf("status=%d filter=%+v owner=%q", response.Code, store.filter, store.owner)
	}
	for _, query := range []string{"?status=bogus", "?page_size=99", "?user_id=owner-b"} {
		response = httptest.NewRecorder()
		handler.ServeHTTP(response, intakeRequest(http.MethodGet, "/api/intake/proposals"+query, token, ""))
		if response.Code != http.StatusBadRequest {
			t.Errorf("query %s: status = %d, want 400", query, response.Code)
		}
	}
}

func TestProposalEditRequiresFields(t *testing.T) {
	store := &fakeReviewStore{}
	handler, token, _ := intakeTestHandler(t, store)
	path := "/api/intake/proposals/" + testProposalID
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, intakeRequest(http.MethodPatch, path, token, `{}`))
	if response.Code != http.StatusBadRequest || store.edits != 0 {
		t.Fatalf("empty edit: status=%d edits=%d", response.Code, store.edits)
	}
	response = httptest.NewRecorder()
	handler.ServeHTTP(response, intakeRequest(http.MethodPatch, path, token, `{"title":"Choose the slot"}`))
	if response.Code != http.StatusOK || store.input.Title == nil || *store.input.Title != "Choose the slot" {
		t.Fatalf("edit: status=%d input=%+v", response.Code, store.input)
	}
}

func TestReviewRoutesUnavailableWithoutReviewStore(t *testing.T) {
	// A capture-only store keeps its old routes working; every review route
	// fails closed rather than accepting a decision it cannot persist.
	handler, token, _ := intakeTestHandler(t, &fakeIntakeStore{})
	for _, tc := range []struct{ method, path, body string }{
		{http.MethodPost, "/api/intake/proposals", `{"evidence_id":"` + testEvidenceID + `"}`},
		{http.MethodGet, "/api/intake/proposals", ""},
		{http.MethodPatch, "/api/intake/proposals/" + testProposalID, `{"title":"x"}`},
		{http.MethodPost, "/api/intake/proposals/" + testProposalID + "/approve", `{"confirm":true}`},
		{http.MethodPost, "/api/intake/proposals/" + testProposalID + "/dismiss", `{"confirm":true}`},
	} {
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, intakeRequest(tc.method, tc.path, token, tc.body))
		if response.Code != http.StatusServiceUnavailable {
			t.Errorf("%s %s: status = %d, want 503", tc.method, tc.path, response.Code)
		}
	}
}

func TestProposalDismissRequiresExplicitConfirm(t *testing.T) {
	store := &fakeReviewStore{}
	handler, token, _ := intakeTestHandler(t, store)
	path := "/api/intake/proposals/" + testProposalID + "/dismiss"
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, intakeRequest(http.MethodPost, path, token, `{"confirm":false}`))
	if response.Code != http.StatusBadRequest || store.dismisses != 0 {
		t.Fatalf("dismiss without confirm: status=%d calls=%d", response.Code, store.dismisses)
	}
	response = httptest.NewRecorder()
	handler.ServeHTTP(response, intakeRequest(http.MethodPost, path, token, `{"confirm":true}`))
	if response.Code != http.StatusOK || store.dismisses != 1 || store.owner != "owner-a" {
		t.Fatalf("dismiss: status=%d calls=%d owner=%q", response.Code, store.dismisses, store.owner)
	}
}
