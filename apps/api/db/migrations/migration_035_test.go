package migrations

import (
	"io"
	"strings"
	"testing"
)

// TestContactsMigrationIsAdditiveGuardedAndRefusesDataLoss pins the contacts
// schema: bounded text, cascade with the application, the deletion guard and
// RLS like every owner table, and a rollback that refuses to drop contacts.
func TestContactsMigrationIsAdditiveGuardedAndRefusesDataLoss(t *testing.T) {
	applied := migrationStatements(t, 35)
	for _, fragment := range []string{
		"CREATE TABLE public.application_contacts",
		"application_id uuid NOT NULL REFERENCES public.applications(id) ON DELETE CASCADE",
		"length(trim(name)) BETWEEN 1 AND 120",
		"length(notes) <= 1000",
		"ENABLE ROW LEVEL SECURITY",
		"CREATE TRIGGER account_deletion_guard",
	} {
		if !strings.Contains(applied, fragment) {
			t.Errorf("migration 035 is missing %q", fragment)
		}
	}
	for _, forbidden := range []string{"DROP TABLE", "DELETE FROM", "DROP COLUMN", "ALTER TABLE public.applications"} {
		if strings.Contains(applied, forbidden) {
			t.Errorf("migration 035 up must not remove or alter existing data: %q", forbidden)
		}
	}

	source, err := NewSource()
	if err != nil {
		t.Fatal(err)
	}
	defer source.Close()
	reader, _, err := source.ReadDown(35)
	if err != nil {
		t.Fatalf("migration 035 must have a down migration: %v", err)
	}
	defer reader.Close()
	down, err := io.ReadAll(reader)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(down), "refusing to roll back application_contacts") {
		t.Error("migration 035 rollback must refuse to discard contacts")
	}
}
