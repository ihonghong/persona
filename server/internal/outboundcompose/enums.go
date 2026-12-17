package outboundcompose

import (
	"encoding/json"
	"fmt"
	"strings"
	"unicode/utf8"
)

func marshalClosedEnum(typeName string, valid bool, wire string) ([]byte, error) {
	if !valid {
		return nil, fmt.Errorf("outboundcompose: cannot marshal invalid %s", typeName)
	}
	return json.Marshal(wire)
}

func unmarshalClosedEnum[T any](typeName string, data []byte, parse func(string) (T, bool), dst *T) error {
	var raw string
	if err := json.Unmarshal(data, &raw); err != nil {
		return fmt.Errorf("outboundcompose: decode %s: %w", typeName, err)
	}
	parsed, ok := parse(raw)
	if !ok {
		return fmt.Errorf("outboundcompose: unknown %s %q", typeName, raw)
	}
	*dst = parsed
	return nil
}

// --- Mode ---

const (
	modeInvalid uint8 = iota
	modeOff
	modeShadow
	modeEnforce
)

// Mode controls whether Persona's stateless outbound composer is off, shadow-only, or enforcing.
type Mode struct{ value uint8 }

var (
	ModeOff     = Mode{value: modeOff}
	ModeShadow  = Mode{value: modeShadow}
	ModeEnforce = Mode{value: modeEnforce}
)

var modeNames = [...]string{
	modeOff:     "off",
	modeShadow:  "shadow",
	modeEnforce: "enforce",
}

func AllModes() []Mode {
	return []Mode{ModeOff, ModeShadow, ModeEnforce}
}

func ParseMode(raw string) (Mode, bool) {
	trimmed := strings.TrimSpace(raw)
	for i := modeOff; i <= modeEnforce; i++ {
		if modeNames[i] == trimmed {
			return Mode{value: i}, true
		}
	}
	return Mode{}, false
}

// NormalizeMode returns m when valid, otherwise ModeOff (fail-safe default).
func NormalizeMode(m Mode) Mode {
	if m.Valid() {
		return m
	}
	return ModeOff
}

// ResolveMode resolves the effective mode from an optional saved string and manager.json fallback,
// defaulting to ModeOff when neither is set or valid.
func ResolveMode(saved *string, fallback string) Mode {
	if saved != nil {
		if parsed, ok := ParseMode(*saved); ok {
			return parsed
		}
	}
	if parsed, ok := ParseMode(fallback); ok {
		return parsed
	}
	return ModeOff
}

func (m Mode) Valid() bool { return m.value >= modeOff && m.value <= modeEnforce }
func (m Mode) String() string {
	if !m.Valid() {
		return ""
	}
	return modeNames[m.value]
}
func (m Mode) MarshalJSON() ([]byte, error) {
	return marshalClosedEnum("Mode", m.Valid(), m.String())
}
func (m *Mode) UnmarshalJSON(data []byte) error {
	return unmarshalClosedEnum("Mode", data, ParseMode, m)
}

// --- OutcomeKind ---

const (
	outcomeInvalid uint8 = iota
	outcomeComposed
	outcomeFallbackTimeout
	outcomeFallbackGuard
	outcomeFallbackLengthBudget
	outcomeFallbackError
	outcomeFallbackCircuitOpen
	outcomeSkippedIneligible
	outcomeSkippedUnconfigured
	outcomeDeduplicated
)

// OutcomeKind classifies the final disposition of a Composer invocation.
type OutcomeKind struct{ value uint8 }

var (
	OutcomeComposed             = OutcomeKind{value: outcomeComposed}
	OutcomeFallbackTimeout      = OutcomeKind{value: outcomeFallbackTimeout}
	OutcomeFallbackGuard        = OutcomeKind{value: outcomeFallbackGuard}
	OutcomeFallbackLengthBudget = OutcomeKind{value: outcomeFallbackLengthBudget}
	OutcomeFallbackError        = OutcomeKind{value: outcomeFallbackError}
	OutcomeFallbackCircuitOpen  = OutcomeKind{value: outcomeFallbackCircuitOpen}
	OutcomeSkippedIneligible    = OutcomeKind{value: outcomeSkippedIneligible}
	OutcomeSkippedUnconfigured  = OutcomeKind{value: outcomeSkippedUnconfigured}
	OutcomeDeduplicated         = OutcomeKind{value: outcomeDeduplicated}
)

var outcomeKindNames = [...]string{
	outcomeComposed:             "composed",
	outcomeFallbackTimeout:      "fallback_timeout",
	outcomeFallbackGuard:        "fallback_guard",
	outcomeFallbackLengthBudget: "fallback_length_budget",
	outcomeFallbackError:        "fallback_error",
	outcomeFallbackCircuitOpen:  "fallback_circuit_open",
	outcomeSkippedIneligible:    "skipped_ineligible",
	outcomeSkippedUnconfigured:  "skipped_unconfigured",
	outcomeDeduplicated:         "deduplicated",
}

