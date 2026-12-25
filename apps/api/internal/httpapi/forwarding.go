package httpapi

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"hireloop/api/internal/intake"
	"hireloop/api/internal/monitoring"
)

type aliasStore interface {
	Active(context.Context, string) (intake.Alias, error)
	Create(context.Context, string) (intake.Alias, string, error)
	Rotate(context.Context, string) (intake.Alias, string, error)
	Revoke(context.Context, string) error
	Resolve(context.Context, string) (string, error)
}

// The in-memory replay cache is used only when the store has no persistent
// replay table. Entries outlive the signature's five-minute window, so a
// replay is caught for as long as its signature could still verify.
const (
	forwardReplayTTL     = 11 * time.Minute
	forwardReplayEntries = 4096
)

type replayEntry struct {
	sum    [sha256.Size]byte
	expiry time.Time
}

type forwardVerifier struct {
	keys [][]byte
	now  func() time.Time
	mu   sync.Mutex
	seen map[[sha256.Size]byte]time.Time
	// order holds claims oldest first. Every claim gets the same TTL, so
	// expiry order is insertion order: expiring and evicting only ever look at
	// the front, never the whole map.
	order []replayEntry
	head  int
	max   int
}

func newForwardVerifier(keys [][]byte, now func() time.Time) *forwardVerifier {
	if now == nil {
		now = time.Now
	}
	return &forwardVerifier{keys: keys, now: now, seen: make(map[[sha256.Size]byte]time.Time), max: forwardReplayEntries}
}

var forwardTimestampPattern = regexp.MustCompile(`^[0-9]+$`)

func (v *forwardVerifier) verify(r *http.Request, body []byte) bool {
	ts, sig := r.Header.Get("X-Hireloop-Timestamp"), r.Header.Get("X-Hireloop-Signature")
	if len(v.keys) == 0 || len(ts) == 0 || len(ts) > 12 || !forwardTimestampPattern.MatchString(ts) || len(sig) > 100 || !strings.HasPrefix(sig, "v1=") {
		return false
	}
	seconds, err := strconv.ParseInt(ts, 10, 64)
	if err != nil {
		return false
	}
	delta := v.now().Sub(time.Unix(seconds, 0))
	if delta < -5*time.Minute || delta > 5*time.Minute {
		return false
	}
	got, err := base64.StdEncoding.DecodeString(strings.TrimPrefix(sig, "v1="))
	if err != nil || len(got) != sha256.Size {
		return false
	}
	valid := 0
	for _, key := range v.keys {
		mac := hmac.New(sha256.New, key)
		mac.Write([]byte(ts))
		mac.Write([]byte("."))
		mac.Write(body)
		valid |= subtle.ConstantTimeCompare(got, mac.Sum(nil))
	}
	return valid == 1
}
func forwardedRequestHash(ts string, body []byte) []byte {
	hash := sha256.New()
	_, _ = hash.Write([]byte(ts))
	_, _ = hash.Write([]byte{'.'})
	_, _ = hash.Write(body)
	return hash.Sum(nil)
}

func (v *forwardVerifier) claimHash(hash []byte) bool {
	var sum [sha256.Size]byte
	copy(sum[:], hash)
	v.mu.Lock()
	defer v.mu.Unlock()
	now := v.now()
	for v.head < len(v.order) && !v.order[v.head].expiry.After(now) {
		v.popOldest()
	}
	if expiry, ok := v.seen[sum]; ok && expiry.After(now) {
		return false
	}
	// A full cache drops its oldest claim instead of refusing every new
	// delivery. Only the signed email worker can add entries, and a dropped
	// claim is already past most of its signature window.
	for len(v.seen) >= v.max && v.head < len(v.order) {
		v.popOldest()
	}
	expiry := now.Add(forwardReplayTTL)
	v.seen[sum] = expiry
	v.order = append(v.order, replayEntry{sum: sum, expiry: expiry})
	return true
}

// popOldest removes the front claim. An entry whose hash was released or
// claimed again later no longer owns the map slot, so the slot is kept.
func (v *forwardVerifier) popOldest() {
	entry := v.order[v.head]
	v.order[v.head] = replayEntry{}
	v.head++
	if current, ok := v.seen[entry.sum]; ok && current.Equal(entry.expiry) {
		delete(v.seen, entry.sum)
	}
	if v.head > len(v.order)/2 {
		v.order = append(v.order[:0], v.order[v.head:]...)
		v.head = 0
	}
}

