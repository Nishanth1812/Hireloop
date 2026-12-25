// Package emailidentities owns user-labeled addresses used on applications.
// A verified identity proves address control only; it does not grant inbox access.
package emailidentities

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"log"
	"net/mail"
	"strings"
	"time"
	"unicode/utf8"

	"hireloop/api/internal/monitoring"
	"hireloop/api/internal/resend"
)

const (
	CodeLifetime    = 10 * time.Minute
	SendCooldown    = time.Minute
	HourlySendLimit = 5
	MaxAttempts     = 5
	maxEmailLength  = 200
	maxLabelLength  = 80
)

var (
	ErrUnavailable     = errors.New("email identity verification unavailable")
	ErrInvalidInput    = errors.New("invalid email identity")
	ErrNotFound        = errors.New("email identity not found")
	ErrAlreadyVerified = errors.New("email identity already verified")
	ErrRateLimited     = errors.New("email identity verification rate limited")
	ErrInvalidCode     = errors.New("invalid verification code")
	ErrExpiredCode     = errors.New("verification code expired")
	ErrDelivery        = errors.New("verification email could not be sent")
)

// Identity is safe to return from routes and include in an account export.
// Verification codes and their digests are never part of this shape.
type Identity struct {
	ID           string     `json:"id"`
	EmailAddress string     `json:"email_address"`
	Label        string     `json:"label"`
	Verified     bool       `json:"verified"`
	CreatedAt    time.Time  `json:"created_at"`
	VerifiedAt   *time.Time `json:"verified_at,omitempty"`
}

// SendReservation identifies the quota slot and challenge reserved by
// StartVerification so a definite send failure can release it without
// disturbing concurrent or newer sends.
type SendReservation struct {
	SendID     int64
	IdentityID string
	CodeHash   []byte
	PrevSentAt *time.Time
}

// Store contains the owner-scoped persistence operations needed by Service.
type Store interface {
	List(context.Context, string) ([]Identity, error)
	Get(context.Context, string, string) (Identity, error)
	StartVerification(context.Context, string, string, string, []byte) (Identity, SendReservation, error)
	ReleaseVerification(context.Context, string, SendReservation) error
	Verify(context.Context, string, string, string) (Identity, error)
}

// Sender is the existing Resend adapter's sending surface.
type Sender interface {
	Send(context.Context, string, resend.Message) (resend.Result, error)
}

// Service validates addresses, creates short-lived verification challenges,
// and delivers them through the configured Resend sender.
type Service struct {
	store  Store
	sender Sender
	from   string
}

func NewService(store Store, sender Sender, from string) *Service {
	return &Service{store: store, sender: sender, from: strings.TrimSpace(from)}
}

func (s *Service) storeAvailable() bool {
	return s != nil && s.store != nil
}

func (s *Service) canSend() bool {
	return s.storeAvailable() && s.sender != nil && s.from != ""
}

func (s *Service) List(ctx context.Context, owner string) ([]Identity, error) {
	if !s.storeAvailable() {
		return nil, ErrUnavailable
	}
	if strings.TrimSpace(owner) == "" {
		return nil, ErrInvalidInput
	}
	return s.store.List(ctx, owner)
}

func (s *Service) Add(ctx context.Context, owner, email, label string) (Identity, error) {
	if !s.canSend() {
		return Identity{}, ErrUnavailable
	}
	owner = strings.TrimSpace(owner)
	email, ok := normalizeEmail(email)
	if owner == "" || !ok {
		return Identity{}, ErrInvalidInput
	}
	label = strings.TrimSpace(label)
	if utf8.RuneCountInString(label) < 1 || utf8.RuneCountInString(label) > maxLabelLength {
		return Identity{}, ErrInvalidInput
	}
	return s.start(ctx, owner, email, label)
}

func (s *Service) Resend(ctx context.Context, owner, id string) (Identity, error) {
	if !s.canSend() {
		return Identity{}, ErrUnavailable
	}
	owner = strings.TrimSpace(owner)
	if owner == "" || strings.TrimSpace(id) == "" {
		return Identity{}, ErrInvalidInput
	}
	identity, err := s.store.Get(ctx, owner, id)
	if err != nil {
		return Identity{}, err
	}
	if identity.Verified {
		return Identity{}, ErrAlreadyVerified
	}
	return s.start(ctx, owner, identity.EmailAddress, identity.Label)
}

func (s *Service) Verify(ctx context.Context, owner, id, code string) (Identity, error) {
	if !s.storeAvailable() {
		return Identity{}, ErrUnavailable
	}
	owner = strings.TrimSpace(owner)
	if owner == "" || strings.TrimSpace(id) == "" {
		return Identity{}, ErrInvalidInput
	}
	return s.store.Verify(ctx, owner, id, code)
}

func (s *Service) start(ctx context.Context, owner, email, label string) (Identity, error) {
	code, err := newCode()
	if err != nil {
		return Identity{}, ErrUnavailable
	}
	digest := hashCode(code)
	identity, reservation, err := s.store.StartVerification(ctx, owner, email, label, digest[:])
	if err != nil {
		return Identity{}, err
	}
	message := resend.Message{
		From: s.from, To: []string{email}, Subject: "Verify your Hireloop application email",
		Text: "Your Hireloop application email verification code is " + code + ".\n\nIt expires in 10 minutes. If you did not request it, you can ignore this email.",
	}
	result, err := s.sender.Send(ctx, "email-identity-"+hex.EncodeToString(digest[:]), message)
	if err != nil || result.Status != resend.StatusAccepted {
		// Release the reserved quota only on definite non-delivery; ambiguous
		// outcomes (such as timeouts) keep the reservation.
		if result.Status == resend.StatusRetryable || result.Status == resend.StatusPermanent {
			releaseCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
			_ = s.store.ReleaseVerification(releaseCtx, owner, reservation)
			cancel()
		}
		reason := "provider_rejected"
		if err != nil {
			reason = "provider_error"
		}
		monitoring.Count("email_verification_send_failed")
		log.Printf("event=email_verification_send_failed reason=%s", reason)
		// Provider errors are deliberately discarded so neither logs nor API
		// responses can accidentally include the recipient or verification code.
		return Identity{}, ErrDelivery
	}
	return identity, nil
}

func normalizeEmail(raw string) (string, bool) {
	email := strings.TrimSpace(raw)
	if len(email) < 3 || len(email) > maxEmailLength || strings.ContainsAny(email, "\x00\r\n\t ") {
		return "", false
	}
	parsed, err := mail.ParseAddress(email)
	if err != nil || parsed.Address != email || !strings.Contains(email, "@") {
		return "", false
	}
	return strings.ToLower(email), true
}

func newCode() (string, error) {
	var raw [16]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", err
	}
	return hex.EncodeToString(raw[:]), nil
}

func hashCode(code string) [sha256.Size]byte {
	raw, err := hex.DecodeString(code)
	if err != nil {
		return sha256.Sum256([]byte(code))
	}
	return sha256.Sum256(raw)
}

func codeMatches(stored []byte, code string) bool {
	var decoded [16]byte
	raw, err := hex.DecodeString(code)
	validCode := err == nil && len(raw) == len(decoded)
	if validCode {
		copy(decoded[:], raw)
	}
	candidate := sha256.Sum256(decoded[:])
	var expected [sha256.Size]byte
	validHash := len(stored) == len(expected)
	if validHash {
		copy(expected[:], stored)
	}
	matched := subtle.ConstantTimeCompare(expected[:], candidate[:])
	return validCode && validHash && matched == 1
}
