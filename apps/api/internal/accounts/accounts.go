// Package accounts owns the cross-domain account lifecycle: a complete,
// owner-scoped export, idempotent erasure of every Hireloop-held record, and
// restore reconciliation. No other module duplicates the deletion SQL.
//
// The owner always comes from a verified Clerk subject. An explicitly bound
// Supabase UUID is resolved from user_identities inside the same transaction,
// so both ownership key variants are erased without trusting client input.
package accounts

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
	"hireloop/api/internal/contacts"
	"hireloop/api/internal/discovery"
	"hireloop/api/internal/emailidentities"
	"hireloop/api/internal/intake"
	"hireloop/api/internal/resume"
	"hireloop/api/internal/tasks"
)

// ExportSchemaVersion is incremented when the export shape changes. Consumers
// can use it to decide how to read an older archive. Version 2 adds retained
// CSV import records; version 3 adds application email; version 4 adds task
// categories; version 5 adds manual intake evidence; version 6 adds review
// proposals; version 7 adds the reviewed master résumé and evidence; version
// 8 adds forwarding aliases; version 9 adds job snapshots; version 10 adds
// tailoring consent and usage; version 11 adds decisions and tailored versions;
// version 12 adds application email identities; version 13 exports new records
// without storage IDs or hashes and includes verification send timestamps;
// version 14 adds discovery preferences and saved listing references;
// version 15 stops exporting the intake evidence message_id and content_hash.
const ExportSchemaVersion = 16

// ErrAccountDeleted means a tombstone exists for the subject. Protected routes
// and exports fail with it rather than serving or recreating deleted data.
var ErrAccountDeleted = errors.New("accounts: account is deleted")

// Status is the durable state of a deletion tombstone.
type Status string

const (
	StatusActive    Status = "active"
	StatusPending   Status = "pending"
	StatusCompleted Status = "completed"
)

// ExportIdentity carries the account identifiers promised by the export
// contract, never session tokens or internal database owner keys.
type ExportIdentity struct {
	ClerkSubject string `json:"clerk_subject"`
	PrimaryEmail string `json:"primary_email"`
}

// IntakeEvidenceExport is the archived shape of one intake capture. It
// deliberately omits the provider message_id and the stored content_hash:
// neither leaves the database in an export. The evidence id stays because
// exported proposals reference it, and the owner key is never serialized.
type IntakeEvidenceExport struct {
	ID             string          `json:"id"`
	SourceType     string          `json:"source_type"`
	Subject        string          `json:"subject"`
	FromAddress    string          `json:"from_address"`
	DateHeader     string          `json:"date_header"`
	Excerpt        string          `json:"excerpt"`
	Metadata       intake.Metadata `json:"metadata"`
	RetentionUntil string          `json:"retention_until"`
	CreatedAt      string          `json:"created_at"`
	ReviewStatus   string          `json:"review_status"`
}

// NotificationSetting is one owner's reminder preference.
type NotificationSetting struct {
	RemindersEnabled bool `json:"reminders_enabled"`
}

// CSVImportOperationExport accounts for a retained CSV import idempotency
// record. It deliberately omits the internal owner key, raw payload and any
// email or task content: only the operation ID, its payload digest, the
// resulting application IDs and the creation time leave the database.
type CSVImportOperationExport struct {
	OperationID   string   `json:"operation_id"`
	RequestDigest string   `json:"request_digest"`
	ResultIDs     []string `json:"result_ids"`
	CreatedAt     string   `json:"created_at"`
}

// ForwardingAliasExport excludes alias identifiers and token hashes.
type ForwardingAliasExport struct {
	Status    string     `json:"status"`
	CreatedAt time.Time  `json:"created_at"`
	RetiredAt *time.Time `json:"retired_at,omitempty"`
}

type ApplicationContextExport struct {
	Company string `json:"company"`
	Role    string `json:"role"`
}

