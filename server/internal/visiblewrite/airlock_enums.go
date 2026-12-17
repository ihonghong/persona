package visiblewrite

import (
	"encoding/json"
	"fmt"
	"strings"
)

func marshalClosedEnum(typeName string, valid bool, wire string) ([]byte, error) {
	if !valid {
		return nil, fmt.Errorf("visiblewrite: cannot marshal invalid %s", typeName)
	}
	return json.Marshal(wire)
}

func unmarshalClosedEnum[T any](typeName string, data []byte, parse func(string) (T, bool), dst *T) error {
	var raw string
	if err := json.Unmarshal(data, &raw); err != nil {
		return fmt.Errorf("visiblewrite: decode %s: %w", typeName, err)
	}
	parsed, ok := parse(raw)
	if !ok {
		return fmt.Errorf("visiblewrite: unknown %s %q", typeName, raw)
	}
	*dst = parsed
	return nil
}

// --- Channel ---

const (
	channelInvalid uint8 = iota
	channelIM
	channelEmail
	channelDoc
	channelCodeReview
	channelChannelReply
	channelWebPublish
	channelGeneric
)

// Channel classifies the outbound delivery surface for an airlock Envelope.
type Channel struct{ value uint8 }

var (
	ChannelIM           = Channel{value: channelIM}
	ChannelEmail        = Channel{value: channelEmail}
	ChannelDoc          = Channel{value: channelDoc}
	ChannelCodeReview   = Channel{value: channelCodeReview}
	ChannelChannelReply = Channel{value: channelChannelReply}
	ChannelWebPublish   = Channel{value: channelWebPublish}
	ChannelGeneric      = Channel{value: channelGeneric}
)

var channelNames = [...]string{
	channelIM:           "im",
	channelEmail:        "email",
	channelDoc:          "doc",
	channelCodeReview:   "code_review",
	channelChannelReply: "channel_reply",
	channelWebPublish:   "web_publish",
	channelGeneric:      "generic",
}

func AllChannels() []Channel {
	return []Channel{ChannelIM, ChannelEmail, ChannelDoc, ChannelCodeReview, ChannelChannelReply, ChannelWebPublish, ChannelGeneric}
}

func ParseChannel(raw string) (Channel, bool) {
	norm := strings.ToLower(strings.TrimSpace(raw))
	for i := channelIM; i <= channelGeneric; i++ {
		if channelNames[i] == norm {
			return Channel{value: i}, true
		}
	}
	return Channel{}, false
}

func (c Channel) Valid() bool { return c.value >= channelIM && c.value <= channelGeneric }
func (c Channel) String() string {
	if !c.Valid() {
		return ""
	}
	return channelNames[c.value]
}
func (c Channel) MarshalJSON() ([]byte, error) {
	return marshalClosedEnum("Channel", c.Valid(), c.String())
}
func (c *Channel) UnmarshalJSON(data []byte) error {
	return unmarshalClosedEnum("Channel", data, ParseChannel, c)
}

// --- Origin ---

const (
	originInvalid uint8 = iota
	originMain
	originLeader
	originInboxAgent
	originDesktop
	originAPI
	originBotGroup
	originNodeCLI
)

// Origin identifies which subsystem or conversation role produced an outbound draft.
type Origin struct{ value uint8 }

var (
	OriginMain       = Origin{value: originMain}
	OriginLeader     = Origin{value: originLeader}
	OriginInboxAgent = Origin{value: originInboxAgent}
	OriginDesktop    = Origin{value: originDesktop}
	OriginAPI        = Origin{value: originAPI}
	OriginBotGroup   = Origin{value: originBotGroup}
	OriginNodeCLI    = Origin{value: originNodeCLI}
)

var originNames = [...]string{
	originMain:       "main",
	originLeader:     "leader",
	originInboxAgent: "inbox_agent",
	originDesktop:    "desktop",
	originAPI:        "api",
	originBotGroup:   "bot_group",
	originNodeCLI:    "node_cli",
}

