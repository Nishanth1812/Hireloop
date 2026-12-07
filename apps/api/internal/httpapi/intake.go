package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net/http"
	"strconv"
	"sync"
	"time"

	"hireloop/api/internal/intake"
	"hireloop/api/internal/monitoring"
)

// The submitted text is bounded to 100 KB by the intake parser. JSON escaping
// can expand each byte to a six-byte \u00XX escape, so the envelope admits
// roughly 600 KB plus the small metadata fields. 1 MiB leaves headroom while
// keeping the request bounded before parsing starts.
const intakeJSONBodyLimit = 1 << 20

// maxIntakeTrackedOwners bounds the in-memory rate-limit table. When it is
// full and no stale entries can be pruned, new owners fail closed rather than
// growing the table without limit.
const maxIntakeTrackedOwners = 4096

// IntakePolicy is the runtime control for manual capture. Enabled is a
// process-level kill switch read when the handler is built: it takes effect on
// restart, not instantly. Limit and Window bound captures per verified owner;
// Limit <= 0 disables rate limiting for callers that do not configure it.
type IntakePolicy struct {
	Enabled bool
	Limit   int
	Window  time.Duration
	Now     func() time.Time
}

func defaultIntakePolicy() IntakePolicy {
	return IntakePolicy{Enabled: true, Limit: 10, Window: time.Minute}
}

// intakeLimiter is a fixed-window counter keyed by the verified owner, never
// by a request field or IP address. It consumes no user content and logs none.
type intakeLimiter struct {
	mu      sync.Mutex
	now     func() time.Time
	window  time.Duration
	limit   int
	purpose string
	shared  intake.RequestRateStore
	hits    map[string][]time.Time
}

func newIntakeLimiter(policy IntakePolicy) *intakeLimiter {
	return newScopedIntakeLimiter(policy, "manual_capture", nil)
}

func newScopedIntakeLimiter(policy IntakePolicy, purpose string, shared intake.RequestRateStore) *intakeLimiter {
	now := policy.Now
	if now == nil {
		now = time.Now
	}
	window := policy.Window
	if window <= 0 {
		window = time.Minute
	}
	return &intakeLimiter{
		now:     now,
		window:  window,
		limit:   policy.Limit,
		purpose: purpose,
		shared:  shared,
		hits:    make(map[string][]time.Time),
	}
}

func (l *intakeLimiter) allow(owner string) bool {
	allowed, err := l.allowRequest(context.Background(), owner, nil)
	return err == nil && allowed
}

func (l *intakeLimiter) allowRequest(ctx context.Context, owner string, key []byte) (bool, error) {
	if l.limit <= 0 {
		return true, nil
	}
	if l.shared != nil {
		return l.shared.AllowIntakeRequest(ctx, owner, l.purpose, key, l.limit, l.window)
	}
	return l.allowInProcess(owner + "\x00" + l.purpose + "\x00" + string(key)), nil
}

func (l *intakeLimiter) allowInProcess(key string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.now()
	cutoff := now.Add(-l.window)
	times := l.hits[key]
	kept := times[:0]
	for _, t := range times {
		if t.After(cutoff) {
			kept = append(kept, t)
		}
	}
	if len(kept) >= l.limit {
		l.hits[key] = kept
		return false
	}
	if len(l.hits) >= maxIntakeTrackedOwners && len(kept) == 0 {
		l.prune(cutoff)
		if len(l.hits) >= maxIntakeTrackedOwners {
			return false
		}
	}
	l.hits[key] = append(kept, now)
	return true
}

func recordIntakeRejection(reason string) {
	monitoring.Count("intake_rejected_" + reason)
	log.Printf("event=intake_rejected reason=%s", reason)
}

func (l *intakeLimiter) prune(cutoff time.Time) {
	for owner, times := range l.hits {
		kept := times[:0]
		for _, t := range times {
			if t.After(cutoff) {
				kept = append(kept, t)
			}
		}
		if len(kept) == 0 {
			delete(l.hits, owner)
		} else {
			l.hits[owner] = kept
		}
	}
}