type EmailIdentityExport struct {
	EmailAddress string     `json:"email_address"`
	Label        string     `json:"label"`
	Verified     bool       `json:"verified"`
	CreatedAt    time.Time  `json:"created_at"`
	VerifiedAt   *time.Time `json:"verified_at,omitempty"`
}

type EmailIdentitySendExport struct {
	SentAt time.Time `json:"sent_at"`
}

type JobSnapshotExport struct {
	Application       ApplicationContextExport `json:"application"`
	SourceKind        string                   `json:"source_kind"`
	SourceURL         string                   `json:"source_url"`
	Text              string                   `json:"text"`
	FetchedAt         string                   `json:"fetched_at"`
	CharCount         int                      `json:"char_count"`
	AICalls           []AICallExport           `json:"ai_calls"`
	TailoringRequests []TailoringRequestExport `json:"tailoring_requests"`
}

type AICallExport struct {
	Application        ApplicationContextExport `json:"application"`
	ProviderID         string                   `json:"provider_id"`
	Model              string                   `json:"model"`
	Operation          resume.Operation         `json:"operation"`
	EstimatedTokensIn  int                      `json:"estimated_tokens_in"`
	EstimatedTokensOut int                      `json:"estimated_tokens_out"`
	EstimatedUnits     int64                    `json:"estimated_units"`
	ActualTokensIn     *int                     `json:"actual_tokens_in,omitempty"`
	ActualTokensOut    *int                     `json:"actual_tokens_out,omitempty"`
	ActualUnits        *int64                   `json:"actual_units,omitempty"`
	Outcome            string                   `json:"outcome"`
	CreatedAt          string                   `json:"created_at"`
	ExpiresAt          string                   `json:"expires_at"`
	UsedAt             *string                  `json:"used_at,omitempty"`
}

type SuggestionDecisionExport struct {
	Decision       string `json:"decision"`
	EditedProposed string `json:"edited_proposed,omitempty"`
	CreatedAt      string `json:"created_at"`
}

type TailoringSuggestionExport struct {
	Suggestion resume.Suggestion         `json:"suggestion"`
	Decision   *SuggestionDecisionExport `json:"decision,omitempty"`
	CreatedAt  string                    `json:"created_at"`
}

type TailoredVersionExport struct {
	MasterUpdatedAt string          `json:"master_updated_at"`
	ProviderID      string          `json:"provider_id"`
	Model           string          `json:"model"`
	Sections        resume.Sections `json:"sections"`
	CreatedAt       string          `json:"created_at"`
}

type TailoringRequestExport struct {
	Application     ApplicationContextExport    `json:"application"`
	MasterUpdatedAt string                      `json:"master_updated_at"`
	ProviderID      string                      `json:"provider_id"`
	Model           string                      `json:"model"`
	GeneratedAt     string                      `json:"generated_at"`
	Suggestions     []TailoringSuggestionExport `json:"suggestions"`
	TailoredVersion *TailoredVersionExport      `json:"tailored_version,omitempty"`
}

// Export is the complete account archive; slices are always present and unpaginated.
type Export struct {
	JobSnapshots           []JobSnapshotExport            `json:"job_snapshots"`
	ForwardingAliases      []ForwardingAliasExport        `json:"forwarding_aliases"`
	SchemaVersion          int                            `json:"schema_version"`
	ExportedAt             string                         `json:"exported_at"`
	Identity               ExportIdentity                 `json:"identity"`
	Applications           []ExportApplication            `json:"applications"`
	Tasks                  []tasks.Task                   `json:"tasks"`
	EmailIdentities        []EmailIdentityExport          `json:"email_identities"`
	EmailIdentitySends     []EmailIdentitySendExport      `json:"email_identity_sends"`
	NotificationSettings   []NotificationSetting          `json:"notification_settings"`
	CSVImportOperations    []CSVImportOperationExport     `json:"csv_import_operations"`
	IntakeEvidence         []IntakeEvidenceExport         `json:"intake_evidence"`
	IntakeProposals        []intake.Proposal              `json:"intake_proposals"`
	MasterResume           []resume.Master                `json:"master_resume"`
	ResumeEvidence         []resume.EvidenceItem          `json:"resume_evidence"`
	ApplicationContacts    []contacts.Contact             `json:"application_contacts"`
	AIConsents             []resume.ProviderConsent       `json:"ai_consents"`
	AIBudgets              []resume.AIBudget              `json:"ai_budgets"`
	DiscoveryPreferences   []discovery.PreferencesExport  `json:"discovery_preferences"`
	DiscoverySavedListings []discovery.SavedListingExport `json:"discovery_saved_listings"`
}

