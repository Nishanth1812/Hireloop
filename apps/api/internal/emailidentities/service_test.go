package emailidentities

import (
	"bytes"
	"context"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"log"
	"regexp"
	"strings"
	"testing"
	"time"

	"hireloop/api/internal/monitoring"
	"hireloop/api/internal/resend"
)

type memoryStore struct {
	items   map[string]Identity
	owners  map[string]string
	hashes  map[string][]byte
	sentAt  map[string]time.Time
	attempt map[string]int
	nextID  int
}

func newMemoryStore() *memoryStore {
	return &memoryStore{
		items: map[string]Identity{}, owners: map[string]string{}, hashes: map[string][]byte{},
		sentAt: map[string]time.Time{}, attempt: map[string]int{},
	}
}

func (s *memoryStore) List(_ context.Context, owner string) ([]Identity, error) {
	items := []Identity{}
	for id, item := range s.items {
		if s.owners[id] == owner {
			items = append(items, item)
		}
	}
	return items, nil
}

func (s *memoryStore) Get(_ context.Context, owner, id string) (Identity, error) {
	item, ok := s.items[id]
	if !ok || s.owners[id] != owner {
		return Identity{}, ErrNotFound
	}
	return item, nil
}

func (s *memoryStore) StartVerification(_ context.Context, owner, email, label string, hash []byte) (Identity, SendReservation, error) {
	for id, item := range s.items {
		if s.owners[id] != owner || item.EmailAddress != email {
			continue
		}
		if item.Verified {
			return Identity{}, SendReservation{}, ErrAlreadyVerified
		}
		if prev, ok := s.sentAt[id]; ok && time.Since(prev) < SendCooldown {
			return Identity{}, SendReservation{}, ErrRateLimited
		}
		var prevPtr *time.Time
		if prev, ok := s.sentAt[id]; ok {
			p := prev
			prevPtr = &p
		}
		item.Label = label
		s.items[id] = item
		s.hashes[id] = append([]byte(nil), hash...)
		s.sentAt[id] = time.Now()
		s.attempt[id] = 0
		return item, SendReservation{IdentityID: id, CodeHash: append([]byte(nil), hash...), PrevSentAt: prevPtr}, nil
	}
	s.nextID++
	id := "identity-" + string(rune('0'+s.nextID))
	item := Identity{ID: id, EmailAddress: email, Label: label, CreatedAt: time.Now().UTC()}
	s.items[id], s.owners[id], s.hashes[id], s.sentAt[id] = item, owner, append([]byte(nil), hash...), time.Now()
	s.attempt[id] = 0
	return item, SendReservation{IdentityID: id, CodeHash: append([]byte(nil), hash...)}, nil
}

func (s *memoryStore) ReleaseVerification(_ context.Context, owner string, res SendReservation) error {
	if s.owners[res.IdentityID] != owner {
		return nil
	}
	if subtle.ConstantTimeCompare(s.hashes[res.IdentityID], res.CodeHash) != 1 {
		return nil
	}
	delete(s.hashes, res.IdentityID)
	if res.PrevSentAt != nil {
		s.sentAt[res.IdentityID] = *res.PrevSentAt
	} else {
		delete(s.sentAt, res.IdentityID)
	}
	return nil
}

func (s *memoryStore) Verify(_ context.Context, owner, id, code string) (Identity, error) {
	item, ok := s.items[id]
	if !ok || s.owners[id] != owner {
		return Identity{}, ErrNotFound
	}
	if item.Verified {
		return Identity{}, ErrAlreadyVerified
	}
	if !codeMatches(s.hashes[id], code) {
		s.attempt[id]++
		if s.attempt[id] >= MaxAttempts {
			delete(s.hashes, id)
		}
		return Identity{}, ErrInvalidCode
	}
	item.Verified = true
	now := time.Now().UTC()
	item.VerifiedAt = &now
	s.items[id] = item
	delete(s.hashes, id)
	return item, nil
}

