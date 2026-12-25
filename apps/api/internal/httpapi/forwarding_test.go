package httpapi

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"hireloop/api/internal/intake"
	"hireloop/api/internal/monitoring"
	"log"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestForwardSignatureAndReplay(t *testing.T) {
	now := time.Unix(1700000000, 0)
	key := []byte("01234567890123456789012345678901")
	v := newForwardVerifier([][]byte{key}, func() time.Time { return now })
	body := []byte(`{"recipient":"test","content":"hello"}`)
	mac := hmac.New(sha256.New, key)
	mac.Write([]byte("1700000000."))
	mac.Write(body)
	req := httptest.NewRequest("POST", "/internal/intake/email", nil)
	req.Header.Set("X-Hireloop-Timestamp", "1700000000")
	req.Header.Set("X-Hireloop-Signature", "v1="+base64.StdEncoding.EncodeToString(mac.Sum(nil)))
	if !v.verify(req, body) {
		t.Fatal("valid signature rejected")
	}
	if v.verify(req, append(body, 'x')) {
		t.Fatal("tampered body accepted")
	}
	if !v.claimHash(forwardedRequestHash(req.Header.Get("X-Hireloop-Timestamp"), body)) {
		t.Fatal("first delivery rejected")
	}
	if v.claimHash(forwardedRequestHash(req.Header.Get("X-Hireloop-Timestamp"), body)) {
		t.Fatal("replay accepted")
	}
	now = now.Add(6 * time.Minute)
	if v.verify(req, body) {
		t.Fatal("stale signature accepted")
	}
}

func TestForwardReplayCacheExpiresAndEvictsOldestWhenFull(t *testing.T) {
	now := time.Unix(1700000000, 0)
	v := newForwardVerifier(nil, func() time.Time { return now })
	v.max = 3
	hash := func(i int) []byte { return forwardedRequestHash(strconv.Itoa(i), nil) }
	for i := range 3 {
		if !v.claimHash(hash(i)) {
			t.Fatalf("claim %d rejected", i)
		}
		now = now.Add(time.Second)
	}
	// Full: a new claim evicts the oldest instead of being refused.
	if !v.claimHash(hash(3)) {
		t.Fatal("a full cache refused a new delivery")
	}
	if len(v.seen) != 3 {
		t.Fatalf("cache holds %d entries, want 3", len(v.seen))
	}
	if v.claimHash(hash(2)) || v.claimHash(hash(3)) {
		t.Fatal("a recent replay was accepted")
	}
	if !v.claimHash(hash(0)) {
		t.Fatal("the evicted oldest claim stayed blocked")
	}
	// A released claim can be retried, and its stale queue entry does not
	// remove the retry's slot when it expires.
	v.releaseHash(hash(3))
	if !v.claimHash(hash(3)) {
		t.Fatal("a released claim could not be retried")
	}
	now = now.Add(forwardReplayTTL + time.Second)
	if !v.claimHash(hash(9)) {
		t.Fatal("claim after expiry rejected")
	}
	if len(v.seen) != 1 {
		t.Fatalf("expired entries kept: %d", len(v.seen))
	}
}

type forwardAliases struct {
	hash string
}

func (s *forwardAliases) Resolve(_ context.Context, hash string) (string, error) {
	if hash != s.hash {
		return "", intake.ErrAliasNotFound
	}
	return "owner", nil
}

type forwardCapture struct {
	intakeStore
	owner string
	input intake.Input
}

func (s *forwardCapture) Create(_ context.Context, owner string, input intake.Input) (intake.Evidence, error) {
	s.owner = owner
	s.input = input
	return intake.Evidence{ID: "evidence"}, nil
}

type forwardReview struct {
	intakeReviewStore
	owner string
	err   error
}

func (s *forwardReview) Propose(_ context.Context, owner, id string) (intake.Proposal, error) {
	s.owner = owner
	return intake.Proposal{ID: "proposal", Status: "proposed"}, s.err
}