// ExportApplication embeds the application's fields and adds its full stage
// history, in the same order the detail view uses.
type ExportApplication struct {
	applications.Application
	Events []applications.Event `json:"events"`
}

// DeleteResult is the non-sensitive status returned by a deletion request.
type DeleteResult struct {
	State          Status `json:"state"`
	ClerkSubject   string `json:"clerk_subject"`
	SupabaseUserID string `json:"supabase_user_id,omitempty"`
}

// PendingDeletion is one tombstone the worker still has to finish at Clerk.
type PendingDeletion struct {
	ClerkSubject   string
	SupabaseUserID string
	CreatedAt      time.Time
}

// Store is the database-backed lifecycle owner.
type Store struct {
	DB *sql.DB
	// VerifiedEmail resolves the subject's verified primary email from Clerk's
	// Backend API at export time. Session JWT email claims are never used.
	// A nil resolver produces an empty email rather than inventing one.
	VerifiedEmail func(context.Context, string) (string, error)
}

// Status reports the tombstone state for subject. A missing tombstone is
// StatusActive. Any database problem is returned so callers fail closed.
func (s *Store) Status(ctx context.Context, subject string) (Status, error) {
	subject = strings.TrimSpace(subject)
	if subject == "" {
		return "", errors.New("accounts: subject required")
	}
	if s == nil || s.DB == nil {
		return "", errors.New("accounts: store unavailable")
	}
	var state string
	err := s.DB.QueryRowContext(ctx,
		`SELECT state FROM account_deletions WHERE clerk_subject = $1`, subject).Scan(&state)
	if errors.Is(err, sql.ErrNoRows) {
		return StatusActive, nil
	}
	if err != nil {
		return "", err
	}
	return Status(state), nil
}

// Gate answers the two questions every authenticated request asks, in one
// query: the subject's tombstone state and the Supabase owner it is bound to.
// bound is false for a Clerk subject with no identity mapping, which owns its
// records by subject. Any database problem is returned so callers fail closed.
func (s *Store) Gate(ctx context.Context, subject string) (state Status, owner string, bound bool, err error) {
	subject = strings.TrimSpace(subject)
	if subject == "" {
		return "", "", false, errors.New("accounts: subject required")
	}
	if s == nil || s.DB == nil {
		return "", "", false, errors.New("accounts: store unavailable")
	}
	var deletion, identity sql.NullString
	err = s.DB.QueryRowContext(ctx, `
		SELECT d.state, i.supabase_user_id::text
		FROM (VALUES ($1::text)) AS s(subject)
		LEFT JOIN account_deletions d ON d.clerk_subject = s.subject
		LEFT JOIN public.user_identities i ON i.clerk_subject = s.subject`, subject).Scan(&deletion, &identity)
	if err != nil {
		return "", "", false, err
	}
	state = StatusActive
	if deletion.Valid {
		state = Status(deletion.String)
	}
	return state, identity.String, identity.Valid, nil
}

