package intake

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"hireloop/api/internal/applications"
	"hireloop/api/internal/tasks"
)

// Store is the slice of intake behavior the HTTP layer needs. The concrete
// implementation re-parses inside Create, so the bounds and sanitization hold
// for every caller, not only requests that happened to pass through HTTP.
type Store interface {
	Create(context.Context, string, Input) (Evidence, error)
	List(context.Context, string, int) ([]Evidence, error)
}

// PostgresStore persists only evidence metadata and the bounded excerpt. It
// never writes the submitted message body. Every query is scoped by the
// verified owner supplied by the caller.
type PostgresStore struct {
	DB *sql.DB
	// Tasks owns task creation and reminder scheduling inside the review
	// approval transaction. Nil fails approval closed rather than committing an
	// event without its action.
	Tasks *tasks.PostgresStore
}

// evidenceQuerier is satisfied by both *sql.DB and *sql.Tx.
type evidenceQuerier interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

// Create is idempotent for a given owner and dedupe key. A repeat capture
// returns the stored row instead of inserting another one: retention and any
// review decision already made are never reset. The owner advisory lock
// serializes concurrent captures for the same owner and the unique index is
// the final guard; ON CONFLICT resolves the race by returning the winner.
func (s *PostgresStore) Create(ctx context.Context, owner string, in Input) (Evidence, error) {
	if s == nil || s.DB == nil {
		return Evidence{}, errors.New("intake: store unavailable")
	}
	owner = strings.TrimSpace(owner)
	if owner == "" {
		return Evidence{}, ErrInvalid
	}
	evidence, err := Parse(in, time.Now())
	if err != nil {
		return Evidence{}, err
	}
	metadata, err := json.Marshal(evidence.Metadata)
	if err != nil {
		return Evidence{}, err
	}
	retainUntil, err := time.Parse(time.RFC3339, evidence.RetentionUntil)
	if err != nil {
		return Evidence{}, err
	}
	key := DedupeKey(evidence)

	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return Evidence{}, err
	}
	defer tx.Rollback()
	if err := applications.LockOwner(ctx, tx, owner); err != nil {
		return Evidence{}, err
	}

	// An expired capture waiting for the hourly cleanup must not swallow a new
	// one: it can no longer be reviewed, so a repeat would never be accepted.
	if _, err := tx.ExecContext(ctx, `DELETE FROM public.intake_evidence
		WHERE user_id = $1 AND dedupe_key = $2 AND retention_until <= now()`, owner, key); err != nil {
		return Evidence{}, err
	}

	var created, retention time.Time
	var reviewStatus string
	err = tx.QueryRowContext(ctx, `
		INSERT INTO public.intake_evidence
			(user_id, source_type, subject, from_address, date_header, message_id,
			 excerpt, content_hash, metadata, retention_until, review_status, dedupe_key)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9::jsonb, $10, $11, $12)
		ON CONFLICT (user_id, dedupe_key) DO NOTHING
		RETURNING id::text, created_at, retention_until, review_status`,
		owner, evidence.SourceType, evidence.Subject, evidence.FromAddress,
		evidence.DateHeader, evidence.MessageID, evidence.Excerpt,
		evidence.ContentHash, string(metadata), retainUntil, evidence.ReviewStatus, key,
	).Scan(&evidence.ID, &created, &retention, &reviewStatus)
	if errors.Is(err, sql.ErrNoRows) {
		existing, loadErr := loadEvidenceByDedupe(ctx, tx, owner, key)
		if loadErr != nil {
			return Evidence{}, loadErr
		}
		if err := tx.Commit(); err != nil {
			return Evidence{}, err
		}
		return existing, nil
	}
	if err != nil {
		return Evidence{}, err
	}
	if err := tx.Commit(); err != nil {
		return Evidence{}, err
	}
	evidence.OwnerID = owner
	evidence.ReviewStatus = reviewStatus
	evidence.CreatedAt = created.UTC().Format(time.RFC3339)
	evidence.RetentionUntil = retention.UTC().Format(time.RFC3339)
	return evidence, nil
}

// loadEvidenceByDedupe returns the row that won an insert race. Its stored
// values are returned verbatim so a retry can never extend retention or undo
// a review decision.
func loadEvidenceByDedupe(ctx context.Context, q evidenceQuerier, owner, key string) (Evidence, error) {
	item, err := scanEvidence(q.QueryRowContext(ctx, `
		SELECT id::text, source_type, subject, from_address, date_header, message_id,
		       excerpt, content_hash, metadata::text, retention_until, created_at, review_status
		FROM public.intake_evidence
		WHERE user_id = $1 AND dedupe_key = $2`, owner, key))
	if err != nil {
		return Evidence{}, err
	}
	item.OwnerID = owner
	return item, nil
}

func scanEvidence(row interface{ Scan(...any) error }) (Evidence, error) {
	var item Evidence
	var metadata string
	var retention, created time.Time
	if err := row.Scan(&item.ID, &item.SourceType, &item.Subject, &item.FromAddress,
		&item.DateHeader, &item.MessageID, &item.Excerpt, &item.ContentHash,
		&metadata, &retention, &created, &item.ReviewStatus); err != nil {
		return Evidence{}, err
	}
	if err := json.Unmarshal([]byte(metadata), &item.Metadata); err != nil {
		return Evidence{}, err
	}
	item.RetentionUntil = retention.UTC().Format(time.RFC3339)
	item.CreatedAt = created.UTC().Format(time.RFC3339)
	return item, nil
}

// List returns the owner's most recent evidence that has not passed its
// retention deadline. The limit is clamped here as well as at the HTTP layer.
func (s *PostgresStore) List(ctx context.Context, owner string, limit int) ([]Evidence, error) {
	if s == nil || s.DB == nil {
		return nil, errors.New("intake: store unavailable")
	}
	owner = strings.TrimSpace(owner)
	if owner == "" {
		return nil, ErrInvalid
	}
	if limit < 1 || limit > MaxListLimit {
		limit = DefaultListLimit
	}
	rows, err := s.DB.QueryContext(ctx, `
		SELECT id::text, source_type, subject, from_address, date_header, message_id,
		       excerpt, content_hash, metadata::text, retention_until, created_at, review_status
		FROM public.intake_evidence
		WHERE user_id = $1 AND retention_until > now()
		ORDER BY created_at DESC, id DESC
		LIMIT $2`, owner, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	items := []Evidence{}
	for rows.Next() {
		item, err := scanEvidence(rows)
		if err != nil {
			return nil, err
		}
		item.OwnerID = owner
		items = append(items, item)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return items, nil
}