func (v *forwardVerifier) releaseHash(hash []byte) {
	var sum [sha256.Size]byte
	copy(sum[:], hash)
	v.mu.Lock()
	defer v.mu.Unlock()
	delete(v.seen, sum)
}

type forwarding struct {
	aliases               aliasStore
	domain                string
	verifier              *forwardVerifier
	aliasLimit, mailLimit *intakeLimiter
}

var recipientPattern = regexp.MustCompile(`^f1-[a-z2-7]{52}$`)

func newForwarding(store aliasStore, domain string, secrets []string) *forwarding {
	domain = strings.ToLower(strings.TrimSpace(domain))
	if store == nil || domain == "" || !regexp.MustCompile(`^[a-z0-9](?:[a-z0-9.-]*[a-z0-9])?$`).MatchString(domain) || strings.Contains(domain, "..") || len(secrets) == 0 {
		return nil
	}
	var keys [][]byte
	for _, s := range secrets {
		b, err := base64.StdEncoding.DecodeString(strings.TrimSpace(s))
		if err != nil || len(b) < 32 {
			return nil
		}
		keys = append(keys, b)
	}
	shared, _ := store.(intake.RequestRateStore)
	return &forwarding{
		aliases: store, domain: domain, verifier: newForwardVerifier(keys, nil),
		aliasLimit: newScopedIntakeLimiter(defaultIntakePolicy(), "alias_management", shared),
		mailLimit:  newScopedIntakeLimiter(defaultIntakePolicy(), "forwarded_mail", shared),
	}
}
func (f *forwarding) alias(w http.ResponseWriter, r *http.Request, owner, action string) {
	if f == nil {
		http.Error(w, "forwarding unavailable", http.StatusServiceUnavailable)
		return
	}
	if action != "get" {
		allowed, err := f.aliasLimit.allowRequest(r.Context(), owner, nil)
		if err != nil {
			recordIntakeRejection("rate_limit_unavailable")
			http.Error(w, "forwarding unavailable", http.StatusServiceUnavailable)
			return
		}
		if !allowed {
			recordIntakeRejection("rate_limited")
			w.Header().Set("Retry-After", "60")
			http.Error(w, "rate limited", http.StatusTooManyRequests)
			return
		}
	}
	if action == "rotate" || action == "revoke" {
		var in intake.ConfirmInput
		if !decodeReviewRequest(w, r, &in) {
			return
		}
		if !in.Confirm {
			http.Error(w, "explicit confirmation is required", 400)
			return
		}
	}
	var a intake.Alias
	var token string
	var err error
	switch action {
	case "get":
		a, err = f.aliases.Active(r.Context(), owner)
	case "create":
		a, token, err = f.aliases.Create(r.Context(), owner)
	case "rotate":
		a, token, err = f.aliases.Rotate(r.Context(), owner)
	case "revoke":
		err = f.aliases.Revoke(r.Context(), owner)
	}
	if err != nil {
		if errors.Is(err, intake.ErrAliasNotFound) {
			http.Error(w, "alias not found", 404)
		} else if errors.Is(err, intake.ErrAliasExists) {
			http.Error(w, "a forwarding address already exists", http.StatusConflict)
		} else {
			http.Error(w, "forwarding unavailable", http.StatusServiceUnavailable)
		}
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	if action == "revoke" {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	if token != "" {
		w.WriteHeader(http.StatusCreated)
	}
	_ = json.NewEncoder(w).Encode(struct {
		Alias   intake.Alias `json:"alias"`
		Address string       `json:"address,omitempty"`
	}{a, func() string {
		if token == "" {
			return ""
		}
		return token
	}()})
}
func (f *forwarding) receive(w http.ResponseWriter, r *http.Request, store intakeStore, review intakeReviewStore, enabled bool) {
	if f == nil || store == nil || review == nil || !enabled {
		http.Error(w, "forwarding unavailable", http.StatusServiceUnavailable)
		return
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, intakeJSONBodyLimit))
	if err != nil {
		recordIntakeRejection("request_too_large")
		http.Error(w, "request too large", http.StatusRequestEntityTooLarge)
		return
	}
	if !f.verifier.verify(r, body) {
		recordIntakeRejection("signature_invalid")
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	var in struct {
		Recipient         string `json:"recipient"`
		Content           string `json:"content"`
		ProviderMessageID string `json:"provider_message_id"`
	}
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.DisallowUnknownFields()
	if dec.Decode(&in) != nil || dec.Decode(&struct{}{}) != io.EOF || len(in.ProviderMessageID) > 500 {
		recordIntakeRejection("invalid_request")
		http.Error(w, "invalid request", 400)
		return
	}
	// 401 is only for a bad signature, which a corrected secret or clock can
	// fix. A recipient that does not exist is a 404, so the mail can bounce.
	parts := strings.Split(strings.ToLower(in.Recipient), "@")
	if len(parts) != 2 || parts[1] != f.domain || !recipientPattern.MatchString(parts[0]) {
		recordIntakeRejection("invalid_recipient")
		http.Error(w, "unknown recipient", http.StatusNotFound)
		return
	}
	hash := intake.HashAliasToken(parts[0])
	owner, err := f.aliases.Resolve(r.Context(), hash)
	if err != nil {
		if errors.Is(err, intake.ErrAliasNotFound) {
			recordIntakeRejection("unknown_alias")
			http.Error(w, "unknown recipient", http.StatusNotFound)
		} else {
			recordIntakeRejection("alias_store_unavailable")
			http.Error(w, "forwarding unavailable", http.StatusServiceUnavailable)
		}
		return
	}
	allowed, err := f.mailLimit.allowRequest(r.Context(), owner, []byte(hash))
	if err != nil {
		recordIntakeRejection("rate_limit_unavailable")
		http.Error(w, "forwarding unavailable", http.StatusServiceUnavailable)
		return
	}
	if !allowed {
		recordIntakeRejection("rate_limited")
		w.Header().Set("Retry-After", "60")
		http.Error(w, "rate limited", http.StatusTooManyRequests)
		return
	}
	timestamp := r.Header.Get("X-Hireloop-Timestamp")
	requestHash := forwardedRequestHash(timestamp, body)
	replayStore, persistentReplay := store.(intake.RequestReplayStore)
	claimed := false
	if persistentReplay {
		claimed, err = replayStore.ClaimSignedRequest(r.Context(), owner, requestHash)
	} else {
		claimed = f.verifier.claimHash(requestHash)
	}
	if err != nil {
		recordIntakeRejection("replay_guard_unavailable")
		http.Error(w, "forwarding unavailable", http.StatusServiceUnavailable)
		return
	}
	if !claimed {
		recordIntakeRejection("replayed_request")
		http.Error(w, "duplicate request", http.StatusConflict)
		return
	}
	completed := false
	defer func() {
		if !completed {
			if persistentReplay {
				// The claim must be released even when the client has gone away.
				if err := replayStore.ReleaseSignedRequest(context.WithoutCancel(r.Context()), owner, requestHash); err != nil {
					monitoring.Count("intake_replay_release_failed")
					log.Printf("event=intake_replay_release_failed")
				}
			} else {
				f.verifier.releaseHash(requestHash)
			}
		}
	}()
	evidence, err := store.Create(r.Context(), owner, intake.Input{Content: in.Content, SourceType: intake.SourceTypeForwarded})
	if err != nil {
		if errors.Is(err, intake.ErrInvalid) || errors.Is(err, intake.ErrTooLarge) {
			reason := "invalid_content"
			if errors.Is(err, intake.ErrTooLarge) {
				reason = "content_too_large"
			}
			recordIntakeRejection(reason)
			http.Error(w, "invalid content", 400)
		} else {
			recordIntakeRejection("storage_unavailable")
			http.Error(w, "forwarding unavailable", http.StatusServiceUnavailable)
		}
		return
	}
	proposal, err := review.Propose(r.Context(), owner, evidence.ID)
	if errors.Is(err, intake.ErrEvidenceReviewed) {
		// The same email arrived again after its review. It is already handled,
		// so the sender must not see a failure and retry or bounce it.
		completed = true
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(struct {
			EvidenceID string `json:"evidence_id"`
			Status     string `json:"status"`
		}{evidence.ID, "already_reviewed"})
		return
	}
	if err != nil {
		recordIntakeRejection("proposal_unavailable")
		http.Error(w, "forwarding unavailable", http.StatusServiceUnavailable)
		return
	}
	completed = true
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(201)
	_ = json.NewEncoder(w).Encode(struct {
		EvidenceID string `json:"evidence_id"`
		ProposalID string `json:"proposal_id"`
		Status     string `json:"status"`
	}{evidence.ID, proposal.ID, proposal.Status})
}
