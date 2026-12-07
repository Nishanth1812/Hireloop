package resume

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
	"time"
)

// Store is the résumé surface the HTTP layer needs. The concrete store
// re-validates every input, so bounds and enums hold for any caller, not only
// requests that happened to arrive over HTTP.
type Store interface {
	Master(context.Context, string) (Master, error)
	SaveMaster(context.Context, string, Sections, string, bool) (Master, error)
	CreateEvidence(context.Context, string, EvidenceInput) (EvidenceItem, error)
	ListEvidence(context.Context, string, int) ([]EvidenceItem, error)
	GetEvidence(context.Context, string, string) (EvidenceItem, error)
	UpdateEvidence(context.Context, string, string, EvidencePatch) (EvidenceItem, error)
	DeleteEvidence(context.Context, string, string) (bool, error)
}

// PostgresStore persists the reviewed master and evidence items. Every query
// is scoped by the verified owner supplied by the caller; no owner key is ever
// taken from a request body.
type PostgresStore struct {
	DB *sql.DB
}

const evidenceColumns = `id::text, item_type, title, description, dates, skills::text, link,
	attachment_filename, attachment_size_bytes, attachment_content_type, created_at, updated_at`

func formatStamp(value time.Time) string { return value.UTC().Format(time.RFC3339Nano) }

func lockOwner(ctx context.Context, tx *sql.Tx, owner string) error {
	var one int
	return tx.QueryRowContext(ctx,
		`SELECT 1 FROM (SELECT pg_advisory_xact_lock(hashtext($1)::bigint)) AS l`, owner).Scan(&one)
}

// Master returns the owner's single reviewed résumé, or ErrNotFound.
func (s *PostgresStore) Master(ctx context.Context, owner string) (Master, error) {
	if s == nil || s.DB == nil {
		return Master{}, ErrStoreUnavailable
	}
	owner = strings.TrimSpace(owner)
	if owner == "" {
		return Master{}, ErrInvalid
	}
	master, err := scanMaster(s.DB.QueryRowContext(ctx, `
		SELECT summary, experience::text, education::text, projects::text, skills::text,
		       certifications::text, other::text, updated_at
		FROM public.resume_master WHERE user_id = $1`, owner))
	if errors.Is(err, sql.ErrNoRows) {
		return Master{}, ErrNotFound
	}
	return master, err
}

// SaveMaster creates or replaces the owner's master. A save requires an
// explicit review confirmation; expectedUpdatedAt is the value returned by the
// preceding GET, so a stale review window cannot overwrite a newer master.
func (s *PostgresStore) SaveMaster(ctx context.Context, owner string, sections Sections, expectedUpdatedAt string, confirm bool) (Master, error) {
	if s == nil || s.DB == nil {
		return Master{}, ErrStoreUnavailable
	}
	owner = strings.TrimSpace(owner)
	if owner == "" {
		return Master{}, ErrInvalid
	}
	if !confirm {
		return Master{}, ErrConfirmRequired
	}
	sections = sections.Normalize()
	if err := sections.Valid(); err != nil {
		return Master{}, err
	}
	experience, err := json.Marshal(sections.Experience)
	if err != nil {
		return Master{}, err
	}
	education, err := json.Marshal(sections.Education)
	if err != nil {
		return Master{}, err
	}
	projects, err := json.Marshal(sections.Projects)
	if err != nil {
		return Master{}, err
	}
	skills, err := json.Marshal(sections.Skills)
	if err != nil {
		return Master{}, err
	}
	certifications, err := json.Marshal(sections.Certifications)
	if err != nil {
		return Master{}, err
	}
	other, err := json.Marshal(sections.Other)
	if err != nil {
		return Master{}, err
	}

	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return Master{}, err
	}
	defer tx.Rollback()
	if err := lockOwner(ctx, tx, owner); err != nil {
		return Master{}, err
	}
	var current sql.NullTime
	if err := tx.QueryRowContext(ctx,
		`SELECT updated_at FROM public.resume_master WHERE user_id = $1 FOR UPDATE`, owner).Scan(&current); err != nil && !errors.Is(err, sql.ErrNoRows) {
		return Master{}, err
	}
	if !current.Valid && expectedUpdatedAt != "" {
		return Master{}, ErrConflict
	}
	if current.Valid && (expectedUpdatedAt == "" || formatStamp(current.Time) != expectedUpdatedAt) {
		return Master{}, ErrConflict
	}

	var updated time.Time
	if err := tx.QueryRowContext(ctx, `
		INSERT INTO public.resume_master
			(user_id, summary, experience, education, projects, skills, certifications, other)
		VALUES ($1, $2, $3::jsonb, $4::jsonb, $5::jsonb, $6::jsonb, $7::jsonb, $8::jsonb)
		ON CONFLICT (user_id) DO UPDATE SET
			summary = EXCLUDED.summary,
			experience = EXCLUDED.experience,
			education = EXCLUDED.education,
			projects = EXCLUDED.projects,
			skills = EXCLUDED.skills,
			certifications = EXCLUDED.certifications,
			other = EXCLUDED.other,
			updated_at = now()
		RETURNING updated_at`,
		owner, sections.Summary, string(experience), string(education), string(projects),
		string(skills), string(certifications), string(other),
	).Scan(&updated); err != nil {
		return Master{}, err
	}
	if err := tx.Commit(); err != nil {
		return Master{}, err
	}
	return Master{Sections: sections, UpdatedAt: formatStamp(updated)}, nil
}