func AllOrigins() []Origin {
	return []Origin{OriginMain, OriginLeader, OriginInboxAgent, OriginDesktop, OriginAPI, OriginBotGroup, OriginNodeCLI}
}

func ParseOrigin(raw string) (Origin, bool) {
	norm := strings.ToLower(strings.TrimSpace(raw))
	for i := originMain; i <= originNodeCLI; i++ {
		if originNames[i] == norm {
			return Origin{value: i}, true
		}
	}
	return Origin{}, false
}

func (o Origin) Valid() bool { return o.value >= originMain && o.value <= originNodeCLI }
func (o Origin) String() string {
	if !o.Valid() {
		return ""
	}
	return originNames[o.value]
}
func (o Origin) MarshalJSON() ([]byte, error) {
	return marshalClosedEnum("Origin", o.Valid(), o.String())
}
func (o *Origin) UnmarshalJSON(data []byte) error {
	return unmarshalClosedEnum("Origin", data, ParseOrigin, o)
}

// --- PrivacyScope ---

const (
	privacyInvalid uint8 = iota
	privacyOwnerPrivate
	privacyInternalWorkspace
	privacyExternalShared
	privacyPublic
)

// PrivacyScope classifies the visibility boundary of the destination where an outbound write lands.
type PrivacyScope struct{ value uint8 }

var (
	PrivacyOwnerPrivate      = PrivacyScope{value: privacyOwnerPrivate}
	PrivacyInternalWorkspace = PrivacyScope{value: privacyInternalWorkspace}
	PrivacyExternalShared    = PrivacyScope{value: privacyExternalShared}
	PrivacyPublic            = PrivacyScope{value: privacyPublic}
)

var privacyScopeNames = [...]string{
	privacyOwnerPrivate:      "owner_private",
	privacyInternalWorkspace: "internal_workspace",
	privacyExternalShared:    "external_shared",
	privacyPublic:            "public",
}

func AllPrivacyScopes() []PrivacyScope {
	return []PrivacyScope{PrivacyOwnerPrivate, PrivacyInternalWorkspace, PrivacyExternalShared, PrivacyPublic}
}

func ParsePrivacyScope(raw string) (PrivacyScope, bool) {
	norm := strings.ToLower(strings.TrimSpace(raw))
	for i := privacyOwnerPrivate; i <= privacyPublic; i++ {
		if privacyScopeNames[i] == norm {
			return PrivacyScope{value: i}, true
		}
	}
	return PrivacyScope{}, false
}

func (p PrivacyScope) Valid() bool { return p.value >= privacyOwnerPrivate && p.value <= privacyPublic }
func (p PrivacyScope) IsExternal() bool {
	return p.value == privacyExternalShared || p.value == privacyPublic
}
func (p PrivacyScope) IsMoreRestrictiveThan(other PrivacyScope) bool {
	return p.Valid() && other.Valid() && p.value < other.value
}
func (p PrivacyScope) String() string {
	if !p.Valid() {
		return ""
	}
	return privacyScopeNames[p.value]
}
func (p PrivacyScope) MarshalJSON() ([]byte, error) {
	return marshalClosedEnum("PrivacyScope", p.Valid(), p.String())
}
func (p *PrivacyScope) UnmarshalJSON(data []byte) error {
	return unmarshalClosedEnum("PrivacyScope", data, ParsePrivacyScope, p)
}

// --- AudienceRegister ---

const (
	audienceRegisterInvalid uint8 = iota
	audienceRegisterEngineer
	audienceRegisterExecutive
)

// AudienceRegister classifies whether the recipient expects full technical symbol preservation
// (RegisterEngineer) or management-level summary where internal identifiers may be omitted while
// still forbidding invented or mutated symbols (RegisterExecutive).
type AudienceRegister struct{ value uint8 }

var (
	RegisterEngineer  = AudienceRegister{value: audienceRegisterEngineer}
	RegisterExecutive = AudienceRegister{value: audienceRegisterExecutive}
)

