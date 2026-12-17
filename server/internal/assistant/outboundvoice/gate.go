// Package outboundvoice implements the server-side outbound voice gate for approval cards and reply suggestions.
//
//persona:layer library
package outboundvoice

import (
	"context"
	"encoding/json"
	"strings"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/voicelint"
)

var (
	// ErrAckRequired is returned (HTTP 400, code voice_lint_ack_required) when allowing a card with unresolved hard blocks without AckHardBlocks.
	ErrAckRequired = i18n.Err("assistant-outbound.voice_lint_ack_required")
	// ErrApprovedTextMismatch is returned (HTTP 409, code approved_text_mismatch) when ApprovedTextSHA256 does not match the effective outgoing text.
	ErrApprovedTextMismatch = i18n.Err("assistant-outbound.approved_text_mismatch")
	// ErrInvalidEditReason is returned (HTTP 400, code invalid_edit_reason) when EditReason is unknown or supplied on an unedited Allow / Dismiss.
	ErrInvalidEditReason = i18n.Err("assistant-outbound.invalid_edit_reason")
)

// ScrubIngress clears manager-owned voice-lint fields at untrusted interaction ingress points.
func ScrubIngress(ix *proto.Interaction) {
	if ix == nil {
		return
	}
	ix.LintReport = nil
	ix.DraftSHA256 = ""
}

// ShouldApplyStyleAndAutoFix reports whether style soft_hints and ZH mechanical auto-fixes apply to this outbound draft.
// Hard blocks run unconditionally on all outbound approval cards; style/auto-fix applies whenever the default identity
// is "user", any enabled SenderOption uses "user" identity, or the card came from the trusted node larkgate outward write.
func ShouldApplyStyleAndAutoFix(identity string, options []proto.SenderOption, fromLarkGate bool) bool {
	if identity == "user" || fromLarkGate {
		return true
	}
	for _, opt := range options {
		if !opt.Disabled && opt.Identity == proto.OutboundIdentityUser {
			return true
		}
	}
	return false
}

// NormalizeGateMode returns mode when valid, else OutboundVoiceGateModeOff.
func NormalizeGateMode(mode proto.OutboundVoiceGateMode) proto.OutboundVoiceGateMode {
	if mode.Valid() {
		return mode
	}
	return proto.OutboundVoiceGateModeOff
}

// ParseGateMode parses a raw string ("off", "advisory", or "strict") into an OutboundVoiceGateMode.
func ParseGateMode(raw string) (proto.OutboundVoiceGateMode, bool) {
	m := proto.OutboundVoiceGateMode(strings.TrimSpace(raw))
	if !m.Valid() {
		return "", false
	}
	return m, true
}

// ResolveGateMode resolves the effective outbound voice gate mode from saved settings,
// falling back to manager.json's assistant.outbound_voice_gate, then "off".
func ResolveGateMode(saved *proto.OutboundVoiceGateMode, fallback proto.OutboundVoiceGateMode) proto.OutboundVoiceGateMode {
	if saved != nil && saved.Valid() {
		return *saved
	}
	return NormalizeGateMode(fallback)
}

// WireGateMode returns the compact wire representation propagated on proto.AssistantLark:
// omitted ("") when "off" or unset, otherwise "advisory" or "strict".
func WireGateMode(mode proto.OutboundVoiceGateMode) proto.OutboundVoiceGateMode {
	m := NormalizeGateMode(mode)
	if m == proto.OutboundVoiceGateModeOff {
		return ""
	}
	return m
}

