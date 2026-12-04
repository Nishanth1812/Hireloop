package migrations

import (
	"io"
	"strings"
	"testing"
)

// TestDiscoveryMigrationIsRegistryFirstAndGuarded pins the Phase 4 schema: the
// source registry starts empty and cannot enable a source without its written
// compliance evidence, owner tables carry the deletion guard, and rollback
// refuses to discard discovery data.
func TestDiscoveryMigrationIsRegistryFirstAndGuarded(t *testing.T) {
	applied := migrationStatements(t, 34)
	for _, fragment := range []string{
		"enabled boolean NOT NULL DEFAULT false",
		"NOT enabled OR (",
		"permission_reference IS NOT NULL",
		"terms_url LIKE 'https://%'",
		"freshness_sla_seconds IS NOT NULL",
		"cost_assessment_ref IS NOT NULL",
		"rate_limit IS NOT NULL",
		"health_state IN ('healthy', 'degraded', 'removed')",
		"listing_url LIKE 'https://%'",
		"UNIQUE (source_id, content_hash)",
		"UNIQUE (user_id, listing_id)",
		"application_id uuid NOT NULL REFERENCES public.applications(id) ON DELETE CASCADE",
		"CREATE TRIGGER account_deletion_guard",
	} {
		if !strings.Contains(applied, fragment) {
			t.Errorf("migration 034 is missing %q", fragment)
		}
	}
	for _, forbidden := range []string{"DROP TABLE", "DELETE FROM", "DROP COLUMN"} {
		if strings.Contains(applied, forbidden) {
			t.Errorf("migration 034 up must not remove data: %q", forbidden)
		}
	}

	source, err := NewSource()
	if err != nil {
		t.Fatal(err)
	}
	defer source.Close()
	reader, _, err := source.ReadDown(34)
	if err != nil {
		t.Fatalf("migration 034 must have a down migration: %v", err)
	}
	defer reader.Close()
	down, err := io.ReadAll(reader)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(down), "refusing to roll back discovery data") {
		t.Error("migration 034 rollback must refuse to discard discovery data")
	}
}