// CreateEvidence adds one item to the owner's library.
func (s *PostgresStore) CreateEvidence(ctx context.Context, owner string, in EvidenceInput) (EvidenceItem, error) {
	if s == nil || s.DB == nil {
		return EvidenceItem{}, ErrStoreUnavailable
	}
	owner = strings.TrimSpace(owner)
	if owner == "" {
		return EvidenceItem{}, ErrInvalid
	}
	in = in.Normalize()
	if err := in.Valid(); err != nil {
		return EvidenceItem{}, err
	}
	skills, err := json.Marshal(in.Skills)
	if err != nil {
		return EvidenceItem{}, err
	}
	filename, size, contentType := attachmentValues(in.Attachment)
	var row evidenceRow
	if err := s.DB.QueryRowContext(ctx, `
		INSERT INTO public.resume_evidence_items
			(user_id, item_type, title, description, dates, skills, link,
			 attachment_filename, attachment_size_bytes, attachment_content_type)
		VALUES ($1, $2, $3, $4, $5, $6::jsonb, $7, $8, $9, $10)
		RETURNING `+evidenceColumns,
		owner, in.Type, in.Title, in.Description, in.Dates, string(skills), in.Link,
		filename, size, contentType,
	).Scan(row.dest()...); err != nil {
		return EvidenceItem{}, err
	}
	if err := row.finish(owner); err != nil {
		return EvidenceItem{}, err
	}
	return row.item, nil
}