func AllOutcomeKinds() []OutcomeKind {
	return []OutcomeKind{
		OutcomeComposed,
		OutcomeFallbackTimeout,
		OutcomeFallbackGuard,
		OutcomeFallbackLengthBudget,
		OutcomeFallbackError,
		OutcomeFallbackCircuitOpen,
		OutcomeSkippedIneligible,
		OutcomeSkippedUnconfigured,
		OutcomeDeduplicated,
	}
}

func ParseOutcomeKind(raw string) (OutcomeKind, bool) {
	norm := strings.ToLower(strings.TrimSpace(raw))
	for i := outcomeComposed; i <= outcomeDeduplicated; i++ {
		if outcomeKindNames[i] == norm {
			return OutcomeKind{value: i}, true
		}
	}
	return OutcomeKind{}, false
}

func (k OutcomeKind) Valid() bool {
	return k.value >= outcomeComposed && k.value <= outcomeDeduplicated
}
func (k OutcomeKind) IsFallback() bool {
	return k.value >= outcomeFallbackTimeout && k.value <= outcomeFallbackCircuitOpen
}
func (k OutcomeKind) IsSkipped() bool {
	return k.value == outcomeSkippedIneligible || k.value == outcomeSkippedUnconfigured
}
func (k OutcomeKind) String() string {
	if !k.Valid() {
		return ""
	}
	return outcomeKindNames[k.value]
}
func (k OutcomeKind) MarshalJSON() ([]byte, error) {
	return marshalClosedEnum("OutcomeKind", k.Valid(), k.String())
}
func (k *OutcomeKind) UnmarshalJSON(data []byte) error {
	return unmarshalClosedEnum("OutcomeKind", data, ParseOutcomeKind, k)
}

// --- FallbackReason ---

const (
	fallbackInvalid uint8 = iota
	fallbackNone
	fallbackTimeout
	fallbackGuard
	fallbackLengthBudget
	fallbackProviderError
	fallbackCircuitOpen
	fallbackEmptyOutput
	fallbackModelUnconfigured
)

// FallbackReason records the closed anonymous cause when Composer falls back to deterministic baseline.
type FallbackReason struct{ value uint8 }

var (
	FallbackNone              = FallbackReason{value: fallbackNone}
	FallbackTimeout           = FallbackReason{value: fallbackTimeout}
	FallbackGuard             = FallbackReason{value: fallbackGuard}
	FallbackLengthBudget      = FallbackReason{value: fallbackLengthBudget}
	FallbackProviderError     = FallbackReason{value: fallbackProviderError}
	FallbackCircuitOpen       = FallbackReason{value: fallbackCircuitOpen}
	FallbackEmptyOutput       = FallbackReason{value: fallbackEmptyOutput}
	FallbackModelUnconfigured = FallbackReason{value: fallbackModelUnconfigured}
)

var fallbackReasonNames = [...]string{
	fallbackNone:              "none",
	fallbackTimeout:           "timeout",
	fallbackGuard:             "guard",
	fallbackLengthBudget:      "length_budget",
	fallbackProviderError:     "provider_error",
	fallbackCircuitOpen:       "circuit_open",
	fallbackEmptyOutput:       "empty_output",
	fallbackModelUnconfigured: "model_unconfigured",
}

func AllFallbackReasons() []FallbackReason {
	return []FallbackReason{
		FallbackNone,
		FallbackTimeout,
		FallbackGuard,
		FallbackLengthBudget,
		FallbackProviderError,
		FallbackCircuitOpen,
		FallbackEmptyOutput,
		FallbackModelUnconfigured,
	}
}

func ParseFallbackReason(raw string) (FallbackReason, bool) {
	norm := strings.ToLower(strings.TrimSpace(raw))
	for i := fallbackNone; i <= fallbackModelUnconfigured; i++ {
		if fallbackReasonNames[i] == norm {
			return FallbackReason{value: i}, true
		}
	}
	return FallbackReason{}, false
}

func (r FallbackReason) Valid() bool {
	return r.value >= fallbackNone && r.value <= fallbackModelUnconfigured
}
func (r FallbackReason) String() string {
	if !r.Valid() {
		return ""
	}
	return fallbackReasonNames[r.value]
}
func (r FallbackReason) MarshalJSON() ([]byte, error) {
	return marshalClosedEnum("FallbackReason", r.Valid(), r.String())
}
func (r *FallbackReason) UnmarshalJSON(data []byte) error {
	return unmarshalClosedEnum("FallbackReason", data, ParseFallbackReason, r)
}

// --- LengthStratum ---

const (
	stratumInvalid uint8 = iota
	stratumShort
	stratumMedium
	stratumLong
)

