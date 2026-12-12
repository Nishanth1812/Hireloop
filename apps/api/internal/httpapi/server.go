package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"time"

	"hireloop/api/internal/accounts"
	"hireloop/api/internal/applications"
	"hireloop/api/internal/clerk"
	"hireloop/api/internal/contacts"
	"hireloop/api/internal/discovery"
	"hireloop/api/internal/emailidentities"
	"hireloop/api/internal/identities"
	"hireloop/api/internal/intake"
	"hireloop/api/internal/monitoring"
	"hireloop/api/internal/reminders"
	"hireloop/api/internal/resend"
	"hireloop/api/internal/resume"
	"hireloop/api/internal/tasks"
)

// notificationSettingsStore is the notification-controls surface the HTTP
// layer uses; *reminders.Store implements it.
type notificationSettingsStore interface {
	RemindersEnabled(ctx context.Context, userID string) (bool, error)
	SetRemindersEnabled(ctx context.Context, userID string, enabled bool) error
	RecordWebhookEvent(ctx context.Context, eventID, eventEmailID, eventType string, tr reminders.Transition) (bool, error)
}

type taskReminderStatusStore interface {
	ListStatusForTasks(ctx context.Context, userID string, taskIDs []string) (map[string][]reminders.TaskStatus, error)
}

type emailIdentityService interface {
	List(context.Context, string) ([]emailidentities.Identity, error)
	Add(context.Context, string, string, string) (emailidentities.Identity, error)
	Resend(context.Context, string, string) (emailidentities.Identity, error)
	Verify(context.Context, string, string, string) (emailidentities.Identity, error)
}

// accountGate is the optional one-query form of the tombstone check plus the
// identity lookup. accounts.Store implements it.
type accountGate interface {
	Gate(ctx context.Context, subject string) (state accounts.Status, owner string, bound bool, err error)
}

type user struct {
	ID string `json:"id"`
	// Subject is the verified Clerk subject. It is the only owner id the
	// account lifecycle may use; ID may be a bound Supabase owner instead.
	Subject string `json:"-"`
	Email   string `json:"email"`
}

// applicationPage is the bounded list envelope. Items is one keyset page;
// Total and Counts describe every matching row so the UI never has to infer
// totals from a page, and never claims more or fewer results than the query
// returned. NextCursor is null on the last page. Total and Counts are left out
// only when the caller asked for counts=none.
type applicationPage struct {
	Items      []applications.Application `json:"items"`
	PageSize   int                        `json:"page_size"`
	Total      *int                       `json:"total,omitempty"`
	Counts     *applicationCounts         `json:"counts,omitempty"`
	NextCursor *string                    `json:"next_cursor"`
}

// applicationCounts describe the current filters except status, so the
// per-stage summary stays truthful while a status filter is applied.
type applicationCounts struct {
	Saved        int `json:"saved"`
	Applied      int `json:"applied"`
	Interviewing int `json:"interviewing"`
	Offer        int `json:"offer"`
	Accepted     int `json:"accepted"`
	Rejected     int `json:"rejected"`
	Withdrawn    int `json:"withdrawn"`
}

// NewHandler keeps the applications-only handler used by existing callers and
// tests. Production wires task routes through NewHandlerWithTasks.
func NewHandler(clerkVerifier *clerk.Verifier, identityMapper identities.Mapper, store applications.Store) http.Handler {
	return NewHandlerWithTasks(clerkVerifier, identityMapper, store, nil, nil, nil)
}

// NewHandlerWithResume is the production constructor for the Phase 3 backend
// foundations: reviewed master résumé and evidence library. The earlier
// constructors pass a nil résumé store, preserving their existing behavior and
// failing the new persistence routes closed with 503. Extraction is offline
// and works without a store.
func NewHandlerWithResume(clerkVerifier *clerk.Verifier, identityMapper identities.Mapper, store applications.Store, taskStore tasks.Store, reminderStore notificationSettingsStore, webhookVerifier *resend.WebhookVerifier, accountStore accounts.LifecycleStore, clerkDeleter accounts.ClerkDeleter, intakeStore intakeStore, policy IntakePolicy, resumeStore resumeStore) http.Handler {
	return newHandler(clerkVerifier, identityMapper, store, taskStore, reminderStore, webhookVerifier, accountStore, clerkDeleter, intakeStore, policy, resumeStore, nil)
}

// NewHandlerWithForwarding wires signed email intake and alias management.
func NewHandlerWithForwarding(clerkVerifier *clerk.Verifier, identityMapper identities.Mapper, store applications.Store, taskStore tasks.Store, reminderStore notificationSettingsStore, webhookVerifier *resend.WebhookVerifier, accountStore accounts.LifecycleStore, clerkDeleter accounts.ClerkDeleter, intakeStore intakeStore, policy IntakePolicy, resumeStore resumeStore, aliases aliasStore, domain string, secrets []string) http.Handler {
	return newHandler(clerkVerifier, identityMapper, store, taskStore, reminderStore, webhookVerifier, accountStore, clerkDeleter, intakeStore, policy, resumeStore, newForwarding(aliases, domain, secrets))
}

// NewHandlerWithForwardingAndTailoring adds the explicitly configured local
// provider to the production handler. A nil provider keeps generation closed.
func NewHandlerWithForwardingAndTailoring(clerkVerifier *clerk.Verifier, identityMapper identities.Mapper, store applications.Store, taskStore tasks.Store, reminderStore notificationSettingsStore, webhookVerifier *resend.WebhookVerifier, accountStore accounts.LifecycleStore, clerkDeleter accounts.ClerkDeleter, intakeStore intakeStore, policy IntakePolicy, resumeStore resumeStore, aliases aliasStore, domain string, secrets []string, provider resume.Provider, emailIdentities emailIdentityService, jobFetcher *resume.JobFetcher, discoveryStore discovery.Store, contactStore contacts.Store) http.Handler {
	return newHandlerWithProvider(clerkVerifier, identityMapper, store, taskStore, reminderStore, webhookVerifier, accountStore, clerkDeleter, intakeStore, policy, resumeStore, newForwarding(aliases, domain, secrets), provider, emailIdentities, jobFetcher, discoveryStore, contactStore)
}

