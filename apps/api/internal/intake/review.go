package intake

import (
	"bytes"
	"context"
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
	// TaskID is the task approval changed or created. Before approval it names
	// the existing task a reschedule or cancellation would change; the reviewer
	// can pick another one, and approval checks owner and application again.
	TaskID string `json:"task_id,omitempty"`
	// SupersedesEventID names an existing event from this owner and application
	// that this proposal would replace. It is a position until approval; the
	// store revalidates owner and application before writing the event chain.
	SupersedesEventID string `json:"supersedes_event_id,omitempty"`
	CreatedAt         string `json:"created_at"`
	DecidedAt         string `json:"decided_at,omitempty"`
}

// ReviewInput is an edit of a proposed review. Pointer fields make "missing"
// distinct from "clear"; only fields the reviewer actually changed are sent.
// Unknown JSON keys are rejected by the HTTP decoder, so no owner id can be
// smuggled into a review.
type ReviewInput struct {
	ApplicationID *string `json:"application_id"`
	TaskID        *string `json:"task_id"`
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
	COALESCE(p.event_id::text, ''), COALESCE(p.task_id::text, ''),
	COALESCE(p.supersedes_event_id::text, ''), p.created_at, p.decided_at`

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
		&p.EventID, &p.TaskID, &p.SupersedesEventID, &created, &decided)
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

// attachMatches loads the stored matches of one proposal in place.
func attachMatches(ctx context.Context, q queryer, proposal *Proposal) error {
	one := []Proposal{*proposal}
	if err := loadMatches(ctx, q, one); err != nil {
		return err
	}
	*proposal = one[0]
	return nil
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
	if err := applications.LockOwner(ctx, tx, owner); err != nil {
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
		if err := attachMatches(ctx, tx, &existing); err != nil {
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
	// Only a single, unambiguous match can name a prior deadline. The lookup is
	// owner- and application-scoped; ambiguous proposals never auto-select an
	// event, and a missing prior leaves no link (approval then creates a task).
	supersedesEventID, targetTaskID := "", ""
	if proposedApplicationID != "" && changesTask(draft.EventType) {
		prior, err := findPriorUpdate(ctx, tx, owner, proposedApplicationID, "")
		if err != nil {
			return Proposal{}, err
		}
		supersedesEventID, targetTaskID = prior.EventID, prior.TaskID
		draft.Reason = truncateBytes(prior.appendReason(draft), 1000)
	}
	var proposalID string
	var created time.Time
	err = tx.QueryRowContext(ctx, `INSERT INTO public.intake_proposals
		(user_id, evidence_id, kind, confidence, event_type, title, reason, application_id,
		 due_precision, due_date, due_local, time_zone, reminder_zone, supersedes_event_id, task_id)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15)
		RETURNING id::text, created_at`,
		owner, evidenceID, draft.Kind, draft.Confidence, draft.EventType, draft.Title, draft.Reason,
		nullableText(proposedApplicationID),
		draft.Deadline.Precision, nullableDate(draft.Deadline.Date),
		nullableText(draft.Deadline.Local), nullableText(draft.Deadline.TimeZone),
		nullableText(draft.Deadline.ReminderZone), nullableText(supersedesEventID),
		nullableText(targetTaskID)).Scan(&proposalID, &created)
	if err != nil {
		return Proposal{}, err
	}
	if len(draft.Matches) > 0 {
		applicationIDs := make([]string, len(draft.Matches))
		signals := make([]string, len(draft.Matches))
		for i, match := range draft.Matches {
			encoded, err := json.Marshal(match.Signals)
			if err != nil {
				return Proposal{}, err
			}
			applicationIDs[i], signals[i] = match.ApplicationID, string(encoded)
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO public.intake_proposal_matches
			(proposal_id, application_id, signals, rank)
			SELECT $1, m.application_id, m.signals::jsonb, m.rank
			FROM unnest($2::uuid[], $3::text[]) WITH ORDINALITY AS m(application_id, signals, rank)`,
			proposalID, applicationIDs, signals); err != nil {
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
		SupersedesEventID: supersedesEventID, TaskID: targetTaskID,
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

// priorUpdate is the existing, owner-scoped task deadline a reschedule or
// cancellation would replace. EventID is empty when no confirmed event owns
// that task; the task can still change, but no event chain is recorded.
type priorUpdate struct {
	EventID  string
	TaskID   string
	Deadline string
}

// changesTask reports whether approving this event changes an existing task.
func changesTask(eventType string) bool {
	return eventType == EventReschedule || eventType == EventCancellation
}

// findPriorUpdate describes the task a reschedule or cancellation would change:
// the named task, or with no taskID the newest open task with a deadline. Both
// the task and its latest confirmed event are read only within one owned
// application, so a wrong or guessed id can never enter a proposal.
func findPriorUpdate(ctx context.Context, tx *sql.Tx, owner, applicationID, taskID string) (priorUpdate, error) {
	var result priorUpdate
	err := tx.QueryRowContext(ctx, `SELECT t.id::text,
		COALESCE(to_char(t.due_date, 'YYYY-MM-DD'),
			to_char(t.due_at AT TIME ZONE COALESCE(t.time_zone, 'UTC'), 'YYYY-MM-DD"T"HH24:MI'), ''),
		COALESCE((SELECT e.id::text FROM public.application_events e
			WHERE e.user_id = t.user_id AND e.application_id = t.application_id AND e.task_id = t.id
			ORDER BY e.occurred_at DESC, e.id DESC LIMIT 1), '')
		FROM public.tasks t WHERE t.user_id = $1 AND t.application_id = $2
		  AND CASE WHEN $3::uuid IS NOT NULL THEN t.id = $3::uuid
			ELSE t.status = '`+tasks.StatusOpen+`' AND t.due_precision <> '`+tasks.PrecisionNone+`' END
		ORDER BY t.created_at DESC, t.id DESC LIMIT 1`, owner, applicationID, nullableText(taskID)).
		Scan(&result.TaskID, &result.Deadline, &result.EventID)
	if errors.Is(err, sql.ErrNoRows) {
		return priorUpdate{}, nil
	}
	return result, err
}

// appendReason names the stored deadline and the proposed action using only
// facts already recorded. It never fills in a missing date or time.
func (p priorUpdate) appendReason(draft Draft) string {
	if draft.EventType == EventCancellation {
		if p.Deadline == "" {
			return draft.Reason + " No open task with a deadline was found for this application; a cancellation needs an existing task."
		}
		return draft.Reason + " The open task with deadline " + p.Deadline +
			" would be marked CANCELLED and its unsent reminders suppressed; no new deadline would be created."
	}
	if draft.EventType != EventReschedule {
		return draft.Reason
	}
	if p.Deadline == "" {
		return draft.Reason + " No open task with a deadline was found for this application; approval would create a new task."
	}
	target := "the deadline you choose explicitly"
	if draft.Deadline.Precision == "date" {
		target = draft.Deadline.Date + " (explicit date in this update)"
	}
	return draft.Reason + " The existing deadline is " + p.Deadline + "; a confirmed approval would move the task to " +
		target + " and supersede the prior event without rewriting it."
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

	where := ` WHERE p.user_id = $1 AND e.retention_until > now()`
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
		// A prior deadline belongs to a reschedule or cancellation. Changing
		// the action to an ordinary update drops the link rather than recording
		// a supersession the reviewer did not choose.
		if !changesTask(eventType) {
			proposal.SupersedesEventID, proposal.TaskID = "", ""
		}
		proposal.EventType = eventType
	}
	if in.ApplicationID != nil {
		applicationID := strings.TrimSpace(*in.ApplicationID)
		if applicationID != "" && !applications.ValidID(applicationID) {
			return ErrInvalidReview
		}
		// A prior event belongs to one application. Reassigning the review drops
		// the link instead of carrying a stale deadline into another record.
		if applicationID != proposal.ApplicationID {
			proposal.SupersedesEventID, proposal.TaskID = "", ""
		}
		proposal.ApplicationID = applicationID
	}
	if in.TaskID != nil {
		taskID := strings.TrimSpace(*in.TaskID)
		if taskID != "" && (!applications.ValidID(taskID) || !changesTask(proposal.EventType) || proposal.ApplicationID == "") {
			return ErrInvalidReview
		}
		proposal.SupersedesEventID, proposal.TaskID = "", taskID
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
		due_local = $11, time_zone = $12, reminder_zone = $13,
		supersedes_event_id = $14, task_id = $15 WHERE user_id = $1 AND id = $2`,
		owner, p.ID, p.Status, nullableText(p.ApplicationID), nullableText(p.NewCompany),
		nullableText(p.NewRole), p.EventType, p.Title, p.Deadline.Precision,
		nullableDate(p.Deadline.Date), nullableText(p.Deadline.Local),
		nullableText(p.Deadline.TimeZone), nullableText(p.Deadline.ReminderZone),
		nullableText(p.SupersedesEventID), nullableText(p.TaskID))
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
	if err := applications.LockOwner(ctx, tx, owner); err != nil {
		return Proposal{}, err
	}
	proposal, err := loadProposal(ctx, tx, owner, id)
	if err != nil {
		return Proposal{}, err
	}
	before := proposal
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
	// A new target needs its own prior task: the reviewer's explicit pick, or
	// the one a fresh proposal for this application would have named.
	retargeted := proposal.ApplicationID != before.ApplicationID || !changesTask(before.EventType)
	if changesTask(proposal.EventType) && proposal.ApplicationID != "" && (proposal.TaskID != "" && in.TaskID != nil || in.TaskID == nil && retargeted) {
		prior, err := findPriorUpdate(ctx, tx, owner, proposal.ApplicationID, proposal.TaskID)
		if err != nil {
			return Proposal{}, err
		}
		if in.TaskID != nil && prior.TaskID == "" {
			return Proposal{}, ErrInvalidReview
		}
		proposal.TaskID, proposal.SupersedesEventID = prior.TaskID, prior.EventID
	}
	if err := writeProposal(ctx, tx, owner, proposal); err != nil {
		return Proposal{}, err
	}
	if err := attachMatches(ctx, tx, &proposal); err != nil {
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
	if err := applications.LockOwner(ctx, tx, owner); err != nil {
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
	supersedesEventID := proposal.SupersedesEventID
	if supersedesEventID != "" {
		// The proposed link is untrusted until it is checked here, inside the
		// approval transaction, against the resolved (possibly edited) target.
		var eventApplicationID string
		err := tx.QueryRowContext(ctx, `SELECT application_id::text FROM public.application_events
			WHERE user_id = $1 AND id = $2`, owner, supersedesEventID).Scan(&eventApplicationID)
		if errors.Is(err, sql.ErrNoRows) || (err == nil && eventApplicationID != applicationID) {
			return Proposal{}, ErrInvalidReview
		}
		if err != nil {
			return Proposal{}, err
		}
	}
	taskID, err := s.applyReviewState(ctx, tx, owner, applicationID, proposal)
	if err != nil {
		return Proposal{}, err
	}
	note := truncateBytes(proposal.EventType+": "+proposal.Title, 400)
	var eventID string
	err = tx.QueryRowContext(ctx, `INSERT INTO public.application_events
		(user_id, application_id, event_type, note, evidence_id, proposal_id, supersedes_event_id, task_id)
		VALUES ($1, $2, 'evidence_confirmed', $3, $4, $5, $6, $7) RETURNING id::text`,
		owner, applicationID, note, proposal.EvidenceID, proposal.ID, nullableText(supersedesEventID), taskID).Scan(&eventID)
	if err != nil {
		return Proposal{}, err
	}
	now := time.Now()
	if _, err := tx.ExecContext(ctx, `UPDATE public.intake_proposals
		SET status = $3, application_id = $4, event_id = $5, task_id = $6, decided_at = $7
		WHERE user_id = $1 AND id = $2`, owner, proposal.ID, ProposalApproved,
		applicationID, eventID, taskID, now); err != nil {
		return Proposal{}, err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE public.intake_evidence
		SET review_status = $3 WHERE user_id = $1 AND id = $2 AND review_status = $4`,
		owner, proposal.EvidenceID, ReviewVerified, ReviewCaptured); err != nil {
		return Proposal{}, err
	}
	if err := attachMatches(ctx, tx, &proposal); err != nil {
		return Proposal{}, err
	}
	if err := tx.Commit(); err != nil {
		return Proposal{}, err
	}
	proposal.Status = ProposalApproved
	proposal.ApplicationID = applicationID
	proposal.EventID = eventID
	proposal.TaskID = taskID
	proposal.DecidedAt = now.UTC().Format(time.RFC3339)
	return proposal, nil
}