// Export reads one consistent REPEATABLE READ snapshot and returns every
// owner-scoped row. It deliberately does not reuse paginated list endpoints.
func (s *Store) Export(ctx context.Context, subject string) (Export, error) {
	subject = strings.TrimSpace(subject)
	if subject == "" {
		return Export{}, errors.New("accounts: subject required")
	}
	if s == nil || s.DB == nil {
		return Export{}, errors.New("accounts: store unavailable")
	}

	email := ""
	if s.VerifiedEmail != nil {
		verified, err := s.VerifiedEmail(ctx, subject)
		if err != nil {
			return Export{}, fmt.Errorf("accounts: verified email: %w", err)
		}
		email = verified
	}

	tx, err := s.DB.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return Export{}, err
	}
	defer tx.Rollback()

	if state, err := statusTx(ctx, tx, subject); err != nil {
		return Export{}, err
	} else if state != StatusActive {
		return Export{}, ErrAccountDeleted
	}
	supabaseID, err := bindingTx(ctx, tx, subject)
	if err != nil {
		return Export{}, err
	}
	owners := ownersFor(subject, supabaseID)

	var exportedAt time.Time
	if err := tx.QueryRowContext(ctx, `SELECT now()`).Scan(&exportedAt); err != nil {
		return Export{}, err
	}
	export := Export{
		ForwardingAliases:      []ForwardingAliasExport{},
		JobSnapshots:           []JobSnapshotExport{},
		SchemaVersion:          ExportSchemaVersion,
		ExportedAt:             exportedAt.UTC().Format(time.RFC3339),
		Identity:               ExportIdentity{ClerkSubject: subject, PrimaryEmail: email},
		Applications:           []ExportApplication{},
		Tasks:                  []tasks.Task{},
		EmailIdentities:        []EmailIdentityExport{},
		EmailIdentitySends:     []EmailIdentitySendExport{},
		NotificationSettings:   []NotificationSetting{},
		CSVImportOperations:    []CSVImportOperationExport{},
		IntakeEvidence:         []IntakeEvidenceExport{},
		IntakeProposals:        []intake.Proposal{},
		MasterResume:           []resume.Master{},
		ResumeEvidence:         []resume.EvidenceItem{},
		ApplicationContacts:    []contacts.Contact{},
		AIConsents:             []resume.ProviderConsent{},
		AIBudgets:              []resume.AIBudget{},
		DiscoveryPreferences:   []discovery.PreferencesExport{},
		DiscoverySavedListings: []discovery.SavedListingExport{},
	}

	apps, err := exportApplications(ctx, tx, owners)
	if err != nil {
		return Export{}, err
	}
	events, err := exportEvents(ctx, tx, owners)
	if err != nil {
		return Export{}, err
	}
	byApp := make(map[string][]applications.Event)
	applicationContexts := make(map[string]ApplicationContextExport, len(apps))
	for _, event := range events {
		byApp[event.ApplicationID] = append(byApp[event.ApplicationID], event)
	}
	for _, app := range apps {
		applicationContexts[app.ID] = ApplicationContextExport{Company: app.Company, Role: app.Role}
		appEvents := byApp[app.ID]
		if appEvents == nil {
			appEvents = []applications.Event{}
		}
		export.Applications = append(export.Applications, ExportApplication{Application: app, Events: appEvents})
	}

	export.Tasks, err = exportTasks(ctx, tx, owners)
	if err != nil {
		return Export{}, err
	}
	identities, err := emailidentities.Export(ctx, tx, owners)
	if err != nil {
		return Export{}, err
	}
	for _, identity := range identities {
		export.EmailIdentities = append(export.EmailIdentities, EmailIdentityExport{
			EmailAddress: identity.EmailAddress,
			Label:        identity.Label,
			Verified:     identity.Verified,
			CreatedAt:    identity.CreatedAt,
			VerifiedAt:   identity.VerifiedAt,
		})
	}
	export.EmailIdentitySends, err = exportEmailIdentitySends(ctx, tx, owners)
	if err != nil {
		return Export{}, err
	}
	export.NotificationSettings, err = exportSettings(ctx, tx, owners)
	if err != nil {
		return Export{}, err
	}
	export.CSVImportOperations, err = exportCSVImportOperations(ctx, tx, owners)
	if err != nil {
		return Export{}, err
	}
	export.IntakeEvidence, err = exportIntakeEvidence(ctx, tx, owners)
	if err != nil {
		return Export{}, err
	}
	export.IntakeProposals, err = intake.ExportProposals(ctx, tx, owners)
	if err != nil {
		return Export{}, err
	}
	export.ForwardingAliases, err = exportForwardingAliases(ctx, tx, owners)
	if err != nil {
		return Export{}, err
	}
	snapshots, err := resume.ExportJobSnapshots(ctx, tx, owners)
	if err != nil {
		return Export{}, err
	}
	snapshotIndexes := make(map[string]int, len(snapshots))
	for _, snapshot := range snapshots {
		snapshotIndexes[snapshot.ID] = len(export.JobSnapshots)
		export.JobSnapshots = append(export.JobSnapshots, JobSnapshotExport{
			Application:       applicationContexts[snapshot.ApplicationID],
			SourceKind:        snapshot.SourceKind,
			SourceURL:         snapshot.SourceURL,
			Text:              snapshot.Text,
			FetchedAt:         snapshot.FetchedAt,
			CharCount:         snapshot.CharCount,
			AICalls:           []AICallExport{},
			TailoringRequests: []TailoringRequestExport{},
		})
	}
	export.MasterResume, err = resume.ExportMasters(ctx, tx, owners)
	if err != nil {
		return Export{}, err
	}
	export.ResumeEvidence, err = resume.ExportEvidence(ctx, tx, owners)
	if err != nil {
		return Export{}, err
	}
	export.ApplicationContacts, err = contacts.Export(ctx, tx, owners)
	if err != nil {
		return Export{}, err
	}
	export.AIConsents, err = resume.ExportProviderConsents(ctx, tx, owners)
	if err != nil {
		return Export{}, err
	}
	export.AIBudgets, err = resume.ExportAIBudgets(ctx, tx, owners)
	if err != nil {
		return Export{}, err
	}
	export.DiscoveryPreferences, err = discovery.ExportPreferences(ctx, tx, owners)
	if err != nil {
		return Export{}, err
	}
	export.DiscoverySavedListings, err = discovery.ExportSavedListings(ctx, tx, owners)
	if err != nil {
		return Export{}, err
	}
	callRows, err := resume.ExportAICalls(ctx, tx, owners)
	if err != nil {
		return Export{}, err
	}
	for _, call := range callRows {
		snapshotIndex, ok := snapshotIndexes[call.SnapshotID]
		if !ok {
			return Export{}, fmt.Errorf("accounts: AI call has no exported snapshot")
		}
		export.JobSnapshots[snapshotIndex].AICalls = append(export.JobSnapshots[snapshotIndex].AICalls, AICallExport{
			Application:        applicationContexts[call.ApplicationID],
			ProviderID:         call.ProviderID,
			Model:              call.Model,
			Operation:          call.Operation,
			EstimatedTokensIn:  call.EstimatedTokensIn,
			EstimatedTokensOut: call.EstimatedTokensOut,
			EstimatedUnits:     call.EstimatedUnits,
			ActualTokensIn:     call.ActualTokensIn,
			ActualTokensOut:    call.ActualTokensOut,
			ActualUnits:        call.ActualUnits,
			Outcome:            call.Outcome,
			CreatedAt:          call.CreatedAt,
			ExpiresAt:          call.ExpiresAt,
			UsedAt:             call.UsedAt,
		})
	}
	requestRows, err := resume.ExportTailoringRequests(ctx, tx, owners)
	if err != nil {
		return Export{}, err
	}
	suggestionRows, err := resume.ExportSuggestions(ctx, tx, owners)
	if err != nil {
		return Export{}, err
	}
	versionRows, err := resume.ExportTailoredVersions(ctx, tx, owners)
	if err != nil {
		return Export{}, err
	}
	type requestLocation struct {
		snapshotIndex int
		requestIndex  int
	}
	requestIndexes := make(map[string]requestLocation, len(requestRows))
	for _, request := range requestRows {
		snapshotIndex, ok := snapshotIndexes[request.SnapshotID]
		if !ok {
			return Export{}, fmt.Errorf("accounts: tailoring request has no exported snapshot")
		}
		requestIndex := len(export.JobSnapshots[snapshotIndex].TailoringRequests)
		requestIndexes[request.ID] = requestLocation{snapshotIndex: snapshotIndex, requestIndex: requestIndex}
		export.JobSnapshots[snapshotIndex].TailoringRequests = append(export.JobSnapshots[snapshotIndex].TailoringRequests, TailoringRequestExport{
			Application:     applicationContexts[request.ApplicationID],
			MasterUpdatedAt: request.MasterUpdatedAt,
			ProviderID:      request.ProviderID,
			Model:           request.Model,
			GeneratedAt:     request.GeneratedAt,
			Suggestions:     []TailoringSuggestionExport{},
		})
	}
	for _, suggestion := range suggestionRows {
		location, ok := requestIndexes[suggestion.RequestID]
		if !ok {
			return Export{}, fmt.Errorf("accounts: suggestion has no exported request")
		}
		item := TailoringSuggestionExport{
			Suggestion: suggestion.Suggestion,
			CreatedAt:  suggestion.CreatedAt,
		}
		if suggestion.Decision != nil {
			item.Decision = &SuggestionDecisionExport{
				Decision:       suggestion.Decision.Decision,
				EditedProposed: suggestion.Decision.EditedProposed,
				CreatedAt:      suggestion.Decision.CreatedAt,
			}
		}
		request := &export.JobSnapshots[location.snapshotIndex].TailoringRequests[location.requestIndex]
		request.Suggestions = append(request.Suggestions, item)
	}
	for _, version := range versionRows {
		location, ok := requestIndexes[version.RequestID]
		if !ok {
			return Export{}, fmt.Errorf("accounts: tailored version has no exported request")
		}
		export.JobSnapshots[location.snapshotIndex].TailoringRequests[location.requestIndex].TailoredVersion = &TailoredVersionExport{
			MasterUpdatedAt: version.MasterUpdatedAt,
			ProviderID:      version.ProviderID,
			Model:           version.Model,
			Sections:        version.Sections,
			CreatedAt:       version.CreatedAt,
		}
	}

	if err := tx.Commit(); err != nil {
		return Export{}, err
	}
	return export, nil
}

