package main

import (
	"net/http"
	"net/http/httptest"
	"testing"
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
