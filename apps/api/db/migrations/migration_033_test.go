package migrations

import (
	"io"
	"strings"
	"testing"
)

func TestSavedJobURLSnapshotsMigrationIsHTTPSBoundedAndGuarded(t *testing.T) {
	applied := migrationStatements(t, 33)
	for _, fragment := range []string{
		"source_kind IN ('paste', 'application_url')",
		"source_url LIKE 'https://%'",
		"octet_length(source_url) <= 2000",
	} {
		if !strings.Contains(applied, fragment) {
			t.Errorf("migration 033 is missing %q", fragment)
		}
	}
	for _, forbidden := range []string{"DROP TABLE", "DELETE FROM"} {
		if strings.Contains(applied, forbidden) {
			t.Errorf("migration 033 must not remove data: %q", forbidden)
		}
	}

	source, err := NewSource()
	if err != nil {
		t.Fatal(err)
	}
	defer source.Close()
	reader, _, err := source.ReadDown(33)
	if err != nil {
		t.Fatalf("migration 033 must have a down migration: %v", err)
	}
	defer reader.Close()
	down, err := io.ReadAll(reader)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(down), "cannot roll back URL snapshot support while fetched snapshots exist") {
		t.Error("migration 033 rollback must refuse to discard fetched snapshots")
	}
}
