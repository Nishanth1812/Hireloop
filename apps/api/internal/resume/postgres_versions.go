package resume

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/lib/pq"
	"hireloop/api/internal/applications"
)

func (s *PostgresStore) SetSuggestionDecision(ctx context.Context, owner, suggestionID, decision, edited string, confirm bool) (TailoringSuggestion, error) {
	if s == nil || s.DB == nil {
		return TailoringSuggestion{}, ErrStoreUnavailable
	}
	owner, suggestionID = strings.TrimSpace(owner), strings.TrimSpace(suggestionID)
	if owner == "" || !applications.ValidID(suggestionID) {
		return TailoringSuggestion{}, ErrInvalid
	}
	if !confirm {
		return TailoringSuggestion{}, ErrConfirmRequired
	}
	switch decision {
	case "accepted", "rejected":
		if edited != "" {
			return TailoringSuggestion{}, ErrInvalid
		}
	case "edited":
		if !safeSuggestionText(edited, 1000, true) {
			return TailoringSuggestion{}, ErrInvalid
		}
	default:
		return TailoringSuggestion{}, ErrInvalid
	}
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return TailoringSuggestion{}, err
	}
	defer tx.Rollback()
	if err := lockOwner(ctx, tx, owner); err != nil {
		return TailoringSuggestion{}, err
	}
	var record TailoringSuggestion
	var payload []byte
	var applicationID, snapshotID string
	var suggestionCreated, masterAt time.Time
	err = tx.QueryRowContext(ctx, `
		SELECT s.id::text, s.request_id::text, s.payload, s.created_at, r.application_id::text, r.snapshot_id::text, r.master_updated_at
		FROM public.resume_suggestions s
		JOIN public.resume_tailor_requests r ON r.id=s.request_id AND r.user_id=s.user_id
		WHERE s.user_id=$1 AND s.id=$2 FOR UPDATE OF s, r`, owner, suggestionID).
		Scan(&record.ID, &record.RequestID, &payload, &suggestionCreated, &applicationID, &snapshotID, &masterAt)
	if errors.Is(err, sql.ErrNoRows) {
		return TailoringSuggestion{}, ErrNotFound
	}
	if err != nil {
		return TailoringSuggestion{}, err
	}
	if err := json.Unmarshal(payload, &record.Suggestion); err != nil {
		return TailoringSuggestion{}, err
	}
	record.CreatedAt = formatStamp(suggestionCreated)
	var exists bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM public.resume_suggestion_decisions WHERE user_id=$1 AND suggestion_id=$2)`, owner, suggestionID).Scan(&exists); err != nil {
		return TailoringSuggestion{}, err
	}
	if exists {
		return TailoringSuggestion{}, ErrConflict
	}
	if decision != "rejected" {
		inputs, err := loadTailoringInputs(ctx, tx, owner, applicationID, snapshotID)
		if err != nil {
			return TailoringSuggestion{}, err
		}
		if inputs.Master.UpdatedAt != formatStamp(masterAt) {
			return TailoringSuggestion{}, ErrConflict
		}
		evidence := evidenceMap(inputs.Evidence)
		proposed := record.Proposed
		if decision == "edited" {
			proposed = edited
		}
		if err := ValidateSuggestionEdit(record.Suggestion, proposed, inputs.Master.Sections, evidence, inputs.Snapshot.Text); err != nil {
			return TailoringSuggestion{}, ErrInvalid
		}
	}
	var editedValue any
	if decision == "edited" {
		editedValue = edited
	}
	var created time.Time
	if err := tx.QueryRowContext(ctx, `
		INSERT INTO public.resume_suggestion_decisions (user_id, suggestion_id, request_id, decision, edited_proposed)
		VALUES ($1,$2,$3,$4,$5) RETURNING created_at`, owner, suggestionID, record.RequestID, decision, editedValue).Scan(&created); err != nil {
		return TailoringSuggestion{}, err
	}
	if err := tx.Commit(); err != nil {
		return TailoringSuggestion{}, err
	}
	record.Decision = &SuggestionDecision{SuggestionID: record.ID, RequestID: record.RequestID, Decision: decision, EditedProposed: edited, CreatedAt: formatStamp(created)}
	return record, nil
}

func evidenceMap(items []EvidenceItem) map[string]EvidenceItem {
	result := make(map[string]EvidenceItem, len(items))
	for _, item := range items {
		result[item.ID] = item
	}
	return result
}

func (s *PostgresStore) CreateTailoredVersion(ctx context.Context, owner, requestID string, confirm bool) (TailoredVersion, error) {
	if s == nil || s.DB == nil {
		return TailoredVersion{}, ErrStoreUnavailable
	}
	owner, requestID = strings.TrimSpace(owner), strings.TrimSpace(requestID)
	if owner == "" || !applications.ValidID(requestID) {
		return TailoredVersion{}, ErrInvalid
	}
	if !confirm {
		return TailoredVersion{}, ErrConfirmRequired
	}
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return TailoredVersion{}, err
	}
	defer tx.Rollback()
	if err := lockOwner(ctx, tx, owner); err != nil {
		return TailoredVersion{}, err
	}
	var appID, snapshotID, providerID, model, jobHash string
	var masterAt time.Time
	err = tx.QueryRowContext(ctx, `
		SELECT application_id::text, snapshot_id::text, master_updated_at, provider_id, model, job_hash
		FROM public.resume_tailor_requests WHERE user_id=$1 AND id=$2 FOR UPDATE`, owner, requestID).
		Scan(&appID, &snapshotID, &masterAt, &providerID, &model, &jobHash)
	if errors.Is(err, sql.ErrNoRows) {
		return TailoredVersion{}, ErrNotFound
	}
	if err != nil {
		return TailoredVersion{}, err
	}
	var exists bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM public.resume_tailored_versions WHERE user_id=$1 AND request_id=$2)`, owner, requestID).Scan(&exists); err != nil {
		return TailoredVersion{}, err
	}
	if exists {
		return TailoredVersion{}, ErrConflict
	}
	inputs, err := loadTailoringInputs(ctx, tx, owner, appID, snapshotID)
	if err != nil {
		return TailoredVersion{}, err
	}
	if inputs.Master.UpdatedAt != formatStamp(masterAt) {
		return TailoredVersion{}, ErrConflict
	}
	rows, err := tx.QueryContext(ctx, `
		SELECT s.payload, d.decision, d.edited_proposed
		FROM public.resume_suggestions s
		LEFT JOIN public.resume_suggestion_decisions d ON d.suggestion_id=s.id AND d.user_id=s.user_id
		WHERE s.user_id=$1 AND s.request_id=$2 ORDER BY s.position`, owner, requestID)
	if err != nil {
		return TailoredVersion{}, err
	}
	choices := []DecidedSuggestion{}
	accepted := 0
	evidence := evidenceMap(inputs.Evidence)
	for rows.Next() {
		var payload []byte
		var decision, edited sql.NullString
		var suggestion Suggestion
		if err := rows.Scan(&payload, &decision, &edited); err != nil {
			rows.Close()
			return TailoredVersion{}, err
		}
		if err := json.Unmarshal(payload, &suggestion); err != nil {
			rows.Close()
			return TailoredVersion{}, err
		}
		if !decision.Valid || decision.String == "rejected" {
			continue
		}
		proposed := suggestion.Proposed
		if decision.String == "edited" {
			if !edited.Valid {
				rows.Close()
				return TailoredVersion{}, ErrInvalid
			}
			proposed = edited.String
		}
		if err := ValidateSuggestionEdit(suggestion, proposed, inputs.Master.Sections, evidence, inputs.Snapshot.Text); err != nil {
			rows.Close()
			return TailoredVersion{}, ErrConflict
		}
		choices = append(choices, DecidedSuggestion{Suggestion: suggestion, Decision: decision.String, EditedProposed: edited.String})
		accepted++
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return TailoredVersion{}, err
	}
	rows.Close()
	if accepted == 0 {
		return TailoredVersion{}, ErrInvalid
	}
	sections, err := ApplyTailoringSuggestions(inputs.Master.Sections, choices)
	if err != nil {
		return TailoredVersion{}, err
	}
	sectionsJSON, err := json.Marshal(sections)
	if err != nil {
		return TailoredVersion{}, err
	}
	if len(sectionsJSON) > MaxSectionsBytes {
		return TailoredVersion{}, ErrTooLarge
	}
	var version TailoredVersion
	var created time.Time
	err = tx.QueryRowContext(ctx, `
		INSERT INTO public.resume_tailored_versions
			(user_id, application_id, request_id, snapshot_id, master_updated_at, provider_id, model, job_hash, sections)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9::jsonb)
		RETURNING id::text, created_at`, owner, appID, requestID, snapshotID, masterAt, providerID, model, jobHash, string(sectionsJSON)).
		Scan(&version.ID, &created)
	if err != nil {
		return TailoredVersion{}, err
	}
	version.ApplicationID, version.RequestID, version.SnapshotID = appID, requestID, snapshotID
	version.MasterUpdatedAt, version.ProviderID, version.Model, version.JobHash = formatStamp(masterAt), providerID, model, jobHash
	version.Sections, version.CreatedAt = sections, formatStamp(created)
	if err := tx.Commit(); err != nil {
		return TailoredVersion{}, err
	}
	return version, nil
}