var audienceRegisterNames = [...]string{
	audienceRegisterEngineer:  "engineer",
	audienceRegisterExecutive: "executive",
}

func AllAudienceRegisters() []AudienceRegister {
	return []AudienceRegister{RegisterEngineer, RegisterExecutive}
}

func ParseAudienceRegister(raw string) (AudienceRegister, bool) {
	norm := strings.ToLower(strings.TrimSpace(raw))
	for i := audienceRegisterEngineer; i <= audienceRegisterExecutive; i++ {
		if audienceRegisterNames[i] == norm {
			return AudienceRegister{value: i}, true
		}
	}
	return AudienceRegister{}, false
}

func (r AudienceRegister) Valid() bool {
	return r.value == audienceRegisterEngineer || r.value == audienceRegisterExecutive
}
func (r AudienceRegister) String() string {
	if !r.Valid() {
		return ""
	}
	return audienceRegisterNames[r.value]
}
func (r AudienceRegister) MarshalJSON() ([]byte, error) {
	return marshalClosedEnum("AudienceRegister", r.Valid(), r.String())
}
func (r *AudienceRegister) UnmarshalJSON(data []byte) error {
	return unmarshalClosedEnum("AudienceRegister", data, ParseAudienceRegister, r)
}

// --- SlotKind ---

const (
	slotKindInvalid uint8 = iota
	slotKindEntityRef
	slotKindMention
	slotKindLink
)

// SlotKind distinguishes authorized entity, mention, and link slots in a SlotTable.
type SlotKind struct{ value uint8 }

var (
	SlotEntityRef = SlotKind{value: slotKindEntityRef}
	SlotMention   = SlotKind{value: slotKindMention}
	SlotLink      = SlotKind{value: slotKindLink}
)

var slotKindNames = [...]string{
	slotKindEntityRef: "entity_ref",
	slotKindMention:   "mention",
	slotKindLink:      "link",
}

func AllSlotKinds() []SlotKind { return []SlotKind{SlotEntityRef, SlotMention, SlotLink} }

func ParseSlotKind(raw string) (SlotKind, bool) {
	norm := strings.ToLower(strings.TrimSpace(raw))
	for i := slotKindEntityRef; i <= slotKindLink; i++ {
		if slotKindNames[i] == norm {
			return SlotKind{value: i}, true
		}
	}
	return SlotKind{}, false
}

func (k SlotKind) Valid() bool {
	return k.value >= slotKindEntityRef && k.value <= slotKindLink
}
func (k SlotKind) String() string {
	if !k.Valid() {
		return ""
	}
	return slotKindNames[k.value]
}
func (k SlotKind) MarshalJSON() ([]byte, error) {
	return marshalClosedEnum("SlotKind", k.Valid(), k.String())
}
func (k *SlotKind) UnmarshalJSON(data []byte) error {
	return unmarshalClosedEnum("SlotKind", data, ParseSlotKind, k)
}

// --- DiagnosticCode ---

const (
	diagInvalid uint8 = iota
	diagMissingContext
	diagUnclearAsk
	diagUnresolvedReference
	diagUnauthorizedEntityScope
	diagDangerousURLScheme
	diagInvisibleControlChars
	diagPayloadHashMismatch
	diagUnauthorizedSlot
	diagUnauthorizedFreeTextURL
	diagUnauthorizedFreeTextMention
	diagRawNativeTag
	diagASCIISymbolMutated
	diagASCIISymbolDropped
)

// DiagnosticCode is a closed anonymous diagnostic identifier emitted during deterministic airlock
// preparation or composed-output validation.
type DiagnosticCode struct{ value uint8 }

