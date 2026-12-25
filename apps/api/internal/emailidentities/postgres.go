package emailidentities

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"
)

// PostgresStore owns persistence, attempt counts and send rate limits so those
// controls remain atomic across API instances.
type PostgresStore struct {
	DB *sql.DB
}

const identityColumns = `id::text, email_address, label, verified_at IS NOT NULL, created_at, verified_at`

type scanner interface {
	Scan(...any) error
}

func scanIdentity(row scanner) (Identity, error) {
	var identity Identity
	var verifiedAt sql.NullTime
	if err := row.Scan(&identity.ID, &identity.EmailAddress, &identity.Label, &identity.Verified,
		&identity.CreatedAt, &verifiedAt); err != nil {
		return Identity{}, err
	}
	identity.CreatedAt = identity.CreatedAt.UTC()
	if verifiedAt.Valid {
		verified := verifiedAt.Time.UTC()
		identity.VerifiedAt = &verified
	}
	return identity, nil
}

func (s PostgresStore) List(ctx context.Context, owner string) ([]Identity, error) {
	if s.DB == nil {
		return nil, ErrUnavailable
	}
	rows, err := s.DB.QueryContext(ctx, `SELECT `+identityColumns+`
		FROM public.application_email_identities WHERE user_id = $1 ORDER BY created_at DESC, id`, owner)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	items := []Identity{}
	for rows.Next() {
		identity, err := scanIdentity(rows)
		if err != nil {
			return nil, err
		}
		items = append(items, identity)
	}
	return items, rows.Err()
}

func (s PostgresStore) Get(ctx context.Context, owner, id string) (Identity, error) {
	if s.DB == nil {
		return Identity{}, ErrUnavailable
	}
	identity, err := scanIdentity(s.DB.QueryRowContext(ctx,
		`SELECT `+identityColumns+` FROM public.application_email_identities WHERE user_id = $1 AND id = $2`, owner, id))
	if errors.Is(err, sql.ErrNoRows) {
		return Identity{}, ErrNotFound
	}
	return identity, err
}

