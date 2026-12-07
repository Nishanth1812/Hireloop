package resume

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"time"
)

var (
	ErrConsentRequired = errors.New("resume: provider consent required")
	ErrBudgetExceeded  = errors.New("resume: monthly budget exceeded")
	ErrEstimateUsed    = errors.New("resume: estimate expired or already used")
	ErrProviderMissing = errors.New("resume: provider unavailable")
	ErrProviderFailure = errors.New("resume: provider output rejected")
)

type ProviderConsent struct {
	ProviderID string    `json:"provider_id"`
	Operation  Operation `json:"operation"`
	Enabled    bool      `json:"enabled"`
	UpdatedAt  string    `json:"updated_at"`
}

type AIBudget struct {
	Month      string `json:"month"`
	LimitUnits int64  `json:"limit_units"`
	SpentUnits int64  `json:"spent_units"`
	UpdatedAt  string `json:"updated_at,omitempty"`
}

type TailoringEstimate struct {
	ID              string    `json:"estimate_id"`
	ApplicationID   string    `json:"-"`
	SnapshotID      string    `json:"-"`
	ProviderID      string    `json:"provider_id"`
	Model           string    `json:"model"`
	Operation       Operation `json:"-"`
	PromptHash      string    `json:"-"`
	SnapshotHash    string    `json:"-"`
	MasterUpdatedAt string    `json:"-"`
	Nonce           string    `json:"-"`
	TokensIn        int       `json:"tokens_in"`
	TokensOut       int       `json:"tokens_out"`
	Units           int64     `json:"units"`
	CostDisplay     string    `json:"cost_display"`
	CreatedAt       string    `json:"-"`
	ExpiresAt       string    `json:"expires_at"`
	UsedAt          string    `json:"-"`
}

type TailoringSuggestion struct {
	ID         string `json:"id"`
	RequestID  string `json:"request_id"`
	Suggestion `json:"suggestion"`
	Decision   *SuggestionDecision `json:"decision,omitempty"`
	CreatedAt  string              `json:"created_at"`
}

type SuggestionDecision struct {
	SuggestionID   string `json:"suggestion_id"`
	RequestID      string `json:"request_id"`
	Decision       string `json:"decision"`
	EditedProposed string `json:"edited_proposed,omitempty"`
	CreatedAt      string `json:"created_at"`
}

type TailoredVersion struct {
	ID              string   `json:"id"`
	ApplicationID   string   `json:"application_id"`
	RequestID       string   `json:"request_id"`
	SnapshotID      string   `json:"snapshot_id"`
	MasterUpdatedAt string   `json:"master_updated_at"`
	ProviderID      string   `json:"provider_id"`
	Model           string   `json:"model"`
	JobHash         string   `json:"job_hash"`
	Sections        Sections `json:"sections"`
	CreatedAt       string   `json:"created_at"`
}

type TailoringRequest struct {
	ID              string                `json:"id"`
	ApplicationID   string                `json:"application_id"`
	SnapshotID      string                `json:"snapshot_id"`
	MasterUpdatedAt string                `json:"master_updated_at"`
	ProviderID      string                `json:"provider_id"`
	Model           string                `json:"model"`
	GeneratedAt     string                `json:"generated_at"`
	Suggestions     []TailoringSuggestion `json:"suggestions"`
}

type AICallExport struct {
	ID                 string    `json:"id"`
	ApplicationID      string    `json:"application_id"`
	SnapshotID         string    `json:"snapshot_id"`
	ProviderID         string    `json:"provider_id"`
	Model              string    `json:"model"`
	Operation          Operation `json:"operation"`
	PromptHash         string    `json:"prompt_hash"`
	SnapshotHash       string    `json:"snapshot_hash"`
	EstimatedTokensIn  int       `json:"estimated_tokens_in"`
	EstimatedTokensOut int       `json:"estimated_tokens_out"`
	EstimatedUnits     int64     `json:"estimated_units"`
	ActualTokensIn     *int      `json:"actual_tokens_in,omitempty"`
	ActualTokensOut    *int      `json:"actual_tokens_out,omitempty"`
	ActualUnits        *int64    `json:"actual_units,omitempty"`
	Outcome            string    `json:"outcome"`
	CreatedAt          string    `json:"created_at"`
	ExpiresAt          string    `json:"expires_at"`
	UsedAt             *string   `json:"used_at,omitempty"`
}

type TailoringInputs struct {
	Master   Master
	Snapshot JobSnapshot
	Evidence []EvidenceItem
}

type GenerationInput struct {
	Estimate TailoringEstimate
	Prompt   ProviderRequest
	Master   Sections
	Job      string
	Evidence map[string]EvidenceItem
}