var (
	DiagMissingContext              = DiagnosticCode{value: diagMissingContext}
	DiagUnclearAsk                  = DiagnosticCode{value: diagUnclearAsk}
	DiagUnresolvedReference         = DiagnosticCode{value: diagUnresolvedReference}
	DiagUnauthorizedEntityScope     = DiagnosticCode{value: diagUnauthorizedEntityScope}
	DiagDangerousURLScheme          = DiagnosticCode{value: diagDangerousURLScheme}
	DiagInvisibleControlChars       = DiagnosticCode{value: diagInvisibleControlChars}
	DiagPayloadHashMismatch         = DiagnosticCode{value: diagPayloadHashMismatch}
	DiagUnauthorizedSlot            = DiagnosticCode{value: diagUnauthorizedSlot}
	DiagUnauthorizedFreeTextURL     = DiagnosticCode{value: diagUnauthorizedFreeTextURL}
	DiagUnauthorizedFreeTextMention = DiagnosticCode{value: diagUnauthorizedFreeTextMention}
	DiagRawNativeTag                = DiagnosticCode{value: diagRawNativeTag}
	DiagASCIISymbolMutated          = DiagnosticCode{value: diagASCIISymbolMutated}
	DiagASCIISymbolDropped          = DiagnosticCode{value: diagASCIISymbolDropped}
)

var diagCodeNames = [...]string{
	diagMissingContext:              "missing_context",
	diagUnclearAsk:                  "unclear_ask",
	diagUnresolvedReference:         "unresolved_reference",
	diagUnauthorizedEntityScope:     "unauthorized_entity_scope",
	diagDangerousURLScheme:          "dangerous_url_scheme",
	diagInvisibleControlChars:       "invisible_control_chars",
	diagPayloadHashMismatch:         "payload_hash_mismatch",
	diagUnauthorizedSlot:            "unauthorized_slot",
	diagUnauthorizedFreeTextURL:     "unauthorized_free_text_url",
	diagUnauthorizedFreeTextMention: "unauthorized_free_text_mention",
	diagRawNativeTag:                "raw_native_tag",
	diagASCIISymbolMutated:          "ascii_symbol_mutated",
	diagASCIISymbolDropped:          "ascii_symbol_dropped",
}

func AllDiagnosticCodes() []DiagnosticCode {
	return []DiagnosticCode{
		DiagMissingContext,
		DiagUnclearAsk,
		DiagUnresolvedReference,
		DiagUnauthorizedEntityScope,
		DiagDangerousURLScheme,
		DiagInvisibleControlChars,
		DiagPayloadHashMismatch,
		DiagUnauthorizedSlot,
		DiagUnauthorizedFreeTextURL,
		DiagUnauthorizedFreeTextMention,
		DiagRawNativeTag,
		DiagASCIISymbolMutated,
		DiagASCIISymbolDropped,
	}
}

func ParseDiagnosticCode(raw string) (DiagnosticCode, bool) {
	norm := strings.ToLower(strings.TrimSpace(raw))
	for i := diagMissingContext; i <= diagASCIISymbolDropped; i++ {
		if diagCodeNames[i] == norm {
			return DiagnosticCode{value: i}, true
		}
	}
	return DiagnosticCode{}, false
}

func (d DiagnosticCode) Valid() bool {
	return d.value >= diagMissingContext && d.value <= diagASCIISymbolDropped
}
func (d DiagnosticCode) String() string {
	if !d.Valid() {
		return ""
	}
	return diagCodeNames[d.value]
}
func (d DiagnosticCode) MarshalJSON() ([]byte, error) {
	return marshalClosedEnum("DiagnosticCode", d.Valid(), d.String())
}
func (d *DiagnosticCode) UnmarshalJSON(data []byte) error {
	return unmarshalClosedEnum("DiagnosticCode", data, ParseDiagnosticCode, d)
}

// --- Communication Intent Value Enums ---

const (
	intentPurposeInvalid uint8 = iota
	intentPurposeInform
	intentPurposeAsk
	intentPurposeReview
	intentPurposeSignoff
	intentPurposeProposalReview
)

// IntentPurpose is an optional closed-set communication purpose tag.
type IntentPurpose struct{ value uint8 }

