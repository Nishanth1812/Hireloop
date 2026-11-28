package intake

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"strconv"
	"strings"
	"time"

	"hireloop/api/internal/applications"
	"hireloop/api/internal/tasks"
)

// This file owns the review half of Phase 2. A proposal is a stored position,
// never a committed application change. Only an explicit approval writes an
// event, a task and its reminder jobs, and it does so in one transaction with
// the proposal and evidence state transitions.

var (
	ErrEvidenceNotFound   = errors.New("intake: evidence not found")
	ErrEvidenceReviewed   = errors.New("intake: evidence already reviewed")
	ErrProposalNotFound   = errors.New("intake: proposal not found")
	ErrProposalDecided    = errors.New("intake: proposal already decided")
	ErrInvalidReview      = errors.New("intake: invalid review")
	ErrNeedsApplication   = errors.New("intake: choose an application or provide company and role")
	ErrApplicationMissing = errors.New("intake: application not found")
	ErrReviewUnavailable  = errors.New("intake: review store unavailable")
)

const (
	ProposalProposed  = "proposed"
	ProposalApproved  = "approved"
	ProposalDismissed = "dismissed"
	ProposalAll       = "all"

	ProposalDefaultPageSize = 25
	ProposalMaxPageSize     = 50
	proposalMaxCursorLength = 1024

	QueryProposalStatus   = "status"
	QueryProposalCursor   = "cursor"
	QueryProposalPageSize = "page_size"

	candidatePageSize = 500
	maxCandidates     = 5000
)

func validProposalStatus(value string) bool {
	switch value {
	case ProposalProposed, ProposalApproved, ProposalDismissed, ProposalAll:
		return true
	default:
		return false
	}
}

func validEventType(value string) bool {
	switch value {
	case EventInterview, EventOffer, EventRejection, EventReschedule, EventCancellation, EventUpdate:
		return true
	default:
		return false
	}
}

// Proposal is the full review record. EvidenceExcerpt is the bounded,
// sanitized text captured earlier; no raw message is ever read or returned.
type Proposal struct {
	ID              string   `json:"id"`
	EvidenceID      string   `json:"evidence_id"`
	EvidenceSubject string   `json:"evidence_subject"`
	EvidenceExcerpt string   `json:"evidence_excerpt"`
	Status          string   `json:"status"`
	Kind            string   `json:"kind"`
	Confidence      string   `json:"confidence"`
	Reason          string   `json:"reason"`
	EventType       string   `json:"event_type"`
	Title           string   `json:"title"`
	ApplicationID   string   `json:"application_id"`
	Matches         []Match  `json:"matches"`
	NewCompany      string   `json:"new_company"`
	NewRole         string   `json:"new_role"`
	Deadline        Deadline `json:"deadline"`
	EventID         string   `json:"event_id,omitempty"`
	TaskID          string   `json:"task_id,omitempty"`
	CreatedAt       string   `json:"created_at"`
	DecidedAt       string   `json:"decided_at,omitempty"`
}

// ReviewInput is an edit of a proposed review. Pointer fields make "missing"
// distinct from "clear"; only fields the reviewer actually changed are sent.
// Unknown JSON keys are rejected by the HTTP decoder, so no owner id can be
// smuggled into a review.
type ReviewInput struct {
	ApplicationID *string `json:"application_id"`
	EventType     *string `json:"event_type"`
	Title         *string `json:"title"`
	DuePrecision  *string `json:"due_precision"`
	DueDate       *string `json:"due_date"`
	DueLocal      *string `json:"due_local"`
	TimeZone      *string `json:"time_zone"`
	ReminderZone  *string `json:"reminder_zone"`
	NewCompany    *string `json:"new_company"`
	NewRole       *string `json:"new_role"`
}

// ConfirmInput makes approval and dismissal deliberately explicit. A bare POST
// without this body is rejected rather than treated as a confirmation.
type ConfirmInput struct {
	Confirm bool `json:"confirm"`
}

// ReviewStore is the review surface used by the HTTP layer.
type ReviewStore interface {
	Propose(context.Context, string, string) (Proposal, error)
	ListProposals(context.Context, string, ProposalFilter) (ProposalPage, error)
	EditProposal(context.Context, string, string, ReviewInput) (Proposal, error)
	ApproveProposal(context.Context, string, string) (Proposal, error)
	DismissProposal(context.Context, string, string) (Proposal, error)
}

