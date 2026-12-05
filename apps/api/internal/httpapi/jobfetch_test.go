package httpapi

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"hireloop/api/internal/applications"
	"hireloop/api/internal/resume"
)

type snapshotApplicationFake struct {
	application applications.Application
	owner       string
	id          string
	calls       int
}

func (f *snapshotApplicationFake) Get(_ context.Context, owner, id string) (applications.Application, error) {
	f.owner, f.id, f.calls = owner, id, f.calls+1
	return f.application, nil
}

type snapshotStoreFake struct {
	owner, applicationID, sourceURL, text string
	confirm                               bool
	calls                                 int
}

func (f *snapshotStoreFake) CreateJobSnapshot(_ context.Context, owner, applicationID, text string, confirm bool) (resume.JobSnapshot, error) {
	f.owner, f.applicationID, f.text, f.confirm = owner, applicationID, text, confirm
	f.calls++
	return resume.JobSnapshot{ID: testSnapshotID, ApplicationID: applicationID, Text: text, SourceKind: "paste"}, nil
}

func (f *snapshotStoreFake) CreateFetchedJobSnapshot(_ context.Context, owner, applicationID, sourceURL, text string, confirm bool) (resume.JobSnapshot, error) {
	f.owner, f.applicationID, f.sourceURL, f.text, f.confirm = owner, applicationID, sourceURL, text, confirm
	f.calls++
	return resume.JobSnapshot{ID: testSnapshotID, ApplicationID: applicationID, SourceKind: "application_url", SourceURL: sourceURL, Text: text}, nil
}

func (f *snapshotStoreFake) GetJobSnapshot(context.Context, string, string) (resume.JobSnapshot, error) {
	return resume.JobSnapshot{}, errors.New("unused")
}

type snapshotFetcherFake struct {
	owner string
	url   string
	text  string
	err   error
	calls int
}

func (f *snapshotFetcherFake) FetchForOwner(_ context.Context, owner, url string) (string, error) {
	f.owner, f.url, f.calls = owner, url, f.calls+1
	return f.text, f.err
}

func (f *snapshotFetcherFake) Enabled() bool { return true }

func TestWriteJobSnapshotCreateFetchesSavedApplicationURLAfterConfirmation(t *testing.T) {
	store := &snapshotStoreFake{}
	apps := &snapshotApplicationFake{application: applications.Application{ID: testApplicationID, URL: "https://jobs.example/saved-role"}}
	fetcher := &snapshotFetcherFake{text: "Fetched role text"}
	body := `{"application_id":"` + testApplicationID + `","source":"application_url","confirm":true}`
	w := httptest.NewRecorder()
	r := httptest.NewRequest("POST", "/api/resume/jobs/snapshot", strings.NewReader(body))
	writeJobSnapshotCreate(w, r, store, apps, fetcher, "verified-owner")
	if w.Code != 201 || apps.owner != "verified-owner" || apps.id != testApplicationID || apps.calls != 1 || fetcher.owner != "verified-owner" || fetcher.url != "https://jobs.example/saved-role" || fetcher.calls != 1 {
		t.Fatalf("status=%d app=%+v fetch=%+v body=%s", w.Code, apps, fetcher, w.Body.String())
	}
	if store.owner != "verified-owner" || store.applicationID != testApplicationID || store.sourceURL != apps.application.URL || store.text != "Fetched role text" || !store.confirm || store.calls != 1 {
		t.Fatalf("snapshot store args = %+v", store)
	}
}

func TestWriteJobSnapshotCreateReturns429WhenJobFetchBusy(t *testing.T) {
	store := &snapshotStoreFake{}
	apps := &snapshotApplicationFake{application: applications.Application{ID: testApplicationID, URL: "https://jobs.example/saved-role"}}
	fetcher := &snapshotFetcherFake{err: resume.ErrJobFetchBusy}
	body := `{"application_id":"` + testApplicationID + `","source":"application_url","confirm":true}`
	w := httptest.NewRecorder()
	r := httptest.NewRequest("POST", "/api/resume/jobs/snapshot", strings.NewReader(body))
	writeJobSnapshotCreate(w, r, store, apps, fetcher, "verified-owner")
	if w.Code != http.StatusTooManyRequests || fetcher.owner != "verified-owner" || fetcher.calls != 1 || store.calls != 0 {
		t.Fatalf("status=%d fetch=%+v store calls=%d body=%s", w.Code, fetcher, store.calls, w.Body.String())
	}
}

func TestWriteJobSnapshotCreateRejectsUnconfirmedDisabledAndClientURLFetch(t *testing.T) {
	for _, tc := range []struct {
		name    string
		body    string
		fetcher *snapshotFetcherFake
		want    int
	}{
		{name: "confirmation required", body: `{"application_id":"` + testApplicationID + `","source":"application_url","confirm":false}`, fetcher: &snapshotFetcherFake{}, want: 400},
		{name: "fetch disabled", body: `{"application_id":"` + testApplicationID + `","source":"application_url","confirm":true}`, fetcher: nil, want: 503},
		{name: "client url rejected", body: `{"application_id":"` + testApplicationID + `","source":"application_url","url":"https://attacker.example/","confirm":true}`, fetcher: &snapshotFetcherFake{}, want: 400},
	} {
		t.Run(tc.name, func(t *testing.T) {
			store := &snapshotStoreFake{}
			apps := &snapshotApplicationFake{application: applications.Application{ID: testApplicationID, URL: "https://jobs.example/saved-role"}}
			w := httptest.NewRecorder()
			r := httptest.NewRequest("POST", "/api/resume/jobs/snapshot", strings.NewReader(tc.body))
			var fetcher jobDescriptionFetcher
			if tc.fetcher != nil {
				fetcher = tc.fetcher
			}
			writeJobSnapshotCreate(w, r, store, apps, fetcher, "verified-owner")
			if w.Code != tc.want || store.calls != 0 {
				t.Fatalf("status=%d store calls=%d body=%s", w.Code, store.calls, w.Body.String())
			}
			if apps.calls != 0 {
				t.Fatalf("looked up application for rejected request: %+v", apps)
			}
			if tc.fetcher != nil && tc.fetcher.calls != 0 {
				t.Fatalf("fetched before request validation: %+v", tc.fetcher)
			}
		})
	}
}
