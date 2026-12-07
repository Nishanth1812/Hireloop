package monitoring

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestAliveRequiresRecentHeartbeat(t *testing.T) {
	now := time.Now()
	if Alive("test-worker-alive", now, time.Minute) {
		t.Fatal("worker without a heartbeat must not be alive")
	}
	Heartbeat("test-worker-alive", now)
	if !Alive("test-worker-alive", now.Add(30*time.Second), time.Minute) {
		t.Fatal("recent heartbeat must be alive")
	}
	if Alive("test-worker-alive", now.Add(2*time.Minute), time.Minute) {
		t.Fatal("stale heartbeat must not be alive")
	}
	if Alive("test-worker-alive", now, 0) {
		t.Fatal("non-positive max age must not be alive")
	}
}

func TestHandlerExposesOnlyCountersAndHeartbeats(t *testing.T) {
	Count("test_event")
	Heartbeat("test-worker-handler", time.Now())
	response := httptest.NewRecorder()
	Handler().ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/internal/metrics", nil))
	if response.Code != http.StatusOK || response.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("metrics response = %d %q", response.Code, response.Header().Get("Cache-Control"))
	}
	var body struct {
		Counters   map[string]uint64          `json:"counters"`
		Heartbeats map[string]json.RawMessage `json:"heartbeats"`
	}
	if err := json.NewDecoder(response.Body).Decode(&body); err != nil {
		t.Fatal(err)
	}
	if body.Counters["test_event"] < 1 || body.Counters["test-worker-handler_heartbeat"] < 1 {
		t.Fatalf("counters = %v", body.Counters)
	}
	if _, ok := body.Heartbeats["test-worker-handler"]; !ok {
		t.Fatalf("heartbeats = %v", body.Heartbeats)
	}
}