var (
	PurposeInform         = IntentPurpose{value: intentPurposeInform}
	PurposeAsk            = IntentPurpose{value: intentPurposeAsk}
	PurposeReview         = IntentPurpose{value: intentPurposeReview}
	PurposeSignoff        = IntentPurpose{value: intentPurposeSignoff}
	PurposeProposalReview = IntentPurpose{value: intentPurposeProposalReview}
)

var intentPurposeNames = [...]string{
	intentPurposeInform:         "inform",
	intentPurposeAsk:            "ask",
	intentPurposeReview:         "review",
	intentPurposeSignoff:        "signoff",
	intentPurposeProposalReview: "proposal_review",
}

func AllIntentPurposes() []IntentPurpose {
	return []IntentPurpose{PurposeInform, PurposeAsk, PurposeReview, PurposeSignoff, PurposeProposalReview}
}

func ParseIntentPurpose(raw string) (IntentPurpose, bool) {
	norm := strings.ToLower(strings.TrimSpace(raw))
	for i := intentPurposeInform; i <= intentPurposeProposalReview; i++ {
		if intentPurposeNames[i] == norm {
			return IntentPurpose{value: i}, true
		}
	}
	return IntentPurpose{}, false
}

func (p IntentPurpose) Valid() bool {
	return p.value >= intentPurposeInform && p.value <= intentPurposeProposalReview
}
func (p IntentPurpose) String() string {
	if !p.Valid() {
		return ""
	}
	return intentPurposeNames[p.value]
}
func (p IntentPurpose) MarshalJSON() ([]byte, error) {
	return marshalClosedEnum("IntentPurpose", p.Valid(), p.String())
}
func (p *IntentPurpose) UnmarshalJSON(data []byte) error {
	return unmarshalClosedEnum("IntentPurpose", data, ParseIntentPurpose, p)
}

const (
	epistemicInvalid uint8 = iota
	epistemicObserved
	epistemicReported
	epistemicInferred
	epistemicPlanned
	epistemicUnknown
)

// EpistemicStatus is an optional inert metadata enum classifying how a Fact is known.
type EpistemicStatus struct{ value uint8 }

var (
	EpistemicObserved = EpistemicStatus{value: epistemicObserved}
	EpistemicReported = EpistemicStatus{value: epistemicReported}
	EpistemicInferred = EpistemicStatus{value: epistemicInferred}
	EpistemicPlanned  = EpistemicStatus{value: epistemicPlanned}
	EpistemicUnknown  = EpistemicStatus{value: epistemicUnknown}
)

var epistemicNames = [...]string{
	epistemicObserved: "observed",
	epistemicReported: "reported",
	epistemicInferred: "inferred",
	epistemicPlanned:  "planned",
	epistemicUnknown:  "unknown",
}

func AllEpistemicStatuses() []EpistemicStatus {
	return []EpistemicStatus{EpistemicObserved, EpistemicReported, EpistemicInferred, EpistemicPlanned, EpistemicUnknown}
}

func ParseEpistemicStatus(raw string) (EpistemicStatus, bool) {
	norm := strings.ToLower(strings.TrimSpace(raw))
	for i := epistemicObserved; i <= epistemicUnknown; i++ {
		if epistemicNames[i] == norm {
			return EpistemicStatus{value: i}, true
		}
	}
	return EpistemicStatus{}, false
}

func (e EpistemicStatus) Valid() bool {
	return e.value >= epistemicObserved && e.value <= epistemicUnknown
}
func (e EpistemicStatus) String() string {
	if !e.Valid() {
		return ""
	}
	return epistemicNames[e.value]
}
func (e EpistemicStatus) MarshalJSON() ([]byte, error) {
	return marshalClosedEnum("EpistemicStatus", e.Valid(), e.String())
}
func (e *EpistemicStatus) UnmarshalJSON(data []byte) error {
	return unmarshalClosedEnum("EpistemicStatus", data, ParseEpistemicStatus, e)
}

