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
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"hireloop/api/internal/intake"
)

type aliasStore interface {
	Active(context.Context, string) (intake.Alias, error)
	Create(context.Context, string) (intake.Alias, string, error)
	Rotate(context.Context, string) (intake.Alias, string, error)
	Revoke(context.Context, string) error
	Resolve(context.Context, string) (string, error)
}
type forwardVerifier struct {
	keys [][]byte
	now  func() time.Time
	mu   sync.Mutex
	seen map[[32]byte]time.Time
}

func newForwardVerifier(keys [][]byte, now func() time.Time) *forwardVerifier {
	if now == nil {
		now = time.Now
	}
	return &forwardVerifier{keys: keys, now: now, seen: make(map[[32]byte]time.Time)}
}
func (v *forwardVerifier) verify(r *http.Request, body []byte) bool {
	ts, sig := r.Header.Get("X-Hireloop-Timestamp"), r.Header.Get("X-Hireloop-Signature")
	if len(v.keys) == 0 || len(ts) == 0 || len(ts) > 12 || !regexp.MustCompile(`^[0-9]+$`).MatchString(ts) || len(sig) > 100 || !strings.HasPrefix(sig, "v1=") {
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
func (v *forwardVerifier) claim(ts string, body []byte) bool {
	sum := sha256.Sum256(append(append([]byte(ts), '.'), body...))
	v.mu.Lock()
	defer v.mu.Unlock()
	now := v.now()
	for key, expiry := range v.seen {
		if !expiry.After(now) {
			delete(v.seen, key)
		}
	}
	if _, ok := v.seen[sum]; ok || len(v.seen) >= 4096 {
		return false
	}
	v.seen[sum] = now.Add(11 * time.Minute)
	return true
}

func (v *forwardVerifier) release(ts string, body []byte) {
	sum := sha256.Sum256(append(append([]byte(ts), '.'), body...))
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
	return &forwarding{aliases: store, domain: domain, verifier: newForwardVerifier(keys, nil), aliasLimit: newIntakeLimiter(defaultIntakePolicy()), mailLimit: newIntakeLimiter(defaultIntakePolicy())}
}
func (f *forwarding) alias(w http.ResponseWriter, r *http.Request, owner, action string) {
	if f == nil {
		http.Error(w, "forwarding unavailable", 503)
		return
	}
	if action != "get" && !f.aliasLimit.allow(owner) {
		w.Header().Set("Retry-After", "60")
		http.Error(w, "rate limited", 429)
		return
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
		} else {
			http.Error(w, "forwarding unavailable", 503)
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
		return token + "@" + f.domain
	}()})
}
func (f *forwarding) receive(w http.ResponseWriter, r *http.Request, store intakeStore, review intakeReviewStore, enabled bool) {
	if f == nil || store == nil || review == nil || !enabled {
		http.Error(w, "forwarding unavailable", 503)
		return
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, intakeJSONBodyLimit))
	if err != nil {
		http.Error(w, "request too large", 413)
		return
	}
	if !f.verifier.verify(r, body) {
		http.Error(w, "unauthorized", 401)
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
		http.Error(w, "invalid request", 400)
		return
	}
	parts := strings.Split(strings.ToLower(in.Recipient), "@")
	if len(parts) != 2 || parts[1] != f.domain || !recipientPattern.MatchString(parts[0]) {
		http.Error(w, "unauthorized", 401)
		return
	}
	hash := intake.HashAliasToken(parts[0])
	if !f.mailLimit.allow(hash) {
		w.Header().Set("Retry-After", "60")
		http.Error(w, "rate limited", 429)
		return
	}
	owner, err := f.aliases.Resolve(r.Context(), hash)
	if err != nil {
		if errors.Is(err, intake.ErrAliasNotFound) {
			http.Error(w, "unauthorized", 401)
		} else {
			http.Error(w, "forwarding unavailable", 503)
		}
		return
	}
	if !f.verifier.claim(r.Header.Get("X-Hireloop-Timestamp"), body) {
		http.Error(w, "duplicate request", 409)
		return
	}
	completed := false
	defer func() {
		if !completed {
			f.verifier.release(r.Header.Get("X-Hireloop-Timestamp"), body)
		}
	}()
	evidence, err := store.Create(r.Context(), owner, intake.Input{Content: in.Content, SourceType: intake.SourceTypeForwarded})
	if err != nil {
		if errors.Is(err, intake.ErrInvalid) || errors.Is(err, intake.ErrTooLarge) {
			http.Error(w, "invalid content", 400)
		} else {
			http.Error(w, "forwarding unavailable", 503)
		}
		return
	}
	proposal, err := review.Propose(r.Context(), owner, evidence.ID)
	if err != nil {
		http.Error(w, "forwarding unavailable", 503)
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