// ApplyModeToWireReport projects a raw calibrated VoiceLintReport into the client wire report for mode:
//   - "off": nil
//   - "advisory": every HardBlock is moved into SoftHints (HardBlocks == nil) so clients show only a non-blocking disclosure
//   - "strict": returns a clone preserving high-precision HardBlocks
//
// Telemetry-only Observations are always stripped in every mode so approval cards never render observation-only hits.
func ApplyModeToWireReport(mode proto.OutboundVoiceGateMode, raw *proto.VoiceLintReport) *proto.VoiceLintReport {
	m := NormalizeGateMode(mode)
	if m == proto.OutboundVoiceGateModeOff || raw == nil {
		return nil
	}
	if m == proto.OutboundVoiceGateModeStrict {
		cloned := CloneLintReport(raw)
		if cloned == nil {
			return nil
		}
		cloned.Observations = nil
		return nonEmptyReport(*cloned)
	}
	out := proto.VoiceLintReport{Lang: raw.Lang}
	if len(raw.HardBlocks) > 0 || len(raw.SoftHints) > 0 {
		out.SoftHints = make([]proto.VoiceLintSoftHint, 0, len(raw.HardBlocks)+len(raw.SoftHints))
		for _, hb := range raw.HardBlocks {
			out.SoftHints = append(out.SoftHints, proto.VoiceLintSoftHint{
				Code: proto.VoiceLintSoftHintCode(hb.Code),
				Msg:  formatDowngradedHardBlockMsg(hb),
			})
		}
		out.SoftHints = append(out.SoftHints, raw.SoftHints...)
	}
	if len(raw.AutoFixes) > 0 {
		out.AutoFixes = append([]proto.VoiceAutoFixCode(nil), raw.AutoFixes...)
	}
	return nonEmptyReport(out)
}

func formatDowngradedHardBlockMsg(hb proto.VoiceLintHardBlock) string {
	msg := strings.TrimSpace(hb.Msg)
	src := strings.TrimSpace(hb.SourceClause)
	out := strings.TrimSpace(hb.OutClause)
	if src != "" && out != "" {
		suffix := src + " -> " + out
		if msg == "" {
			return suffix
		}
		return msg + " (" + suffix + ")"
	}
	if msg != "" {
		return msg
	}
	if out != "" {
		return out
	}
	return string(hb.Code)
}

// TelemetryLintReport selects the undistorted raw report for sent_as_user.lint_hits telemetry,
// falling back to wire when raw is absent (for example on older durable cards).
func TelemetryLintReport(raw, wire *proto.VoiceLintReport) *proto.VoiceLintReport {
	if raw != nil {
		return CloneLintReport(raw)
	}
	return CloneLintReport(wire)
}

// TelemetryLintReportForCard selects the undistorted raw report for sent_as_user.lint_hits
// telemetry. When composeAnnotated is true, wire carries UI-only compose annotations (such as the
// collapsed original draft or group-review/dialect hints), so nil raw MUST NOT fall back to wire.
func TelemetryLintReportForCard(raw, wire *proto.VoiceLintReport, composeAnnotated bool) *proto.VoiceLintReport {
	if composeAnnotated {
		return CloneLintReport(raw)
	}
	return TelemetryLintReport(raw, wire)
}

// RawNodeLintReport returns the undistorted raw lint report for a resolved node outward card so
// advisory-mode telemetry preserves original calibrated HardBlocks in sent_as_user.lint_hits.
func RawNodeLintReport(mode proto.OutboundVoiceGateMode, ix proto.Interaction) *proto.VoiceLintReport {
	if NormalizeGateMode(mode) == proto.OutboundVoiceGateModeAdvisory &&
		ix.Kind == proto.IxPermission && ix.OutwardWrite && strings.TrimSpace(ix.EditableText) != "" {
		return nonEmptyReport(voicelint.LintMessage(ix.EditableText))
	}
	return CloneLintReport(ix.LintReport)
}

// HasHardBlocks reports whether standalone outbound text triggers any hard-block rule in strict mode
// so auto-send fast paths fail closed into manual review. Always false in "off" and "advisory" modes.
func HasHardBlocks(mode proto.OutboundVoiceGateMode, text string) bool {
	return HasHardBlocksWithSource(mode, text, "")
}

