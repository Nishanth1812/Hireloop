package intake

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"strings"
	"time"
)

// RequestRateStore shares fixed-window request limits across API instances.
type RequestRateStore interface {
	AllowIntakeRequest(context.Context, string, string, []byte, int, time.Duration) (bool, error)
}

// RequestReplayStore durably claims the digest of a signed forwarding request.
type RequestReplayStore interface {
	ClaimSignedRequest(context.Context, string, []byte) (bool, error)
	ReleaseSignedRequest(context.Context, string, []byte) error
}

func (s *PostgresStore) AllowIntakeRequest(ctx context.Context, owner, purpose string, key []byte, limit int, window time.Duration) (bool, error) {
	if s == nil || s.DB == nil {
		return false, errors.New("intake: request guard unavailable")
	}
	return allowIntakeRequest(ctx, s.DB, owner, purpose, key, limit, window)
}

func (s *PostgresAliasStore) AllowIntakeRequest(ctx context.Context, owner, purpose string, key []byte, limit int, window time.Duration) (bool, error) {
	if s == nil || s.DB == nil {
		return false, errors.New("intake: request guard unavailable")
	}
	return allowIntakeRequest(ctx, s.DB, owner, purpose, key, limit, window)
}

func allowIntakeRequest(ctx context.Context, db *sql.DB, owner, purpose string, key []byte, limit int, window time.Duration) (bool, error) {
	owner = strings.TrimSpace(owner)
	if owner == "" || purpose == "" || limit < 1 || window <= 0 {
		return false, errors.New("intake: invalid request limit")
	}

	hash := sha256.New()
	_, _ = hash.Write([]byte(purpose))
	_, _ = hash.Write([]byte{0})
	_, _ = hash.Write(key)
	bucketHash := hash.Sum(nil)
	// PostgreSQL text cannot hold NUL bytes, so the separator is the unit separator.
	lockKey := owner + "\x1f" + hex.EncodeToString(bucketHash)

	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1, 0))`, lockKey); err != nil {
		return false, err
	}
	var count int
	if err := tx.QueryRowContext(ctx, `SELECT count(*)
		FROM public.intake_request_events
		WHERE user_id = $1 AND event_type = 'rate_limit' AND bucket_hash = $2
		  AND created_at > now() - ($3::bigint * interval '1 millisecond')`,
		owner, bucketHash, window.Milliseconds()).Scan(&count); err != nil {
		return false, err
	}
	if count >= limit {
		return false, nil
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO public.intake_request_events (user_id, event_type, bucket_hash)
		VALUES ($1, 'rate_limit', $2)`, owner, bucketHash); err != nil {
		return false, err
	}
	if err := tx.Commit(); err != nil {
		return false, err
	}
	return true, nil
}

func (s *PostgresStore) ClaimSignedRequest(ctx context.Context, owner string, requestHash []byte) (bool, error) {
	if s == nil || s.DB == nil {
		return false, errors.New("intake: request guard unavailable")
	}
	if strings.TrimSpace(owner) == "" || len(requestHash) != sha256.Size {
		return false, ErrInvalid
	}
	result, err := s.DB.ExecContext(ctx, `INSERT INTO public.intake_request_events
		(user_id, event_type, bucket_hash, replay_hash)
		VALUES ($1, 'signed_replay', $2, $2)
		ON CONFLICT (replay_hash) WHERE replay_hash IS NOT NULL DO NOTHING`, owner, requestHash)
	if err != nil {
		return false, err
	}
	rows, err := result.RowsAffected()
	return rows == 1, err
}

func (s *PostgresStore) ReleaseSignedRequest(ctx context.Context, owner string, requestHash []byte) error {
	if s == nil || s.DB == nil {
		return errors.New("intake: request guard unavailable")
	}
	if strings.TrimSpace(owner) == "" || len(requestHash) != sha256.Size {
		return ErrInvalid
	}
	_, err := s.DB.ExecContext(ctx, `DELETE FROM public.intake_request_events
		WHERE user_id = $1 AND replay_hash = $2`, owner, requestHash)
	return err
}
