package main

import (
	"database/sql"
	"errors"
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
