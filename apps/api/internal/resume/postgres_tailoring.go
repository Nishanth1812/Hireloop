package resume

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/lib/pq"
	"hireloop/api/internal/applications"
)

type tailoringQueryer interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

const estimateColumns = `id::text, application_id::text, snapshot_id::text, provider_id, model, operation,
	prompt_hash, snapshot_hash, master_updated_at, nonce, estimated_tokens_in, estimated_tokens_out,
	estimated_units, created_at, expires_at, used_at`

func scanEstimate(row interface{ Scan(...any) error }) (TailoringEstimate, error) {
	var estimate TailoringEstimate
	var operation string
	var masterAt, created, expires time.Time
	var used sql.NullTime
	err := row.Scan(&estimate.ID, &estimate.ApplicationID, &estimate.SnapshotID, &estimate.ProviderID,
		&estimate.Model, &operation, &estimate.PromptHash, &estimate.SnapshotHash, &masterAt, &estimate.Nonce,
		&estimate.TokensIn, &estimate.TokensOut, &estimate.Units, &created, &expires, &used)
	if errors.Is(err, sql.ErrNoRows) {
		return TailoringEstimate{}, ErrNotFound
	}
	if err != nil {
		return TailoringEstimate{}, err
	}
	estimate.Operation = Operation(operation)
	estimate.MasterUpdatedAt = formatStamp(masterAt)
	estimate.CreatedAt = formatStamp(created)
	estimate.ExpiresAt = formatStamp(expires)
	if used.Valid {
		estimate.UsedAt = formatStamp(used.Time)
	}
	estimate.CostDisplay = fmt.Sprintf("%d provider units (estimate; not a real price)", estimate.Units)
	return estimate, nil
}

func (s *PostgresStore) TailoringInputs(ctx context.Context, owner, applicationID, snapshotID string) (TailoringInputs, error) {
	if s == nil || s.DB == nil {
		return TailoringInputs{}, ErrStoreUnavailable
	}
	owner = strings.TrimSpace(owner)
	if owner == "" || !applications.ValidID(applicationID) || !applications.ValidID(snapshotID) {
		return TailoringInputs{}, ErrInvalid
	}
	return loadTailoringInputs(ctx, s.DB, owner, applicationID, snapshotID)
}

func loadTailoringInputs(ctx context.Context, q tailoringQueryer, owner, applicationID, snapshotID string) (TailoringInputs, error) {
	var result TailoringInputs
	snapshot, err := scanJobSnapshot(q.QueryRowContext(ctx, `
		SELECT s.id::text, s.application_id::text, s.source_kind, s.source_url, s.text, s.content_hash, s.fetched_at, s.char_count
		FROM public.resume_job_snapshots s
		JOIN public.applications a ON a.id = s.application_id AND a.user_id = $1
		WHERE s.user_id = $1 AND s.application_id = $2 AND s.id = $3`, owner, applicationID, snapshotID))
	if err != nil {
		return TailoringInputs{}, err
	}
	result.Snapshot = snapshot
	master, err := scanMaster(q.QueryRowContext(ctx, `
		SELECT summary, experience::text, education::text, projects::text, skills::text,
		       certifications::text, other::text, updated_at
		FROM public.resume_master WHERE user_id = $1`, owner))
	if errors.Is(err, sql.ErrNoRows) {
		return TailoringInputs{}, ErrNotFound
	}
	if err != nil {
		return TailoringInputs{}, err
	}
	result.Master = master
	result.Evidence, err = listEvidence(ctx, q, owner, MaxEvidenceLimit)
	return result, err
}

