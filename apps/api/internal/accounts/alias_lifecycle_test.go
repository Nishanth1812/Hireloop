package accounts

import (
	"context"
	"strings"
	"testing"
)

func TestForwardingAliasExportAndDeletion(t *testing.T) {
	db := testDB(t)
	ctx := context.Background()
	f := seedOwner(t, ctx, db, "alias", false)
	hash := strings.Repeat("f", 64)
	if _, err := db.ExecContext(ctx, `INSERT INTO intake_aliases (user_id, token_hash, status) VALUES ($1, $2, 'active')`, f.supabaseID, hash); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = db.ExecContext(ctx, `DELETE FROM intake_aliases WHERE user_id = ANY($1::text[])`, f.owners)
	})
	s := &Store{DB: db}
	exported, err := s.Export(ctx, f.subject)
	if err != nil {
		t.Fatal(err)
	}
	if exported.SchemaVersion != ExportSchemaVersion || len(exported.ForwardingAliases) != 1 || exported.ForwardingAliases[0].Status != "active" {
		t.Fatalf("alias export: %+v", exported.ForwardingAliases)
	}
	if body := mustMarshalExport(t, exported); strings.Contains(body, hash) || strings.Contains(body, "token_hash") {
		t.Fatal("export leaked alias hash")
	}
	if _, err := s.Delete(ctx, f.subject); err != nil {
		t.Fatal(err)
	}
	var count int
	if err := db.QueryRowContext(ctx, `SELECT count(*) FROM intake_aliases WHERE user_id = ANY($1::text[])`, f.owners).Scan(&count); err != nil || count != 0 {
		t.Fatalf("remaining aliases %d: %v", count, err)
	}
	if _, err := db.ExecContext(ctx, `INSERT INTO intake_aliases (user_id, token_hash, status) VALUES ($1, $2, 'active')`, f.subject, hash); err == nil {
		t.Fatal("deleted owner created alias")
	}
}