func statusTx(ctx context.Context, tx *sql.Tx, subject string) (Status, error) {
	var state string
	err := tx.QueryRowContext(ctx,
		`SELECT state FROM account_deletions WHERE clerk_subject = $1`, subject).Scan(&state)
	if errors.Is(err, sql.ErrNoRows) {
		return StatusActive, nil
	}
	if err != nil {
		return "", err
	}
	return Status(state), nil
}

func bindingTx(ctx context.Context, tx *sql.Tx, subject string) (string, error) {
	var id sql.NullString
	err := tx.QueryRowContext(ctx,
		`SELECT supabase_user_id FROM user_identities WHERE clerk_subject = $1`, subject).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	if !id.Valid {
		return "", nil
	}
	return id.String, nil
}

func ownersFor(subject, supabaseID string) []string {
	owners := []string{subject}
	if supabaseID != "" && supabaseID != subject {
		owners = append(owners, supabaseID)
	}
	return owners
}

// exportApplications scans the same owner-scoped projection the API uses,
// joining verified email identities in one query rather than per row.
func exportApplications(ctx context.Context, tx *sql.Tx, owners []string) ([]applications.Application, error) {
	rows, err := tx.QueryContext(ctx, `SELECT a.id, a.company, a.role, a.status,
		COALESCE(a.source, ''), COALESCE(a.address, ''), COALESCE(a.url, ''),
		COALESCE(a.channel, ''), COALESCE(a.job_id, ''), COALESCE(a.applied_on::text, ''),
		COALESCE(a.application_email, ''), COALESCE(a.notes, ''),
		(i.id IS NOT NULL)
		FROM applications a
		LEFT JOIN public.application_email_identities i
			ON i.user_id = a.user_id
			AND i.verified_at IS NOT NULL
			AND lower(btrim(i.email_address)) = lower(btrim(COALESCE(a.application_email, '')))
		WHERE a.user_id = ANY($1::text[])
		ORDER BY a.created_at DESC, a.id DESC`, owners)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := []applications.Application{}
	for rows.Next() {
		var a applications.Application
		if err := rows.Scan(&a.ID, &a.Company, &a.Role, &a.Status, &a.Source, &a.Address,
			&a.URL, &a.Channel, &a.JobID, &a.AppliedOn, &a.ApplicationEmail, &a.Notes,
			&a.ApplicationEmailVerified); err != nil {
			return nil, err
		}
		result = append(result, a)
	}
	return result, rows.Err()
}