// ListEvidence returns the owner's most recent items, bounded at the store as
// well as at the HTTP layer.
func (s *PostgresStore) ListEvidence(ctx context.Context, owner string, limit int) ([]EvidenceItem, error) {
	if s == nil || s.DB == nil {
		return nil, ErrStoreUnavailable
	}
	owner = strings.TrimSpace(owner)
	if owner == "" {
		return nil, ErrInvalid
	}
	if limit < 1 || limit > MaxEvidenceLimit {
		limit = DefaultEvidenceLimit
	}
	rows, err := s.DB.QueryContext(ctx, `
		SELECT `+evidenceColumns+` FROM public.resume_evidence_items
		WHERE user_id = $1 ORDER BY created_at DESC, id DESC LIMIT $2`, owner, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	items := []EvidenceItem{}
	for rows.Next() {
		var row evidenceRow
		if err := rows.Scan(row.dest()...); err != nil {
			return nil, err
		}
		if err := row.finish(owner); err != nil {
			return nil, err
		}
		items = append(items, row.item)
	}
	return items, rows.Err()
}

// GetEvidence reads one item inside the owner's scope.
func (s *PostgresStore) GetEvidence(ctx context.Context, owner, id string) (EvidenceItem, error) {
	if s == nil || s.DB == nil {
		return EvidenceItem{}, ErrStoreUnavailable
	}
	owner, id = strings.TrimSpace(owner), strings.TrimSpace(id)
	if owner == "" || id == "" {
		return EvidenceItem{}, ErrInvalid
	}
	var row evidenceRow
	err := s.DB.QueryRowContext(ctx, `
		SELECT `+evidenceColumns+` FROM public.resume_evidence_items
		WHERE user_id = $1 AND id = $2`, owner, id).Scan(row.dest()...)
	if errors.Is(err, sql.ErrNoRows) {
		return EvidenceItem{}, ErrNotFound
	}
	if err != nil {
		return EvidenceItem{}, err
	}
	if err := row.finish(owner); err != nil {
		return EvidenceItem{}, err
	}
	return row.item, nil
}

// UpdateEvidence applies a partial change to an owned item. The row lock makes
// the read-modify-write safe when two reviews edit the same item.
func (s *PostgresStore) UpdateEvidence(ctx context.Context, owner, id string, patch EvidencePatch) (EvidenceItem, error) {
	if s == nil || s.DB == nil {
		return EvidenceItem{}, ErrStoreUnavailable
	}
	owner, id = strings.TrimSpace(owner), strings.TrimSpace(id)
	if owner == "" || id == "" {
		return EvidenceItem{}, ErrInvalid
	}
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return EvidenceItem{}, err
	}
	defer tx.Rollback()
	if err := lockOwner(ctx, tx, owner); err != nil {
		return EvidenceItem{}, err
	}
	var current evidenceRow
	err = tx.QueryRowContext(ctx, `
		SELECT `+evidenceColumns+` FROM public.resume_evidence_items
		WHERE user_id = $1 AND id = $2 FOR UPDATE`, owner, id).Scan(current.dest()...)
	if errors.Is(err, sql.ErrNoRows) {
		return EvidenceItem{}, ErrNotFound
	}
	if err != nil {
		return EvidenceItem{}, err
	}
	if err := current.finish(owner); err != nil {
		return EvidenceItem{}, err
	}
	next, err := patch.Apply(EvidenceInput{
		Type: current.item.Type, Title: current.item.Title,
		Description: current.item.Description, Dates: current.item.Dates,
		Skills: current.item.Skills, Link: current.item.Link,
		Attachment: current.item.Attachment,
	})
	if err != nil {
		return EvidenceItem{}, err
	}
	skills, err := json.Marshal(next.Skills)
	if err != nil {
		return EvidenceItem{}, err
	}
	filename, size, contentType := attachmentValues(next.Attachment)
	var updated time.Time
	if err := tx.QueryRowContext(ctx, `
		UPDATE public.resume_evidence_items SET
			item_type = $3, title = $4, description = $5, dates = $6, skills = $7::jsonb,
			link = $8, attachment_filename = $9, attachment_size_bytes = $10,
			attachment_content_type = $11, updated_at = now()
		WHERE user_id = $1 AND id = $2 RETURNING updated_at`,
		owner, id, next.Type, next.Title, next.Description, next.Dates, string(skills),
		next.Link, filename, size, contentType,
	).Scan(&updated); err != nil {
		return EvidenceItem{}, err
	}
	if err := tx.Commit(); err != nil {
		return EvidenceItem{}, err
	}
	item := current.item
	item.Type, item.Title, item.Description = next.Type, next.Title, next.Description
	item.Dates, item.Skills, item.Link = next.Dates, next.Skills, next.Link
	item.Attachment = next.Attachment
	item.UpdatedAt = formatStamp(updated)
	return item, nil
}

// DeleteEvidence removes one owned item. A missing or other-owner id reports
// false so the HTTP layer can answer 404 without revealing ownership.
func (s *PostgresStore) DeleteEvidence(ctx context.Context, owner, id string) (bool, error) {
	if s == nil || s.DB == nil {
		return false, ErrStoreUnavailable
	}
	owner, id = strings.TrimSpace(owner), strings.TrimSpace(id)
	if owner == "" || id == "" {
		return false, ErrInvalid
	}
	result, err := s.DB.ExecContext(ctx, `
		DELETE FROM public.resume_evidence_items WHERE user_id = $1 AND id = $2`, owner, id)
	if err != nil {
		return false, err
	}
	affected, err := result.RowsAffected()
	return affected == 1, err
}

