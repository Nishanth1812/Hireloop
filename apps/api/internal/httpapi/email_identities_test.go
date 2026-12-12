package httpapi

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"hireloop/api/internal/emailidentities"
)

type emailIdentityRouteService struct {
	owner string
	item  emailidentities.Identity
	code  string
}

func (s *emailIdentityRouteService) List(_ context.Context, owner string) ([]emailidentities.Identity, error) {
	s.owner = owner
	return []emailidentities.Identity{s.item}, nil
}

func (s *emailIdentityRouteService) Add(_ context.Context, owner, email, label string) (emailidentities.Identity, error) {
	s.owner = owner
	s.item.EmailAddress, s.item.Label = email, label
	return s.item, nil
}

func (s *emailIdentityRouteService) Resend(_ context.Context, owner, id string) (emailidentities.Identity, error) {
	s.owner = owner
	s.item.ID = id
	return s.item, nil
}

func (s *emailIdentityRouteService) Verify(_ context.Context, owner, id, code string) (emailidentities.Identity, error) {
	s.owner, s.code = owner, code
	s.item.ID = id
	s.item.Verified = true
	now := time.Now().UTC()
	s.item.VerifiedAt = &now
	return s.item, nil
}

func TestEmailIdentityRoutesUseVerifiedSessionOwner(t *testing.T) {
	now := time.Now()
	token, key := signTestRS256(t, now, map[string]any{"sub": "clerk-email-owner"}, "kid-1")
	verifier := clerkVerifierForTest(t, now, key)
	service := &emailIdentityRouteService{item: emailidentities.Identity{
		ID: "00000000-0000-0000-0000-000000000031", CreatedAt: now.UTC(),
	}}
	mapper := testMapper{bindings: map[string]string{"clerk-email-owner": "bound-account-owner"}}
	handler := newHandlerWithProvider(verifier, mapper, &isolationStore{}, nil, nil, nil,
		nil, nil, nil, IntakePolicy{}, nil, nil, nil, service, nil, nil, nil)

	unauthorized := httptest.NewRecorder()
	handler.ServeHTTP(unauthorized, httptest.NewRequest(http.MethodGet, "/api/account/email-identities", nil))
	if unauthorized.Code != http.StatusUnauthorized {
		t.Fatalf("unauthorized status = %d, want 401", unauthorized.Code)
	}
	if service.owner != "" {
		t.Fatalf("unauthenticated request reached identity service for %q", service.owner)
	}

	created := requireAuth(t, handler, http.MethodPost, "/api/account/email-identities", token,
		`{"email_address":"person@example.com","label":"Personal"}`)
	if created.Code != http.StatusCreated {
		t.Fatalf("create status = %d, body = %s", created.Code, created.Body.String())
	}
	if service.owner != "bound-account-owner" {
		t.Fatalf("create owner = %q, want verified session mapping", service.owner)
	}
	if !strings.Contains(created.Body.String(), `"email_address":"person@example.com"`) || strings.Contains(created.Body.String(), "verification_code") {
		t.Fatalf("unexpected create response: %s", created.Body.String())
	}

	verified := requireAuth(t, handler, http.MethodPost,
		"/api/account/email-identities/00000000-0000-0000-0000-000000000031/verify", token,
		`{"code":"a-random-code"}`)
	if verified.Code != http.StatusOK || service.owner != "bound-account-owner" || service.code != "a-random-code" {
		t.Fatalf("verify status = %d, owner = %q, code = %q, body = %s", verified.Code, service.owner, service.code, verified.Body.String())
	}

	listed := requireAuth(t, handler, http.MethodGet, "/api/account/email-identities", token, "")
	if listed.Code != http.StatusOK || service.owner != "bound-account-owner" {
		t.Fatalf("list status = %d, owner = %q, body = %s", listed.Code, service.owner, listed.Body.String())
	}
}
