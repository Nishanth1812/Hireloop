package migrations

import (
	"strings"
	"testing"
)

// The event ledger keeps the task link after its evidence is deleted. It must
// stay a plain uuid: ON DELETE SET NULL would update events during account
// erasure, which the deletion guard rejects.
func TestEventTaskMigrationBackfillsWithoutAForeignKey(t *testing.T) {
	applied := migrationStatements(t, 36)
	for _, fragment := range []string{"ADD COLUMN task_id uuid;", "SET task_id = p.task_id", "LIMIT 50000"} {
		if !strings.Contains(applied, fragment) {
			t.Errorf("migration 036 is missing %q", fragment)
		}
	}
	if strings.Contains(applied, "REFERENCES") {
		t.Error("application_events.task_id must not be a foreign key")
	}
}
