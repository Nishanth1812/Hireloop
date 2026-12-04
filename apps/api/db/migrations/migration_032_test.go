package migrations

import (
	"strings"
	"testing"
)

func TestIntakeRequestEventsMigrationIsBoundedAndProtected(t *testing.T) {
	applied := migrationStatements(t, 32)
	for _, fragment := range []string{
		"CREATE TABLE public.intake_request_events",
		"event_type IN ('rate_limit', 'signed_replay')",
		"CREATE UNIQUE INDEX intake_request_events_replay_hash_key",
		"ALTER TABLE public.intake_request_events ENABLE ROW LEVEL SECURITY",
		"CREATE TRIGGER account_deletion_guard",
		"LIMIT 1000",
		"interval '11 minutes'",
		"interval '1 hour'",
	} {
		if !strings.Contains(applied, fragment) {
			t.Errorf("migration 032 is missing %q", fragment)
		}
	}
	for _, forbidden := range []string{"request_body", "alias_token", "email_address", "DROP TABLE"} {
		if strings.Contains(applied, forbidden) {
			t.Errorf("migration 032 must not store request contents or remove data: %q", forbidden)
		}
	}

	raw := rawMigration(t, 32)
	if !strings.Contains(raw, "Rollback:") {
		// Down migration documents its data-loss guard in the first line.
		if !strings.Contains(raw, "Refuse rollback while request guard history exists") {
			t.Error("migration 032 must document its rollback protection")
		}
	}
	source, err := NewSource()
	if err != nil {
		t.Fatal(err)
	}
	defer source.Close()
	reader, _, err := source.ReadDown(32)
	if err != nil {
		t.Fatalf("migration 032 must have a down migration: %v", err)
	}
	defer reader.Close()
}