// The mail worker bounces on 404 but retries on 401, so the two must differ.
func TestForwardedMailToAnUnknownRecipientIsNotFound(t *testing.T) {
	key := []byte("01234567890123456789012345678901")
	known, unknown := "f1-"+strings.Repeat("a", 52), "f1-"+strings.Repeat("b", 52)
	for _, recipient := range []string{unknown + "@in.example.com", known + "@other.example.com", "someone@in.example.com"} {
		body := []byte(`{"recipient":"` + recipient + `","content":"hello"}`)
		f := newForwarding(&forwardAliases{hash: intake.HashAliasToken(known)}, "in.example.com", []string{base64.StdEncoding.EncodeToString(key)})
		ts := strconv.FormatInt(time.Now().Unix(), 10)
		mac := hmac.New(sha256.New, key)
		mac.Write([]byte(ts + "."))
		mac.Write(body)
		request := httptest.NewRequest(http.MethodPost, "/internal/intake/email", bytes.NewReader(body))
		request.Header.Set("X-Hireloop-Timestamp", ts)
		request.Header.Set("X-Hireloop-Signature", "v1="+base64.StdEncoding.EncodeToString(mac.Sum(nil)))
		response := httptest.NewRecorder()
		f.receive(response, request, &forwardCapture{}, &forwardReview{}, true)
		if response.Code != http.StatusNotFound {
			t.Errorf("%s: status = %d, want 404", recipient, response.Code)
		}
	}
}

func TestForwardedMailAgainAfterItsReviewIsNotAFailure(t *testing.T) {
	key := []byte("01234567890123456789012345678901")
	token := "f1-" + strings.Repeat("a", 52)
	body := []byte(`{"recipient":"` + token + `@in.example.com","content":"hello"}`)
	for want, err := range map[int]error{
		http.StatusOK:                 intake.ErrEvidenceReviewed,
		http.StatusServiceUnavailable: errors.New("database down"),
	} {
		f := newForwarding(&forwardAliases{hash: intake.HashAliasToken(token)}, "in.example.com", []string{base64.StdEncoding.EncodeToString(key)})
		ts := strconv.FormatInt(time.Now().Unix(), 10)
		mac := hmac.New(sha256.New, key)
		mac.Write([]byte(ts + "."))
		mac.Write(body)
		r := httptest.NewRequest("POST", "/internal/intake/email", bytes.NewReader(body))
		r.Header.Set("X-Hireloop-Timestamp", ts)
		r.Header.Set("X-Hireloop-Signature", "v1="+base64.StdEncoding.EncodeToString(mac.Sum(nil)))
		w := httptest.NewRecorder()
		f.receive(w, r, &forwardCapture{}, &forwardReview{err: err}, true)
		if w.Code != want {
			t.Errorf("%v: status = %d, want %d", err, w.Code, want)
		}
	}
}

type existingAlias struct{ forwardAliases }

func (*existingAlias) Create(context.Context, string) (intake.Alias, string, error) {
	return intake.Alias{}, "", intake.ErrAliasExists
}

func TestSecondForwardingAliasIsAConflict(t *testing.T) {
	f := newForwarding(&existingAlias{}, "in.example.com", []string{base64.StdEncoding.EncodeToString([]byte("01234567890123456789012345678901"))})
	w := httptest.NewRecorder()
	f.alias(w, httptest.NewRequest("POST", "/", nil), "owner", "create")
	if w.Code != http.StatusConflict {
		t.Fatalf("status = %d, want 409", w.Code)
	}
}

func TestForwardReceiveResolvesOwnerAndCreatesProposal(t *testing.T) {
	key := []byte("01234567890123456789012345678901")
	token := "f1-" + strings.Repeat("a", 52)
	aliases := &forwardAliases{hash: intake.HashAliasToken(token)}
	capture := &forwardCapture{}
	review := &forwardReview{}
	f := newForwarding(aliases, "in.example.com", []string{base64.StdEncoding.EncodeToString(key)})
	body := []byte(`{"recipient":"` + token + `@in.example.com","content":"hello"}`)
	ts := strconv.FormatInt(time.Now().Unix(), 10)
	mac := hmac.New(sha256.New, key)
	mac.Write([]byte(ts + "."))
	mac.Write(body)
	request := func() *http.Request {
		r := httptest.NewRequest("POST", "/internal/intake/email", bytes.NewReader(body))
		r.Header.Set("X-Hireloop-Timestamp", ts)
		r.Header.Set("X-Hireloop-Signature", "v1="+base64.StdEncoding.EncodeToString(mac.Sum(nil)))
		return r
	}
	w := httptest.NewRecorder()
	f.receive(w, request(), capture, review, true)
	if w.Code != 201 || capture.owner != "owner" || review.owner != "owner" || capture.input.SourceType != intake.SourceTypeForwarded {
		t.Fatalf("status %d, owner %q, review %q, source %q", w.Code, capture.owner, review.owner, capture.input.SourceType)
	}
	w = httptest.NewRecorder()
	f.receive(w, request(), capture, review, true)
	if w.Code != 409 {
		t.Fatalf("replay status %d", w.Code)
	}
}

