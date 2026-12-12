package main

import (
	"context"
	"database/sql"
	"errors"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"

	"hireloop/api/db/migrations"
	"hireloop/api/internal/accounts"
	"hireloop/api/internal/applications"
	"hireloop/api/internal/clerk"
	"hireloop/api/internal/contacts"
	"hireloop/api/internal/dbpool"
	"hireloop/api/internal/discovery"
	"hireloop/api/internal/emailidentities"
	"hireloop/api/internal/httpapi"
	"hireloop/api/internal/identities"
	"hireloop/api/internal/intake"
	"hireloop/api/internal/reminders"
	"hireloop/api/internal/resend"
	"hireloop/api/internal/resume"
	"hireloop/api/internal/tasks"

	_ "github.com/jackc/pgx/v5/stdlib"
)

func main() {
	var store applications.Store
	var taskStore tasks.Store
	var taskDBStore tasks.PostgresStore
	var reminderStore *reminders.Store
	var intakeStore intake.Store
	var resumeStore resume.Store
	var db *sql.DB
	if databaseURL := os.Getenv("DATABASE_URL"); databaseURL != "" {
		var err error
		db, err = prepareDatabase(databaseURL, migrations.Apply)
		if err != nil {
			log.Fatal("database initialization or migration failed; check database configuration and migration state")
		}
		defer db.Close()
		reminderStore = &reminders.Store{DB: db}
		store = applications.PostgresStore{DB: db, Jobs: reminderStore}
		taskDBStore = tasks.PostgresStore{DB: db, Jobs: reminderStore}
		taskStore = taskDBStore
		// The review store shares the task store so an approval commits the
		// event, task and reminder jobs in one transaction.
		intakeStore = &intake.PostgresStore{DB: db, Tasks: &taskDBStore}
		resumeStore = &resume.PostgresStore{DB: db}
	}

	// Clerk authentication (migration target). Supabase remains the database.
	// Configure CLERK_JWKS_URL and CLERK_ISSUER to verify Clerk session tokens.
	// CLERK_ISSUER is the instance's Frontend API origin. Clerk session tokens
	// carry no audience by default, so there is no audience to configure (the
	// app ID is not the audience). CLERK_AUTHORIZED_PARTIES optionally lists
	// the origins (comma separated) permitted to mint tokens, matched against
	// the token's `azp` claim. Authentication fails closed when Clerk is unset.
	var clerkVerifier *clerk.Verifier
	issuer, jwksURL := os.Getenv("CLERK_ISSUER"), os.Getenv("CLERK_JWKS_URL")
	if (issuer == "") != (jwksURL == "") {
		log.Fatal("CLERK_ISSUER and CLERK_JWKS_URL must be configured together")
	}
	if jwksURL != "" {
		var err error
		clerkVerifier, err = clerk.NewVerifier(issuer, jwksURL)
		if err != nil {
			log.Fatalf("invalid Clerk configuration: %v", err)
		}
		if parties := os.Getenv("CLERK_AUTHORIZED_PARTIES"); parties != "" {
			for _, party := range strings.Split(parties, ",") {
				if party = strings.TrimSpace(party); party != "" {
					clerkVerifier.AuthorizedParties = append(clerkVerifier.AuthorizedParties, party)
				}
			}
		}
	}

	// Identity mapping: binds each verified Clerk subject to its existing
	// Supabase auth.users owner. Only built when a database is configured.
	var identityMapper identities.Mapper
	if db != nil {
		identityMapper = identities.PostgresMapper{DB: db}
	}

	// Account lifecycle. The same server-side Clerk client supplies the
	// verified primary email at export time and performs ban/delete at
	// deletion. Without CLERK_SECRET_KEY, export returns 503 rather than using
	// an unverified email; deletion still erases locally and stays pending.
	var accountStore *accounts.Store
	var accountClerk *clerk.BackendClient
	if db != nil {
		accountStore = &accounts.Store{DB: db}
		if client, err := clerk.NewBackendClient(os.Getenv("CLERK_SECRET_KEY")); err == nil {
			accountClerk = client
			accountStore.VerifiedEmail = client.VerifiedPrimaryEmail
		} else {
			log.Printf("Clerk backend unavailable; export is disabled and account deletions stay pending: %v", err)
			accountStore.VerifiedEmail = func(context.Context, string) (string, error) {
				return "", errors.New("clerk: backend API key is not configured")
			}
		}
	}

	address := os.Getenv("HIRELOOP_API_ADDR")
	if address == "" {
		address = "127.0.0.1:8080"
	}

	// Resend webhook receiver: verifies Svix signatures over the raw body.
	// Fail closed when no signing secret is configured (the route then
	// returns 503 instead of accepting events).
	var webhookVerifier *resend.WebhookVerifier
	if secret := strings.TrimSpace(os.Getenv("RESEND_WEBHOOK_SECRET")); secret != "" {
		v, err := resend.NewWebhookVerifier(secret)
		if err != nil {
			log.Fatalf("invalid Resend webhook secret: %v", err)
		}
		webhookVerifier = v
	}

	// Manual capture has a process-level kill switch and a per-owner rate
	// limit. HIRELOOP_INTAKE_ENABLED=false disables capture on the next
	// process start; it is not an instant runtime switch because this codebase
	// has no global dynamic settings store. Invalid values fail closed.
	intakePolicy := intakePolicyFromEnv(os.Getenv)
	var aliases *intake.PostgresAliasStore
	if db != nil {
		aliases = &intake.PostgresAliasStore{DB: db, Domain: strings.ToLower(strings.TrimSpace(os.Getenv("INTAKE_DOMAIN")))}
	}
	var signingKeys []string
	if raw := strings.TrimSpace(os.Getenv("INTAKE_WORKER_SIGNING_KEYS")); raw != "" {
		signingKeys = strings.Split(raw, ",")
	}
	tailoringProvider := resume.ProviderFromConfig(os.Getenv("HIRELOOP_TAILORING_PROVIDER"))
	// Job discovery is off unless HIRELOOP_DISCOVERY_ENABLED parses as true.
	// The source registry is compiled in and empty, so enabling this alone
	// fetches nothing and the API reports that no sources are configured.
	var discoveryStore discovery.Store
	if enabled, _ := strconv.ParseBool(os.Getenv("HIRELOOP_DISCOVERY_ENABLED")); enabled && db != nil {
		discoveryStore = discovery.PostgresStore{DB: db}
	}
	var contactStore contacts.Store
	if db != nil {
		contactStore = contacts.PostgresStore{DB: db}
	}
	// URL fetching stays disabled when the allowlist is empty or invalid.
	jobFetcher, fetcherErr := resume.NewJobFetcher(strings.Split(os.Getenv("HIRELOOP_JOB_FETCH_ALLOWLIST"), ","))
	if fetcherErr != nil {
		log.Printf("invalid HIRELOOP_JOB_FETCH_ALLOWLIST; saved-link fetching is disabled")
		jobFetcher, _ = resume.NewJobFetcher(nil)
	}
	var emailIdentityService *emailidentities.Service
	if db != nil {
		var sender emailidentities.Sender
		apiKey := strings.TrimSpace(os.Getenv("RESEND_API_KEY"))
		if apiKey != "" {
			configured, err := resend.NewSender(apiKey, 0)
			if err == nil {
				sender = configured
			} else {
				log.Printf("application email identity verification unavailable: invalid Resend configuration")
			}
		}
		emailIdentityService = emailidentities.NewService(
			emailidentities.PostgresStore{DB: db}, sender, os.Getenv("RESEND_FROM"))
	}
	server := &http.Server{
		Addr: address,
		Handler: httpapi.New(httpapi.Deps{
			Clerk:           clerkVerifier,
			Identities:      identityMapper,
			Applications:    store,
			Tasks:           taskStore,
			Reminders:       reminderStore,
			Webhooks:        webhookVerifier,
			Accounts:        accountStore,
			ClerkDeleter:    accountClerk,
			Intake:          intakeStore,
			IntakePolicy:    &intakePolicy,
			Resume:          resumeStore,
			Aliases:         aliases,
			IntakeDomain:    os.Getenv("INTAKE_DOMAIN"),
			SigningSecrets:  signingKeys,
			Provider:        tailoringProvider,
			EmailIdentities: emailIdentityService,
			JobFetcher:      jobFetcher,
			Discovery:       discoveryStore,
			Contacts:        contactStore,
		}),
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       serverReadTimeout,
		WriteTimeout:      serverWriteTimeout,
		IdleTimeout:       serverIdleTimeout,
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	log.Printf("Hireloop API listening on http://%s", server.Addr)
	listener, err := net.Listen("tcp", server.Addr)
	if err != nil {
		log.Fatal(err)
	}
	if err := serve(ctx, server, listener); err != nil {
		log.Fatal(err)
	}
	log.Printf("Hireloop API stopped")
}

const (
	// apiMaxOpenConns is the default pool size; HIRELOOP_DB_MAX_OPEN_CONNS
	// overrides it.
	apiMaxOpenConns = 10
	// The body limit is 1 MiB (CSV import), so 60s is generous even on a slow
	// connection; writes include the slowest handler (a 10s job fetch).
	serverReadTimeout  = 60 * time.Second
	serverWriteTimeout = 90 * time.Second
	serverIdleTimeout  = 120 * time.Second
	// shutdownGrace lets in-flight requests, such as a CSV confirmation or a
	// proposal approval, finish before the process exits.
	shutdownGrace = 20 * time.Second
)

// serve runs the server until ctx is canceled, then stops accepting new
// connections and waits up to shutdownGrace for in-flight requests.
func serve(ctx context.Context, server *http.Server, listener net.Listener) error {
	errs := make(chan error, 1)
	go func() { errs <- server.Serve(listener) }()
	select {
	case err := <-errs:
		if errors.Is(err, http.ErrServerClosed) {
			return nil
		}
		return err
	case <-ctx.Done():
	}
	shutdownCtx, cancel := context.WithTimeout(context.Background(), shutdownGrace)
	defer cancel()
	if err := server.Shutdown(shutdownCtx); err != nil {
		return err
	}
	if err := <-errs; err != nil && !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}

func intakePolicyFromEnv(getenv func(string) string) httpapi.IntakePolicy {
	policy := httpapi.IntakePolicy{Enabled: true, Limit: 10, Window: time.Minute}
	if raw := strings.TrimSpace(getenv("HIRELOOP_INTAKE_ENABLED")); raw != "" {
		enabled, err := strconv.ParseBool(raw)
		if err != nil || !enabled {
			policy.Enabled = false
			if err != nil {
				log.Printf("invalid HIRELOOP_INTAKE_ENABLED; intake capture is disabled")
			}
		}
	}
	return policy
}

func prepareDatabase(databaseURL string, apply func(*sql.DB) error) (*sql.DB, error) {
	db, err := sql.Open("pgx", databaseURL)
	if err != nil {
		return nil, err
	}
	dbpool.Configure(db, os.Getenv, apiMaxOpenConns)
	if err := apply(db); err != nil {
		db.Close()
		return nil, err
	}
	return db, nil
}