type TailoringStore interface {
	ListProviderConsents(context.Context, string) ([]ProviderConsent, error)
	SetProviderConsent(context.Context, string, string, Operation, bool) (ProviderConsent, error)
	AIBudget(context.Context, string, string) (AIBudget, error)
	SetAIBudget(context.Context, string, string, int64) (AIBudget, error)
	TailoringInputs(context.Context, string, string, string) (TailoringInputs, error)
	CreateTailoringEstimate(context.Context, string, TailoringEstimate) (TailoringEstimate, error)
	GetTailoringEstimate(context.Context, string, string) (TailoringEstimate, error)
	BeginTailoringGeneration(context.Context, string, string, bool) (GenerationInput, error)
	FinishTailoringGeneration(context.Context, string, GenerationInput, ProviderResponse, SuggestionBatch, string) (TailoringRequest, error)
	GetTailoringRequest(context.Context, string, string) (TailoringRequest, error)
	ListTailoringRequests(context.Context, string, string) ([]TailoringRequest, error)
	SetSuggestionDecision(context.Context, string, string, string, string, bool) (TailoringSuggestion, error)
	CreateTailoredVersion(context.Context, string, string, bool) (TailoredVersion, error)
	GetTailoredVersion(context.Context, string, string) (TailoredVersion, error)
	ListTailoredVersions(context.Context, string, string) ([]TailoredVersion, error)
}

func CurrentBudgetMonth(now time.Time) string { return now.UTC().Format("2006-01") }

func NewTailoringEstimate(provider Provider, inputs TailoringInputs, applicationID string) (ProviderRequest, TailoringEstimate, error) {
	if provider == nil {
		return ProviderRequest{}, TailoringEstimate{}, ErrProviderMissing
	}
	if inputs.Master.UpdatedAt == "" || inputs.Snapshot.ID == "" || inputs.Snapshot.ApplicationID != applicationID {
		return ProviderRequest{}, TailoringEstimate{}, ErrInvalid
	}
	nonce, err := newPromptNonce()
	if err != nil {
		return ProviderRequest{}, TailoringEstimate{}, err
	}
	data := promptData{Job: inputs.Snapshot.Text, Master: inputs.Master.Sections, Evidence: inputs.Evidence}
	req, _, err := buildTailoringPrompt(data, nonce)
	if err != nil {
		return ProviderRequest{}, TailoringEstimate{}, err
	}
	req.Model = provider.Model()
	usage, err := provider.Estimate(req)
	if err != nil || usage.TokensIn < 0 || usage.TokensOut < 0 || usage.Units < 0 {
		return ProviderRequest{}, TailoringEstimate{}, ErrProviderFailure
	}
	return req, TailoringEstimate{
		ApplicationID: applicationID, SnapshotID: inputs.Snapshot.ID,
		ProviderID: provider.ID(), Model: provider.Model(), Operation: OpTailorResume,
		PromptHash: hashProviderRequest(req), SnapshotHash: inputs.Snapshot.ContentHash,
		MasterUpdatedAt: inputs.Master.UpdatedAt, Nonce: nonce,
		TokensIn: usage.TokensIn, TokensOut: usage.TokensOut, Units: usage.Units,
		CostDisplay: fmt.Sprintf("%d provider units (estimate; not a real price)", usage.Units),
	}, nil
}

func hashProviderRequest(req ProviderRequest) string {
	hash := sha256.Sum256([]byte(string(req.Operation) + "\x00" + req.Model + "\x00" + req.System + "\x00" + req.UserData))
	return hex.EncodeToString(hash[:])
}

func ValidateSuggestionEdit(suggestion Suggestion, edited string, master Sections, evidence map[string]EvidenceItem, job string) error {
	suggestion.Proposed = edited
	return ValidateBatch(SuggestionBatch{Suggestions: []Suggestion{suggestion}}, master, evidence, job)
}

func operationsValid(op Operation) bool {
	switch op {
	case OpTailorResume, OpParseJob, OpExtractEmail:
		return true
	default:
		return false
	}
}

func validateConsent(providerID string, op Operation) error {
	if providerID != MockProviderID || !operationsValid(op) {
		return ErrInvalid
	}
	return nil
}

func validateBudgetMonth(month string, now time.Time) bool {
	return month == CurrentBudgetMonth(now) && len(month) == 7 && strings.Count(month, "-") == 1
}

func validateTailoringEstimate(estimate TailoringEstimate) error {
	if estimate.ProviderID != MockProviderID || estimate.Model != MockProviderModel || estimate.Operation != OpTailorResume ||
		estimate.ApplicationID == "" || estimate.SnapshotID == "" || estimate.MasterUpdatedAt == "" ||
		len(estimate.PromptHash) != 64 || len(estimate.SnapshotHash) != 64 || estimate.Nonce == "" ||
		estimate.TokensIn < 0 || estimate.TokensOut < 0 || estimate.Units < 0 || estimate.Units != int64(estimate.TokensIn+estimate.TokensOut) {
		return ErrInvalid
	}
	return nil
}