func exportEvents(ctx context.Context, tx *sql.Tx, owners []string) ([]applications.Event, error) {
	rows, err := tx.QueryContext(ctx, `SELECT e.id, e.application_id, e.event_type,
		COALESCE(e.from_status, ''), COALESCE(e.to_status, ''), COALESCE(e.note, ''),
		COALESCE(e.supersedes_event_id::text, ''),
		EXISTS (SELECT 1 FROM application_events s
			WHERE s.user_id = e.user_id AND s.supersedes_event_id = e.id), e.occurred_at
		FROM application_events e WHERE e.user_id = ANY($1::text[])
		ORDER BY e.application_id, e.occurred_at DESC, e.id DESC`, owners)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := []applications.Event{}
	for rows.Next() {
		var e applications.Event
		var occurredAt time.Time
		if err := rows.Scan(&e.ID, &e.ApplicationID, &e.EventType, &e.FromStatus,
			&e.ToStatus, &e.Note, &e.SupersedesEventID, &e.Superseded, &occurredAt); err != nil {
			return nil, err
		}
		e.OccurredAt = occurredAt.UTC().Format(time.RFC3339)
		result = append(result, e)
	}
	return result, rows.Err()
}

func exportTasks(ctx context.Context, tx *sql.Tx, owners []string) ([]tasks.Task, error) {
	rows, err := tx.QueryContext(ctx, `SELECT id, application_id, title, status, COALESCE(category, ''), due_precision,
		COALESCE(to_char(due_date, 'YYYY-MM-DD'), ''), due_at, COALESCE(time_zone, ''),
		COALESCE(reminder_zone, ''), created_at
		FROM tasks WHERE user_id = ANY($1::text[])
		ORDER BY created_at DESC, id DESC`, owners)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := []tasks.Task{}
	for rows.Next() {
		var t tasks.Task
		var date sql.NullString
		var at, created sql.NullTime
		var zone, reminderZone sql.NullString
		if err := rows.Scan(&t.ID, &t.ApplicationID, &t.Title, &t.Status, &t.Category, &t.DuePrecision,
			&date, &at, &zone, &reminderZone, &created); err != nil {
			return nil, err
		}
		t.DueDate, t.TimeZone, t.ReminderZone = date.String, zone.String, reminderZone.String
		if created.Valid {
			t.CreatedAt = created.Time.UTC().Format(time.RFC3339)
		}
		if t.DuePrecision == "instant" && at.Valid {
			t.DueAt = at.Time.UTC().Format(time.RFC3339Nano)
			// DueLocal preserves the original wall-clock presentation from the
			// stored instant and zone; recomputing it keeps the export faithful.
			t.DueLocal = renderLocal(at.Time, zone.String)
		}
		result = append(result, t)
	}
	return result, rows.Err()
}

