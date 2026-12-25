package main

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"hireloop/api/internal/clerk"
	"hireloop/api/internal/reminders"
)

type testWorkerHealth bool

func (w testWorkerHealth) Alive() bool { return bool(w) }

func TestWorkerHealthEndpointUsesHeartbeatState(t *testing.T) {
	handler := workerHealthHandler(testWorkerHealth(false))
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/health", nil))
	if response.Code != http.StatusServiceUnavailable {
		t.Fatalf("stale worker health = %d, want 503", response.Code)
	}

	handler = workerHealthHandler(testWorkerHealth(true))
	response = httptest.NewRecorder()
	handler.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/health", nil))
	if response.Code != http.StatusNoContent {
		t.Fatalf("live worker health = %d, want 204", response.Code)
	}
}

func TestNewResendDispatcherUsesSharedClerkClient(t *testing.T) {
	store := &reminders.Store{}
	t.Setenv("RESEND_ENABLED", "true")
	t.Setenv("RESEND_API_KEY", "re_test_key")
	t.Setenv("RESEND_FROM", "Hireloop <noreply@example.test>")

	if d := newResendDispatcher(store, nil); d != nil {
		t.Fatal("expected nil dispatcher when shared Clerk client is nil")
	}

	client, err := clerk.NewBackendClient("sk_test_key")
	if err != nil {
		t.Fatal(err)
	}
	if d := newResendDispatcher(store, client); d == nil {
		t.Fatal("expected non-nil dispatcher with shared Clerk client")
	}

	t.Setenv("RESEND_ENABLED", "false")
	if d := newResendDispatcher(store, client); d != nil {
		t.Fatal("expected nil dispatcher when RESEND_ENABLED is false")
	}
}