// HasHardBlocksWithSource reports whether outbound text triggers any hard-block rule in strict mode
// (including source-anchored polarity and fact guards when sourceFacts is non-empty)
// so auto-send fast paths fail closed into manual review. Always false in "off" and "advisory" modes.
func HasHardBlocksWithSource(mode proto.OutboundVoiceGateMode, text, sourceFacts string) bool {
	if NormalizeGateMode(mode) != proto.OutboundVoiceGateModeStrict || strings.TrimSpace(text) == "" {
		return false
	}
	opts := []voicelint.Option{voicelint.WithHardBlocksOnly()}
	if strings.TrimSpace(sourceFacts) != "" {
		opts = append(opts, voicelint.WithSource(sourceFacts), voicelint.WithSourceOnlyFacts())
	}
	return len(voicelint.LintMessage(text, opts...).HardBlocks) > 0
}

// AutoFixMessageSendRaw applies zero-semantic-risk mechanical formatting fixes to raw message_send text
// before freezing the approval card when mode is enabled ("advisory" or "strict") and user-voice policy applies.
// Always a no-op in "off" mode. Never call this after owner approval.
func AutoFixMessageSendRaw(mode proto.OutboundVoiceGateMode, rawText, identity string, options []proto.SenderOption) (string, []proto.VoiceAutoFixCode) {
	if NormalizeGateMode(mode) == proto.OutboundVoiceGateModeOff || !ShouldApplyStyleAndAutoFix(identity, options, false) {
		return rawText, nil
	}
	return voicelint.AutoFixMessage(rawText)
}

// LintMessageSend computes the wire VoiceLintReport, raw telemetry VoiceLintReport, and canonical DraftSHA256
// for a frozen message_send draft under mode.
func LintMessageSend(mode proto.OutboundVoiceGateMode, editableText, sourceFacts, identity string, options []proto.SenderOption, autoFixes []proto.VoiceAutoFixCode) (wireReport, rawReport *proto.VoiceLintReport, draftSHA string) {
	return LintMessageSendBrief(mode, editableText, sourceFacts, "", false, identity, options, autoFixes)
}

// LintMessageSendBrief computes the wire VoiceLintReport, raw telemetry VoiceLintReport, and canonical DraftSHA256
// for a frozen message_send draft using optional structured brief controls (sourceFacts, msgType, allowLong).
// In "off" mode, voicelint does not run and both reports are nil while DraftSHA256 is still computed.
func LintMessageSendBrief(mode proto.OutboundVoiceGateMode, editableText, sourceFacts, msgType string, allowLong bool, identity string, options []proto.SenderOption, autoFixes []proto.VoiceAutoFixCode) (wireReport, rawReport *proto.VoiceLintReport, draftSHA string) {
	draftSHA = voicelint.DraftSHA256(editableText)
	m := NormalizeGateMode(mode)
	if m == proto.OutboundVoiceGateModeOff {
		return nil, nil, draftSHA
	}
	var opts []voicelint.Option
	if strings.TrimSpace(sourceFacts) != "" {
		opts = append(opts, voicelint.WithSource(sourceFacts), voicelint.WithSourceOnlyFacts())
	}
	if mt := strings.TrimSpace(msgType); mt != "" {
		opts = append(opts, voicelint.WithMsgType(mt))
	}
	if allowLong {
		opts = append(opts, voicelint.WithAllowLong(true))
	}
	if !ShouldApplyStyleAndAutoFix(identity, options, false) {
		opts = append(opts, voicelint.WithHardBlocksOnly())
	}
	rep := voicelint.LintMessage(editableText, opts...)
	if len(autoFixes) > 0 {
		rep.AutoFixes = append([]proto.VoiceAutoFixCode(nil), autoFixes...)
	}
	raw := nonEmptyReport(rep)
	return ApplyModeToWireReport(m, raw), raw, draftSHA
}

