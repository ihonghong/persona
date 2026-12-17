package outboundcompose

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/visiblewrite"
)

const (
	anonHashHexLen  = 16
	maxModelIDRunes = 80
)

// TelemetrySink receives strictly anonymous ComposeOutcome records.
type TelemetrySink interface {
	RecordComposeOutcome(outcome ComposeOutcome)
}

// ComposeOutcome is a strictly anonymous, zero-PII telemetry digest of one outbound compose run.
// It carries only 16-hex SHA-256 hashes, closed enum strings, integers, booleans, closed
// visiblewrite DiagnosticCode strings, and a sanitized model identifier — never raw prose,
// snippets, URLs, @mentions, or raw entity/account IDs.
type ComposeOutcome struct {
	mode                       Mode
	channel                    visiblewrite.Channel
	origin                     visiblewrite.Origin
	audienceRegister           visiblewrite.AudienceRegister
	kind                       OutcomeKind
	fallbackReason             FallbackReason
	lengthStratum              LengthStratum
	actionHash                 string
	accountScopeHash           string
	targetScopeHash            string
	modelID                    string
	latencyMs                  int64
	draftRunes                 int
	outputRunes                int
	lengthRatioBP              int
	snippetCount               int
	filteredSnippetCount       int
	inputDialectCount          int
	outputDialectCount         int
	coldStart                  bool
	dialectResidual            bool
	circuitOpen                bool
	groupReviewApplied         bool
	groupReviewMissingDecision bool
	guardCodes                 []string
	recordedAt                 string
}

func (o ComposeOutcome) Mode() Mode                                      { return o.mode }
func (o ComposeOutcome) Channel() visiblewrite.Channel                   { return o.channel }
func (o ComposeOutcome) Origin() visiblewrite.Origin                     { return o.origin }
func (o ComposeOutcome) AudienceRegister() visiblewrite.AudienceRegister { return o.audienceRegister }
func (o ComposeOutcome) Kind() OutcomeKind                               { return o.kind }
func (o ComposeOutcome) FallbackReason() FallbackReason                  { return o.fallbackReason }
func (o ComposeOutcome) LengthStratum() LengthStratum                    { return o.lengthStratum }
func (o ComposeOutcome) ActionHash() string                              { return o.actionHash }
func (o ComposeOutcome) AccountScopeHash() string                        { return o.accountScopeHash }
func (o ComposeOutcome) TargetScopeHash() string                         { return o.targetScopeHash }
func (o ComposeOutcome) ModelID() string                                 { return o.modelID }
func (o ComposeOutcome) LatencyMs() int64                                { return o.latencyMs }
func (o ComposeOutcome) DraftRunes() int                                 { return o.draftRunes }
func (o ComposeOutcome) OutputRunes() int                                { return o.outputRunes }
func (o ComposeOutcome) LengthRatioBP() int                              { return o.lengthRatioBP }
func (o ComposeOutcome) SnippetCount() int                               { return o.snippetCount }
func (o ComposeOutcome) FilteredSnippetCount() int                       { return o.filteredSnippetCount }
func (o ComposeOutcome) InputDialectCount() int                          { return o.inputDialectCount }
func (o ComposeOutcome) OutputDialectCount() int                         { return o.outputDialectCount }
func (o ComposeOutcome) ColdStart() bool                                 { return o.coldStart }
func (o ComposeOutcome) DialectResidual() bool                           { return o.dialectResidual }
func (o ComposeOutcome) CircuitOpen() bool                               { return o.circuitOpen }
func (o ComposeOutcome) GroupReviewApplied() bool                        { return o.groupReviewApplied }
func (o ComposeOutcome) GroupReviewMissingDecision() bool                { return o.groupReviewMissingDecision }
func (o ComposeOutcome) GuardCodes() []string                            { return slices.Clone(o.guardCodes) }
func (o ComposeOutcome) RecordedAt() string                              { return o.recordedAt }