func TestForwardRejectionEventDoesNotLogSignedPayloadOrAlias(t *testing.T) {
	var output bytes.Buffer
	previous := log.Writer()
	log.SetOutput(&output)
	t.Cleanup(func() { log.SetOutput(previous) })
	before, _ := monitoring.Snapshot()
	key := []byte("01234567890123456789012345678901")
	token := "f1-" + strings.Repeat("a", 52)
	f := newForwarding(&forwardAliases{hash: intake.HashAliasToken(token)}, "in.example.com",
		[]string{base64.StdEncoding.EncodeToString(key)})
	body := []byte(`{"recipient":"` + token + `@in.example.com","content":"PRIVATE_SIGNED_BODY resume secret","provider_message_id":"PRIVATE_PROVIDER_ID"}`)
	request := httptest.NewRequest(http.MethodPost, "/internal/intake/email", bytes.NewReader(body))
	request.Header.Set("X-Hireloop-Timestamp", strconv.FormatInt(time.Now().Unix(), 10))
	request.Header.Set("X-Hireloop-Signature", "v1=invalid")
	response := httptest.NewRecorder()
	f.receive(response, request, &forwardCapture{}, &forwardReview{}, true)
	if response.Code != http.StatusUnauthorized {
		t.Fatalf("invalid signature status = %d", response.Code)
	}
	got := output.String()
	if !strings.Contains(got, "event=intake_rejected reason=signature_invalid") {
		t.Fatalf("signature rejection event missing: %q", got)
	}
	for _, sensitive := range []string{string(body), token, "PRIVATE_PROVIDER_ID", "resume secret", "verification-code"} {
		if strings.Contains(got, sensitive) {
			t.Fatalf("forwarding rejection log leaked %q: %q", sensitive, got)
		}
	}
	after, _ := monitoring.Snapshot()
	if after["intake_rejected_signature_invalid"] != before["intake_rejected_signature_invalid"]+1 {
		t.Fatalf("signature rejection counter = %d", after["intake_rejected_signature_invalid"])
	}
}
func (s *forwardAliases) Active(_ context.Context, _ string) (intake.Alias, error) {
	return intake.Alias{Status: "active"}, nil
}
func (s *forwardAliases) Create(_ context.Context, _ string) (intake.Alias, string, error) {
	return intake.Alias{Status: "active"}, "f1-" + strings.Repeat("a", 52) + "@in.example.com", nil
}
func (s *forwardAliases) Rotate(_ context.Context, _ string) (intake.Alias, string, error) {
	return s.Create(context.Background(), "")
}
func (s *forwardAliases) Revoke(_ context.Context, _ string) error { return nil }
func TestForwardAliasConfirmationAndOneTimeAddress(t *testing.T) {
	f := newForwarding(&forwardAliases{}, "in.example.com", []string{base64.StdEncoding.EncodeToString([]byte("01234567890123456789012345678901"))})
	w := httptest.NewRecorder()
	f.alias(w, httptest.NewRequest("POST", "/", strings.NewReader(`{"confirm":false}`)), "owner", "rotate")
	if w.Code != 400 {
		t.Fatalf("unconfirmed rotation: %d", w.Code)
	}
	w = httptest.NewRecorder()
	f.alias(w, httptest.NewRequest("POST", "/", strings.NewReader(`{"confirm":true}`)), "owner", "rotate")
	if w.Code != 201 || !strings.Contains(w.Body.String(), `"address":"f1-`+strings.Repeat("a", 52)+`@in.example.com"`) {
		t.Fatalf("rotation: %d %s", w.Code, w.Body.String())
	}
	w = httptest.NewRecorder()
	f.alias(w, httptest.NewRequest("GET", "/", nil), "owner", "get")
	if strings.Contains(w.Body.String(), "address") {
		t.Fatal("address exposed on subsequent read")
	}
}