const (
	disclosureInvalid uint8 = iota
	disclosureOwnerOnly
	disclosureInternalWorkspace
	disclosureExternalAllowed
)

// DisclosureScope is an optional inert metadata enum tagging intended fact visibility.
type DisclosureScope struct{ value uint8 }

var (
	DisclosureOwnerOnly         = DisclosureScope{value: disclosureOwnerOnly}
	DisclosureInternalWorkspace = DisclosureScope{value: disclosureInternalWorkspace}
	DisclosureExternalAllowed   = DisclosureScope{value: disclosureExternalAllowed}
)

var disclosureNames = [...]string{
	disclosureOwnerOnly:         "owner_only",
	disclosureInternalWorkspace: "internal_workspace",
	disclosureExternalAllowed:   "external_allowed",
}

func AllDisclosureScopes() []DisclosureScope {
	return []DisclosureScope{DisclosureOwnerOnly, DisclosureInternalWorkspace, DisclosureExternalAllowed}
}

func ParseDisclosureScope(raw string) (DisclosureScope, bool) {
	norm := strings.ToLower(strings.TrimSpace(raw))
	for i := disclosureOwnerOnly; i <= disclosureExternalAllowed; i++ {
		if disclosureNames[i] == norm {
			return DisclosureScope{value: i}, true
		}
	}
	return DisclosureScope{}, false
}

func (d DisclosureScope) Valid() bool {
	return d.value >= disclosureOwnerOnly && d.value <= disclosureExternalAllowed
}
func (d DisclosureScope) String() string {
	if !d.Valid() {
		return ""
	}
	return disclosureNames[d.value]
}
func (d DisclosureScope) MarshalJSON() ([]byte, error) {
	return marshalClosedEnum("DisclosureScope", d.Valid(), d.String())
}
func (d *DisclosureScope) UnmarshalJSON(data []byte) error {
	return unmarshalClosedEnum("DisclosureScope", data, ParseDisclosureScope, d)
}

const (
	provenanceOriginInvalid uint8 = iota
	provenanceOriginHuman
	provenanceOriginSystem
	provenanceOriginAgent
)

// ProvenanceOrigin is an optional inert metadata enum tagging source origin.
type ProvenanceOrigin struct{ value uint8 }

var (
	ProvenanceHuman  = ProvenanceOrigin{value: provenanceOriginHuman}
	ProvenanceSystem = ProvenanceOrigin{value: provenanceOriginSystem}
	ProvenanceAgent  = ProvenanceOrigin{value: provenanceOriginAgent}
)

var provenanceOriginNames = [...]string{
	provenanceOriginHuman:  "human",
	provenanceOriginSystem: "system",
	provenanceOriginAgent:  "agent",
}

func AllProvenanceOrigins() []ProvenanceOrigin {
	return []ProvenanceOrigin{ProvenanceHuman, ProvenanceSystem, ProvenanceAgent}
}

func ParseProvenanceOrigin(raw string) (ProvenanceOrigin, bool) {
	norm := strings.ToLower(strings.TrimSpace(raw))
	for i := provenanceOriginHuman; i <= provenanceOriginAgent; i++ {
		if provenanceOriginNames[i] == norm {
			return ProvenanceOrigin{value: i}, true
		}
	}
	return ProvenanceOrigin{}, false
}

func (p ProvenanceOrigin) Valid() bool {
	return p.value >= provenanceOriginHuman && p.value <= provenanceOriginAgent
}
func (p ProvenanceOrigin) String() string {
	if !p.Valid() {
		return ""
	}
	return provenanceOriginNames[p.value]
}
func (p ProvenanceOrigin) MarshalJSON() ([]byte, error) {
	return marshalClosedEnum("ProvenanceOrigin", p.Valid(), p.String())
}
func (p *ProvenanceOrigin) UnmarshalJSON(data []byte) error {
	return unmarshalClosedEnum("ProvenanceOrigin", data, ParseProvenanceOrigin, p)
}
