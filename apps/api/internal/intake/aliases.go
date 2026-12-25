package intake

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/base32"
	"encoding/hex"
	"errors"
	"strings"
	"time"

	"hireloop/api/internal/applications"
)

var (
	ErrAliasNotFound = errors.New("intake: alias not found")
	ErrAliasExists   = errors.New("intake: an active alias already exists")
)

type Alias struct {
	ID        string     `json:"id"`
	Masked    string     `json:"masked"`
	Status    string     `json:"status"`
	CreatedAt time.Time  `json:"created_at"`
	RetiredAt *time.Time `json:"retired_at,omitempty"`
}

type PostgresAliasStore struct {
	DB     *sql.DB
	Domain string
}

func GenerateAliasToken() (string, error) {
	var b [32]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return "f1-" + strings.ToLower(base32.StdEncoding.WithPadding(base32.NoPadding).EncodeToString(b[:])), nil
}

func HashAliasToken(token string) string {
	sum := sha256.Sum256([]byte(strings.ToLower(token)))
	return hex.EncodeToString(sum[:])
}

func (s *PostgresAliasStore) validate(owner string) (string, error) {
	owner = strings.TrimSpace(owner)
	if owner == "" {
		return "", errors.New("intake: owner required")
	}
	if s == nil || s.DB == nil || strings.TrimSpace(s.Domain) == "" {
		return "", errors.New("intake: alias store unavailable")
	}
	return owner, nil
}
func (s *PostgresAliasStore) scan(row *sql.Row) (Alias, error) {
	var a Alias
	err := row.Scan(&a.ID, &a.Status, &a.CreatedAt, &a.RetiredAt)
	if errors.Is(err, sql.ErrNoRows) {
		return Alias{}, ErrAliasNotFound
	}
	a.Masked = "f1-…@" + s.Domain
	return a, err
}
func (s *PostgresAliasStore) Active(ctx context.Context, owner string) (Alias, error) {
	owner, err := s.validate(owner)
	if err != nil {
		return Alias{}, err
	}
	return s.scan(s.DB.QueryRowContext(ctx, `SELECT id::text, status, created_at, retired_at FROM public.intake_aliases WHERE user_id = $1 AND status = 'active'`, owner))
}
func (s *PostgresAliasStore) Resolve(ctx context.Context, tokenHash string) (string, error) {
	if s == nil || s.DB == nil {
		return "", errors.New("intake: alias store unavailable")
	}
	decoded, err := hex.DecodeString(tokenHash)
	if err != nil || len(decoded) != sha256.Size || tokenHash != strings.ToLower(tokenHash) {
		return "", errors.New("intake: invalid alias hash")
	}
	var owner string
	err = s.DB.QueryRowContext(ctx, `SELECT user_id FROM public.intake_aliases WHERE token_hash = $1 AND status = 'active'`, tokenHash).Scan(&owner)
	if errors.Is(err, sql.ErrNoRows) {
		return "", ErrAliasNotFound
	}
	return owner, err
}
func (s *PostgresAliasStore) Create(ctx context.Context, owner string) (Alias, string, error) {
	return s.create(ctx, owner, false)
}
func (s *PostgresAliasStore) Rotate(ctx context.Context, owner string) (Alias, string, error) {
	return s.create(ctx, owner, true)
}
func (s *PostgresAliasStore) create(ctx context.Context, owner string, rotate bool) (Alias, string, error) {
	owner, err := s.validate(owner)
	if err != nil {
		return Alias{}, "", err
	}
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return Alias{}, "", err
	}
	defer tx.Rollback()
	if err = applications.LockOwner(ctx, tx, owner); err != nil {
		return Alias{}, "", err
	}
	if rotate {
		result, err := tx.ExecContext(ctx, `UPDATE public.intake_aliases SET status = 'rotated', retired_at = now() WHERE user_id = $1 AND status = 'active'`, owner)
		if err != nil {
			return Alias{}, "", err
		}
		n, err := result.RowsAffected()
		if err != nil {
			return Alias{}, "", err
		}
		if n == 0 {
			return Alias{}, "", ErrAliasNotFound
		}
	} else {
		var active bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM public.intake_aliases WHERE user_id = $1 AND status = 'active')`, owner).Scan(&active); err != nil {
			return Alias{}, "", err
		}
		if active {
			return Alias{}, "", ErrAliasExists
		}
	}
	for {
		token, err := GenerateAliasToken()
		if err != nil {
			return Alias{}, "", err
		}
		a, err := s.scan(tx.QueryRowContext(ctx, `INSERT INTO public.intake_aliases (user_id, token_hash, status) VALUES ($1, $2, 'active') ON CONFLICT (token_hash) DO NOTHING RETURNING id::text, status, created_at, retired_at`, owner, HashAliasToken(token)))
		if errors.Is(err, ErrAliasNotFound) {
			continue
		}
		if err != nil {
			return Alias{}, "", err
		}
		if err = tx.Commit(); err != nil {
			return Alias{}, "", err
		}
		return a, token + "@" + s.Domain, nil
	}
}
func (s *PostgresAliasStore) Revoke(ctx context.Context, owner string) error {
	owner, err := s.validate(owner)
	if err != nil {
		return err
	}
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err = applications.LockOwner(ctx, tx, owner); err != nil {
		return err
	}
	result, err := tx.ExecContext(ctx, `UPDATE public.intake_aliases SET status = 'revoked', retired_at = now() WHERE user_id = $1 AND status = 'active'`, owner)
	if err != nil {
		return err
	}
	n, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if n == 0 {
		return ErrAliasNotFound
	}
	return tx.Commit()
}