// PrepareNodeInteraction scrubs untrusted ingress lint metadata, computes canonical DraftSHA256 for trusted
// node outward-write permission cards, and runs LINT-ONLY voice checks when mode is enabled ("advisory" or "strict").
// It NEVER mutates ix.EditableText so node command splicing stays intact.
func PrepareNodeInteraction(mode proto.OutboundVoiceGateMode, ix *proto.Interaction, lang i18n.Lang) {
	if ix == nil {
		return
	}
	ScrubIngress(ix)
	if ix.Kind != proto.IxPermission || !ix.OutwardWrite || strings.TrimSpace(ix.EditableText) == "" {
		return
	}
	ix.DraftSHA256 = voicelint.DraftSHA256(ix.EditableText)
	m := NormalizeGateMode(mode)
	if m == proto.OutboundVoiceGateModeOff {
		return
	}
	rep := voicelint.LintMessage(ix.EditableText)
	ix.LintReport = ApplyModeToWireReport(m, nonEmptyReport(rep))
	if ix.HasVoiceLintHardBlocks() {
		ix.Summary = PrependHardBlockSummary(lang, ix.Summary, ix.LintReport)
	}
}

// LintInboxReply lints an Inbox reply suggestion or on-demand draft under mode and returns its wire report.
// Returns nil in "off" mode; downgrades HardBlocks to SoftHints in "advisory" mode.
func LintInboxReply(mode proto.OutboundVoiceGateMode, text, incomingContext, ownerInstruction string) *proto.VoiceLintReport {
	wire, _ := LintInboxReplyReports(mode, text, incomingContext, ownerInstruction)
	return wire
}

// LintInboxReplyReports lints an Inbox reply suggestion or on-demand draft under mode, returning both the
// client-facing wire report (downgraded in "advisory" mode) and the undistorted raw report for sent_as_user telemetry.
// Another party's incoming message (incomingContext) is intentionally NOT passed as a factual source
// so answering someone's question with new times, statuses, or declines never triggers false hard blocks;
// only an explicit owner-authored instruction anchors source-fact polarity/number checks, while
// unprompted-commitment and style/language checks always run when enabled.
func LintInboxReplyReports(mode proto.OutboundVoiceGateMode, text, incomingContext, ownerInstruction string) (wireReport, rawReport *proto.VoiceLintReport) {
	_ = incomingContext
	m := NormalizeGateMode(mode)
	if m == proto.OutboundVoiceGateModeOff || strings.TrimSpace(text) == "" {
		return nil, nil
	}
	var opts []voicelint.Option
	if ins := strings.TrimSpace(ownerInstruction); ins != "" {
		opts = append(opts, voicelint.WithSource(ins), voicelint.WithSourceOnlyFacts())
	}
	raw := nonEmptyReport(voicelint.LintMessage(text, opts...))
	return ApplyModeToWireReport(m, raw), raw
}

// HardBlockSummaryLine formats a concise localized N-1 fallback warning line for clients that do not render LintReport.
func HardBlockSummaryLine(lang i18n.Lang, report *proto.VoiceLintReport) string {
	if report == nil || len(report.HardBlocks) == 0 {
		return ""
	}
	first := strings.TrimSpace(report.HardBlocks[0].Msg)
	if first == "" {
		first = string(report.HardBlocks[0].Code)
	}
	return i18n.T(lang, "assistant-outbound.voice_lint_hard_block_warning", i18n.Args{
		"count":   len(report.HardBlocks),
		"summary": first,
	})
}

// PrependHardBlockSummary prepends the localized N-1 hard-block warning line to summary when report has hard blocks.
func PrependHardBlockSummary(lang i18n.Lang, summary string, report *proto.VoiceLintReport) string {
	warn := HardBlockSummaryLine(lang, report)
	if warn == "" {
		return summary
	}
	if strings.HasPrefix(summary, warn) {
		return summary
	}
	if strings.TrimSpace(summary) == "" {
		return warn
	}
	return warn + "\n\n" + summary
}