func renderLocal(instant time.Time, zone string) string {
	if zone == "" {
		return ""
	}
	loc, err := time.LoadLocation(zone)
	if err != nil {
		return ""
	}
	return instant.In(loc).Format("2006-01-02T15:04")
}

func exportSettings(ctx context.Context, tx *sql.Tx, owners []string) ([]NotificationSetting, error) {
	rows, err := tx.QueryContext(ctx,
		`SELECT reminders_enabled FROM user_notification_settings WHERE user_id = ANY($1::text[]) ORDER BY user_id`, owners)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := []NotificationSetting{}
	for rows.Next() {
		var s NotificationSetting
		if err := rows.Scan(&s.RemindersEnabled); err != nil {
			return nil, err
		}
		result = append(result, s)
	}
	return result, rows.Err()
}

// exportCSVImportOperations accounts for the retained idempotency records in
// the archive. They hold no raw CSV: only a one-way digest and the application
// IDs already present in the applications array.
func exportCSVImportOperations(ctx context.Context, tx *sql.Tx, owners []string) ([]CSVImportOperationExport, error) {
	rows, err := tx.QueryContext(ctx, `
		SELECT id::text, request_digest, result_ids::text[], created_at
		FROM csv_import_operations WHERE user_id = ANY($1::text[])
		ORDER BY created_at, id`, owners)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := []CSVImportOperationExport{}
	for rows.Next() {
		var op CSVImportOperationExport
		var createdAt time.Time
		if err := rows.Scan(&op.OperationID, &op.RequestDigest, pq.Array(&op.ResultIDs), &createdAt); err != nil {
			return nil, err
		}
		op.CreatedAt = createdAt.UTC().Format(time.RFC3339)
		result = append(result, op)
	}
	return result, rows.Err()
}