// applyReviewState commits the action a proposal describes. Ordinary updates
// keep the original create path. A reschedule patches the existing task's
// deadline (or creates one when no prior task exists); a cancellation patches
// its status to CANCELLED and never creates a deadline. Both patches go through
// tasks.PatchInTx, so job suppression and leases stay owned by the tasks module
// and commit with this event.
func (s *PostgresStore) applyReviewState(ctx context.Context, tx *sql.Tx, owner, applicationID string, proposal Proposal) (string, error) {
	create := func() (string, error) {
		task, err := s.Tasks.CreateInTx(ctx, tx, owner, tasks.Input{
			ApplicationID: applicationID,
			Title:         proposal.Title,
			DuePrecision:  proposal.Deadline.Precision,
			DueDate:       proposal.Deadline.Date,
			DueLocal:      proposal.Deadline.Local,
			TimeZone:      proposal.Deadline.TimeZone,
			ReminderZone:  proposal.Deadline.ReminderZone,
		})
		return task.ID, mapReviewTaskErr(err)
	}
	if !changesTask(proposal.EventType) {
		return create()
	}

	taskID := proposal.TaskID
	if taskID == "" && proposal.SupersedesEventID != "" {
		// Proposals stored before a target task was recorded name only the event.
		var err error
		if taskID, err = linkedTaskForEvent(ctx, tx, owner, applicationID, proposal.SupersedesEventID); err != nil {
			return "", err
		}
	}
	var status string
	if taskID != "" {
		err := tx.QueryRowContext(ctx, `SELECT status FROM public.tasks
			WHERE user_id = $1 AND id = $2 AND application_id = $3`, owner, taskID, applicationID).Scan(&status)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return "", err
		}
	}
	if proposal.EventType == EventCancellation {
		if status == "" {
			return "", ErrInvalidReview
		}
		if status != tasks.StatusOpen {
			// Finished work stays finished; the event still records the update.
			return taskID, nil
		}
		cancelled := tasks.StatusCancelled
		if _, err := s.Tasks.PatchInTx(ctx, tx, owner, taskID, tasks.PatchInput{Status: &cancelled}); err != nil {
			return "", mapReviewTaskErr(err)
		}
		return taskID, nil
	}
	if status == "" {
		return create()
	}
	// A reschedule with no explicit new date must not silently clear the
	// existing deadline and its reminders. The reviewer has to edit first.
	if proposal.Deadline.Precision == tasks.PrecisionNone {
		return "", ErrInvalidReview
	}
	patch := deadlinePatch(proposal.Deadline)
	if status != tasks.StatusOpen {
		// A new date on a finished task would stay hidden and never remind.
		open := tasks.StatusOpen
		patch.Status = &open
	}
	_, err := s.Tasks.PatchInTx(ctx, tx, owner, taskID, patch)
	return taskID, mapReviewTaskErr(err)
}