type sourceFactsCtxKey struct{}

// WithSourceFacts attaches optional source_facts to ctx for one-shot prepared cards.
func WithSourceFacts(ctx context.Context, sourceFacts string) context.Context {
	if strings.TrimSpace(sourceFacts) == "" {
		return ctx
	}
	return context.WithValue(ctx, sourceFactsCtxKey{}, sourceFacts)
}

// SourceFactsFromContext retrieves source_facts attached by WithSourceFacts, or "".
func SourceFactsFromContext(ctx context.Context) string {
	if ctx == nil {
		return ""
	}
	s, _ := ctx.Value(sourceFactsCtxKey{}).(string)
	return s
}

// DurableSourceFacts extracts the optional source_facts field from durable message_send metadata JSON.
func DurableSourceFacts(meta json.RawMessage) string {
	if len(meta) == 0 {
		return ""
	}
	var m struct {
		SourceFacts string `json:"source_facts"`
	}
	if json.Unmarshal(meta, &m) != nil {
		return ""
	}
	return m.SourceFacts
}

// ValidateVoiceGateResolution enforces edit_reason validity, immutable ApprovedTextSHA256 binding, and
// explicit hard-block acknowledgement (or edit-to-fix re-lint) before an outbound approval card is resolved.
func ValidateVoiceGateResolution(ix proto.Interaction, r proto.Resolution, sourceFacts string) error {
	if r.EditReason != "" {
		if !r.EditReason.Valid() {
			return ErrInvalidEditReason
		}
		if ix.Kind != proto.IxPermission || r.Dismiss || r.Cancel || r.Allow == nil {
			return ErrInvalidEditReason
		}
		if *r.Allow {
			edited := r.EditedText != "" && normalizeLineEndings(r.EditedText) != normalizeLineEndings(ix.EditableText)
			if !edited {
				return ErrInvalidEditReason
			}
		}
	}

	if r.Dismiss || r.Cancel || r.Allow == nil || !*r.Allow {
		return nil
	}

	effectiveText := ix.EditableText
	edited := false
	if r.EditedText != "" {
		effectiveText = r.EditedText
		edited = normalizeLineEndings(r.EditedText) != normalizeLineEndings(ix.EditableText)
	}

	if sha := strings.TrimSpace(r.ApprovedTextSHA256); sha != "" {
		if ix.EditableText == "" && ix.DraftSHA256 == "" {
			return ErrApprovedTextMismatch
		}
		want := voicelint.DraftSHA256(effectiveText)
		if !edited && ix.DraftSHA256 != "" {
			want = ix.DraftSHA256
		}
		if !strings.EqualFold(sha, want) {
			return ErrApprovedTextMismatch
		}
	}

	if ix.HasVoiceLintHardBlocks() {
		if !edited {
			if !r.AckHardBlocks {
				return ErrAckRequired
			}
			return nil
		}
		var opts []voicelint.Option
		opts = append(opts, voicelint.WithHardBlocksOnly())
		if strings.TrimSpace(sourceFacts) != "" {
			opts = append(opts, voicelint.WithSource(sourceFacts), voicelint.WithSourceOnlyFacts())
		}
		relint := voicelint.LintMessage(r.EditedText, opts...)
		if len(relint.HardBlocks) > 0 && !r.AckHardBlocks {
			return ErrAckRequired
		}
	}

	return nil
}

func nonEmptyReport(rep proto.VoiceLintReport) *proto.VoiceLintReport {
	if len(rep.HardBlocks) == 0 && len(rep.SoftHints) == 0 && len(rep.AutoFixes) == 0 && len(rep.Observations) == 0 {
		return nil
	}
	return &rep
}

func normalizeLineEndings(s string) string {
	s = strings.ReplaceAll(s, "\r\n", "\n")
	return strings.ReplaceAll(s, "\r", "\n")
}