// exportIntakeEvidence includes every manual capture still inside its
// retention window. Expired rows are filtered here as well as in the list
// store so an archive never surfaces a stale excerpt when the worker is late.
// Only bounded metadata and the excerpt leave the database; the submitted
// body was never stored, the owner key is not serialized, and the stored
// message_id and content_hash are not selected for the archive.
func exportIntakeEvidence(ctx context.Context, tx *sql.Tx, owners []string) ([]IntakeEvidenceExport, error) {
	rows, err := tx.QueryContext(ctx, `
		SELECT id::text, source_type, subject, from_address, date_header,
		       excerpt, metadata::text, retention_until, created_at, review_status
		FROM intake_evidence
		WHERE user_id = ANY($1::text[]) AND retention_until > now()
		ORDER BY created_at, id`, owners)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := []IntakeEvidenceExport{}
	for rows.Next() {
		var item IntakeEvidenceExport
		var metadata string
		var retention, created time.Time
		if err := rows.Scan(&item.ID, &item.SourceType, &item.Subject, &item.FromAddress,
			&item.DateHeader, &item.Excerpt,
			&metadata, &retention, &created, &item.ReviewStatus); err != nil {
			return nil, err
		}
		if err := json.Unmarshal([]byte(metadata), &item.Metadata); err != nil {
			return nil, err
		}
		item.RetentionUntil = retention.UTC().Format(time.RFC3339)
		item.CreatedAt = created.UTC().Format(time.RFC3339)
		result = append(result, item)
	}
	return result, rows.Err()
}

func exportForwardingAliases(ctx context.Context, tx *sql.Tx, owners []string) ([]ForwardingAliasExport, error) {
	rows, err := tx.QueryContext(ctx, `SELECT status, created_at, retired_at FROM public.intake_aliases WHERE user_id = ANY($1::text[]) ORDER BY created_at, id`, owners)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := []ForwardingAliasExport{}
	for rows.Next() {
		var a ForwardingAliasExport
		if err := rows.Scan(&a.Status, &a.CreatedAt, &a.RetiredAt); err != nil {
			return nil, err
		}
		result = append(result, a)
	}
	return result, rows.Err()
}

func exportEmailIdentitySends(ctx context.Context, tx *sql.Tx, owners []string) ([]EmailIdentitySendExport, error) {
	rows, err := tx.QueryContext(ctx, `SELECT sent_at FROM public.application_email_identity_sends WHERE user_id = ANY($1::text[]) ORDER BY sent_at, id`, owners)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := []EmailIdentitySendExport{}
	for rows.Next() {
		var item EmailIdentitySendExport
		if err := rows.Scan(&item.SentAt); err != nil {
			return nil, err
		}
		result = append(result, item)
	}
	return result, rows.Err()
}
