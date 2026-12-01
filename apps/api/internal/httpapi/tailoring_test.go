package httpapi

import (
	"context"
	"hireloop/api/internal/resume"
	"net/http/httptest"
	"strings"
	"testing"
)

type snapshotFake struct {
	owner string
	calls int
}

func (s *snapshotFake) CreateJobSnapshot(_ context.Context, owner, app, text string, confirm bool) (resume.JobSnapshot, error) {
	s.owner = owner
	s.calls++
	return resume.JobSnapshot{ApplicationID: app, Text: text}, nil
}
func (s *snapshotFake) GetJobSnapshot(_ context.Context, owner, id string) (resume.JobSnapshot, error) {
	s.owner = owner
	return resume.JobSnapshot{ID: id}, nil
}
func TestSnapshotRequiresConfirmationAndRejectsOwner(t *testing.T) {
	s := &snapshotFake{}
	for _, body := range []string{`{"application_id":"a","source":"paste","text":"x"}`, `{"application_id":"a","source":"paste","text":"x","confirm":true,"owner":"other"}`} {
		w := httptest.NewRecorder()
		r := httptest.NewRequest("POST", "/", strings.NewReader(body))
		writeJobSnapshotCreate(w, r, s, "verified")
		if w.Code != 400 || s.calls != 0 {
			t.Fatalf("status %d calls %d", w.Code, s.calls)
		}
	}
	w := httptest.NewRecorder()
	r := httptest.NewRequest("POST", "/", strings.NewReader(`{"application_id":"a","source":"paste","text":"x","confirm":true}`))
	writeJobSnapshotCreate(w, r, s, "verified")
	if w.Code != 201 || s.owner != "verified" {
		t.Fatalf("status %d owner %q", w.Code, s.owner)
	}
}
