package dbpool

import (
	"database/sql"
	"testing"

	_ "github.com/jackc/pgx/v5/stdlib"
)

func TestConfigureUsesDefaultAndValidOverride(t *testing.T) {
	db, err := sql.Open("pgx", "postgres://127.0.0.1:1/none")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	env := map[string]string{}
	getenv := func(key string) string { return env[key] }

	if got := Configure(db, getenv, 10); got != 10 || db.Stats().MaxOpenConnections != 10 {
		t.Fatalf("default = %d (stats %d), want 10", got, db.Stats().MaxOpenConnections)
	}
	env["HIRELOOP_DB_MAX_OPEN_CONNS"] = " 4 "
	if got := Configure(db, getenv, 10); got != 4 || db.Stats().MaxOpenConnections != 4 {
		t.Fatalf("override = %d, want 4", got)
	}
	for _, bad := range []string{"0", "-3", "abc", "1000"} {
		env["HIRELOOP_DB_MAX_OPEN_CONNS"] = bad
		if got := Configure(db, getenv, 10); got != 10 {
			t.Fatalf("invalid %q gave %d, want the default", bad, got)
		}
	}
}