func (s PostgresStore) StartVerification(ctx context.Context, owner, email, label string, hash []byte) (Identity, SendReservation, error) {
	if s.DB == nil {
		return Identity{}, SendReservation{}, ErrUnavailable
	}
	if owner == "" || len(hash) != 32 {
		return Identity{}, SendReservation{}, ErrInvalidInput
	}
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return Identity{}, SendReservation{}, err
	}
	defer tx.Rollback()
	// This is the same lock the account-deletion guard takes. It also serializes
	// per-owner rate checks so concurrent requests cannot exceed the limit.
	if _, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(hashtext($1)::bigint)`, owner); err != nil {
		return Identity{}, SendReservation{}, err
	}
	var dbNow time.Time
	if err := tx.QueryRowContext(ctx, `SELECT now()`).Scan(&dbNow); err != nil {
		return Identity{}, SendReservation{}, err
	}
	var existingID string
	var verifiedAt, sentAt sql.NullTime
	err = tx.QueryRowContext(ctx, `SELECT id::text, verified_at, verification_sent_at
		FROM public.application_email_identities
		WHERE user_id = $1 AND lower(btrim(email_address)) = $2
		FOR UPDATE`, owner, email).Scan(&existingID, &verifiedAt, &sentAt)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return Identity{}, SendReservation{}, err
	}
	isNew := errors.Is(err, sql.ErrNoRows)
	if !isNew && verifiedAt.Valid {
		return Identity{}, SendReservation{}, ErrAlreadyVerified
	}
	if !isNew && sentAt.Valid && sentAt.Time.After(dbNow.Add(-SendCooldown)) {
		return Identity{}, SendReservation{}, ErrRateLimited
	}
	var prevSentAt *time.Time
	if !isNew && sentAt.Valid {
		t := sentAt.Time
		prevSentAt = &t
	}
	var recentSends int
	if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM public.application_email_identity_sends
		WHERE user_id = $1 AND sent_at > $2::timestamptz - interval '1 hour'`, owner, dbNow).Scan(&recentSends); err != nil {
		return Identity{}, SendReservation{}, err
	}
	if recentSends >= HourlySendLimit {
		return Identity{}, SendReservation{}, ErrRateLimited
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM public.application_email_identity_sends
		WHERE user_id = $1 AND sent_at <= $2::timestamptz - interval '1 hour'`, owner, dbNow); err != nil {
		return Identity{}, SendReservation{}, err
	}
	var sendID int64
	if err := tx.QueryRowContext(ctx, `INSERT INTO public.application_email_identity_sends (user_id, sent_at) VALUES ($1, $2) RETURNING id`, owner, dbNow).Scan(&sendID); err != nil {
		return Identity{}, SendReservation{}, err
	}
	expiresAt := dbNow.Add(CodeLifetime)
	var identity Identity
	if isNew {
		identity, err = scanIdentity(tx.QueryRowContext(ctx, `INSERT INTO public.application_email_identities
			(user_id, email_address, label, verification_code_hash, verification_expires_at, verification_attempts, verification_sent_at)
			VALUES ($1, $2, $3, $4, $5, 0, $6) RETURNING `+identityColumns,
			owner, email, label, hash, expiresAt, dbNow))
	} else {
		identity, err = scanIdentity(tx.QueryRowContext(ctx, `UPDATE public.application_email_identities SET
			email_address = $1, label = $2, verification_code_hash = $3, verification_expires_at = $4,
			verification_attempts = 0, verification_sent_at = $5
			WHERE user_id = $6 AND id = $7 RETURNING `+identityColumns,
			email, label, hash, expiresAt, dbNow, owner, existingID))
	}
	if err != nil {
		return Identity{}, SendReservation{}, err
	}
	if err := tx.Commit(); err != nil {
		return Identity{}, SendReservation{}, err
	}
	reservation := SendReservation{
		SendID:     sendID,
		IdentityID: identity.ID,
		CodeHash:   append([]byte(nil), hash...),
		PrevSentAt: prevSentAt,
	}
	return identity, reservation, nil
}

func (s PostgresStore) ReleaseVerification(ctx context.Context, owner string, res SendReservation) error {
	if s.DB == nil {
		return ErrUnavailable
	}
	if owner == "" {
		return ErrInvalidInput
	}
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(hashtext($1)::bigint)`, owner); err != nil {
		return err
	}
	if res.SendID > 0 {
		if _, err := tx.ExecContext(ctx,
			`DELETE FROM public.application_email_identity_sends WHERE user_id = $1 AND id = $2`,
			owner, res.SendID); err != nil {
			return err
		}
	}
	if res.IdentityID != "" && len(res.CodeHash) == 32 {
		var prevSentAt any
		if res.PrevSentAt != nil {
			prevSentAt = *res.PrevSentAt
		}
		if _, err := tx.ExecContext(ctx, `UPDATE public.application_email_identities
			SET verification_sent_at = $4,
				verification_code_hash = NULL,
				verification_expires_at = NULL
			WHERE user_id = $1 AND id = $2
				AND verified_at IS NULL
				AND verification_code_hash = $3`,
			owner, res.IdentityID, res.CodeHash, prevSentAt); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func (s PostgresStore) Verify(ctx context.Context, owner, id, code string) (Identity, error) {
	if s.DB == nil {
		return Identity{}, ErrUnavailable
	}
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return Identity{}, err
	}
	defer tx.Rollback()
	var dbNow time.Time
	if err := tx.QueryRowContext(ctx, `SELECT now()`).Scan(&dbNow); err != nil {
		return Identity{}, err
	}
	var storedHash []byte
	var expiresAt sql.NullTime
	var attempts int
	var verifiedAt sql.NullTime
	err = tx.QueryRowContext(ctx, `SELECT verification_code_hash, verification_expires_at,
		verification_attempts, verified_at FROM public.application_email_identities
		WHERE user_id = $1 AND id = $2 FOR UPDATE`, owner, id).Scan(&storedHash, &expiresAt, &attempts, &verifiedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return Identity{}, ErrNotFound
	}
	if err != nil {
		return Identity{}, err
	}
	if verifiedAt.Valid {
		return Identity{}, ErrAlreadyVerified
	}
	if len(storedHash) == 0 || !expiresAt.Valid || !expiresAt.Time.After(dbNow) || attempts >= MaxAttempts {
		if len(storedHash) != 0 {
			if _, err := tx.ExecContext(ctx, `UPDATE public.application_email_identities
				SET verification_code_hash = NULL, verification_expires_at = NULL
				WHERE user_id = $1 AND id = $2`, owner, id); err != nil {
				return Identity{}, err
			}
			if err := tx.Commit(); err != nil {
				return Identity{}, err
			}
		}
		return Identity{}, ErrExpiredCode
	}
	if !codeMatches(storedHash, code) {
		attempts++
		if attempts >= MaxAttempts {
			_, err = tx.ExecContext(ctx, `UPDATE public.application_email_identities SET
				verification_attempts = $1, verification_code_hash = NULL, verification_expires_at = NULL
				WHERE user_id = $2 AND id = $3`, attempts, owner, id)
		} else {
			_, err = tx.ExecContext(ctx, `UPDATE public.application_email_identities
				SET verification_attempts = $1 WHERE user_id = $2 AND id = $3`, attempts, owner, id)
		}
		if err != nil {
			return Identity{}, err
		}
		if err := tx.Commit(); err != nil {
			return Identity{}, err
		}
		return Identity{}, ErrInvalidCode
	}
	identity, err := scanIdentity(tx.QueryRowContext(ctx, `UPDATE public.application_email_identities SET
		verified_at = $1, verification_code_hash = NULL, verification_expires_at = NULL, verification_attempts = 0
		WHERE user_id = $2 AND id = $3 RETURNING `+identityColumns, dbNow, owner, id))
	if err != nil {
		return Identity{}, err
	}
	if err := tx.Commit(); err != nil {
		return Identity{}, fmt.Errorf("email identities: commit verification: %w", err)
	}
	return identity, nil
}

// Export returns every identity for either verified owner-key variant while
// omitting challenge hashes, expiry times and attempt counts.
func Export(ctx context.Context, tx *sql.Tx, owners []string) ([]Identity, error) {
	if tx == nil {
		return nil, ErrUnavailable
	}
	if len(owners) == 0 {
		return []Identity{}, nil
	}
	rows, err := tx.QueryContext(ctx, `SELECT `+identityColumns+`
		FROM public.application_email_identities WHERE user_id = ANY($1::text[])
		ORDER BY created_at, id`, owners)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	items := []Identity{}
	for rows.Next() {
		identity, err := scanIdentity(rows)
		if err != nil {
			return nil, err
		}
		items = append(items, identity)
	}
	return items, rows.Err()
}