// ProposalFilter is a validated, bounded review-inbox query. Status defaults
// to un-decided proposals so an old approval cannot be acted on twice by
// accident.
type ProposalFilter struct {
	Status   string
	PageSize int
	After    *ProposalCursor
}

type ProposalCursor struct {
	CreatedAt time.Time
	ID        string
}

type ProposalPage struct {
	Items      []Proposal
	PageSize   int
	NextCursor string
}

type proposalCursorToken struct {
	Version int    `json:"v"`
	At      string `json:"t"`
	ID      string `json:"i"`
	Status  string `json:"s"`
}

const proposalCursorVersion = 1

func ParseProposalQuery(values url.Values) (ProposalFilter, error) {
	for key := range values {
		switch key {
		case QueryProposalStatus, QueryProposalCursor, QueryProposalPageSize:
		default:
			return ProposalFilter{}, fmt.Errorf("unsupported proposal query parameter %q", key)
		}
	}
	filter := ProposalFilter{Status: values.Get(QueryProposalStatus)}
	if filter.Status == "" {
		filter.Status = ProposalProposed
	}
	if !validProposalStatus(filter.Status) {
		return ProposalFilter{}, fmt.Errorf("invalid %s", QueryProposalStatus)
	}
	if raw := values.Get(QueryProposalPageSize); raw != "" {
		size, err := strconv.Atoi(raw)
		if err != nil || size < 1 || size > ProposalMaxPageSize {
			return ProposalFilter{}, fmt.Errorf("%s must be between 1 and %d", QueryProposalPageSize, ProposalMaxPageSize)
		}
		filter.PageSize = size
	}
	if filter.PageSize == 0 {
		filter.PageSize = ProposalDefaultPageSize
	}
	if values.Has(QueryProposalCursor) {
		cursor, err := filter.decodeCursor(values.Get(QueryProposalCursor))
		if err != nil {
			return ProposalFilter{}, err
		}
		filter.After = &cursor
	}
	return filter, nil
}

func (f ProposalFilter) filterHash() string {
	sum := sha256.Sum256([]byte("status=" + f.Status))
	return base64.RawURLEncoding.EncodeToString(sum[:])
}

func (f ProposalFilter) encodeCursor(createdAt time.Time, id string) string {
	payload, err := json.Marshal(proposalCursorToken{
		Version: proposalCursorVersion,
		At:      createdAt.UTC().Format(time.RFC3339Nano),
		ID:      id,
		Status:  f.Status,
	})
	if err != nil {
		return ""
	}
	return base64.RawURLEncoding.EncodeToString(payload)
}

func (f ProposalFilter) decodeCursor(raw string) (ProposalCursor, error) {
	if raw == "" || len(raw) > proposalMaxCursorLength {
		return ProposalCursor{}, fmt.Errorf("invalid %s", QueryProposalCursor)
	}
	payload, err := base64.RawURLEncoding.DecodeString(raw)
	if err != nil {
		return ProposalCursor{}, fmt.Errorf("invalid %s", QueryProposalCursor)
	}
	var token proposalCursorToken
	decoder := json.NewDecoder(bytes.NewReader(payload))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&token); err != nil || decoder.Decode(&struct{}{}) != io.EOF {
		return ProposalCursor{}, fmt.Errorf("invalid %s", QueryProposalCursor)
	}
	if token.Version != proposalCursorVersion || token.Status != f.Status || !applications.ValidID(token.ID) {
		return ProposalCursor{}, fmt.Errorf("%s does not match these proposals", QueryProposalCursor)
	}
	at, err := time.Parse(time.RFC3339Nano, token.At)
	if err != nil {
		return ProposalCursor{}, fmt.Errorf("invalid %s", QueryProposalCursor)
	}
	return ProposalCursor{CreatedAt: at, ID: token.ID}, nil
}

const proposalColumns = `p.id::text, p.evidence_id::text, e.excerpt, e.subject, p.status, p.kind,
	p.confidence, p.reason, p.event_type, p.title, COALESCE(p.application_id::text, ''),
	COALESCE(p.new_company, ''), COALESCE(p.new_role, ''), p.due_precision,
	COALESCE(to_char(p.due_date, 'YYYY-MM-DD'), ''), COALESCE(p.due_local, ''),
	COALESCE(p.time_zone, ''), COALESCE(p.reminder_zone, ''),
	COALESCE(p.event_id::text, ''), COALESCE(p.task_id::text, ''), p.created_at, p.decided_at`

