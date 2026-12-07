// Package monitoring exposes redacted event counters and worker heartbeats.
package monitoring

import (
	"encoding/json"
	"net/http"
	"sync"
	"time"
)

var state = struct {
	sync.RWMutex
	counters   map[string]uint64
	heartbeats map[string]time.Time
}{
	counters:   make(map[string]uint64),
	heartbeats: make(map[string]time.Time),
}

// Count increments a counter named by a fixed event identifier.
func Count(event string) {
	state.Lock()
	state.counters[event]++
	state.Unlock()
}

// Heartbeat records the wall-clock time of a worker poll and increments its
// heartbeat counter.
func Heartbeat(worker string, at time.Time) {
	state.Lock()
	state.heartbeats[worker] = at.UTC()
	state.counters[worker+"_heartbeat"]++
	state.Unlock()
}

// Alive reports whether a worker has emitted a heartbeat within maxAge.
func Alive(worker string, now time.Time, maxAge time.Duration) bool {
	state.RLock()
	last, ok := state.heartbeats[worker]
	state.RUnlock()
	if !ok || maxAge <= 0 {
		return false
	}
	age := now.Sub(last)
	return age >= 0 && age <= maxAge
}

// Snapshot returns only stable counters and heartbeat timestamps.
func Snapshot() (map[string]uint64, map[string]time.Time) {
	state.RLock()
	defer state.RUnlock()
	counters := make(map[string]uint64, len(state.counters))
	for name, count := range state.counters {
		counters[name] = count
	}
	heartbeats := make(map[string]time.Time, len(state.heartbeats))
	for worker, at := range state.heartbeats {
		heartbeats[worker] = at
	}
	return counters, heartbeats
}

// Handler serves the redacted process-local counters for internal scraping.
func Handler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		counters, heartbeats := Snapshot()
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Cache-Control", "no-store")
		_ = json.NewEncoder(w).Encode(struct {
			Counters   map[string]uint64    `json:"counters"`
			Heartbeats map[string]time.Time `json:"heartbeats"`
		}{Counters: counters, Heartbeats: heartbeats})
	})
}