type evidenceRow struct {
	item        EvidenceItem
	skills      string
	filename    sql.NullString
	size        sql.NullInt64
	contentType sql.NullString
	created     time.Time
	updated     time.Time
}

func (r *evidenceRow) dest() []any {
	return []any{
		&r.item.ID, &r.item.Type, &r.item.Title, &r.item.Description, &r.item.Dates,
		&r.skills, &r.item.Link, &r.filename, &r.size, &r.contentType, &r.created, &r.updated,
	}
}

// finish decodes jsonb/attachment columns. The owner argument is set only by
// storage reads; export projections leave it empty so no internal owner key is
// serialized.
func (r *evidenceRow) finish(owner string) error {
	if err := json.Unmarshal([]byte(r.skills), &r.item.Skills); err != nil {
		return err
	}
	if r.item.Skills == nil {
		r.item.Skills = []string{}
	}
	if r.filename.Valid {
		r.item.Attachment = &Attachment{
			FileName: r.filename.String, SizeBytes: r.size.Int64, ContentType: r.contentType.String,
		}
	}
	r.item.CreatedAt = formatStamp(r.created)
	r.item.UpdatedAt = formatStamp(r.updated)
	r.item.OwnerID = owner
	return nil
}

func attachmentValues(attachment *Attachment) (any, any, any) {
	if attachment == nil {
		return nil, nil, nil
	}
	return attachment.FileName, attachment.SizeBytes, attachment.ContentType
}

type rowScanner interface {
	Scan(...any) error
}

func scanMaster(row rowScanner) (Master, error) {
	var master Master
	var summary string
	var experience, education, projects, skills, certifications, other []byte
	var updated time.Time
	if err := row.Scan(&summary, &experience, &education, &projects, &skills,
		&certifications, &other, &updated); err != nil {
		return Master{}, err
	}
	sections := Sections{}
	for target, raw := range map[*[]Entry][]byte{
		&sections.Experience: experience, &sections.Education: education,
		&sections.Projects: projects, &sections.Certifications: certifications,
	} {
		if err := json.Unmarshal(raw, target); err != nil {
			return Master{}, err
		}
	}
	for target, raw := range map[*[]string][]byte{&sections.Skills: skills, &sections.Other: other} {
		if err := json.Unmarshal(raw, target); err != nil {
			return Master{}, err
		}
	}
	sections.Summary = summary
	master.Sections = sections.Normalize()
	master.UpdatedAt = formatStamp(updated)
	return master, nil
}

// ExportMasters and ExportEvidence are the account-export projections. They
// reuse the storage columns but never serialize the internal owner key.
func ExportMasters(ctx context.Context, tx *sql.Tx, owners []string) ([]Master, error) {
	if len(owners) == 0 {
		return []Master{}, nil
	}
	rows, err := tx.QueryContext(ctx, `
		SELECT summary, experience::text, education::text, projects::text, skills::text,
		       certifications::text, other::text, updated_at
		FROM public.resume_master WHERE user_id = ANY($1::text[]) ORDER BY user_id`, owners)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := []Master{}
	for rows.Next() {
		master, err := scanMaster(rows)
		if err != nil {
			return nil, err
		}
		result = append(result, master)
	}
	return result, rows.Err()
}

func ExportEvidence(ctx context.Context, tx *sql.Tx, owners []string) ([]EvidenceItem, error) {
	if len(owners) == 0 {
		return []EvidenceItem{}, nil
	}
	rows, err := tx.QueryContext(ctx, `
		SELECT `+evidenceColumns+` FROM public.resume_evidence_items
		WHERE user_id = ANY($1::text[]) ORDER BY created_at, id`, owners)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := []EvidenceItem{}
	for rows.Next() {
		var row evidenceRow
		if err := rows.Scan(row.dest()...); err != nil {
			return nil, err
		}
		if err := row.finish(""); err != nil {
			return nil, err
		}
		result = append(result, row.item)
	}
	return result, rows.Err()
}