func (s *PostgresStore) GetTailoredVersion(ctx context.Context, owner, id string) (TailoredVersion, error) {
	if s == nil || s.DB == nil {
		return TailoredVersion{}, ErrStoreUnavailable
	}
	owner, id = strings.TrimSpace(owner), strings.TrimSpace(id)
	if owner == "" || !applications.ValidID(id) {
		return TailoredVersion{}, ErrInvalid
	}
	return scanTailoredVersion(s.DB.QueryRowContext(ctx, `
		SELECT id::text, application_id::text, request_id::text, snapshot_id::text, master_updated_at,
		       provider_id, model, job_hash, sections::text, created_at
		FROM public.resume_tailored_versions WHERE user_id=$1 AND id=$2`, owner, id))
}

func (s *PostgresStore) ListTailoredVersions(ctx context.Context, owner, applicationID string) ([]TailoredVersion, error) {
	if s == nil || s.DB == nil {
		return nil, ErrStoreUnavailable
	}
	owner, applicationID = strings.TrimSpace(owner), strings.TrimSpace(applicationID)
	if owner == "" || !applications.ValidID(applicationID) {
		return nil, ErrInvalid
	}
	rows, err := s.DB.QueryContext(ctx, `
		SELECT id::text, application_id::text, request_id::text, snapshot_id::text, master_updated_at,
		       provider_id, model, job_hash, sections::text, created_at
		FROM public.resume_tailored_versions WHERE user_id=$1 AND application_id=$2 ORDER BY created_at DESC, id DESC LIMIT 100`, owner, applicationID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := []TailoredVersion{}
	for rows.Next() {
		version, err := scanTailoredVersion(rows)
		if err != nil {
			return nil, err
		}
		result = append(result, version)
	}
	return result, rows.Err()
}

func scanTailoredVersion(row interface{ Scan(...any) error }) (TailoredVersion, error) {
	var version TailoredVersion
	var masterAt, created time.Time
	var sections string
	err := row.Scan(&version.ID, &version.ApplicationID, &version.RequestID, &version.SnapshotID,
		&masterAt, &version.ProviderID, &version.Model, &version.JobHash, &sections, &created)
	if errors.Is(err, sql.ErrNoRows) {
		return TailoredVersion{}, ErrNotFound
	}
	if err != nil {
		return TailoredVersion{}, err
	}
	if err := json.Unmarshal([]byte(sections), &version.Sections); err != nil {
		return TailoredVersion{}, err
	}
	version.Sections = version.Sections.Normalize()
	if err := version.Sections.Valid(); err != nil {
		return TailoredVersion{}, err
	}
	version.MasterUpdatedAt, version.CreatedAt = formatStamp(masterAt), formatStamp(created)
	return version, nil
}

func ExportSuggestionDecisions(ctx context.Context, tx *sql.Tx, owners []string) ([]SuggestionDecision, error) {
	if len(owners) == 0 {
		return []SuggestionDecision{}, nil
	}
	rows, err := tx.QueryContext(ctx, `
		SELECT suggestion_id::text, request_id::text, decision, edited_proposed, created_at
		FROM public.resume_suggestion_decisions WHERE user_id=ANY($1::text[]) ORDER BY user_id, request_id, created_at, suggestion_id`, pq.Array(owners))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := []SuggestionDecision{}
	for rows.Next() {
		var item SuggestionDecision
		var edited sql.NullString
		var created time.Time
		if err := rows.Scan(&item.SuggestionID, &item.RequestID, &item.Decision, &edited, &created); err != nil {
			return nil, err
		}
		if edited.Valid {
			item.EditedProposed = edited.String
		}
		item.CreatedAt = formatStamp(created)
		result = append(result, item)
	}
	return result, rows.Err()
}

func ExportTailoredVersions(ctx context.Context, tx *sql.Tx, owners []string) ([]TailoredVersion, error) {
	if len(owners) == 0 {
		return []TailoredVersion{}, nil
	}
	rows, err := tx.QueryContext(ctx, `
		SELECT id::text, application_id::text, request_id::text, snapshot_id::text, master_updated_at,
		       provider_id, model, job_hash, sections::text, created_at
		FROM public.resume_tailored_versions WHERE user_id=ANY($1::text[]) ORDER BY user_id, created_at, id`, pq.Array(owners))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := []TailoredVersion{}
	for rows.Next() {
		version, err := scanTailoredVersion(rows)
		if err != nil {
			return nil, err
		}
		result = append(result, version)
	}
	return result, rows.Err()
}