type composeOutcomeWire struct {
	RecordedAt                 string   `json:"recorded_at,omitempty"`
	Mode                       string   `json:"mode"`
	Channel                    string   `json:"channel,omitempty"`
	Origin                     string   `json:"origin,omitempty"`
	AudienceRegister           string   `json:"audience_register,omitempty"`
	Outcome                    string   `json:"outcome"`
	FallbackReason             string   `json:"fallback_reason"`
	LengthStratum              string   `json:"length_stratum"`
	ActionHash                 string   `json:"action_hash,omitempty"`
	AccountScopeHash           string   `json:"account_scope_hash,omitempty"`
	TargetScopeHash            string   `json:"target_scope_hash,omitempty"`
	ModelID                    string   `json:"model_id,omitempty"`
	LatencyMs                  int64    `json:"latency_ms"`
	DraftRunes                 int      `json:"draft_runes"`
	OutputRunes                int      `json:"output_runes"`
	LengthRatioBP              int      `json:"length_ratio_bp"`
	SnippetCount               int      `json:"snippet_count"`
	FilteredSnippetCount       int      `json:"filtered_snippet_count"`
	InputDialectCount          int      `json:"input_dialect_count"`
	OutputDialectCount         int      `json:"output_dialect_count"`
	ColdStart                  bool     `json:"cold_start"`
	DialectResidual            bool     `json:"dialect_residual"`
	CircuitOpen                bool     `json:"circuit_open"`
	GroupReviewApplied         bool     `json:"group_review_applied"`
	GroupReviewMissingDecision bool     `json:"group_review_missing_decision"`
	GuardCodes                 []string `json:"guard_codes,omitempty"`
}

// MarshalJSON encodes o as compact, strictly anonymous JSON with zero raw prose or raw identifiers.
func (o ComposeOutcome) MarshalJSON() ([]byte, error) {
	wire := composeOutcomeWire{
		RecordedAt:                 o.recordedAt,
		Mode:                       NormalizeMode(o.mode).String(),
		Channel:                    o.channel.String(),
		Origin:                     o.origin.String(),
		AudienceRegister:           o.audienceRegister.String(),
		Outcome:                    o.kind.String(),
		FallbackReason:             o.fallbackReason.String(),
		LengthStratum:              o.lengthStratum.String(),
		ActionHash:                 o.actionHash,
		AccountScopeHash:           o.accountScopeHash,
		TargetScopeHash:            o.targetScopeHash,
		ModelID:                    o.modelID,
		LatencyMs:                  o.latencyMs,
		DraftRunes:                 o.draftRunes,
		OutputRunes:                o.outputRunes,
		LengthRatioBP:              o.lengthRatioBP,
		SnippetCount:               o.snippetCount,
		FilteredSnippetCount:       o.filteredSnippetCount,
		InputDialectCount:          o.inputDialectCount,
		OutputDialectCount:         o.outputDialectCount,
		ColdStart:                  o.coldStart,
		DialectResidual:            o.dialectResidual,
		CircuitOpen:                o.circuitOpen,
		GroupReviewApplied:         o.groupReviewApplied,
		GroupReviewMissingDecision: o.groupReviewMissingDecision,
		GuardCodes:                 o.guardCodes,
	}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(wire); err != nil {
		return nil, err
	}
	return bytes.TrimRight(buf.Bytes(), "\n"), nil
}

