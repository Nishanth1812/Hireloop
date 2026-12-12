// Package dbpool bounds a process's PostgreSQL connection pool. The Supabase
// session pooler and a small Compose database both cap connections, and an
// unbounded database/sql pool can exhaust that cap during a burst, turning
// every route into a 503.
package dbpool

import (
	"database/sql"
	"log"
	"strconv"
	"strings"
	"time"
)

const (
	maxLifetime = 30 * time.Minute
	maxIdleTime = 5 * time.Minute
)

// Configure applies the pool bounds. maxOpen comes from HIRELOOP_DB_MAX_OPEN_CONNS
// when it holds a positive integer, otherwise defaultOpen. Idle connections are
// capped at half of that (at least one), and connections are recycled so a
// pooler failover or credential rotation is picked up.
func Configure(db *sql.DB, getenv func(string) string, defaultOpen int) int {
	maxOpen := defaultOpen
	if raw := strings.TrimSpace(getenv("HIRELOOP_DB_MAX_OPEN_CONNS")); raw != "" {
		if parsed, err := strconv.Atoi(raw); err == nil && parsed > 0 && parsed <= 200 {
			maxOpen = parsed
		} else {
			log.Printf("invalid HIRELOOP_DB_MAX_OPEN_CONNS; using %d", defaultOpen)
		}
	}
	idle := maxOpen / 2
	if idle < 1 {
		idle = 1
	}
	db.SetMaxOpenConns(maxOpen)
	db.SetMaxIdleConns(idle)
	db.SetConnMaxLifetime(maxLifetime)
	db.SetConnMaxIdleTime(maxIdleTime)
	return maxOpen
}