// intakeStore is the capture-only slice of intake.PostgresStore used here.
// There is no approve/reassign/update method: a proposal flow is a later
// increment and never auto-commits a critical change.
type intakeStore interface {
	Create(context.Context, string, intake.Input) (intake.Evidence, error)
	List(context.Context, string, int) ([]intake.Evidence, error)
}

func decodeIntakeRequest(w http.ResponseWriter, r *http.Request, target any) bool {
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, intakeJSONBodyLimit))
	decoder.DisallowUnknownFields()
	if decoder.Decode(target) != nil || decoder.Decode(&struct{}{}) != io.EOF {
		recordIntakeRejection("invalid_request")
		http.Error(w, "invalid intake request", http.StatusBadRequest)
		return false
	}
	return true
}

// writeIntakeCapture never trusts an owner from the request body. The excerpt,
// metadata and retention deadline are produced by the owning domain package;
// this handler only authenticates, bounds the envelope and maps errors.
func writeIntakeCapture(w http.ResponseWriter, r *http.Request, store intakeStore, owner string, policy IntakePolicy, limiter *intakeLimiter) {
	if store == nil || !policy.Enabled {
		http.Error(w, "intake unavailable", http.StatusServiceUnavailable)
		return
	}
	if limiter != nil {
		allowed, err := limiter.allowRequest(r.Context(), owner, nil)
		if err != nil {
			recordIntakeRejection("rate_limit_unavailable")
			http.Error(w, "intake unavailable", http.StatusServiceUnavailable)
			return
		}
		if !allowed {
			recordIntakeRejection("rate_limited")
			w.Header().Set("Retry-After", strconv.Itoa(int(limiter.window.Seconds())))
			http.Error(w, "too many intake captures; try again later", http.StatusTooManyRequests)
			return
		}
	}
	var in intake.Input
	if !decodeIntakeRequest(w, r, &in) {
		return
	}
	if in.SourceType == intake.SourceTypeForwarded {
		recordIntakeRejection("invalid_source_type")
		http.Error(w, "invalid intake content", http.StatusBadRequest)
		return
	}
	evidence, err := store.Create(r.Context(), owner, in)
	if err != nil {
		switch {
		case errors.Is(err, intake.ErrTooLarge):
			recordIntakeRejection("content_too_large")
			http.Error(w, "content exceeds the 100 KB limit", http.StatusBadRequest)
		case errors.Is(err, intake.ErrInvalid):
			recordIntakeRejection("invalid_content")
			http.Error(w, "invalid intake content", http.StatusBadRequest)
		default:
			recordIntakeRejection("storage_unavailable")
			http.Error(w, "intake unavailable", http.StatusServiceUnavailable)
		}
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusCreated)
	_ = json.NewEncoder(w).Encode(evidence)
}

// writeIntakeList is a bounded, owner-scoped read of recent evidence. expired
// rows are filtered in the store, so a stale excerpt is never surfaced.
func writeIntakeList(w http.ResponseWriter, r *http.Request, store intakeStore, owner string) {
	if store == nil {
		http.Error(w, "intake unavailable", http.StatusServiceUnavailable)
		return
	}
	limit := intake.DefaultListLimit
	if raw := r.URL.Query().Get("limit"); raw != "" {
		parsed, err := strconv.Atoi(raw)
		if err != nil || parsed < 1 || parsed > intake.MaxListLimit {
			http.Error(w, "invalid limit", http.StatusBadRequest)
			return
		}
		limit = parsed
	}
	items, err := store.List(r.Context(), owner, limit)
	if err != nil {
		http.Error(w, "intake unavailable", http.StatusServiceUnavailable)
		return
	}
	if items == nil {
		items = []intake.Evidence{}
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(struct {
		Items []intake.Evidence `json:"items"`
		Count int               `json:"count"`
	}{Items: items, Count: len(items)})
}