type captureSender struct {
	messages []resend.Message
	keys     []string
	err      error
	status   resend.Status
	onSend   func()
}

func (s *captureSender) Send(_ context.Context, key string, message resend.Message) (resend.Result, error) {
	if s.onSend != nil {
		s.onSend()
	}
	s.keys = append(s.keys, key)
	s.messages = append(s.messages, message)
	if s.status != "" && s.status != resend.StatusAccepted {
		err := s.err
		if err == nil {
			err = errors.New("send failed")
		}
		return resend.Result{Status: s.status}, err
	}
	if s.err != nil {
		return resend.Result{Status: resend.StatusPermanent}, s.err
	}
	return resend.Result{Status: resend.StatusAccepted, MessageID: "sent"}, nil
}

var codePattern = regexp.MustCompile(`\b[a-f0-9]{32}\b`)

func codeFromMessage(t *testing.T, message resend.Message) string {
	t.Helper()
	code := codePattern.FindString(message.Text)
	if code == "" {
		t.Fatalf("message contains no verification code: %q", message.Text)
	}
	return code
}

func TestServiceAddStoresOnlyCodeHashAndVerifies(t *testing.T) {
	store := newMemoryStore()
	sender := &captureSender{}
	service := NewService(store, sender, "Hireloop <noreply@example.com>")

	identity, err := service.Add(context.Background(), "verified-owner", " Person@Example.com ", "Work")
	if err != nil {
		t.Fatal(err)
	}
	if identity.EmailAddress != "person@example.com" || identity.Label != "Work" || identity.Verified {
		t.Fatalf("identity = %+v", identity)
	}
	if len(sender.messages) != 1 || len(sender.messages[0].To) != 1 || sender.messages[0].To[0] != identity.EmailAddress {
		t.Fatalf("sent messages = %+v", sender.messages)
	}
	code := codeFromMessage(t, sender.messages[0])
	decoded, err := hex.DecodeString(code)
	if err != nil || len(decoded) != 16 {
		t.Fatalf("verification code is not a 128-bit random code: %q, %v", code, err)
	}
	if len(store.hashes[identity.ID]) != 32 || subtle.ConstantTimeCompare(store.hashes[identity.ID], []byte(code)) == 1 {
		t.Fatalf("stored code is not a digest: %x", store.hashes[identity.ID])
	}
	encoded, err := json.Marshal(identity)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(encoded), code) {
		t.Fatalf("identity response leaks verification code: %s", encoded)
	}

	verified, err := service.Verify(context.Background(), "verified-owner", identity.ID, code)
	if err != nil || !verified.Verified {
		t.Fatalf("verification = %+v, %v", verified, err)
	}
	if _, err := service.Verify(context.Background(), "another-owner", identity.ID, code); !errors.Is(err, ErrNotFound) {
		t.Fatalf("cross-owner verification error = %v, want ErrNotFound", err)
	}
}

func TestServiceDoesNotCreateIdentityWithoutResend(t *testing.T) {
	store := newMemoryStore()
	service := NewService(store, nil, "Hireloop <noreply@example.com>")
	if _, err := service.Add(context.Background(), "owner", "person@example.com", "Personal"); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("Add error = %v, want ErrUnavailable", err)
	}
	if len(store.items) != 0 {
		t.Fatalf("created %d identities without a sender", len(store.items))
	}
}