const proposalFrom = ` FROM public.intake_proposals p
	JOIN public.intake_evidence e ON e.id = p.evidence_id AND e.user_id = p.user_id`

type scanner interface {
	Scan(dest ...any) error
}

type proposalPageRow struct {
	Proposal  Proposal
	CreatedAt time.Time
}

func scanProposal(row scanner) (Proposal, time.Time, error) {
	var p Proposal
	var created time.Time
	var decided sql.NullTime
	err := row.Scan(&p.ID, &p.EvidenceID, &p.EvidenceExcerpt, &p.EvidenceSubject,
		&p.Status, &p.Kind, &p.Confidence, &p.Reason, &p.EventType, &p.Title,
		&p.ApplicationID, &p.NewCompany, &p.NewRole, &p.Deadline.Precision,
		&p.Deadline.Date, &p.Deadline.Local, &p.Deadline.TimeZone, &p.Deadline.ReminderZone,
		&p.EventID, &p.TaskID, &created, &decided)
	if err != nil {
		return Proposal{}, time.Time{}, err
	}
	p.CreatedAt = created.UTC().Format(time.RFC3339)
	if decided.Valid {
		p.DecidedAt = decided.Time.UTC().Format(time.RFC3339)
	}
	p.Matches = []Match{}
	return p, created, nil
}

type queryer interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}

// loadMatches attaches the stored signals to each proposal in one owner-agnostic
// query. The proposal ids were already read from owner-scoped rows, and the
// matches table has no user id of its own.
func loadMatches(ctx context.Context, q queryer, proposals []Proposal) error {
	if len(proposals) == 0 {
		return nil
	}
	ids := make([]string, 0, len(proposals))
	byID := make(map[string]*Proposal, len(proposals))
	for i := range proposals {
		ids = append(ids, proposals[i].ID)
		byID[proposals[i].ID] = &proposals[i]
	}
	rows, err := q.QueryContext(ctx, `SELECT proposal_id::text, application_id::text, signals::text, rank
		FROM public.intake_proposal_matches WHERE proposal_id = ANY($1::uuid[])
		ORDER BY rank, application_id`, ids)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var proposalID, applicationID, rawSignals string
		var rank int
		if err := rows.Scan(&proposalID, &applicationID, &rawSignals, &rank); err != nil {
			return err
		}
		proposal := byID[proposalID]
		if proposal == nil {
			continue
		}
		var signals []Signal
		if err := json.Unmarshal([]byte(rawSignals), &signals); err != nil {
			return err
		}
		if signals == nil {
			signals = []Signal{}
		}
		proposal.Matches = append(proposal.Matches, Match{ApplicationID: applicationID, Signals: signals})
	}
	return rows.Err()
}

func lockOwnerInTx(ctx context.Context, tx *sql.Tx, owner string) error {
	var one int
	return tx.QueryRowContext(ctx,
		`SELECT 1 FROM (SELECT pg_advisory_xact_lock(hashtext($1)::bigint)) AS l`, owner).Scan(&one)
}

