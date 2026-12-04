package resume

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/lib/pq"
	"hireloop/api/internal/applications"
)

const MaxJobPasteBytes = 256 << 10
const MaxJobSnapshotBytes = 64 << 10

type JobSnapshot struct {
	ID            string `json:"id"`
	ApplicationID string `json:"application_id"`
	SourceKind    string `json:"source_kind"`
	SourceURL     string `json:"source_url"`
	Text          string `json:"text"`
	ContentHash   string `json:"content_hash"`
	FetchedAt     string `json:"fetched_at"`
	CharCount     int    `json:"char_count"`
}

func NewJobSnapshotText(text string) (JobSnapshot, error) {
	if len(text) > MaxJobPasteBytes {
		return JobSnapshot{}, ErrTooLarge
	}
	if !utf8.ValidString(text) {
		return JobSnapshot{}, ErrInvalid
	}
	text = strings.ReplaceAll(strings.ReplaceAll(text, "\r\n", "\n"), "\r", "\n")
	text = strings.TrimSpace(strings.Map(func(r rune) rune {
		if unicode.IsControl(r) && r != '\n' && r != '\t' {
			return -1
		}
		return r
	}, text))
	if text == "" {
		return JobSnapshot{}, ErrInvalid
	}
	if len(text) > MaxJobSnapshotBytes {
		text = text[:MaxJobSnapshotBytes]
		for !utf8.ValidString(text) {
			text = text[:len(text)-1]
		}
		text = strings.TrimSpace(text)
	}
	hash := sha256.Sum256([]byte(text))
	return JobSnapshot{SourceKind: "paste", Text: text, ContentHash: hex.EncodeToString(hash[:]), CharCount: utf8.RuneCountInString(text)}, nil
}

func scanJobSnapshot(row interface{ Scan(...any) error }) (JobSnapshot, error) {
	var s JobSnapshot
	var at time.Time
	err := row.Scan(&s.ID, &s.ApplicationID, &s.SourceKind, &s.SourceURL, &s.Text, &s.ContentHash, &at, &s.CharCount)
	if errors.Is(err, sql.ErrNoRows) {
		return JobSnapshot{}, ErrNotFound
	}
	if err != nil {
		return JobSnapshot{}, err
	}
	s.FetchedAt = formatStamp(at)
	return s, nil
}

const snapshotColumns = `id::text, application_id::text, source_kind, source_url, text, content_hash, fetched_at, char_count`

func (s *PostgresStore) CreateJobSnapshot(ctx context.Context, owner, applicationID, text string, confirm bool) (JobSnapshot, error) {
	return s.createJobSnapshot(ctx, owner, applicationID, "paste", "", text, confirm)
}

func (s *PostgresStore) CreateFetchedJobSnapshot(ctx context.Context, owner, applicationID, sourceURL, text string, confirm bool) (JobSnapshot, error) {
	return s.createJobSnapshot(ctx, owner, applicationID, "application_url", sourceURL, text, confirm)
}

func (s *PostgresStore) createJobSnapshot(ctx context.Context, owner, applicationID, sourceKind, sourceURL, text string, confirm bool) (JobSnapshot, error) {
	if s == nil || s.DB == nil {
		return JobSnapshot{}, ErrStoreUnavailable
	}
	if strings.TrimSpace(owner) == "" || !applications.ValidID(applicationID) {
		return JobSnapshot{}, ErrInvalid
	}
	if !confirm {
		return JobSnapshot{}, ErrConfirmRequired
	}
	if sourceKind != "paste" && sourceKind != "application_url" || sourceKind == "paste" && sourceURL != "" {
		return JobSnapshot{}, ErrInvalid
	}
	if sourceKind == "application_url" {
		if len(sourceURL) > 2000 {
			return JobSnapshot{}, ErrInvalid
		}
		if _, err := parseJobFetchURL(sourceURL); err != nil {
			return JobSnapshot{}, ErrInvalid
		}
	}
	snap, err := NewJobSnapshotText(text)
	if err != nil {
		return JobSnapshot{}, err
	}
	snap.SourceKind = sourceKind
	snap.SourceURL = sourceURL
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return JobSnapshot{}, err
	}
	defer tx.Rollback()
	if err = lockOwner(ctx, tx, owner); err != nil {
		return JobSnapshot{}, err
	}
	snap, err = scanJobSnapshot(tx.QueryRowContext(ctx, `INSERT INTO public.resume_job_snapshots (user_id,application_id,source_kind,source_url,text,content_hash,char_count) SELECT $1,id,$3,$4,$5,$6,$7 FROM public.applications WHERE id=$2 AND user_id=$1 RETURNING `+snapshotColumns, owner, applicationID, sourceKind, sourceURL, snap.Text, snap.ContentHash, snap.CharCount))
	if err != nil {
		return JobSnapshot{}, err
	}
	if err = tx.Commit(); err != nil {
		return JobSnapshot{}, err
	}
	return snap, nil
}
func (s *PostgresStore) GetJobSnapshot(ctx context.Context, owner, id string) (JobSnapshot, error) {
	if s == nil || s.DB == nil {
		return JobSnapshot{}, ErrStoreUnavailable
	}
	if strings.TrimSpace(owner) == "" || !applications.ValidID(id) {
		return JobSnapshot{}, ErrInvalid
	}
	return scanJobSnapshot(s.DB.QueryRowContext(ctx, `SELECT `+snapshotColumns+` FROM public.resume_job_snapshots WHERE user_id=$1 AND id=$2`, owner, id))
}
func ExportJobSnapshots(ctx context.Context, tx *sql.Tx, owners []string) ([]JobSnapshot, error) {
	rows, err := tx.QueryContext(ctx, `SELECT `+snapshotColumns+` FROM public.resume_job_snapshots WHERE user_id=ANY($1::text[]) ORDER BY fetched_at,id`, pq.Array(owners))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := []JobSnapshot{}
	for rows.Next() {
		s, err := scanJobSnapshot(rows)
		if err != nil {
			return nil, err
		}
		result = append(result, s)
	}
	return result, rows.Err()
}