func TestServiceDoesNotExposeProviderFailureDetails(t *testing.T) {
	var output bytes.Buffer
	previous := log.Writer()
	log.SetOutput(&output)
	t.Cleanup(func() { log.SetOutput(previous) })
	before, _ := monitoring.Snapshot()
	store := newMemoryStore()
	sender := &captureSender{err: errors.New("provider response included sensitive details")}
	service := NewService(store, sender, "noreply@example.com")
	_, err := service.Add(context.Background(), "owner", "person@example.com", "Personal")
	if !errors.Is(err, ErrDelivery) {
		t.Fatalf("Add error = %v, want ErrDelivery", err)
	}
	if strings.Contains(err.Error(), "provider response") {
		t.Fatalf("provider details leaked: %v", err)
	}
	if code := codePattern.FindString(sender.messages[0].Text); code != "" && strings.Contains(err.Error(), code) {
		t.Fatalf("verification code leaked: %v", err)
	}
	logged := output.String()
	if !strings.Contains(logged, "event=email_verification_send_failed reason=provider_error") {
		t.Fatalf("missing redacted send failure event: %q", logged)
	}
	for _, sensitive := range []string{"person@example.com", codeFromMessage(t, sender.messages[0]), "sensitive details"} {
		if strings.Contains(logged, sensitive) {
			t.Fatalf("verification send log leaked %q: %q", sensitive, logged)
		}
	}
	after, _ := monitoring.Snapshot()
	if after["email_verification_send_failed"] != before["email_verification_send_failed"]+1 {
		t.Fatalf("send failure counter = %d, want %d", after["email_verification_send_failed"], before["email_verification_send_failed"]+1)
	}
}

func TestServiceRateLimitsBeforeSendingAnotherCode(t *testing.T) {
	store := newMemoryStore()
	sender := &captureSender{}
	service := NewService(store, sender, "noreply@example.com")
	if _, err := service.Add(context.Background(), "owner", "person@example.com", "Personal"); err != nil {
		t.Fatal(err)
	}
	if _, err := service.Add(context.Background(), "owner", "person@example.com", "Personal"); !errors.Is(err, ErrRateLimited) {
		t.Fatalf("second Add error = %v, want ErrRateLimited", err)
	}
	if len(sender.messages) != 1 {
		t.Fatalf("sent %d messages, want 1", len(sender.messages))
	}
}

func TestCodeMatchesUsesDigestForValidAndInvalidInputs(t *testing.T) {
	code := "0123456789abcdef0123456789abcdef"
	digest := hashCode(code)
	if !codeMatches(digest[:], code) {
		t.Fatal("expected original code to match its digest")
	}
	if codeMatches(digest[:], "0123456789abcdef0123456789abcdeg") {
		t.Fatal("invalid hex code unexpectedly matched")
	}
}

func TestServiceDefiniteFailureReleasesQuotaWhileAmbiguousKeepsIt(t *testing.T) {
	store := newMemoryStore()
	sender := &captureSender{status: resend.StatusRetryable, err: errors.New("provider 503")}
	service := NewService(store, sender, "noreply@example.com")

	if _, err := service.Add(context.Background(), "owner", "retry@example.com", "Work"); !errors.Is(err, ErrDelivery) {
		t.Fatalf("first Add = %v, want ErrDelivery", err)
	}
	// Definite failure must release the reservation so an immediate retry succeeds.
	sender.status = resend.StatusAccepted
	sender.err = nil
	if _, err := service.Add(context.Background(), "owner", "retry@example.com", "Work"); err != nil {
		t.Fatalf("retry after definite failure = %v, want success", err)
	}

	// Ambiguous failure (e.g. timeout) must keep the reservation to prevent abuse.
	sender.status = resend.StatusAmbiguous
	sender.err = errors.New("timeout")
	if _, err := service.Add(context.Background(), "owner", "ambig@example.com", "Personal"); !errors.Is(err, ErrDelivery) {
		t.Fatalf("ambiguous Add = %v, want ErrDelivery", err)
	}
	sender.status = resend.StatusAccepted
	sender.err = nil
	if _, err := service.Add(context.Background(), "owner", "ambig@example.com", "Personal"); !errors.Is(err, ErrRateLimited) {
		t.Fatalf("immediate retry after ambiguous failure = %v, want ErrRateLimited", err)
	}
}
