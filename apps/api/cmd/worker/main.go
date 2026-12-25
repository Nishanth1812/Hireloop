// Command worker claims due reminder jobs for Hireloop and dispatches them
// through the delivery-adapter boundary.
//
// Real sending is opt-in: the worker runs without a dispatcher (jobs stay
// scheduled instead of being leased or exhausted) unless sending is
// explicitly enabled and fully configured: RESEND_ENABLED=true with
// RESEND_API_KEY and RESEND_FROM set.
//
// Retention cleanup runs automatically every hour (configurable via
// CleanupInterval in worker.Config) even when sending is disabled, so PII
// payloads and stale pending events are bounded in all deployments.
//
// Job discovery polling is opt-in and shares this process: it runs only when
// HIRELOOP_DISCOVERY_ENABLED parses as true, on
// HIRELOOP_DISCOVERY_POLL_INTERVAL (default 1h, minimum 5m). The compiled-in
// source registry is empty, so until a compliant source is registered with a
// complete compliance record the poller fetches nothing.
package main

import (
	"context"
	"database/sql"
	"errors"
	"log"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"hireloop/api/db/migrations"
	"hireloop/api/internal/accounts"
	"hireloop/api/internal/clerk"
	"hireloop/api/internal/dbpool"
	"hireloop/api/internal/discovery"
	"hireloop/api/internal/monitoring"
	"hireloop/api/internal/reminders"
	"hireloop/api/internal/resend"

	_ "github.com/jackc/pgx/v5/stdlib"
)

func main() {
	databaseURL := os.Getenv("DATABASE_URL")
	if databaseURL == "" {
		log.Fatal("DATABASE_URL is required for the reminder worker")
	}
	db, err := sql.Open("pgx", databaseURL)
	if err != nil {
		log.Fatalf("open database: %v", err)
	}
	defer db.Close()
	dbpool.Configure(db, os.Getenv, workerMaxOpenConns)
	if err := migrations.Apply(db); err != nil {
		log.Fatalf("database initialization or migration failed; check database configuration and migration state: %v", err)
	}

	clerkClient, clerkErr := clerk.NewBackendClient(os.Getenv("CLERK_SECRET_KEY"))
	if clerkErr != nil {
		log.Printf("Clerk backend client unavailable: %v", clerkErr)
	}

	store := &reminders.Store{DB: db}
	dispatcher := newResendDispatcher(store, clerkClient)

	// Pending account deletions are retried on every poll, independently of
	// email sending. Without CLERK_SECRET_KEY the capability is unavailable:
	// fail closed by reporting the outage on every tick instead of silently
	// dropping the retry. The tombstone keeps Hireloop access blocked.
	accountStore := &accounts.Store{DB: db}
	deletionRetry := func(context.Context) (int, error) {
		return 0, errors.New("CLERK_SECRET_KEY is required to finish pending account deletions")
	}
	if clerkClient != nil {
		deletionRetry = func(ctx context.Context) (int, error) {
			return accounts.RetryPending(ctx, accountStore, clerkClient)
		}
	}

	worker := reminders.NewWorker(store, reminders.Config{
		Dispatcher:    dispatcher,
		DeletionRetry: deletionRetry,
	})
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	// Discovery polling shares the worker context, so shutdown cancels an
	// in-flight fetch. It stays off unless explicitly enabled; the registry
	// built here is the compiled-in empty one, which fetches nothing.
	var discoveryWG sync.WaitGroup
	if envBool(os.Getenv("HIRELOOP_DISCOVERY_ENABLED")) {
		interval := discovery.ParsePollInterval(os.Getenv("HIRELOOP_DISCOVERY_POLL_INTERVAL"))
		poller := &discovery.Poller{
			Registry:  discovery.NewRegistry(nil, nil),
			Publisher: discovery.PostgresStore{DB: db},
			Interval:  interval,
		}
		discoveryWG.Add(1)
		go func() {
			defer discoveryWG.Done()
			_ = poller.Run(ctx)
		}()
		log.Printf("discovery polling enabled interval=%s", interval)
	}
	healthServer := &http.Server{Addr: ":8081", Handler: workerHealthHandler(worker), ReadHeaderTimeout: 5 * time.Second}
	go func() {
		if err := healthServer.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			log.Printf("event=worker_health_server_failed")
		}
	}()
	defer healthServer.Close()
	if dispatcher == nil {
		log.Printf("Hireloop reminder worker running with sending disabled: set RESEND_ENABLED=true with RESEND_API_KEY and RESEND_FROM to dispatch")
	} else {
		log.Printf("Hireloop reminder worker running; real sending is enabled")
	}
	if err := worker.Run(ctx); err != nil && !errors.Is(err, context.Canceled) {
		log.Fatal(err)
	}
	discoveryWG.Wait()
	log.Printf("Hireloop reminder worker stopped")
}

// workerMaxOpenConns is the worker's default pool size: one poll loop, cleanup,
// deletion retries and discovery never need more.
const workerMaxOpenConns = 4

func workerHealthHandler(worker interface{ Alive() bool }) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /health", func(w http.ResponseWriter, _ *http.Request) {
		if !worker.Alive() {
			http.Error(w, "worker heartbeat stale", http.StatusServiceUnavailable)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	})
	mux.Handle("GET /internal/metrics", monitoring.Handler())
	return mux
}

// newResendDispatcher returns the Resend dispatcher when real sending is
// explicitly enabled and fully configured; nil otherwise. A nil dispatcher
// makes the worker idle (Worker.Ready is false): a missing provider must
// not lease or exhaust jobs.
func newResendDispatcher(store *reminders.Store, clerkClient *clerk.BackendClient) reminders.Dispatcher {
	if !envBool(os.Getenv("RESEND_ENABLED")) {
		return nil
	}
	apiKey := strings.TrimSpace(os.Getenv("RESEND_API_KEY"))
	from := strings.TrimSpace(os.Getenv("RESEND_FROM"))
	if apiKey == "" || from == "" {
		log.Printf("Resend sending is enabled but incompletely configured; leaving jobs scheduled")
		return nil
	}
	sender, err := resend.NewSender(apiKey, 0)
	if err != nil {
		log.Printf("Resend sending unavailable: %v", err)
		return nil
	}
	if clerkClient == nil {
		log.Printf("Resend sending unavailable: CLERK_SECRET_KEY is required")
		return nil
	}
	return reminders.NewResendDispatcher(store, sender, from, reminders.NewOwnerEmailResolver(store.DB, clerkClient))
}

// envBool parses a boolean env value; empty or unparsable means false.
func envBool(value string) bool {
	parsed, err := strconv.ParseBool(strings.TrimSpace(value))
	return err == nil && parsed
}