func NewHandlerWithTasks(clerkVerifier *clerk.Verifier, identityMapper identities.Mapper, store applications.Store, taskStore tasks.Store, reminderStore notificationSettingsStore, webhookVerifier *resend.WebhookVerifier) http.Handler {
	return newHandler(clerkVerifier, identityMapper, store, taskStore, reminderStore, webhookVerifier, nil, nil, nil, defaultIntakePolicy(), nil, nil)
}

// NewHandlerWithAccount is the production constructor. It adds the account
// export/deletion routes, manual intake capture, and the tombstone guard on
// every protected route. The lifecycle store is required. Without a Clerk
// deletion capability the local erasure still runs and stays pending rather
// than claiming completion.
func NewHandlerWithAccount(clerkVerifier *clerk.Verifier, identityMapper identities.Mapper, store applications.Store, taskStore tasks.Store, reminderStore notificationSettingsStore, webhookVerifier *resend.WebhookVerifier, accountStore accounts.LifecycleStore, clerkDeleter accounts.ClerkDeleter, intakeStore intakeStore) http.Handler {
	return newHandler(clerkVerifier, identityMapper, store, taskStore, reminderStore, webhookVerifier, accountStore, clerkDeleter, intakeStore, defaultIntakePolicy(), nil, nil)
}

// NewHandlerWithIntakePolicy is the production constructor for deployments
// that configure the capture kill switch and per-owner rate limit. Other
// constructors use a permissive default so callers without an intake store
// keep their existing behavior.
func NewHandlerWithIntakePolicy(clerkVerifier *clerk.Verifier, identityMapper identities.Mapper, store applications.Store, taskStore tasks.Store, reminderStore notificationSettingsStore, webhookVerifier *resend.WebhookVerifier, accountStore accounts.LifecycleStore, clerkDeleter accounts.ClerkDeleter, intakeStore intakeStore, policy IntakePolicy) http.Handler {
	return newHandler(clerkVerifier, identityMapper, store, taskStore, reminderStore, webhookVerifier, accountStore, clerkDeleter, intakeStore, policy, nil, nil)
}

func newHandler(clerkVerifier *clerk.Verifier, identityMapper identities.Mapper, store applications.Store, taskStore tasks.Store, reminderStore notificationSettingsStore, webhookVerifier *resend.WebhookVerifier, accountStore accounts.LifecycleStore, clerkDeleter accounts.ClerkDeleter, intakeStore intakeStore, intakePolicy IntakePolicy, resumeStore resumeStore, forward *forwarding) http.Handler {
	return newHandlerWithProvider(clerkVerifier, identityMapper, store, taskStore, reminderStore, webhookVerifier, accountStore, clerkDeleter, intakeStore, intakePolicy, resumeStore, forward, nil, nil, nil, nil, nil)
}