func listEvidence(ctx context.Context, q tailoringQueryer, owner string, limit int) ([]EvidenceItem, error) {
	rows, err := q.QueryContext(ctx, `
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

func (s *PostgresStore) ListProviderConsents(ctx context.Context, owner string) ([]ProviderConsent, error) {
	if s == nil || s.DB == nil {
		return nil, ErrStoreUnavailable
	}
	owner = strings.TrimSpace(owner)
	if owner == "" {
		return nil, ErrInvalid
	}
	rows, err := s.DB.QueryContext(ctx, `
		SELECT provider_id, operation, enabled, updated_at
		FROM public.resume_provider_consents WHERE user_id=$1 ORDER BY provider_id, operation`, owner)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	consents := []ProviderConsent{}
	for rows.Next() {
		var consent ProviderConsent
		var operation string
		var updated time.Time
		if err := rows.Scan(&consent.ProviderID, &operation, &consent.Enabled, &updated); err != nil {
			return nil, err
		}
		consent.Operation, consent.UpdatedAt = Operation(operation), formatStamp(updated)
		consents = append(consents, consent)
	}
	return consents, rows.Err()
}

func (s *PostgresStore) SetProviderConsent(ctx context.Context, owner, providerID string, operation Operation, enabled bool) (ProviderConsent, error) {
	if s == nil || s.DB == nil {
		return ProviderConsent{}, ErrStoreUnavailable
	}
	owner = strings.TrimSpace(owner)
	if owner == "" || validateConsent(providerID, operation) != nil {
		return ProviderConsent{}, ErrInvalid
	}
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return ProviderConsent{}, err
	}
	defer tx.Rollback()
	if err := lockOwner(ctx, tx, owner); err != nil {
		return ProviderConsent{}, err
	}
	var consent ProviderConsent
	var operationValue string
	var updated time.Time
	err = tx.QueryRowContext(ctx, `
		INSERT INTO public.resume_provider_consents (user_id, provider_id, operation, enabled)
		VALUES ($1,$2,$3,$4)
		ON CONFLICT (user_id, provider_id, operation) DO UPDATE SET enabled=EXCLUDED.enabled, updated_at=now()
		RETURNING provider_id, operation, enabled, updated_at`, owner, providerID, operation, enabled).
		Scan(&consent.ProviderID, &operationValue, &consent.Enabled, &updated)
	if err != nil {
		return ProviderConsent{}, err
	}
	consent.Operation, consent.UpdatedAt = Operation(operationValue), formatStamp(updated)
	if err := tx.Commit(); err != nil {
		return ProviderConsent{}, err
	}
	return consent, nil
}

func (s *PostgresStore) AIBudget(ctx context.Context, owner, month string) (AIBudget, error) {
	if s == nil || s.DB == nil {
		return AIBudget{}, ErrStoreUnavailable
	}
	owner = strings.TrimSpace(owner)
	if owner == "" || !validateBudgetMonth(month, time.Now()) {
		return AIBudget{}, ErrInvalid
	}
	date, _ := time.Parse("2006-01", month)
	budget := AIBudget{Month: month}
	var updated time.Time
	if err := expireStaleReservations(ctx, s.DB, owner); err != nil {
		return AIBudget{}, err
	}
	err := s.DB.QueryRowContext(ctx, `
		SELECT to_char(month, 'YYYY-MM'), limit_units, spent_units, updated_at
		FROM public.resume_ai_budgets WHERE user_id=$1 AND month=$2`, owner, date).Scan(&budget.Month, &budget.LimitUnits, &budget.SpentUnits, &updated)
	if errors.Is(err, sql.ErrNoRows) {
		return budget, nil
	}
	if err != nil {
		return AIBudget{}, err
	}
	budget.UpdatedAt = formatStamp(updated)
	return budget, nil
}

// staleReservationAge is far beyond any generation request, so a call still
// pending after it lost its process and will never settle its reserved units.
const staleReservationAge = "15 minutes"

func expireStaleReservations(ctx context.Context, q interface {
	ExecContext(context.Context, string, ...any) (sql.Result, error)
}, owner string) error {
	_, err := q.ExecContext(ctx, `
		WITH stale AS (
			UPDATE public.resume_ai_calls
			SET outcome='failed', actual_tokens_in=0, actual_tokens_out=0, actual_units=0
			WHERE user_id=$1 AND outcome='pending' AND used_at < now() - $2::interval
			RETURNING estimated_units, budget_month
		), freed AS (
			SELECT budget_month, sum(estimated_units)::bigint AS units FROM stale GROUP BY budget_month
		)
		UPDATE public.resume_ai_budgets b SET spent_units=GREATEST(0, b.spent_units-freed.units), updated_at=now()
		FROM freed WHERE b.user_id=$1 AND b.month=freed.budget_month`, owner, staleReservationAge)
	return err
}

func (s *PostgresStore) SetAIBudget(ctx context.Context, owner, month string, limit int64) (AIBudget, error) {
	if s == nil || s.DB == nil {
		return AIBudget{}, ErrStoreUnavailable
	}
	owner = strings.TrimSpace(owner)
	if owner == "" || !validateBudgetMonth(month, time.Now()) || limit < 0 || limit > 1_000_000_000 {
		return AIBudget{}, ErrInvalid
	}
	date, _ := time.Parse("2006-01", month)
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return AIBudget{}, err
	}
	defer tx.Rollback()
	if err := lockOwner(ctx, tx, owner); err != nil {
		return AIBudget{}, err
	}
	var budget AIBudget
	var updated time.Time
	err = tx.QueryRowContext(ctx, `
		INSERT INTO public.resume_ai_budgets (user_id, month, limit_units) VALUES ($1,$2,$3)
		ON CONFLICT (user_id, month) DO UPDATE SET limit_units=EXCLUDED.limit_units, updated_at=now()
		RETURNING to_char(month, 'YYYY-MM'), limit_units, spent_units, updated_at`, owner, date, limit).
		Scan(&budget.Month, &budget.LimitUnits, &budget.SpentUnits, &updated)
	if err != nil {
		return AIBudget{}, err
	}
	budget.UpdatedAt = formatStamp(updated)
	if err := tx.Commit(); err != nil {
		return AIBudget{}, err
	}
	return budget, nil
}

func (s *PostgresStore) CreateTailoringEstimate(ctx context.Context, owner string, estimate TailoringEstimate) (TailoringEstimate, error) {
	if s == nil || s.DB == nil {
		return TailoringEstimate{}, ErrStoreUnavailable
	}
	owner = strings.TrimSpace(owner)
	if owner == "" || validateTailoringEstimate(estimate) != nil {
		return TailoringEstimate{}, ErrInvalid
	}
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return TailoringEstimate{}, err
	}
	defer tx.Rollback()
	if err := lockOwner(ctx, tx, owner); err != nil {
		return TailoringEstimate{}, err
	}
	inputs, err := loadTailoringInputs(ctx, tx, owner, estimate.ApplicationID, estimate.SnapshotID)
	if err != nil {
		return TailoringEstimate{}, err
	}
	if inputs.Master.UpdatedAt != estimate.MasterUpdatedAt || inputs.Snapshot.ContentHash != estimate.SnapshotHash {
		return TailoringEstimate{}, ErrConflict
	}
	created, expires := time.Time{}, time.Time{}
	err = tx.QueryRowContext(ctx, `
		INSERT INTO public.resume_ai_calls
			(user_id, application_id, snapshot_id, provider_id, model, operation, prompt_hash,
			 snapshot_hash, master_updated_at, nonce, estimated_tokens_in, estimated_tokens_out,
			 estimated_units, expires_at)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,now()+interval '10 minutes')
		RETURNING id::text, created_at, expires_at`, owner, estimate.ApplicationID, estimate.SnapshotID,
		estimate.ProviderID, estimate.Model, estimate.Operation, estimate.PromptHash, estimate.SnapshotHash,
		estimate.MasterUpdatedAt, estimate.Nonce, estimate.TokensIn, estimate.TokensOut, estimate.Units).
		Scan(&estimate.ID, &created, &expires)
	if err != nil {
		return TailoringEstimate{}, err
	}
	estimate.CreatedAt, estimate.ExpiresAt = formatStamp(created), formatStamp(expires)
	if err := tx.Commit(); err != nil {
		return TailoringEstimate{}, err
	}
	return estimate, nil
}

func (s *PostgresStore) GetTailoringEstimate(ctx context.Context, owner, id string) (TailoringEstimate, error) {
	if s == nil || s.DB == nil {
		return TailoringEstimate{}, ErrStoreUnavailable
	}
	owner, id = strings.TrimSpace(owner), strings.TrimSpace(id)
	if owner == "" || !applications.ValidID(id) {
		return TailoringEstimate{}, ErrInvalid
	}
	return scanEstimate(s.DB.QueryRowContext(ctx, `SELECT `+estimateColumns+` FROM public.resume_ai_calls WHERE user_id=$1 AND id=$2`, owner, id))
}

func (s *PostgresStore) BeginTailoringGeneration(ctx context.Context, owner, estimateID string, explicitConsent bool) (GenerationInput, error) {
	if s == nil || s.DB == nil {
		return GenerationInput{}, ErrStoreUnavailable
	}
	owner, estimateID = strings.TrimSpace(owner), strings.TrimSpace(estimateID)
	if owner == "" || !applications.ValidID(estimateID) {
		return GenerationInput{}, ErrInvalid
	}
	if !explicitConsent {
		return GenerationInput{}, ErrConsentRequired
	}
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return GenerationInput{}, err
	}
	defer tx.Rollback()
	if err := lockOwner(ctx, tx, owner); err != nil {
		return GenerationInput{}, err
	}
	estimate, err := scanEstimate(tx.QueryRowContext(ctx, `SELECT `+estimateColumns+` FROM public.resume_ai_calls WHERE user_id=$1 AND id=$2 FOR UPDATE`, owner, estimateID))
	if err != nil {
		return GenerationInput{}, err
	}
	if estimate.UsedAt != "" || estimate.Operation != OpTailorResume || estimate.ExpiresAt <= formatStamp(time.Now().UTC()) {
		return GenerationInput{}, ErrEstimateUsed
	}
	var enabled bool
	err = tx.QueryRowContext(ctx, `SELECT enabled FROM public.resume_provider_consents WHERE user_id=$1 AND provider_id=$2 AND operation=$3`, owner, estimate.ProviderID, estimate.Operation).Scan(&enabled)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return GenerationInput{}, err
	}
	if !enabled {
		return GenerationInput{}, ErrConsentRequired
	}
	inputs, err := loadTailoringInputs(ctx, tx, owner, estimate.ApplicationID, estimate.SnapshotID)
	if err != nil {
		return GenerationInput{}, err
	}
	if inputs.Master.UpdatedAt != estimate.MasterUpdatedAt || inputs.Snapshot.ContentHash != estimate.SnapshotHash {
		return GenerationInput{}, ErrConflict
	}
	prompt, _, err := buildTailoringPrompt(promptData{Job: inputs.Snapshot.Text, Master: inputs.Master.Sections, Evidence: inputs.Evidence}, estimate.Nonce)
	if err != nil {
		return GenerationInput{}, err
	}
	prompt.Model = estimate.Model
	if hashProviderRequest(prompt) != estimate.PromptHash {
		return GenerationInput{}, ErrConflict
	}
	if err := expireStaleReservations(ctx, tx, owner); err != nil {
		return GenerationInput{}, err
	}
	month := time.Now().UTC().Format("2006-01")
	monthDate, _ := time.Parse("2006-01", month)
	result, err := tx.ExecContext(ctx, `
		UPDATE public.resume_ai_budgets SET spent_units=spent_units+$3, updated_at=now()
		WHERE user_id=$1 AND month=$2 AND spent_units+$3 <= limit_units`, owner, monthDate, estimate.Units)
	if err != nil {
		return GenerationInput{}, err
	}
	affected, err := result.RowsAffected()
	if err != nil {
		return GenerationInput{}, err
	}
	if affected != 1 {
		return GenerationInput{}, ErrBudgetExceeded
	}
	var used time.Time
	if err := tx.QueryRowContext(ctx, `
		UPDATE public.resume_ai_calls SET outcome='pending', used_at=now(), budget_month=$3
		WHERE user_id=$1 AND id=$2 AND outcome='estimated' AND used_at IS NULL AND expires_at>now()
		RETURNING used_at`, owner, estimateID, monthDate).Scan(&used); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return GenerationInput{}, ErrEstimateUsed
		}
		return GenerationInput{}, err
	}
	if err := tx.Commit(); err != nil {
		return GenerationInput{}, err
	}
	estimate.UsedAt = formatStamp(used)
	evidence := make(map[string]EvidenceItem, len(inputs.Evidence))
	for _, item := range inputs.Evidence {
		evidence[item.ID] = item
	}
	return GenerationInput{Estimate: estimate, Prompt: prompt, Master: inputs.Master.Sections, Job: inputs.Snapshot.Text, Evidence: evidence}, nil
}

func (s *PostgresStore) FinishTailoringGeneration(ctx context.Context, owner string, generation GenerationInput, response ProviderResponse, batch SuggestionBatch, outcome string) (TailoringRequest, error) {
	if s == nil || s.DB == nil {
		return TailoringRequest{}, ErrStoreUnavailable
	}
	owner = strings.TrimSpace(owner)
	if owner == "" || !applications.ValidID(generation.Estimate.ID) || (outcome != "succeeded" && outcome != "rejected" && outcome != "failed") {
		return TailoringRequest{}, ErrInvalid
	}
	if outcome == "succeeded" {
		if err := ValidateBatch(batch, generation.Master, generation.Evidence, generation.Job); err != nil {
			outcome, batch = "rejected", SuggestionBatch{Suggestions: []Suggestion{}}
		}
	}
	if response.InputTokens < 0 || response.OutputTokens < 0 || response.InputTokens > 1_000_000 || response.OutputTokens > 1_000_000 {
		return TailoringRequest{}, ErrInvalid
	}
	actualUnits := int64(response.InputTokens + response.OutputTokens)
	if outcome == "failed" {
		response.InputTokens, response.OutputTokens, actualUnits = 0, 0, 0
	}
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return TailoringRequest{}, err
	}
	defer tx.Rollback()
	if err := lockOwner(ctx, tx, owner); err != nil {
		return TailoringRequest{}, err
	}
	var reserved int64
	var month time.Time
	if err := tx.QueryRowContext(ctx, `
		SELECT estimated_units, budget_month FROM public.resume_ai_calls
		WHERE user_id=$1 AND id=$2 AND outcome='pending' FOR UPDATE`, owner, generation.Estimate.ID).Scan(&reserved, &month); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return TailoringRequest{}, ErrConflict
		}
		return TailoringRequest{}, err
	}
	if _, err := tx.ExecContext(ctx, `
		UPDATE public.resume_ai_budgets SET spent_units=GREATEST(0, spent_units-$3+$4), updated_at=now()
		WHERE user_id=$1 AND month=$2`, owner, month, reserved, actualUnits); err != nil {
		return TailoringRequest{}, err
	}
	if _, err := tx.ExecContext(ctx, `
		UPDATE public.resume_ai_calls SET actual_tokens_in=$3, actual_tokens_out=$4,
		       actual_units=$5, outcome=$6
		WHERE user_id=$1 AND id=$2`, owner, generation.Estimate.ID, response.InputTokens, response.OutputTokens, actualUnits, outcome); err != nil {
		return TailoringRequest{}, err
	}
	request := TailoringRequest{Suggestions: []TailoringSuggestion{}}
	if outcome == "succeeded" {
		var generated time.Time
		err = tx.QueryRowContext(ctx, `
			INSERT INTO public.resume_tailor_requests
				(user_id, application_id, snapshot_id, estimate_id, master_updated_at, provider_id, model, prompt_hash, job_hash)
			VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9)
			RETURNING id::text, generated_at`, owner, generation.Estimate.ApplicationID, generation.Estimate.SnapshotID,
			generation.Estimate.ID, generation.Estimate.MasterUpdatedAt, generation.Estimate.ProviderID,
			generation.Estimate.Model, generation.Estimate.PromptHash, generation.Estimate.SnapshotHash).
			Scan(&request.ID, &generated)
		if err != nil {
			return TailoringRequest{}, err
		}
		request.ApplicationID, request.SnapshotID = generation.Estimate.ApplicationID, generation.Estimate.SnapshotID
		request.MasterUpdatedAt, request.ProviderID, request.Model = generation.Estimate.MasterUpdatedAt, generation.Estimate.ProviderID, generation.Estimate.Model
		request.GeneratedAt = formatStamp(generated)
		request.Suggestions, err = insertTailoringSuggestions(ctx, tx, owner, request.ID, batch.Suggestions)
		if err != nil {
			return TailoringRequest{}, err
		}
	}
	if err := tx.Commit(); err != nil {
		return TailoringRequest{}, err
	}
	if outcome == "rejected" {
		return TailoringRequest{}, ErrProviderFailure
	}
	return request, nil
}

func (s *PostgresStore) GetTailoringRequest(ctx context.Context, owner, id string) (TailoringRequest, error) {
	if s == nil || s.DB == nil {
		return TailoringRequest{}, ErrStoreUnavailable
	}
	owner, id = strings.TrimSpace(owner), strings.TrimSpace(id)
	if owner == "" || !applications.ValidID(id) {
		return TailoringRequest{}, ErrInvalid
	}
	request, err := scanTailoringRequest(s.DB.QueryRowContext(ctx, `
		SELECT id::text, application_id::text, snapshot_id::text, master_updated_at, provider_id, model, generated_at
		FROM public.resume_tailor_requests WHERE user_id=$1 AND id=$2`, owner, id))
	if err != nil {
		return TailoringRequest{}, err
	}
	suggestions, err := scanTailoringSuggestions(ctx, s.DB, owner, []string{id})
	if err != nil {
		return TailoringRequest{}, err
	}
	request.Suggestions = append(request.Suggestions, suggestions[request.ID]...)
	return request, nil
}

func (s *PostgresStore) ListTailoringRequests(ctx context.Context, owner, applicationID string) ([]TailoringRequest, error) {
	if s == nil || s.DB == nil {
		return nil, ErrStoreUnavailable
	}
	owner, applicationID = strings.TrimSpace(owner), strings.TrimSpace(applicationID)
	if owner == "" || !applications.ValidID(applicationID) {
		return nil, ErrInvalid
	}
	rows, err := s.DB.QueryContext(ctx, `
		SELECT id::text, application_id::text, snapshot_id::text, master_updated_at, provider_id, model, generated_at
		FROM public.resume_tailor_requests WHERE user_id=$1 AND application_id=$2 ORDER BY generated_at DESC, id DESC LIMIT 100`, owner, applicationID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	requests := []TailoringRequest{}
	ids := []string{}
	for rows.Next() {
		request, err := scanTailoringRequest(rows)
		if err != nil {
			return nil, err
		}
		requests = append(requests, request)
		ids = append(ids, request.ID)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	// Free the connection before the next query takes one from the bounded pool.
	rows.Close()
	suggestions, err := scanTailoringSuggestions(ctx, s.DB, owner, ids)
	if err != nil {
		return nil, err
	}
	for i := range requests {
		requests[i].Suggestions = append(requests[i].Suggestions, suggestions[requests[i].ID]...)
	}
	return requests, nil
}

func scanTailoringRequest(row interface{ Scan(...any) error }) (TailoringRequest, error) {
	var request TailoringRequest
	var masterAt, generated time.Time
	err := row.Scan(&request.ID, &request.ApplicationID, &request.SnapshotID, &masterAt, &request.ProviderID, &request.Model, &generated)
	if errors.Is(err, sql.ErrNoRows) {
		return TailoringRequest{}, ErrNotFound
	}
	if err != nil {
		return TailoringRequest{}, err
	}
	request.MasterUpdatedAt, request.GeneratedAt = formatStamp(masterAt), formatStamp(generated)
	request.Suggestions = []TailoringSuggestion{}
	return request, nil
}

// insertTailoringSuggestions writes a whole batch in one statement.
func insertTailoringSuggestions(ctx context.Context, q tailoringQueryer, owner, requestID string, batch []Suggestion) ([]TailoringSuggestion, error) {
	result := make([]TailoringSuggestion, len(batch))
	payloads := make([]string, len(batch))
	for i, suggestion := range batch {
		payload, err := json.Marshal(suggestion)
		if err != nil {
			return nil, err
		}
		payloads[i] = string(payload)
		result[i] = TailoringSuggestion{RequestID: requestID, Suggestion: suggestion}
	}
	rows, err := q.QueryContext(ctx, `
		INSERT INTO public.resume_suggestions (user_id, request_id, position, payload)
		SELECT $1, $2, t.ordinality-1, t.payload::jsonb
		FROM unnest($3::text[]) WITH ORDINALITY AS t(payload, ordinality)
		RETURNING id::text, position, created_at`, owner, requestID, pq.Array(payloads))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		var position int
		var created time.Time
		if err := rows.Scan(&id, &position, &created); err != nil {
			return nil, err
		}
		result[position].ID, result[position].CreatedAt = id, formatStamp(created)
	}
	return result, rows.Err()
}

// scanTailoringSuggestions reads the suggestions of several requests, keyed by request id.
func scanTailoringSuggestions(ctx context.Context, q tailoringQueryer, owner string, requestIDs []string) (map[string][]TailoringSuggestion, error) {
	rows, err := q.QueryContext(ctx, `
		SELECT s.id::text, s.request_id::text, s.payload, s.created_at,
		       d.decision, d.edited_proposed, d.created_at
		FROM public.resume_suggestions s
		LEFT JOIN public.resume_suggestion_decisions d ON d.suggestion_id=s.id AND d.user_id=s.user_id
		WHERE s.user_id=$1 AND s.request_id=ANY($2::uuid[]) ORDER BY s.request_id, s.position`, owner, pq.Array(requestIDs))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := map[string][]TailoringSuggestion{}
	for rows.Next() {
		var item TailoringSuggestion
		var payload []byte
		var created time.Time
		var decision, edited sql.NullString
		var decidedAt sql.NullTime
		if err := rows.Scan(&item.ID, &item.RequestID, &payload, &created, &decision, &edited, &decidedAt); err != nil {
			return nil, err
		}
		if err := json.Unmarshal(payload, &item.Suggestion); err != nil {
			return nil, err
		}
		item.CreatedAt = formatStamp(created)
		if decision.Valid {
			item.Decision = &SuggestionDecision{SuggestionID: item.ID, RequestID: item.RequestID, Decision: decision.String, CreatedAt: formatStamp(decidedAt.Time)}
			if edited.Valid {
				item.Decision.EditedProposed = edited.String
			}
		}
		result[item.RequestID] = append(result[item.RequestID], item)
	}
	return result, rows.Err()
}

func ExportProviderConsents(ctx context.Context, tx *sql.Tx, owners []string) ([]ProviderConsent, error) {
	if len(owners) == 0 {
		return []ProviderConsent{}, nil
	}
	rows, err := tx.QueryContext(ctx, `SELECT provider_id, operation, enabled, updated_at FROM public.resume_provider_consents WHERE user_id=ANY($1::text[]) ORDER BY user_id, provider_id, operation`, pq.Array(owners))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := []ProviderConsent{}
	for rows.Next() {
		var item ProviderConsent
		var operation string
		var updated time.Time
		if err := rows.Scan(&item.ProviderID, &operation, &item.Enabled, &updated); err != nil {
			return nil, err
		}
		item.Operation, item.UpdatedAt = Operation(operation), formatStamp(updated)
		result = append(result, item)
	}
	return result, rows.Err()
}

func ExportAIBudgets(ctx context.Context, tx *sql.Tx, owners []string) ([]AIBudget, error) {
	if len(owners) == 0 {
		return []AIBudget{}, nil
	}
	rows, err := tx.QueryContext(ctx, `SELECT to_char(month,'YYYY-MM'), limit_units, spent_units, updated_at FROM public.resume_ai_budgets WHERE user_id=ANY($1::text[]) ORDER BY user_id, month`, pq.Array(owners))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := []AIBudget{}
	for rows.Next() {
		var item AIBudget
		var updated time.Time
		if err := rows.Scan(&item.Month, &item.LimitUnits, &item.SpentUnits, &updated); err != nil {
			return nil, err
		}
		item.UpdatedAt = formatStamp(updated)
		result = append(result, item)
	}
	return result, rows.Err()
}

func ExportAICalls(ctx context.Context, tx *sql.Tx, owners []string) ([]AICallExport, error) {
	if len(owners) == 0 {
		return []AICallExport{}, nil
	}
	rows, err := tx.QueryContext(ctx, `
		SELECT id::text, application_id::text, snapshot_id::text, provider_id, model, operation,
		       prompt_hash, snapshot_hash, estimated_tokens_in, estimated_tokens_out, estimated_units,
		       actual_tokens_in, actual_tokens_out, actual_units, outcome, created_at, expires_at, used_at
		FROM public.resume_ai_calls WHERE user_id=ANY($1::text[]) ORDER BY user_id, created_at, id`, pq.Array(owners))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := []AICallExport{}
	for rows.Next() {
		var item AICallExport
		var operation string
		var in, out, units sql.NullInt64
		var created, expires time.Time
		var used sql.NullTime
		if err := rows.Scan(&item.ID, &item.ApplicationID, &item.SnapshotID, &item.ProviderID, &item.Model, &operation,
			&item.PromptHash, &item.SnapshotHash, &item.EstimatedTokensIn, &item.EstimatedTokensOut, &item.EstimatedUnits,
			&in, &out, &units, &item.Outcome, &created, &expires, &used); err != nil {
			return nil, err
		}
		item.Operation, item.CreatedAt, item.ExpiresAt = Operation(operation), formatStamp(created), formatStamp(expires)
		if in.Valid {
			value := int(in.Int64)
			item.ActualTokensIn = &value
		}
		if out.Valid {
			value := int(out.Int64)
			item.ActualTokensOut = &value
		}
		if units.Valid {
			value := units.Int64
			item.ActualUnits = &value
		}
		if used.Valid {
			value := formatStamp(used.Time)
			item.UsedAt = &value
		}
		result = append(result, item)
	}
	return result, rows.Err()
}

func ExportTailoringRequests(ctx context.Context, tx *sql.Tx, owners []string) ([]TailoringRequest, error) {
	if len(owners) == 0 {
		return []TailoringRequest{}, nil
	}
	rows, err := tx.QueryContext(ctx, `
		SELECT id::text, application_id::text, snapshot_id::text, master_updated_at, provider_id, model, generated_at
		FROM public.resume_tailor_requests WHERE user_id=ANY($1::text[]) ORDER BY user_id, generated_at, id`, pq.Array(owners))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	requests := []TailoringRequest{}
	for rows.Next() {
		request, err := scanTailoringRequest(rows)
		if err != nil {
			return nil, err
		}
		requests = append(requests, request)
	}
	return requests, rows.Err()
}

func ExportSuggestions(ctx context.Context, tx *sql.Tx, owners []string) ([]TailoringSuggestion, error) {
	if len(owners) == 0 {
		return []TailoringSuggestion{}, nil
	}
	rows, err := tx.QueryContext(ctx, `
		SELECT s.id::text, s.request_id::text, s.payload, s.created_at,
		       d.decision, d.edited_proposed, d.created_at
		FROM public.resume_suggestions s
		LEFT JOIN public.resume_suggestion_decisions d ON d.suggestion_id=s.id AND d.user_id=s.user_id
		WHERE s.user_id=ANY($1::text[]) ORDER BY s.user_id, s.request_id, s.position`, pq.Array(owners))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := []TailoringSuggestion{}
	for rows.Next() {
		var item TailoringSuggestion
		var payload []byte
		var created time.Time
		var decision, edited sql.NullString
		var decidedAt sql.NullTime
		if err := rows.Scan(&item.ID, &item.RequestID, &payload, &created, &decision, &edited, &decidedAt); err != nil {
			return nil, err
		}
		if err := json.Unmarshal(payload, &item.Suggestion); err != nil {
			return nil, err
		}
		item.CreatedAt = formatStamp(created)
		if decision.Valid {
			item.Decision = &SuggestionDecision{SuggestionID: item.ID, RequestID: item.RequestID, Decision: decision.String, CreatedAt: formatStamp(decidedAt.Time)}
			if edited.Valid {
				item.Decision.EditedProposed = edited.String
			}
		}
		result = append(result, item)
	}
	return result, rows.Err()
}