// Propose derives and stores one review proposal for an unexpired, not-yet-
// reviewed evidence row. Repeating the call returns the stored proposal: no
// record is overwritten and no second proposal can be created for one capture.
func (s *PostgresStore) Propose(ctx context.Context, owner, evidenceID string) (Proposal, error) {
	if s == nil || s.DB == nil {
		return Proposal{}, ErrReviewUnavailable
	}
	owner = strings.TrimSpace(owner)
	evidenceID = strings.TrimSpace(evidenceID)
	if owner == "" || !applications.ValidID(evidenceID) {
		return Proposal{}, ErrInvalidReview
	}
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return Proposal{}, err
	}
	defer tx.Rollback()
	if err := lockOwnerInTx(ctx, tx, owner); err != nil {
		return Proposal{}, err
	}

	var evidence Evidence
	var reviewStatus string
	var createdAt time.Time
	err = tx.QueryRowContext(ctx, `SELECT id::text, subject, excerpt, from_address, date_header,
		created_at, review_status FROM public.intake_evidence
		WHERE user_id = $1 AND id = $2 AND retention_until > now() FOR UPDATE`,
		owner, evidenceID).Scan(&evidence.ID, &evidence.Subject, &evidence.Excerpt,
		&evidence.FromAddress, &evidence.DateHeader, &createdAt, &reviewStatus)
	if errors.Is(err, sql.ErrNoRows) {
		return Proposal{}, ErrEvidenceNotFound
	}
	if err != nil {
		return Proposal{}, err
	}
	evidence.CreatedAt = createdAt.UTC().Format(time.RFC3339)
	if reviewStatus != ReviewCaptured {
		return Proposal{}, ErrEvidenceReviewed
	}

	var existing Proposal
	existing, _, err = scanProposal(tx.QueryRowContext(ctx, `SELECT `+proposalColumns+proposalFrom+`
		WHERE p.user_id = $1 AND p.evidence_id = $2`, owner, evidenceID))
	if err == nil {
		if err := loadMatches(ctx, tx, []Proposal{existing}); err != nil {
			return Proposal{}, err
		}
		return existing, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return Proposal{}, err
	}

	candidates, err := loadCandidates(ctx, tx, owner)
	if err != nil {
		return Proposal{}, err
	}
	draft := BuildDraft(evidence, candidates)
	// A single exact-signal match is recorded as the proposed target. It is still
	// a position, not a committed change: approval always needs an explicit
	// confirmation, and the reviewer can reassign before approving. Ambiguous
	// proposals deliberately carry no target so a human must choose one.
	proposedApplicationID := ""
	if draft.Kind == KindMatch && draft.Confidence == ConfidenceHigh && len(draft.Matches) == 1 {
		proposedApplicationID = draft.Matches[0].ApplicationID
	}
	var proposalID string
	var created time.Time
	err = tx.QueryRowContext(ctx, `INSERT INTO public.intake_proposals
		(user_id, evidence_id, kind, confidence, event_type, title, reason, application_id,
		 due_precision, due_date, due_local, time_zone, reminder_zone)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13)
		RETURNING id::text, created_at`,
		owner, evidenceID, draft.Kind, draft.Confidence, draft.EventType, draft.Title, draft.Reason,
		nullableText(proposedApplicationID),
		draft.Deadline.Precision, nullableDate(draft.Deadline.Date),
		nullableText(draft.Deadline.Local), nullableText(draft.Deadline.TimeZone),
		nullableText(draft.Deadline.ReminderZone)).Scan(&proposalID, &created)
	if err != nil {
		return Proposal{}, err
	}
	for rank, match := range draft.Matches {
		signals, err := json.Marshal(match.Signals)
		if err != nil {
			return Proposal{}, err
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO public.intake_proposal_matches
			(proposal_id, application_id, signals, rank) VALUES ($1, $2, $3::jsonb, $4)`,
			proposalID, match.ApplicationID, string(signals), rank+1); err != nil {
			return Proposal{}, err
		}
	}
	if err := tx.Commit(); err != nil {
		return Proposal{}, err
	}
	return Proposal{
		ID: proposalID, EvidenceID: evidenceID, EvidenceSubject: evidence.Subject,
		EvidenceExcerpt: evidence.Excerpt, Status: ProposalProposed, Kind: draft.Kind,
		Confidence: draft.Confidence, Reason: draft.Reason, EventType: draft.EventType,
		Title: draft.Title, ApplicationID: proposedApplicationID,
		Matches: draft.Matches, Deadline: draft.Deadline,
		CreatedAt: created.UTC().Format(time.RFC3339),
	}, nil
}

func nullableDate(value string) any {
	if value == "" {
		return nil
	}
	return value
}

func nullableText(value string) any {
	if value == "" {
		return nil
	}
	return value
}

// loadCandidates walks the owner's applications with a keyset, so a large
// tracker cannot hide a later ambiguity from the matcher. The walk is bounded:
// if it exceeds maxCandidates the proposal fails closed instead of quietly
// comparing only a prefix of the owner's records.
func loadCandidates(ctx context.Context, q queryer, owner string) ([]Candidate, error) {
	result := make([]Candidate, 0, candidatePageSize)
	lastCreated := time.Date(9999, 12, 31, 0, 0, 0, 0, time.UTC)
	lastID := "ffffffff-ffff-ffff-ffff-ffffffffffff"
	for {
		rows, err := q.QueryContext(ctx, `SELECT id::text, company, role, COALESCE(url, ''),
			COALESCE(job_id, ''), COALESCE(application_email, ''), COALESCE(applied_on::text, ''), created_at
			FROM public.applications WHERE user_id = $1 AND (created_at, id) < ($2::timestamptz, $3::uuid)
			ORDER BY created_at DESC, id DESC LIMIT $4`, owner, lastCreated, lastID, candidatePageSize)
		if err != nil {
			return nil, err
		}
		count := 0
		for rows.Next() {
			var candidate Candidate
			if err := rows.Scan(&candidate.ID, &candidate.Company, &candidate.Role, &candidate.URL,
				&candidate.JobID, &candidate.ApplicationEmail, &candidate.AppliedOn, &lastCreated); err != nil {
				rows.Close()
				return nil, err
			}
			lastID = candidate.ID
			result = append(result, candidate)
			count++
			if len(result) > maxCandidates {
				rows.Close()
				return nil, fmt.Errorf("intake: too many applications to review safely")
			}
		}
		err = rows.Err()
		rows.Close()
		if err != nil {
			return nil, err
		}
		if count < candidatePageSize {
			return result, nil
		}
	}
}

// ListProposals returns one owner-scoped, keyset-paginated page of the review
// inbox. Count is deliberately not reported: the inbox is a work queue, and a
// partial page must never be presented as the whole queue.
func (s *PostgresStore) ListProposals(ctx context.Context, owner string, filter ProposalFilter) (ProposalPage, error) {
	if s == nil || s.DB == nil {
		return ProposalPage{}, ErrReviewUnavailable
	}
	owner = strings.TrimSpace(owner)
	if owner == "" {
		return ProposalPage{}, ErrInvalidReview
	}
	if filter.PageSize < 1 || filter.PageSize > ProposalMaxPageSize {
		filter.PageSize = ProposalDefaultPageSize
	}
	if !validProposalStatus(filter.Status) {
		filter.Status = ProposalProposed
	}
	tx, err := s.DB.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return ProposalPage{}, err
	}
	defer tx.Rollback()

	where := ` WHERE p.user_id = $1`
	args := []any{owner}
	if filter.Status != ProposalAll {
		args = append(args, filter.Status)
		where += fmt.Sprintf(` AND p.status = $%d`, len(args))
	}
	pageSQL := `SELECT ` + proposalColumns + proposalFrom + where
	if filter.After != nil {
		args = append(args, filter.After.CreatedAt, filter.After.ID)
		pageSQL += fmt.Sprintf(` AND (p.created_at, p.id) < ($%d::timestamptz, $%d::uuid)`, len(args)-1, len(args))
	}
	args = append(args, filter.PageSize+1)
	pageSQL += ` ORDER BY p.created_at DESC, p.id DESC LIMIT $` + strconv.Itoa(len(args))
	rows, err := tx.QueryContext(ctx, pageSQL, args...)
	if err != nil {
		return ProposalPage{}, err
	}
	page := make([]proposalPageRow, 0, filter.PageSize+1)
	for rows.Next() {
		var row proposalPageRow
		row.Proposal, row.CreatedAt, err = scanProposal(rows)
		if err != nil {
			rows.Close()
			return ProposalPage{}, err
		}
		page = append(page, row)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return ProposalPage{}, err
	}
	result := ProposalPage{Items: []Proposal{}, PageSize: filter.PageSize}
	if len(page) > filter.PageSize {
		last := page[filter.PageSize-1]
		result.NextCursor = filter.encodeCursor(last.CreatedAt, last.Proposal.ID)
		page = page[:filter.PageSize]
	}
	for _, row := range page {
		result.Items = append(result.Items, row.Proposal)
	}
	if err := loadMatches(ctx, tx, result.Items); err != nil {
		return ProposalPage{}, err
	}
	if err := tx.Commit(); err != nil {
		return ProposalPage{}, err
	}
	return result, nil
}

// loadProposal locks one owned proposal and rejects any decision that was
// already recorded, so a second approval or dismiss cannot overwrite the first.
func loadProposal(ctx context.Context, tx *sql.Tx, owner, id string) (Proposal, error) {
	if !applications.ValidID(id) {
		return Proposal{}, ErrInvalidReview
	}
	proposal, _, err := scanProposal(tx.QueryRowContext(ctx,
		`SELECT `+proposalColumns+proposalFrom+` WHERE p.user_id = $1 AND p.id = $2 FOR UPDATE OF p`, owner, id))
	if errors.Is(err, sql.ErrNoRows) {
		return Proposal{}, ErrProposalNotFound
	}
	if err != nil {
		return Proposal{}, err
	}
	if proposal.Status != ProposalProposed {
		return Proposal{}, ErrProposalDecided
	}
	return proposal, nil
}

// applyReviewInput validates and merges an edit into a proposed record. The
// deadline is re-validated with the tasks module's resolver, so a reviewed
// deadline can never be one the task store would reject at approval time.
func applyReviewInput(proposal *Proposal, in ReviewInput) error {
	if in.Title != nil {
		title := strings.TrimSpace(*in.Title)
		if title == "" || len(title) > 200 || strings.ContainsRune(title, 0) {
			return ErrInvalidReview
		}
		proposal.Title = title
	}
	if in.EventType != nil {
		eventType := strings.TrimSpace(*in.EventType)
		if !validEventType(eventType) {
			return ErrInvalidReview
		}
		proposal.EventType = eventType
	}
	if in.ApplicationID != nil {
		applicationID := strings.TrimSpace(*in.ApplicationID)
		if applicationID != "" && !applications.ValidID(applicationID) {
			return ErrInvalidReview
		}
		proposal.ApplicationID = applicationID
	}
	if in.NewCompany != nil {
		company := strings.TrimSpace(*in.NewCompany)
		if len(company) > 200 || strings.ContainsRune(company, 0) {
			return ErrInvalidReview
		}
		proposal.NewCompany = company
	}
	if in.NewRole != nil {
		role := strings.TrimSpace(*in.NewRole)
		if len(role) > 200 || strings.ContainsRune(role, 0) {
			return ErrInvalidReview
		}
		proposal.NewRole = role
	}

	deadline := proposal.Deadline
	if in.DuePrecision != nil {
		deadline = Deadline{Precision: strings.TrimSpace(*in.DuePrecision)}
	}
	if in.DueDate != nil {
		deadline.Date = strings.TrimSpace(*in.DueDate)
	}
	if in.DueLocal != nil {
		deadline.Local = strings.TrimSpace(*in.DueLocal)
	}
	if in.TimeZone != nil {
		deadline.TimeZone = strings.TrimSpace(*in.TimeZone)
	}
	if in.ReminderZone != nil {
		deadline.ReminderZone = strings.TrimSpace(*in.ReminderZone)
	}
	if deadline.Precision == "" {
		deadline.Precision = "none"
	}
	switch deadline.Precision {
	case "none":
		deadline = Deadline{Precision: "none"}
	case "date":
		deadline.Local, deadline.TimeZone = "", ""
	case "instant":
		deadline.Date, deadline.ReminderZone = "", ""
	default:
		return ErrInvalidReview
	}
	if !tasks.ValidateDeadline(deadline.Precision, deadline.Date, deadline.Local, deadline.TimeZone, deadline.ReminderZone) {
		return ErrInvalidReview
	}
	proposal.Deadline = deadline
	return nil
}

func writeProposal(ctx context.Context, tx *sql.Tx, owner string, p Proposal) error {
	_, err := tx.ExecContext(ctx, `UPDATE public.intake_proposals SET
		status = $3, application_id = $4, new_company = $5, new_role = $6,
		event_type = $7, title = $8, due_precision = $9, due_date = $10,
		due_local = $11, time_zone = $12, reminder_zone = $13 WHERE user_id = $1 AND id = $2`,
		owner, p.ID, p.Status, nullableText(p.ApplicationID), nullableText(p.NewCompany),
		nullableText(p.NewRole), p.EventType, p.Title, p.Deadline.Precision,
		nullableDate(p.Deadline.Date), nullableText(p.Deadline.Local),
		nullableText(p.Deadline.TimeZone), nullableText(p.Deadline.ReminderZone))
	return err
}

// EditProposal persists review choices only. It never writes an application,
// event, task or reminder, and refuses a decision that was already made.
func (s *PostgresStore) EditProposal(ctx context.Context, owner, id string, in ReviewInput) (Proposal, error) {
	if s == nil || s.DB == nil {
		return Proposal{}, ErrReviewUnavailable
	}
	owner = strings.TrimSpace(owner)
	if owner == "" {
		return Proposal{}, ErrInvalidReview
	}
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return Proposal{}, err
	}
	defer tx.Rollback()
	if err := lockOwnerInTx(ctx, tx, owner); err != nil {
		return Proposal{}, err
	}
	proposal, err := loadProposal(ctx, tx, owner, id)
	if err != nil {
		return Proposal{}, err
	}
	if err := applyReviewInput(&proposal, in); err != nil {
		return Proposal{}, err
	}
	if proposal.ApplicationID != "" {
		var owned int
		err := tx.QueryRowContext(ctx, `SELECT 1 FROM public.applications WHERE user_id = $1 AND id = $2`,
			owner, proposal.ApplicationID).Scan(&owned)
		if errors.Is(err, sql.ErrNoRows) {
			return Proposal{}, ErrApplicationMissing
		}
		if err != nil {
			return Proposal{}, err
		}
	}
	if err := writeProposal(ctx, tx, owner, proposal); err != nil {
		return Proposal{}, err
	}
	if err := loadMatches(ctx, tx, []Proposal{proposal}); err != nil {
		return Proposal{}, err
	}
	if err := tx.Commit(); err != nil {
		return Proposal{}, err
	}
	return proposal, nil
}

// ApproveProposal is the only path that turns a review into state. Event, task,
// reminder jobs, proposal status and evidence status all commit together; any
// failure leaves every record untouched.
func (s *PostgresStore) ApproveProposal(ctx context.Context, owner, id string) (Proposal, error) {
	if s == nil || s.DB == nil || s.Tasks == nil {
		return Proposal{}, ErrReviewUnavailable
	}
	owner = strings.TrimSpace(owner)
	if owner == "" {
		return Proposal{}, ErrInvalidReview
	}
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return Proposal{}, err
	}
	defer tx.Rollback()
	if err := lockOwnerInTx(ctx, tx, owner); err != nil {
		return Proposal{}, err
	}
	proposal, err := loadProposal(ctx, tx, owner, id)
	if err != nil {
		return Proposal{}, err
	}
	var evidenceStatus string
	var retention time.Time
	err = tx.QueryRowContext(ctx, `SELECT review_status, retention_until FROM public.intake_evidence
		WHERE user_id = $1 AND id = $2 FOR UPDATE`, owner, proposal.EvidenceID).Scan(&evidenceStatus, &retention)
	if errors.Is(err, sql.ErrNoRows) {
		return Proposal{}, ErrEvidenceNotFound
	}
	if err != nil {
		return Proposal{}, err
	}
	if evidenceStatus != ReviewCaptured || !retention.After(time.Now()) {
		return Proposal{}, ErrEvidenceReviewed
	}

	applicationID, err := resolveApprovalTarget(ctx, tx, owner, proposal)
	if err != nil {
		return Proposal{}, err
	}
	note := truncateBytes(proposal.EventType+": "+proposal.Title, 400)
	var eventID string
	err = tx.QueryRowContext(ctx, `INSERT INTO public.application_events
		(user_id, application_id, event_type, note, evidence_id, proposal_id)
		VALUES ($1, $2, 'evidence_confirmed', $3, $4, $5) RETURNING id::text`,
		owner, applicationID, note, proposal.EvidenceID, proposal.ID).Scan(&eventID)
	if err != nil {
		return Proposal{}, err
	}
	task, err := s.Tasks.CreateInTx(ctx, tx, owner, tasks.Input{
		ApplicationID: applicationID,
		Title:         proposal.Title,
		DuePrecision:  proposal.Deadline.Precision,
		DueDate:       proposal.Deadline.Date,
		DueLocal:      proposal.Deadline.Local,
		TimeZone:      proposal.Deadline.TimeZone,
		ReminderZone:  proposal.Deadline.ReminderZone,
	})
	if errors.Is(err, tasks.ErrInvalid) {
		return Proposal{}, ErrInvalidReview
	}
	if errors.Is(err, tasks.ErrNotFound) {
		return Proposal{}, ErrApplicationMissing
	}
	if err != nil {
		return Proposal{}, err
	}
	now := time.Now()
	if _, err := tx.ExecContext(ctx, `UPDATE public.intake_proposals
		SET status = $3, application_id = $4, event_id = $5, task_id = $6, decided_at = $7
		WHERE user_id = $1 AND id = $2`, owner, proposal.ID, ProposalApproved,
		applicationID, eventID, task.ID, now); err != nil {
		return Proposal{}, err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE public.intake_evidence
		SET review_status = $3 WHERE user_id = $1 AND id = $2 AND review_status = $4`,
		owner, proposal.EvidenceID, ReviewVerified, ReviewCaptured); err != nil {
		return Proposal{}, err
	}
	if err := tx.Commit(); err != nil {
		return Proposal{}, err
	}
	proposal.Status = ProposalApproved
	proposal.ApplicationID = applicationID
	proposal.EventID = eventID
	proposal.TaskID = task.ID
	proposal.DecidedAt = now.UTC().Format(time.RFC3339)
	if err := loadMatches(ctx, s.DB, []Proposal{proposal}); err != nil {
		return Proposal{}, err
	}
	return proposal, nil
}

