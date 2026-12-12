package main

import (
	"context"
	"database/sql"
	"errors"
	"io"
	"net"
	"net/http"
	"testing"
	"time"
)

func TestIntakePolicyFromEnvFailsClosed(t *testing.T) {
	cases := []struct {
		name     string
		value    string
		expected bool
	}{
		{"unset", "", true},
		{"enabled", "true", true},
		{"disabled", "false", false},
		{"invalid", "sometimes", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			policy := intakePolicyFromEnv(func(string) string { return tc.value })
			if policy.Enabled != tc.expected {
				t.Fatalf("enabled = %v, want %v", policy.Enabled, tc.expected)
			}
			if policy.Limit != 10 || policy.Window != time.Minute {
				t.Fatalf("rate limit = %d/%s", policy.Limit, policy.Window)
			}
		})
	}
}

func TestPrepareDatabaseStopsOnMigrationFailure(t *testing.T) {
	want := errors.New("migration failed")
	called := false
	db, err := prepareDatabase("postgres://example.invalid/test", func(*sql.DB) error { called = true; return want })
	if db != nil {
		t.Fatal("database returned after failed migration")
	}
	if !called || !errors.Is(err, want) {
		t.Fatalf("called=%v err=%v", called, err)
	}
}

func TestServeLetsInFlightRequestsFinishOnShutdown(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	started := make(chan struct{})
	server := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		close(started)
		time.Sleep(150 * time.Millisecond)
		_, _ = w.Write([]byte("done"))
	})}
	ctx, cancel := context.WithCancel(context.Background())
	served := make(chan error, 1)
	go func() { served <- serve(ctx, server, listener) }()

	response := make(chan string, 1)
	go func() {
		res, err := http.Get("http://" + listener.Addr().String() + "/")
		if err != nil {
			response <- "error: " + err.Error()
			return
		}
		defer res.Body.Close()
		body, _ := io.ReadAll(res.Body)
		response <- string(body)
	}()
	<-started
	cancel() // like SIGTERM while the request is still running
	if got := <-response; got != "done" {
		t.Fatalf("in-flight request got %q, want it to finish", got)
	}
	if err := <-served; err != nil {
		t.Fatalf("serve returned %v after a clean shutdown", err)
	}
	if _, err := http.Get("http://" + listener.Addr().String() + "/"); err == nil {
		t.Fatal("server still accepts connections after shutdown")
	}
}

func TestServerTimeoutsAreSet(t *testing.T) {
	if serverReadTimeout <= 0 || serverWriteTimeout <= serverReadTimeout/2 || serverIdleTimeout <= 0 || shutdownGrace <= 0 {
		t.Fatal("API server timeouts must all be positive")
	}
}
