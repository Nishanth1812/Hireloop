package intake

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
	"time"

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

	var created, retention time.Time
	err = s.DB.QueryRowContext(ctx, `
		INSERT INTO public.intake_evidence
			(user_id, source_type, subject, from_address, date_header, message_id,
			 excerpt, content_hash, metadata, retention_until, review_status)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9::jsonb, $10, $11)
		RETURNING id::text, created_at, retention_until`,
		owner, evidence.SourceType, evidence.Subject, evidence.FromAddress,
		evidence.DateHeader, evidence.MessageID, evidence.Excerpt,
		evidence.ContentHash, string(metadata), retainUntil, evidence.ReviewStatus,
	).Scan(&evidence.ID, &created, &retention)
	if err != nil {
		return Evidence{}, err
	}
	evidence.OwnerID = owner
	evidence.ReviewStatus = ReviewCaptured
	evidence.CreatedAt = created.UTC().Format(time.RFC3339)
	evidence.RetentionUntil = retention.UTC().Format(time.RFC3339)
	return evidence, nil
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
		var item Evidence
		var metadata string
		var retention, created time.Time
		if err := rows.Scan(&item.ID, &item.SourceType, &item.Subject, &item.FromAddress,
			&item.DateHeader, &item.MessageID, &item.Excerpt, &item.ContentHash,
			&metadata, &retention, &created, &item.ReviewStatus); err != nil {
			return nil, err
		}
		if err := json.Unmarshal([]byte(metadata), &item.Metadata); err != nil {
			return nil, err
		}
		item.OwnerID = owner
		item.RetentionUntil = retention.UTC().Format(time.RFC3339)
		item.CreatedAt = created.UTC().Format(time.RFC3339)
		items = append(items, item)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return items, nil
}