func deadlinePatch(deadline Deadline) tasks.PatchInput {
	precision := deadline.Precision
	patch := tasks.PatchInput{DuePrecision: &precision}
	switch precision {
	case "date":
		date, reminderZone := deadline.Date, deadline.ReminderZone
		patch.DueDate, patch.ReminderZone = &date, &reminderZone
	case "instant":
		local, zone := deadline.Local, deadline.TimeZone
		patch.DueLocal, patch.TimeZone = &local, &zone
	}
	return patch
}

// linkedTaskForEvent finds the task a confirmed event changed, if it still
// belongs to this owner and application. A missing link is not an error.
func linkedTaskForEvent(ctx context.Context, tx *sql.Tx, owner, applicationID, eventID string) (string, error) {
	var taskID string
	err := tx.QueryRowContext(ctx, `SELECT t.id::text FROM public.application_events e
		JOIN public.tasks t ON t.id = e.task_id AND t.user_id = e.user_id AND t.application_id = e.application_id
		WHERE e.user_id = $1 AND e.id = $2 AND e.application_id = $3`, owner, eventID, applicationID).Scan(&taskID)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return taskID, err
}

func mapReviewTaskErr(err error) error {
	switch {
	case errors.Is(err, tasks.ErrInvalid):
		return ErrInvalidReview
	case errors.Is(err, tasks.ErrNotFound):
		return ErrApplicationMissing
	default:
		return err
	}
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
	if err := applications.LockOwner(ctx, tx, owner); err != nil {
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
	if err := attachMatches(ctx, tx, &proposal); err != nil {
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
		WHERE p.user_id = ANY($1::text[]) AND e.retention_until > now() ORDER BY p.created_at, p.id`, owners)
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