// LengthStratum stratifies draft length for Intent-to-Treat (ITT) reliability and quality metrics:
// short (< 80 runes), medium (80..240 runes), and long (> 240 runes).
type LengthStratum struct{ value uint8 }

var (
	StratumShort  = LengthStratum{value: stratumShort}
	StratumMedium = LengthStratum{value: stratumMedium}
	StratumLong   = LengthStratum{value: stratumLong}
)

var lengthStratumNames = [...]string{
	stratumShort:  "short",
	stratumMedium: "medium",
	stratumLong:   "long",
}

const (
	stratumShortMaxRunes  = 79
	stratumMediumMaxRunes = 240
)

func AllLengthStrata() []LengthStratum {
	return []LengthStratum{StratumShort, StratumMedium, StratumLong}
}

func ParseLengthStratum(raw string) (LengthStratum, bool) {
	norm := strings.ToLower(strings.TrimSpace(raw))
	for i := stratumShort; i <= stratumLong; i++ {
		if lengthStratumNames[i] == norm {
			return LengthStratum{value: i}, true
		}
	}
	return LengthStratum{}, false
}

// ClassifyLengthStratum maps text to StratumShort (< 80 runes), StratumMedium (80..240 runes),
// or StratumLong (> 240 runes) using LF-normalized trimmed rune count.
func ClassifyLengthStratum(text string) LengthStratum {
	n := utf8.RuneCountInString(strings.TrimSpace(normalizeLF(text)))
	switch {
	case n <= stratumShortMaxRunes:
		return StratumShort
	case n <= stratumMediumMaxRunes:
		return StratumMedium
	default:
		return StratumLong
	}
}

func (s LengthStratum) Valid() bool {
	return s.value >= stratumShort && s.value <= stratumLong
}
func (s LengthStratum) String() string {
	if !s.Valid() {
		return ""
	}
	return lengthStratumNames[s.value]
}
func (s LengthStratum) MarshalJSON() ([]byte, error) {
	return marshalClosedEnum("LengthStratum", s.Valid(), s.String())
}
func (s *LengthStratum) UnmarshalJSON(data []byte) error {
	return unmarshalClosedEnum("LengthStratum", data, ParseLengthStratum, s)
}

// --- SnippetSource ---

const (
	snippetSourceInvalid uint8 = iota
	snippetSourceTodoNotes
	snippetSourceProjectMemory
	snippetSourceProjectSummary
	snippetSourceThreadHistory
	snippetSourceExplicitContext
)

// SnippetSource identifies the local runtime origin of a Context Pack decoding snippet.
type SnippetSource struct{ value uint8 }

var (
	SourceTodoNotes       = SnippetSource{value: snippetSourceTodoNotes}
	SourceProjectMemory   = SnippetSource{value: snippetSourceProjectMemory}
	SourceProjectSummary  = SnippetSource{value: snippetSourceProjectSummary}
	SourceThreadHistory   = SnippetSource{value: snippetSourceThreadHistory}
	SourceExplicitContext = SnippetSource{value: snippetSourceExplicitContext}
)

var snippetSourceNames = [...]string{
	snippetSourceTodoNotes:       "todo_notes",
	snippetSourceProjectMemory:   "project_memory",
	snippetSourceProjectSummary:  "project_summary",
	snippetSourceThreadHistory:   "thread_history",
	snippetSourceExplicitContext: "explicit_context",
}

func AllSnippetSources() []SnippetSource {
	return []SnippetSource{
		SourceTodoNotes,
		SourceProjectMemory,
		SourceProjectSummary,
		SourceThreadHistory,
		SourceExplicitContext,
	}
}

func ParseSnippetSource(raw string) (SnippetSource, bool) {
	norm := strings.ToLower(strings.TrimSpace(raw))
	for i := snippetSourceTodoNotes; i <= snippetSourceExplicitContext; i++ {
		if snippetSourceNames[i] == norm {
			return SnippetSource{value: i}, true
		}
	}
	return SnippetSource{}, false
}

func (s SnippetSource) Valid() bool {
	return s.value >= snippetSourceTodoNotes && s.value <= snippetSourceExplicitContext
}
func (s SnippetSource) String() string {
	if !s.Valid() {
		return ""
	}
	return snippetSourceNames[s.value]
}
func (s SnippetSource) MarshalJSON() ([]byte, error) {
	return marshalClosedEnum("SnippetSource", s.Valid(), s.String())
}
func (s *SnippetSource) UnmarshalJSON(data []byte) error {
	return unmarshalClosedEnum("SnippetSource", data, ParseSnippetSource, s)
}

func normalizeLF(s string) string {
	s = strings.ReplaceAll(s, "\r\n", "\n")
	return strings.ReplaceAll(s, "\r", "\n")
}