func newHandlerWithProvider(clerkVerifier *clerk.Verifier, identityMapper identities.Mapper, store applications.Store, taskStore tasks.Store, reminderStore notificationSettingsStore, webhookVerifier *resend.WebhookVerifier, accountStore accounts.LifecycleStore, clerkDeleter accounts.ClerkDeleter, intakeStore intakeStore, intakePolicy IntakePolicy, resumeStore resumeStore, forward *forwarding, provider resume.Provider, emailIdentities emailIdentityService, jobFetcher *resume.JobFetcher, discoveryStore discovery.Store, contactStore contacts.Store) http.Handler {
	// The CSV slice needs the concrete match/confirm methods. Read-only
	// preview degrades to no matches when a simple test store is supplied;
	// confirmation fails closed with 503.
	csvStore, _ := store.(csvImportStore)
	// Review routes are a superset of capture. A caller that supplies only a
	// capture store keeps its old behavior; the review endpoints fail closed.
	reviewStore, _ := intakeStore.(intakeReviewStore)
	intakeLimiter := newIntakeLimiter(intakePolicy)
	if shared, ok := intakeStore.(intake.RequestRateStore); ok {
		intakeLimiter.shared = shared
	}
	mux := http.NewServeMux()
	tailoringStore, _ := resumeStore.(resume.TailoringStore)
	mux.HandleFunc("GET /health", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte("{\"status\":\"ok\"}\n"))
	})
	mux.Handle("GET /internal/metrics", monitoring.Handler())
	authenticate := func(w http.ResponseWriter, r *http.Request) (user, bool) {
		w.Header().Set("Cache-Control", "no-store")
		parts := strings.Fields(r.Header.Get("Authorization"))
		if len(parts) != 2 || !strings.EqualFold(parts[0], "Bearer") || len(parts[1]) > 8192 {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return user{}, false
		}
		token := parts[1]

		// Clerk authentication path: the migration target. Supabase remains
		// the database; a verified Clerk subject is resolved to its bound
		// Supabase owner through an explicit identity mapping. A Clerk user
		// with no binding is a new signup whose stable owner is the Clerk
		// subject itself — no artificial Supabase auth.users row is created
		// and ownership is never inferred from email.
		if clerkVerifier != nil {
			if identityMapper == nil {
				http.Error(w, "authentication unavailable", http.StatusServiceUnavailable)
				return user{}, false
			}
			cu, err := clerkVerifier.Verify(r.Context(), token)
			if err != nil {
				// Fail closed: never reveal why a Clerk token was rejected. A
				// transient verification failure (JWKS unreachable) is
				// reported as unavailable rather than as a bad token.
				if errors.Is(err, clerk.ErrUnavailable) {
					http.Error(w, "authentication unavailable", http.StatusServiceUnavailable)
					return user{}, false
				}
				http.Error(w, "unauthorized", http.StatusUnauthorized)
				return user{}, false
			}
			// A store that can answer both questions at once saves a round
			// trip on every request; the checks and failure modes are the same.
			if gate, ok := accountStore.(accountGate); ok {
				state, bound, found, err := gate.Gate(r.Context(), cu.ID)
				if err != nil {
					http.Error(w, "authentication unavailable", http.StatusServiceUnavailable)
					return user{}, false
				}
				if state == accounts.StatusPending || state == accounts.StatusCompleted {
					http.Error(w, "account is deleted", http.StatusForbidden)
					return user{}, false
				}
				owner := cu.ID
				if found {
					owner = bound
				}
				return user{ID: owner, Subject: cu.ID, Email: cu.Email}, true
			}
			// A tombstone blocks every protected route, including a JWT that
			// was issued before deletion. If the lifecycle state cannot be
			// checked, fail closed with 503 rather than serving deleted data.
			if accountStore != nil {
				state, err := accountStore.Status(r.Context(), cu.ID)
				if err != nil {
					http.Error(w, "authentication unavailable", http.StatusServiceUnavailable)
					return user{}, false
				}
				if state == accounts.StatusPending || state == accounts.StatusCompleted {
					http.Error(w, "account is deleted", http.StatusForbidden)
					return user{}, false
				}
			}
			supabaseID, found, err := identityMapper.Resolve(r.Context(), cu.ID)
			if err != nil {
				http.Error(w, "authentication unavailable", http.StatusServiceUnavailable)
				return user{}, false
			}
			owner := cu.ID // new Clerk signups own themselves by Clerk subject
			if found {
				// Existing user: preserve the explicitly bound Supabase owner.
				owner = supabaseID
			}
			return user{ID: owner, Subject: cu.ID, Email: cu.Email}, true
		}

		http.Error(w, "authentication unavailable", http.StatusServiceUnavailable)
		return user{}, false
	}
	registerDiscoveryRoutes(mux, authenticate, discoveryStore)
	registerContactRoutes(mux, authenticate, contactStore)
	mux.HandleFunc("GET /api/me", func(w http.ResponseWriter, r *http.Request) {
		u, ok := authenticate(w, r)
		if !ok {
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(u)
	})
	mux.HandleFunc("GET /api/account/email-identities", func(w http.ResponseWriter, r *http.Request) {
		u, ok := authenticate(w, r)
		if !ok {
			return
		}
		if emailIdentities == nil {
			http.Error(w, "email identity verification unavailable", http.StatusServiceUnavailable)
			return
		}
		items, err := emailIdentities.List(r.Context(), u.ID)
		if err != nil {
			writeEmailIdentityError(w, err)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(struct {
			Items []emailidentities.Identity `json:"items"`
		}{Items: items})
	})
	mux.HandleFunc("POST /api/account/email-identities", func(w http.ResponseWriter, r *http.Request) {
		u, ok := authenticate(w, r)
		if !ok {
			return
		}
		if emailIdentities == nil {
			http.Error(w, "email identity verification unavailable", http.StatusServiceUnavailable)
			return
		}
		var input struct {
			EmailAddress string `json:"email_address"`
			Label        string `json:"label"`
		}
		decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096))
		decoder.DisallowUnknownFields()
		if decoder.Decode(&input) != nil || decoder.Decode(&struct{}{}) != io.EOF {
			http.Error(w, "invalid email identity", http.StatusBadRequest)
			return
		}
		identity, err := emailIdentities.Add(r.Context(), u.ID, input.EmailAddress, input.Label)
		if err != nil {
			writeEmailIdentityError(w, err)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusCreated)
		_ = json.NewEncoder(w).Encode(identity)
	})
	mux.HandleFunc("POST /api/account/email-identities/{id}/resend", func(w http.ResponseWriter, r *http.Request) {
		u, ok := authenticate(w, r)
		if !ok {
			return
		}
		if emailIdentities == nil {
			http.Error(w, "email identity verification unavailable", http.StatusServiceUnavailable)
			return
		}
		id := r.PathValue("id")
		if !applications.ValidID(id) {
			http.Error(w, "email identity not found", http.StatusNotFound)
			return
		}
		identity, err := emailIdentities.Resend(r.Context(), u.ID, id)
		if err != nil {
			writeEmailIdentityError(w, err)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(identity)
	})
	mux.HandleFunc("POST /api/account/email-identities/{id}/verify", func(w http.ResponseWriter, r *http.Request) {
		u, ok := authenticate(w, r)
		if !ok {
			return
		}
		if emailIdentities == nil {
			http.Error(w, "email identity verification unavailable", http.StatusServiceUnavailable)
			return
		}
		id := r.PathValue("id")
		if !applications.ValidID(id) {
			http.Error(w, "email identity not found", http.StatusNotFound)
			return
		}
		var input struct {
			Code string `json:"code"`
		}
		decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096))
		decoder.DisallowUnknownFields()
		if decoder.Decode(&input) != nil || decoder.Decode(&struct{}{}) != io.EOF {
			http.Error(w, "invalid verification code", http.StatusBadRequest)
			return
		}
		identity, err := emailIdentities.Verify(r.Context(), u.ID, id, input.Code)
		if err != nil {
			writeEmailIdentityError(w, err)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(identity)
	})
	mux.HandleFunc("POST /api/applications", func(w http.ResponseWriter, r *http.Request) {
		u, ok := authenticate(w, r)
		if !ok {
			return
		}
		var input applications.Input
		decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<10))
		decoder.DisallowUnknownFields()
		if decoder.Decode(&input) != nil || decoder.Decode(&struct{}{}) != io.EOF || !input.Valid() {
			http.Error(w, "invalid application", http.StatusBadRequest)
			return
		}
		if store == nil {
			http.Error(w, "applications unavailable", http.StatusServiceUnavailable)
			return
		}
		a, err := store.Create(r.Context(), u.ID, input)
		if err != nil {
			http.Error(w, "applications unavailable", http.StatusServiceUnavailable)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusCreated)
		_ = json.NewEncoder(w).Encode(a)
	})

	// CSV review flow. Headers and preview are read-only; preview additionally
	// reports owner-scoped possible matches (existing records and other rows in
	// the same file) as suggestions. Confirmation rechecks those matches inside
	// the same transaction and owner lock as the batch creation. The owner is
	// always the verified session identity, never a request field.
	mux.HandleFunc("POST /api/applications/csv/headers", func(w http.ResponseWriter, r *http.Request) {
		if _, ok := authenticate(w, r); !ok {
			return
		}
		writeCSVHeaders(w, r)
	})
	mux.HandleFunc("POST /api/applications/csv/preview", func(w http.ResponseWriter, r *http.Request) {
		u, ok := authenticate(w, r)
		if !ok {
			return
		}
		writeCSVPreview(w, r, csvStore, u.ID)
	})
	mux.HandleFunc("POST /api/applications/csv/confirm", func(w http.ResponseWriter, r *http.Request) {
		u, ok := authenticate(w, r)
		if !ok {
			return
		}
		writeCSVConfirm(w, r, csvStore, u.ID)
	})

	mux.HandleFunc("POST /internal/intake/email", func(w http.ResponseWriter, r *http.Request) {
		forward.receive(w, r, intakeStore, reviewStore, intakePolicy.Enabled)
	})
	for _, route := range []struct{ pattern, action string }{
		{"GET /api/intake/alias", "get"}, {"POST /api/intake/alias", "create"}, {"POST /api/intake/alias/rotate", "rotate"}, {"POST /api/intake/alias/revoke", "revoke"},
	} {
		mux.HandleFunc(route.pattern, func(w http.ResponseWriter, r *http.Request) {
			u, ok := authenticate(w, r)
			if ok {
				forward.alias(w, r, u.ID, route.action)
			}
		})
	}

	// Manual paste/text intake. Capture stores evidence only; it never
	// matches an application or commits an event, task or deadline. The owner
	// is the verified session identity, never a body or query field.
	mux.HandleFunc("POST /api/intake/evidence", func(w http.ResponseWriter, r *http.Request) {
		u, ok := authenticate(w, r)
		if !ok {
			return
		}
		writeIntakeCapture(w, r, intakeStore, u.ID, intakePolicy, intakeLimiter)
	})
	mux.HandleFunc("GET /api/intake/evidence", func(w http.ResponseWriter, r *http.Request) {
		u, ok := authenticate(w, r)
		if !ok {
			return
		}
		writeIntakeList(w, r, intakeStore, u.ID)
	})

	// Review inbox. Preparing a proposal only records a position; nothing is
	// committed to an application until an explicit confirm is received. Every
	// route derives the owner from the verified session and never from the body.
	mux.HandleFunc("POST /api/intake/proposals", func(w http.ResponseWriter, r *http.Request) {
		u, ok := authenticate(w, r)
		if !ok {
			return
		}
		writePropose(w, r, reviewStore, u.ID, intakeLimiter)
	})
	mux.HandleFunc("GET /api/intake/proposals", func(w http.ResponseWriter, r *http.Request) {
		u, ok := authenticate(w, r)
		if !ok {
			return
		}
		writeProposalList(w, r, reviewStore, u.ID)
	})
	mux.HandleFunc("PATCH /api/intake/proposals/{id}", func(w http.ResponseWriter, r *http.Request) {
		u, ok := authenticate(w, r)
		if !ok {
			return
		}
		writeProposalEdit(w, r, reviewStore, u.ID, r.PathValue("id"))
	})
	mux.HandleFunc("POST /api/intake/proposals/{id}/approve", func(w http.ResponseWriter, r *http.Request) {
		u, ok := authenticate(w, r)
		if !ok {
			return
		}
		writeDecision(w, r, reviewStore, u.ID, r.PathValue("id"), true)
	})
	mux.HandleFunc("POST /api/intake/proposals/{id}/dismiss", func(w http.ResponseWriter, r *http.Request) {
		u, ok := authenticate(w, r)
		if !ok {
			return
		}
		writeDecision(w, r, reviewStore, u.ID, r.PathValue("id"), false)
	})

	mux.HandleFunc("POST /api/resume/jobs/snapshot", func(w http.ResponseWriter, r *http.Request) {
		u, ok := authenticate(w, r)
		if !ok {
			return
		}
		snapshots, _ := resumeStore.(snapshotStore)
		var fetcher jobDescriptionFetcher
		if jobFetcher != nil {
			fetcher = jobFetcher
		}
		writeJobSnapshotCreate(w, r, snapshots, store, fetcher, u.ID)
	})
	mux.HandleFunc("GET /api/resume/jobs/{id}", func(w http.ResponseWriter, r *http.Request) {
		u, ok := authenticate(w, r)
		if !ok {
			return
		}
		snapshots, _ := resumeStore.(snapshotStore)
		writeJobSnapshotGet(w, r, snapshots, u.ID, r.PathValue("id"))
	})
	mux.HandleFunc("GET /api/resume/providers", func(w http.ResponseWriter, r *http.Request) {
		u, ok := authenticate(w, r)
		if !ok {
			return
		}
		writeTailoringProviders(w, r, tailoringStore, provider, jobFetcher != nil && jobFetcher.Enabled(), u.ID)
	})
	mux.HandleFunc("PUT /api/resume/providers/{provider}/operations/{operation}/consent", func(w http.ResponseWriter, r *http.Request) {
		u, ok := authenticate(w, r)
		if !ok {
			return
		}
		writeProviderConsent(w, r, tailoringStore, provider, u.ID, r.PathValue("provider"), r.PathValue("operation"))
	})
	mux.HandleFunc("GET /api/resume/budget", func(w http.ResponseWriter, r *http.Request) {
		u, ok := authenticate(w, r)
		if !ok {
			return
		}
		writeAIBudgetGet(w, r, tailoringStore, u.ID)
	})
	mux.HandleFunc("PUT /api/resume/budget", func(w http.ResponseWriter, r *http.Request) {
		u, ok := authenticate(w, r)
		if !ok {
			return
		}
		writeAIBudgetSet(w, r, tailoringStore, u.ID)
	})
	mux.HandleFunc("POST /api/resume/tailoring/estimate", func(w http.ResponseWriter, r *http.Request) {
		u, ok := authenticate(w, r)
		if !ok {
			return
		}
		writeTailoringEstimate(w, r, tailoringStore, store, provider, u.ID)
	})
	mux.HandleFunc("POST /api/resume/tailoring/generate", func(w http.ResponseWriter, r *http.Request) {
		u, ok := authenticate(w, r)
		if !ok {
			return
		}
		writeTailoringGenerate(w, r, tailoringStore, store, provider, u.ID)
	})
	mux.HandleFunc("GET /api/resume/tailoring/requests", func(w http.ResponseWriter, r *http.Request) {
		u, ok := authenticate(w, r)
		if !ok {
			return
		}
		writeTailoringRequestList(w, r, tailoringStore, store, u.ID)
	})
	mux.HandleFunc("GET /api/resume/tailoring/requests/{id}", func(w http.ResponseWriter, r *http.Request) {
		u, ok := authenticate(w, r)
		if !ok {
			return
		}
		writeTailoringRequestGet(w, r, tailoringStore, u.ID, r.PathValue("id"))
	})
	mux.HandleFunc("POST /api/resume/tailoring/suggestions/{id}/decision", func(w http.ResponseWriter, r *http.Request) {
		u, ok := authenticate(w, r)
		if !ok {
			return
		}
		writeSuggestionDecision(w, r, tailoringStore, u.ID, r.PathValue("id"))
	})
	mux.HandleFunc("POST /api/resume/tailoring/versions", func(w http.ResponseWriter, r *http.Request) {
		u, ok := authenticate(w, r)
		if !ok {
			return
		}
		writeTailoredVersionCreate(w, r, tailoringStore, u.ID)
	})
	mux.HandleFunc("GET /api/resume/tailoring/versions", func(w http.ResponseWriter, r *http.Request) {
		u, ok := authenticate(w, r)
		if !ok {
			return
		}
		writeTailoredVersionList(w, r, tailoringStore, store, u.ID)
	})
	mux.HandleFunc("GET /api/resume/tailoring/versions/{id}", func(w http.ResponseWriter, r *http.Request) {
		u, ok := authenticate(w, r)
		if !ok {
			return
		}
		writeTailoredVersionGet(w, r, tailoringStore, u.ID, r.PathValue("id"))
	})
	mux.HandleFunc("GET /api/resume/tailoring/versions/{id}/markdown", func(w http.ResponseWriter, r *http.Request) {
		u, ok := authenticate(w, r)
		if !ok {
			return
		}
		writeTailoredVersionMarkdown(w, r, tailoringStore, u.ID, r.PathValue("id"))
	})
	mux.HandleFunc("GET /api/resume/tailoring/versions/{id}/pdf", func(w http.ResponseWriter, r *http.Request) {
		u, ok := authenticate(w, r)
		if !ok {
			return
		}
		writeTailoredVersionPDF(w, r, tailoringStore, u.ID, r.PathValue("id"))
	})

	// Phase 3 backend foundations. Extraction is offline and never persists.
	// A master is saved only with explicit confirmation and the stamp from the
	// preceding read; every route derives the owner from the verified session.
	mux.HandleFunc("POST /api/resume/extract", func(w http.ResponseWriter, r *http.Request) {
		if _, ok := authenticate(w, r); !ok {
			return
		}
		writeResumeExtract(w, r)
	})
	mux.HandleFunc("GET /api/resume/master", func(w http.ResponseWriter, r *http.Request) {
		u, ok := authenticate(w, r)
		if !ok {
			return
		}
		writeResumeMasterGet(w, r, resumeStore, u.ID)
	})
	mux.HandleFunc("PUT /api/resume/master", func(w http.ResponseWriter, r *http.Request) {
		u, ok := authenticate(w, r)
		if !ok {
			return
		}
		writeResumeMasterSave(w, r, resumeStore, u.ID)
	})
	mux.HandleFunc("POST /api/resume/evidence", func(w http.ResponseWriter, r *http.Request) {
		u, ok := authenticate(w, r)
		if !ok {
			return
		}
		writeResumeEvidenceCreate(w, r, resumeStore, u.ID)
	})
	mux.HandleFunc("GET /api/resume/evidence", func(w http.ResponseWriter, r *http.Request) {
		u, ok := authenticate(w, r)
		if !ok {
			return
		}
		writeResumeEvidenceList(w, r, resumeStore, u.ID)
	})
	mux.HandleFunc("GET /api/resume/evidence/{id}", func(w http.ResponseWriter, r *http.Request) {
		u, ok := authenticate(w, r)
		if !ok {
			return
		}
		writeResumeEvidenceGet(w, r, resumeStore, u.ID, r.PathValue("id"))
	})
	mux.HandleFunc("PATCH /api/resume/evidence/{id}", func(w http.ResponseWriter, r *http.Request) {
		u, ok := authenticate(w, r)
		if !ok {
			return
		}
		writeResumeEvidencePatch(w, r, resumeStore, u.ID, r.PathValue("id"))
	})
	mux.HandleFunc("DELETE /api/resume/evidence/{id}", func(w http.ResponseWriter, r *http.Request) {
		u, ok := authenticate(w, r)
		if !ok {
			return
		}
		writeResumeEvidenceDelete(w, r, resumeStore, u.ID, r.PathValue("id"))
	})

	mux.HandleFunc("GET /api/applications", func(w http.ResponseWriter, r *http.Request) {
		u, ok := authenticate(w, r)
		if !ok {
			return
		}
		if store == nil {
			http.Error(w, "applications unavailable", http.StatusServiceUnavailable)
			return
		}
		query, err := applications.ParseQuery(r.URL.Query())
		if err != nil {
			http.Error(w, "invalid application query", http.StatusBadRequest)
			return
		}
		result, err := store.List(r.Context(), u.ID, query)
		if err != nil {
			http.Error(w, "applications unavailable", http.StatusServiceUnavailable)
			return
		}
		if result.Items == nil {
			result.Items = []applications.Application{}
		}
		var nextCursor *string
		if result.NextCursor != "" {
			cursor := result.NextCursor
			nextCursor = &cursor
		}
		page := applicationPage{Items: result.Items, PageSize: result.PageSize, NextCursor: nextCursor}
		if !query.SkipCounts {
			total := result.Total
			page.Total = &total
			page.Counts = &applicationCounts{
				Saved:        result.Counts.Saved,
				Applied:      result.Counts.Applied,
				Interviewing: result.Counts.Interviewing,
				Offer:        result.Counts.Offer,
				Accepted:     result.Counts.Accepted,
				Rejected:     result.Counts.Rejected,
				Withdrawn:    result.Counts.Withdrawn,
			}
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(page)
	})
	mux.HandleFunc("GET /api/applications/{id}", func(w http.ResponseWriter, r *http.Request) {
		u, ok := authenticate(w, r)
		if !ok {
			return
		}
		id := r.PathValue("id")
		if !applications.ValidID(id) {
			http.Error(w, "invalid application ID", http.StatusBadRequest)
			return
		}
		if store == nil {
			http.Error(w, "applications unavailable", http.StatusServiceUnavailable)
			return
		}
		app, err := store.Get(r.Context(), u.ID, id)
		if err != nil {
			http.Error(w, "applications unavailable", http.StatusServiceUnavailable)
			return
		}
		if app.ID == "" {
			http.Error(w, "application not found", http.StatusNotFound)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(app)
	})
	// Owner-scoped stage history. The application id comes from the route and
	// is checked against the verified owner inside the store query, so a
	// guessed id cannot disclose another account's history.
	mux.HandleFunc("GET /api/applications/{id}/events", func(w http.ResponseWriter, r *http.Request) {
		u, ok := authenticate(w, r)
		if !ok {
			return
		}
		id := r.PathValue("id")
		if !applications.ValidID(id) {
			http.Error(w, "invalid application ID", http.StatusBadRequest)
			return
		}
		if store == nil {
			http.Error(w, "applications unavailable", http.StatusServiceUnavailable)
			return
		}
		query, err := applications.ParseEventQuery(r.URL.Query(), id)
		if err != nil {
			http.Error(w, "invalid application event query", http.StatusBadRequest)
			return
		}
		result, err := store.Events(r.Context(), u.ID, id, query)
		if err != nil {
			if errors.Is(err, applications.ErrApplicationNotFound) {
				http.Error(w, "application not found", http.StatusNotFound)
				return
			}
			http.Error(w, "applications unavailable", http.StatusServiceUnavailable)
			return
		}
		items := result.Items
		if items == nil {
			items = []applications.Event{}
		}
		var nextCursor *string
		if result.NextCursor != "" {
			cursor := result.NextCursor
			nextCursor = &cursor
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(struct {
			Items      []applications.Event `json:"items"`
			PageSize   int                  `json:"page_size"`
			NextCursor *string              `json:"next_cursor"`
		}{Items: items, PageSize: result.PageSize, NextCursor: nextCursor})
	})
	mux.HandleFunc("PATCH /api/applications/{id}", func(w http.ResponseWriter, r *http.Request) {
		u, ok := authenticate(w, r)
		if !ok {
			return
		}
		id := r.PathValue("id")
		if !applications.ValidID(id) {
			http.Error(w, "invalid application ID", http.StatusBadRequest)
			return
		}
		var input applications.PatchInput
		decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<10))
		decoder.DisallowUnknownFields()
		if decoder.Decode(&input) != nil || decoder.Decode(&struct{}{}) != io.EOF || !input.Valid() {
			http.Error(w, "invalid application", http.StatusBadRequest)
			return
		}
		if store == nil {
			http.Error(w, "applications unavailable", http.StatusServiceUnavailable)
			return
		}
		app, err := store.Patch(r.Context(), u.ID, id, input)
		if err != nil {
			http.Error(w, "applications unavailable", http.StatusServiceUnavailable)
			return
		}
		if app.ID == "" {
			http.Error(w, "application not found", http.StatusNotFound)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(app)
	})
	mux.HandleFunc("DELETE /api/applications/{id}", func(w http.ResponseWriter, r *http.Request) {
		u, ok := authenticate(w, r)
		if !ok {
			return
		}
		id := r.PathValue("id")
		if !applications.ValidID(id) {
			http.Error(w, "invalid application ID", http.StatusBadRequest)
			return
		}
		if store == nil {
			http.Error(w, "applications unavailable", http.StatusServiceUnavailable)
			return
		}
		found, err := store.Delete(r.Context(), u.ID, id)
		if err != nil {
			http.Error(w, "applications unavailable", http.StatusServiceUnavailable)
			return
		}
		if !found {
			http.Error(w, "application not found", http.StatusNotFound)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	})

	// Task routes. The owner always comes from the verified session; a body
	// field or a guessed id can only ever narrow to that owner's rows.
	taskFailure := func(w http.ResponseWriter, err error) {
		if errors.Is(err, tasks.ErrInvalid) {
			http.Error(w, "invalid task", http.StatusBadRequest)
			return
		}
		if errors.Is(err, tasks.ErrNotFound) {
			http.Error(w, "task not found", http.StatusNotFound)
			return
		}
		if errors.Is(err, tasks.ErrApplicationNotFound) {
			http.Error(w, "application not found", http.StatusNotFound)
			return
		}
		http.Error(w, "tasks unavailable", http.StatusServiceUnavailable)
	}
	mux.HandleFunc("POST /api/tasks", func(w http.ResponseWriter, r *http.Request) {
		u, ok := authenticate(w, r)
		if !ok {
			return
		}
		var input tasks.Input
		decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<10))
		decoder.DisallowUnknownFields()
		if decoder.Decode(&input) != nil || decoder.Decode(&struct{}{}) != io.EOF || !input.Valid() {
			http.Error(w, "invalid task", http.StatusBadRequest)
			return
		}
		if taskStore == nil {
			http.Error(w, "tasks unavailable", http.StatusServiceUnavailable)
			return
		}
		task, err := taskStore.Create(r.Context(), u.ID, input)
		if err != nil {
			taskFailure(w, err)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusCreated)
		_ = json.NewEncoder(w).Encode(task)
	})
	mux.HandleFunc("GET /api/tasks", func(w http.ResponseWriter, r *http.Request) {
		u, ok := authenticate(w, r)
		if !ok {
			return
		}
		if taskStore == nil {
			http.Error(w, "tasks unavailable", http.StatusServiceUnavailable)
			return
		}
		filter, err := tasks.ParseQuery(r.URL.Query())
		if err != nil {
			http.Error(w, "invalid task query", http.StatusBadRequest)
			return
		}
		result, err := taskStore.List(r.Context(), u.ID, filter)
		if err != nil {
			taskFailure(w, err)
			return
		}
		items := result.Items
		if items == nil {
			items = []tasks.Task{}
		}
		var reminderStatus map[string][]reminders.TaskStatus
		if statusStore, ok := reminderStore.(taskReminderStatusStore); ok {
			taskIDs := make([]string, 0, len(items))
			reminderStatus = make(map[string][]reminders.TaskStatus, len(items))
			for _, task := range items {
				taskIDs = append(taskIDs, task.ID)
				reminderStatus[task.ID] = []reminders.TaskStatus{}
			}
			if len(taskIDs) > 0 {
				statuses, err := statusStore.ListStatusForTasks(r.Context(), u.ID, taskIDs)
				if err != nil {
					http.Error(w, "tasks unavailable", http.StatusServiceUnavailable)
					return
				}
				for taskID, jobs := range statuses {
					if _, onPage := reminderStatus[taskID]; onPage {
						reminderStatus[taskID] = jobs
					}
				}
			}
		}
		var nextCursor *string
		if result.NextCursor != "" {
			cursor := result.NextCursor
			nextCursor = &cursor
		}
		groupCounts := result.GroupCounts
		if groupCounts == nil {
			groupCounts = map[string]int{}
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(struct {
			Items          []tasks.Task                      `json:"items"`
			PageSize       int                               `json:"page_size"`
			Total          int                               `json:"total"`
			NextCursor     *string                           `json:"next_cursor"`
			GroupCounts    map[string]int                    `json:"group_counts"`
			ReminderStatus map[string][]reminders.TaskStatus `json:"reminder_status,omitempty"`
		}{Items: items, PageSize: result.PageSize, Total: result.Total, NextCursor: nextCursor, GroupCounts: groupCounts, ReminderStatus: reminderStatus})
	})
	mux.HandleFunc("GET /api/tasks/{id}", func(w http.ResponseWriter, r *http.Request) {
		u, ok := authenticate(w, r)
		if !ok {
			return
		}
		id := r.PathValue("id")
		if !tasks.ValidID(id) {
			http.Error(w, "invalid task ID", http.StatusBadRequest)
			return
		}
		if taskStore == nil {
			http.Error(w, "tasks unavailable", http.StatusServiceUnavailable)
			return
		}
		task, err := taskStore.Get(r.Context(), u.ID, id)
		if err != nil {
			taskFailure(w, err)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(task)
	})
	mux.HandleFunc("PATCH /api/tasks/{id}", func(w http.ResponseWriter, r *http.Request) {
		u, ok := authenticate(w, r)
		if !ok {
			return
		}
		id := r.PathValue("id")
		if !tasks.ValidID(id) {
			http.Error(w, "invalid task ID", http.StatusBadRequest)
			return
		}
		var input tasks.PatchInput
		decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<10))
		decoder.DisallowUnknownFields()
		if decoder.Decode(&input) != nil || decoder.Decode(&struct{}{}) != io.EOF || !input.Valid() {
			http.Error(w, "invalid task", http.StatusBadRequest)
			return
		}
		if taskStore == nil {
			http.Error(w, "tasks unavailable", http.StatusServiceUnavailable)
			return
		}
		task, err := taskStore.Patch(r.Context(), u.ID, id, input)
		if err != nil {
			taskFailure(w, err)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(task)
	})
	// Per-task calendar export. The task read is owner-scoped, so a
	// cross-owner id is a 404 and the export is generated from exactly the
	// deadline shape stored on the task.
	mux.HandleFunc("GET /api/tasks/{id}/ics", func(w http.ResponseWriter, r *http.Request) {
		u, ok := authenticate(w, r)
		if !ok {
			return
		}
		id := r.PathValue("id")
		if !tasks.ValidID(id) {
			http.Error(w, "invalid task ID", http.StatusBadRequest)
			return
		}
		if taskStore == nil {
			http.Error(w, "tasks unavailable", http.StatusServiceUnavailable)
			return
		}
		task, err := taskStore.Get(r.Context(), u.ID, id)
		if err != nil {
			taskFailure(w, err)
			return
		}
		export, err := tasks.ExportIcs(task)
		if err != nil {
			taskFailure(w, err)
			return
		}
		w.Header().Set("Content-Type", "text/calendar; charset=utf-8")
		w.Header().Set("Content-Disposition", "attachment; filename=task-"+id+".ics")
		_, _ = w.Write([]byte(export))
	})
	// Notification controls. The owner always comes from the verified
	// session; the preference is per-owner and defaults to enabled.
	notificationSettings := func(w http.ResponseWriter, enabled bool) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(struct {
			RemindersEnabled bool `json:"reminders_enabled"`
		}{RemindersEnabled: enabled})
	}
	mux.HandleFunc("GET /api/notification-settings", func(w http.ResponseWriter, r *http.Request) {
		u, ok := authenticate(w, r)
		if !ok {
			return
		}
		if reminderStore == nil {
			http.Error(w, "notification settings unavailable", http.StatusServiceUnavailable)
			return
		}
		enabled, err := reminderStore.RemindersEnabled(r.Context(), u.ID)
		if err != nil {
			http.Error(w, "notification settings unavailable", http.StatusServiceUnavailable)
			return
		}
		notificationSettings(w, enabled)
	})
	mux.HandleFunc("PATCH /api/notification-settings", func(w http.ResponseWriter, r *http.Request) {
		u, ok := authenticate(w, r)
		if !ok {
			return
		}
		var input struct {
			RemindersEnabled *bool `json:"reminders_enabled"`
		}
		decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096))
		decoder.DisallowUnknownFields()
		if decoder.Decode(&input) != nil || decoder.Decode(&struct{}{}) != io.EOF || input.RemindersEnabled == nil {
			http.Error(w, "invalid notification settings", http.StatusBadRequest)
			return
		}
		if reminderStore == nil {
			http.Error(w, "notification settings unavailable", http.StatusServiceUnavailable)
			return
		}
		if err := reminderStore.SetRemindersEnabled(r.Context(), u.ID, *input.RemindersEnabled); err != nil {
			http.Error(w, "notification settings unavailable", http.StatusServiceUnavailable)
			return
		}
		enabled, err := reminderStore.RemindersEnabled(r.Context(), u.ID)
		if err != nil {
			http.Error(w, "notification settings unavailable", http.StatusServiceUnavailable)
			return
		}
		notificationSettings(w, enabled)
	})

	// Account lifecycle. Both routes derive the owner exclusively from the
	// verified session subject; no request field can name another owner.
	mux.HandleFunc("GET /api/account/export", func(w http.ResponseWriter, r *http.Request) {
		u, ok := authenticate(w, r)
		if !ok {
			return
		}
		if accountStore == nil {
			http.Error(w, "account export unavailable", http.StatusServiceUnavailable)
			return
		}
		export, err := accountStore.Export(r.Context(), u.Subject)
		if err != nil {
			if errors.Is(err, accounts.ErrAccountDeleted) {
				http.Error(w, "account is deleted", http.StatusForbidden)
				return
			}
			http.Error(w, "account export unavailable", http.StatusServiceUnavailable)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Content-Disposition", `attachment; filename="hireloop-account-export-`+time.Now().UTC().Format("2006-01-02")+`.json"`)
		_ = json.NewEncoder(w).Encode(export)
	})
	mux.HandleFunc("DELETE /api/account", func(w http.ResponseWriter, r *http.Request) {
		u, ok := authenticate(w, r)
		if !ok {
			return
		}
		if accountStore == nil {
			http.Error(w, "account deletion unavailable", http.StatusServiceUnavailable)
			return
		}
		state, err := accounts.AttemptDeletion(r.Context(), accountStore, clerkDeleter, u.Subject)
		if err != nil {
			http.Error(w, "account deletion unavailable", http.StatusServiceUnavailable)
			return
		}
		if state == accounts.StatusCompleted {
			// Local erasure and Clerk deletion are both confirmed.
			w.WriteHeader(http.StatusNoContent)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusAccepted)
		_ = json.NewEncoder(w).Encode(struct {
			State accounts.Status `json:"state"`
		}{State: state})
	})

	// Resend webhooks. The route is not authenticated: it exists so the
	// provider can deliver delivery events, and it fails closed when no
	// signing secret is configured (503) and rejects unsigned or invalid
	// events (400). Every verified event is persisted with a unique
	// provider-event-id constraint before it can change anything, so
	// replays are ignored durably and can never overwrite rescheduled
	// versions of the same job.
	mux.HandleFunc("POST /api/webhook/resend", func(w http.ResponseWriter, r *http.Request) {
		if webhookVerifier == nil {
			http.Error(w, "resend webhooks unavailable", http.StatusServiceUnavailable)
			return
		}
		event, err := webhookVerifier.VerifyRequest(r.Context(), r)
		if err != nil {
			http.Error(w, "invalid webhook", http.StatusBadRequest)
			return
		}
		if reminderStore == nil {
			http.Error(w, "notification settings unavailable", http.StatusServiceUnavailable)
			return
		}
		tr, ok := reminders.TransitionForEvent(event.Type)
		if !ok {
			// Events that never change delivery state (scheduled, opened,
			// clicked, received): acknowledge without writing.
			w.WriteHeader(http.StatusNoContent)
			return
		}
		if _, err := reminderStore.RecordWebhookEvent(r.Context(), event.ID, event.EmailID, string(event.Type), tr); err != nil {
			http.Error(w, "webhook processing failed", http.StatusInternalServerError)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	})
	return mux
}

func writeEmailIdentityError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, emailidentities.ErrInvalidInput):
		http.Error(w, "invalid email identity", http.StatusBadRequest)
	case errors.Is(err, emailidentities.ErrNotFound):
		http.Error(w, "email identity not found", http.StatusNotFound)
	case errors.Is(err, emailidentities.ErrAlreadyVerified):
		http.Error(w, "email identity already verified", http.StatusConflict)
	case errors.Is(err, emailidentities.ErrRateLimited):
		http.Error(w, "verification email rate limited", http.StatusTooManyRequests)
	case errors.Is(err, emailidentities.ErrInvalidCode), errors.Is(err, emailidentities.ErrExpiredCode):
		http.Error(w, "invalid or expired verification code", http.StatusBadRequest)
	default:
		http.Error(w, "email identity verification unavailable", http.StatusServiceUnavailable)
	}
}