// FormatLogFields formats strictly anonymous key=value fields suitable for structured server logs.
func (o ComposeOutcome) FormatLogFields() string {
	parts := make([]string, 0, 20)
	parts = append(parts, "mode="+NormalizeMode(o.mode).String())
	if o.channel.Valid() {
		parts = append(parts, "channel="+o.channel.String())
	}
	if o.origin.Valid() {
		parts = append(parts, "origin="+o.origin.String())
	}
	if o.audienceRegister.Valid() {
		parts = append(parts, "register="+o.audienceRegister.String())
	}
	if o.kind.Valid() {
		parts = append(parts, "outcome="+o.kind.String())
	}
	if o.fallbackReason.Valid() && o.fallbackReason != FallbackNone {
		parts = append(parts, "fallback="+o.fallbackReason.String())
	}
	if o.lengthStratum.Valid() {
		parts = append(parts, "stratum="+o.lengthStratum.String())
	}
	if o.actionHash != "" {
		parts = append(parts, "action_hash="+o.actionHash)
	}
	if o.accountScopeHash != "" {
		parts = append(parts, "account_hash="+o.accountScopeHash)
	}
	if o.targetScopeHash != "" {
		parts = append(parts, "target_scope_hash="+o.targetScopeHash)
	}
	if o.modelID != "" {
		parts = append(parts, "model="+o.modelID)
	}
	parts = append(parts,
		fmt.Sprintf("latency_ms=%d", o.latencyMs),
		fmt.Sprintf("draft_runes=%d", o.draftRunes),
		fmt.Sprintf("output_runes=%d", o.outputRunes),
		fmt.Sprintf("ratio_bp=%d", o.lengthRatioBP),
		fmt.Sprintf("snippets=%d", o.snippetCount),
		fmt.Sprintf("filtered_snippets=%d", o.filteredSnippetCount),
		fmt.Sprintf("in_dialect=%d", o.inputDialectCount),
		fmt.Sprintf("out_dialect=%d", o.outputDialectCount),
		fmt.Sprintf("cold_start=%t", o.coldStart),
		fmt.Sprintf("dialect_residual=%t", o.dialectResidual),
	)
	if o.circuitOpen {
		parts = append(parts, "circuit_open=true")
	}
	if o.groupReviewApplied {
		parts = append(parts, "group_review=true")
	}
	if o.groupReviewMissingDecision {
		parts = append(parts, "group_review_missing_decision=true")
	}
	if len(o.guardCodes) > 0 {
		parts = append(parts, "guard="+strings.Join(o.guardCodes, ","))
	}
	return strings.Join(parts, " ")
}

// HashAnonymous16 returns the first 16 lowercase hex chars of SHA-256(trimmed), or "" if empty.
func HashAnonymous16(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return ""
	}
	sum := sha256.Sum256([]byte(trimmed))
	return hex.EncodeToString(sum[:])[:anonHashHexLen]
}

// SanitizeModelID strips URLs, query parameters, credential-like tokens, and whitespace so
// telemetry records only a bounded, non-sensitive model identifier.
func SanitizeModelID(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	lower := strings.ToLower(s)
	if strings.Contains(lower, "://") || strings.Contains(lower, "http") ||
		strings.Contains(lower, "sk-") || strings.Contains(lower, "key=") ||
		strings.Contains(lower, "token=") || strings.Contains(lower, "bearer") ||
		strings.Contains(lower, "aiza") || strings.Contains(lower, "akia") ||
		strings.Contains(lower, "ghp_") || strings.Contains(lower, "gho_") ||
		strings.Contains(lower, "xoxb-") || strings.Contains(lower, "xoxp-") ||
		strings.Count(s, "/") > 1 ||
		strings.ContainsAny(s, "@?#& \t\r\n") {
		return ""
	}
	var b strings.Builder
	b.Grow(min(len(s), maxModelIDRunes))
	for i := 0; i < len(s) && b.Len() < maxModelIDRunes; i++ {
		c := s[i]
		if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') ||
			c == '.' || c == '_' || c == '-' || c == '/' || c == ':' {
			b.WriteByte(c)
		}
	}
	return b.String()
}

func computeLengthRatioBP(draftRunes, outputRunes int) int {
	if draftRunes <= 0 {
		return 0
	}
	return (outputRunes * 10000) / draftRunes
}

func closedGuardCodes(diags []visiblewrite.Diagnostic) []string {
	if len(diags) == 0 {
		return nil
	}
	seen := make(map[string]struct{}, len(diags))
	out := make([]string, 0, len(diags))
	for _, d := range diags {
		if !d.Valid() {
			continue
		}
		code := d.Code().String()
		if _, dup := seen[code]; dup {
			continue
		}
		seen[code] = struct{}{}
		out = append(out, code)
	}
	slices.Sort(out)
	return out
}

func formatRecordedAt(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.UTC().Format(time.RFC3339)
}