func resolveApprovalTarget(ctx context.Context, tx *sql.Tx, owner string, proposal Proposal) (string, error) {
	if proposal.ApplicationID != "" {
		var owned int
		err := tx.QueryRowContext(ctx, `SELECT 1 FROM public.applications WHERE user_id = $1 AND id = $2 FOR SHARE`,
			owner, proposal.ApplicationID).Scan(&owned)
		if errors.Is(err, sql.ErrNoRows) {
			return "", ErrApplicationMissing
		}
		if err != nil {
			return "", err
		}
		return proposal.ApplicationID, nil
	}
	in := applications.Input{Company: proposal.NewCompany, Role: proposal.NewRole, Status: applications.StatusSaved}
	if !in.Valid() {
		return "", ErrNeedsApplication
	}
	var id string
	if err := tx.QueryRowContext(ctx, `INSERT INTO applications (user_id, company, role, status)
		VALUES ($1, $2, $3, $4) RETURNING id::text`, owner, in.Company, in.Role, in.Status).Scan(&id); err != nil {
		return "", err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO application_events
		(user_id, application_id, event_type, to_status) VALUES ($1, $2, $3, $4)`,
		owner, id, applications.EventCreated, in.Status); err != nil {
		return "", err
	}
	return id, nil
}

// DismissProposal records only a decision: no event, task, reminder or stage
// is touched. The evidence is marked dismissed so it cannot be approved later.
func (s *PostgresStore) DismissProposal(ctx context.Context, owner, id string) (Proposal, error) {
	if s == nil || s.DB == nil {
		return Proposal{}, ErrReviewUnavailable
	}
	owner = strings.TrimSpace(owner)
	if owner == "" {
		return Proposal{}, ErrInvalidReview
	}
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return Proposal{}, err
	}
	defer tx.Rollback()
	if err := lockOwnerInTx(ctx, tx, owner); err != nil {
		return Proposal{}, err
	}
	proposal, err := loadProposal(ctx, tx, owner, id)
	if err != nil {
		return Proposal{}, err
	}
	now := time.Now()
	if _, err := tx.ExecContext(ctx, `UPDATE public.intake_proposals
		SET status = $3, decided_at = $4 WHERE user_id = $1 AND id = $2`,
		owner, proposal.ID, ProposalDismissed, now); err != nil {
		return Proposal{}, err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE public.intake_evidence
		SET review_status = $3 WHERE user_id = $1 AND id = $2 AND review_status = $4`,
		owner, proposal.EvidenceID, ReviewDismissed, ReviewCaptured); err != nil {
		return Proposal{}, err
	}
	if err := tx.Commit(); err != nil {
		return Proposal{}, err
	}
	proposal.Status = ProposalDismissed
	proposal.DecidedAt = now.UTC().Format(time.RFC3339)
	return proposal, nil
}

// ExportProposals is the account-export projection. It deliberately omits the
// internal owner key and reuses the same bounded excerpt and signals as the
// review inbox. Matches are attached in one query.
func ExportProposals(ctx context.Context, tx *sql.Tx, owners []string) ([]Proposal, error) {
	if len(owners) == 0 {
		return []Proposal{}, nil
	}
	rows, err := tx.QueryContext(ctx, `SELECT `+proposalColumns+` FROM public.intake_proposals p
		JOIN public.intake_evidence e ON e.id = p.evidence_id AND e.user_id = p.user_id
		WHERE p.user_id = ANY($1::text[]) ORDER BY p.created_at, p.id`, owners)
	if err != nil {
		return nil, err
	}
	result := []Proposal{}
	for rows.Next() {
		proposal, _, err := scanProposal(rows)
		if err != nil {
			rows.Close()
			return nil, err
		}
		result = append(result, proposal)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return nil, err
	}
	if err := loadMatches(ctx, tx, result); err != nil {
		return nil, err
	}
	return result, nil
}
