package launch

import (
	"slices"
	"strings"

	"github.com/nwverse/persona/server/internal/domainkit/defect"
	"github.com/nwverse/persona/server/internal/domainkit/fail"
	"github.com/nwverse/persona/server/internal/domainkit/opt"
	"github.com/nwverse/persona/server/internal/domainkit/outcome"
)

const (
	maxModelIDLen    = 256
	maxProtocolLen   = 40
	oneMillionSuffix = "[1m]"
	maxAlternatives  = 3
	maxRefusalModels = 8
	maxCatalogModels = 16
)

// RuntimeName is the engine that drives an agent loop on a computer (for example "claude", "codex", "agy").
// The zero RuntimeName is no runtime; ParseRuntimeName never makes one.
type RuntimeName struct{ runtimeName string }

// ParseRuntimeName parses a non-empty runtime name (trimmed and lowercased).
func ParseRuntimeName(raw string) (out outcome.Of[RuntimeName, Fail]) {
	s := strings.ToLower(strings.TrimSpace(raw))
	if s == "" || !validToken(s) {
		return out.Err(invalidOne("launch.runtime.invalid", "runtime"))
	}
	return out.Ok(RuntimeName{runtimeName: s})
}

// Wire is the runtime name as the wire carries it. Adapters and testkit only.
func (r RuntimeName) Wire() string { return r.runtimeName }

// isUnknown reports whether r is the placeholder runtime name used when a launcher's runtime could not be determined.
func (r RuntimeName) isUnknown() bool { return r.runtimeName == "unknown" }

// ChannelName is the upstream connection a runtime uses ("native:claude", a managed gateway name, or "shell:<name>").
// The zero ChannelName is no channel; ParseChannelName never makes one.
type ChannelName struct{ channelName string }

// ParseChannelName parses a non-empty channel name.
func ParseChannelName(raw string) (out outcome.Of[ChannelName, Fail]) {
	s := strings.TrimSpace(raw)
	if s == "" || !validChannelName(s) {
		return out.Err(invalidOne("launch.channel.invalid", "channel"))
	}
	return out.Ok(ChannelName{channelName: s})
}

// Wire is the channel name as the wire carries it. Adapters and testkit only.
func (c ChannelName) Wire() string { return c.channelName }

// ModelID is a validated canonical or wire model identifier. The zero ModelID is no model; ParseModelID never makes one.
type ModelID struct{ modelID string }

// ParseModelID validates a model identifier using the cross-platform model ID spelling rules:
// starts with an ASCII letter or digit (or '~' followed by one), then only letters, digits and . _ - / : @ [ ],
// at most 256 bytes.
func ParseModelID(raw string) (out outcome.Of[ModelID, Fail]) {
	s := strings.TrimSpace(raw)
	if !validModelIDString(s) {
		return out.Err(invalidOne("launch.model.invalid", "model"))
	}
	return out.Ok(ModelID{modelID: s})
}

// IsOneMillion reports whether m carries the "[1m]" context window suffix.
func (m ModelID) IsOneMillion() bool {
	if m.modelID == "" {
		defect.Raise("launch.ModelID.IsOneMillion", "the zero ModelID")
	}
	return strings.HasSuffix(strings.ToLower(m.modelID), oneMillionSuffix)
}

// Base returns m without any trailing "[1m]" suffix.
func (m ModelID) Base() ModelID {
	if m.modelID == "" {
		defect.Raise("launch.ModelID.Base", "the zero ModelID")
	}
	return ModelID{modelID: trimModelWindow(m.modelID)}
}

// Wire is the model identifier as the wire carries it. Adapters and testkit only.
func (m ModelID) Wire() string { return m.modelID }

// ModelQuery is a caller's raw model input before matching (canonical ID, shorthand, alias, or bare family name).
// The zero ModelQuery is no query; ParseModelQuery never makes one.
type ModelQuery struct{ modelQuery string }

// ParseModelQuery validates a caller's model query for matching.
func ParseModelQuery(raw string) (out outcome.Of[ModelQuery, Fail]) {
	s := strings.TrimSpace(raw)
	if !validModelIDString(s) {
		return out.Err(invalidOne("launch.model.invalid", "model"))
	}
	return out.Ok(ModelQuery{modelQuery: s})
}

// Wire is the raw query text. Adapters and testkit only.
func (q ModelQuery) Wire() string { return q.modelQuery }

// LauncherAlias is a legacy compatibility launcher name representing a (runtime, channel) pair.
// The zero LauncherAlias is no alias; ParseLauncherAlias never makes one.
type LauncherAlias struct{ launcherAlias string }

// ParseLauncherAlias parses a non-empty launcher alias.
func ParseLauncherAlias(raw string) (out outcome.Of[LauncherAlias, Fail]) {
	s := strings.TrimSpace(raw)
	if s == "" || strings.ContainsAny(s, " \t\r\n") {
		return out.Err(invalidOne("launch.launcher.invalid", "launcher"))
	}
	return out.Ok(LauncherAlias{launcherAlias: s})
}

// Wire is the launcher alias as the wire carries it. Adapters and testkit only.
func (l LauncherAlias) Wire() string { return l.launcherAlias }

// PresetName is the name of a tier preset shortcut. The zero PresetName is no preset; ParsePresetName never makes one.
type PresetName struct{ presetName string }

// ParsePresetName parses a non-empty preset name.
func ParsePresetName(raw string) (out outcome.Of[PresetName, Fail]) {
	s := strings.TrimSpace(raw)
	if s == "" || strings.ContainsAny(s, " \t\r\n") {
		return out.Err(invalidOne("launch.preset.invalid", "preset"))
	}
	return out.Ok(PresetName{presetName: s})
}

// Wire is the preset name as the wire carries it. Adapters and testkit only.
func (p PresetName) Wire() string { return p.presetName }

// Protocol is an upstream wire protocol (for example "anthropic_messages", "openai_responses", "gemini_native").
// The zero Protocol is no protocol; ParseProtocol never makes one.
type Protocol struct{ protocol string }

// ParseProtocol validates a protocol identifier: 1 to 40 characters of a-z, 0-9, and '_'.
func ParseProtocol(raw string) (out outcome.Of[Protocol, Fail]) {
	s := strings.TrimSpace(raw)
	if !validProtocolString(s) {
		return out.Err(invalidOne("launch.protocol.invalid", "protocol"))
	}
	return out.Ok(Protocol{protocol: s})
}

// Wire is the protocol identifier as the wire carries it. Adapters and testkit only.
func (p Protocol) Wire() string { return p.protocol }

// PoolName is an execution pool name. The zero PoolName is no pool; ParsePoolName never makes one.
type PoolName struct{ poolName string }

// ParsePoolName parses a non-empty execution pool name.
func ParsePoolName(raw string) (out outcome.Of[PoolName, Fail]) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return out.Err(invalidOne("launch.pool.empty", "pool"))
	}
	return out.Ok(PoolName{poolName: s})
}

// Wire is the pool name as the wire carries it. Adapters and testkit only.
func (p PoolName) Wire() string { return p.poolName }

// WorkdirPath is a working directory path on a computer. The zero WorkdirPath is no directory; ParseWorkdirPath never makes one.
type WorkdirPath struct{ workdirPath string }

// ParseWorkdirPath parses a non-empty working directory path.
func ParseWorkdirPath(raw string) (out outcome.Of[WorkdirPath, Fail]) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return out.Err(invalidOne("launch.workdir.empty", "workdir"))
	}
	return out.Ok(WorkdirPath{workdirPath: s})
}

// Wire is the working directory path as the wire carries it. Adapters and testkit only.
func (w WorkdirPath) Wire() string { return w.workdirPath }

// BranchName is a git worktree branch name. The zero BranchName is no branch; ParseBranchName never makes one.
type BranchName struct{ branchName string }

// ParseBranchName parses a non-empty branch name without whitespace.
func ParseBranchName(raw string) (out outcome.Of[BranchName, Fail]) {
	s := strings.TrimSpace(raw)
	if s == "" || strings.ContainsAny(s, " \t\r\n") {
		return out.Err(invalidOne("launch.branch.invalid", "branch"))
	}
	return out.Ok(BranchName{branchName: s})
}

// Wire is the branch name as the wire carries it. Adapters and testkit only.
func (b BranchName) Wire() string { return b.branchName }

// PromptText is initial prompt text carried by a launch payload. The zero PromptText is empty text.
type PromptText struct{ promptText string }

// ParsePromptText wraps prompt text; empty text yields the zero PromptText.
func ParsePromptText(raw string) PromptText { return PromptText{promptText: raw} }

// Wire is the prompt text as the wire carries it. Adapters and testkit only.
func (p PromptText) Wire() string { return p.promptText }

// LabelText is human-readable display text (such as a machine name, channel display name, or preset description).
// The zero LabelText is no label; ParseLabelText never makes one.
type LabelText struct{ labelText string }

// ParseLabelText parses non-empty display text.
func ParseLabelText(raw string) (out outcome.Of[LabelText, Fail]) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return out.Err(invalidOne("launch.label.empty", "label"))
	}
	return out.Ok(LabelText{labelText: s})
}

// Wire is the display label as the wire carries it. Adapters and testkit only.
func (l LabelText) Wire() string { return l.labelText }

// TodoRef is an optional work record (to-do) identifier. The zero TodoRef is no to-do; ParseTodoRef never makes one.
type TodoRef struct{ todoRef string }

// ParseTodoRef parses a non-empty work record identifier.
func ParseTodoRef(raw string) (out outcome.Of[TodoRef, Fail]) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return out.Err(invalidOne("launch.todo.empty", "todo"))
	}
	return out.Ok(TodoRef{todoRef: s})
}

// Wire is the to-do identifier as the wire carries it. Adapters and testkit only.
func (t TodoRef) Wire() string { return t.todoRef }

// EntryPoint names which entry constructed a draft (for display and statistics only; never affects resolution).
// The zero EntryPoint is no entry; ParseEntryPoint never makes one.
type EntryPoint struct{ entryPoint string }

// ParseEntryPoint parses a non-empty entry point name.
func ParseEntryPoint(raw string) (out outcome.Of[EntryPoint, Fail]) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return out.Err(invalidOne("launch.entry.empty", "entry"))
	}
	return out.Ok(EntryPoint{entryPoint: s})
}

// Wire is the entry point name as the wire carries it. Adapters and testkit only.
func (e EntryPoint) Wire() string { return e.entryPoint }

// Count is a non-negative item count (for example attachments or truncated overflow entries).
// The zero Count is zero items.
type Count struct{ count int }

// ParseCount validates a non-negative integer count.
func ParseCount(n int) (out outcome.Of[Count, Fail]) {
	if n < 0 {
		return out.Err(invalidOne("launch.count.negative", "count"))
	}
	return out.Ok(Count{count: n})
}

// IsZero reports whether c is zero.
func (c Count) IsZero() bool { return c.count == 0 }

// Wire is the count as an integer. Adapters and testkit only.
func (c Count) Wire() int { return c.count }

// --- Closed Sets (every constructor named <Type><Value>) ---

// Effort is a platform thinking effort level. The zero Effort is unset; only constructors and ParseEffort make one.
type Effort struct{ effort uint8 }

// EffortAuto lets the model or runtime choose its own default effort.
func EffortAuto() Effort { return Effort{effort: 1} }

// EffortNone disables explicit reasoning effort.
func EffortNone() Effort { return Effort{effort: 2} }

// EffortMinimal is the lowest active reasoning effort.
func EffortMinimal() Effort { return Effort{effort: 3} }

// EffortLow is low reasoning effort.
func EffortLow() Effort { return Effort{effort: 4} }

// EffortMedium is medium reasoning effort.
func EffortMedium() Effort { return Effort{effort: 5} }

// EffortHigh is high reasoning effort.
func EffortHigh() Effort { return Effort{effort: 6} }

// EffortXHigh is extra-high reasoning effort.
func EffortXHigh() Effort { return Effort{effort: 7} }

// EffortMax is maximum reasoning effort.
func EffortMax() Effort { return Effort{effort: 8} }

// EffortUltra is ultra reasoning effort.
func EffortUltra() Effort { return Effort{effort: 9} }

// ParseEffort parses a thinking effort word (case-insensitive).
func ParseEffort(raw string) (out outcome.Of[Effort, Fail]) {
	e, ok := parseEffortWord(raw)
	if !ok {
		return out.Err(invalidOne("launch.effort.invalid", "effort"))
	}
	return out.Ok(e)
}

// EffortVisitor is told which thinking effort level an Effort holds.
type EffortVisitor interface {
	VisitEffortAuto()
	VisitEffortNone()
	VisitEffortMinimal()
	VisitEffortLow()
	VisitEffortMedium()
	VisitEffortHigh()
	VisitEffortXHigh()
	VisitEffortMax()
	VisitEffortUltra()
}

// Accept tells v which effort level e holds; the zero Effort is a defect.
func (e Effort) Accept(v EffortVisitor) {
	switch e.effort {
	case 1:
		v.VisitEffortAuto()
	case 2:
		v.VisitEffortNone()
	case 3:
		v.VisitEffortMinimal()
	case 4:
		v.VisitEffortLow()
	case 5:
		v.VisitEffortMedium()
	case 6:
		v.VisitEffortHigh()
	case 7:
		v.VisitEffortXHigh()
	case 8:
		v.VisitEffortMax()
	case 9:
		v.VisitEffortUltra()
	default:
		defect.Raise("launch.Effort.Accept", "the zero Effort")
	}
}

func (e Effort) word() string {
	switch e.effort {
	case 1:
		return "auto"
	case 2:
		return "none"
	case 3:
		return "minimal"
	case 4:
		return "low"
	case 5:
		return "medium"
	case 6:
		return "high"
	case 7:
		return "xhigh"
	case 8:
		return "max"
	case 9:
		return "ultra"
	default:
		return ""
	}
}

func parseEffortWord(raw string) (Effort, bool) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "auto":
		return EffortAuto(), true
	case "none":
		return EffortNone(), true
	case "minimal":
		return EffortMinimal(), true
	case "low":
		return EffortLow(), true
	case "medium":
		return EffortMedium(), true
	case "high":
		return EffortHigh(), true
	case "xhigh":
		return EffortXHigh(), true
	case "max":
		return EffortMax(), true
	case "ultra":
		return EffortUltra(), true
	default:
		return Effort{}, false
	}
}

// Speed is the execution speed tier. The zero Speed is unset.
type Speed struct{ speed uint8 }

// SpeedStandard is standard execution speed.
func SpeedStandard() Speed { return Speed{speed: 1} }

// SpeedFast is fast execution speed.
func SpeedFast() Speed { return Speed{speed: 2} }

// SpeedUltrafast is ultrafast execution speed (supported on runtimes such as Codex).
func SpeedUltrafast() Speed { return Speed{speed: 3} }

// ParseSpeed parses "standard", "fast", or "ultrafast".
func ParseSpeed(raw string) (out outcome.Of[Speed, Fail]) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "standard":
		return out.Ok(SpeedStandard())
	case "fast":
		return out.Ok(SpeedFast())
	case "ultrafast":
		return out.Ok(SpeedUltrafast())
	default:
		return out.Err(invalidOne("launch.speed.invalid", "speed"))
	}
}

// SpeedVisitor is told which speed tier a Speed holds.
type SpeedVisitor interface {
	VisitSpeedStandard()
	VisitSpeedFast()
	VisitSpeedUltrafast()
}

// Accept tells v which speed tier s holds; the zero Speed is a defect.
func (s Speed) Accept(v SpeedVisitor) {
	switch s.speed {
	case 1:
		v.VisitSpeedStandard()
	case 2:
		v.VisitSpeedFast()
	case 3:
		v.VisitSpeedUltrafast()
	default:
		defect.Raise("launch.Speed.Accept", "the zero Speed")
	}
}

// ModelFamily is a recognized model family. The zero ModelFamily is unknown/unset.
type ModelFamily struct{ modelFamily uint8 }

// ModelFamilyClaude is the Claude family.
func ModelFamilyClaude() ModelFamily { return ModelFamily{modelFamily: 1} }

// ModelFamilyGPT is the GPT / OpenAI reasoning family.
func ModelFamilyGPT() ModelFamily { return ModelFamily{modelFamily: 2} }

// ModelFamilyGemini is the Gemini family.
func ModelFamilyGemini() ModelFamily { return ModelFamily{modelFamily: 3} }

// ParseModelFamily parses a bare family name ("claude", "gpt", "gemini").
func ParseModelFamily(raw string) (out outcome.Of[ModelFamily, Fail]) {
	fam, ok := parseBareFamily(raw)
	if !ok {
		return out.Err(invalidOne("launch.family.invalid", "family"))
	}
	return out.Ok(fam)
}

// ModelFamilyVisitor is told which family a ModelFamily names.
type ModelFamilyVisitor interface {
	VisitFamilyClaude()
	VisitFamilyGPT()
	VisitFamilyGemini()
}

// Accept tells v which family f names; the zero ModelFamily is a defect.
func (f ModelFamily) Accept(v ModelFamilyVisitor) {
	switch f.modelFamily {
	case 1:
		v.VisitFamilyClaude()
	case 2:
		v.VisitFamilyGPT()
	case 3:
		v.VisitFamilyGemini()
	default:
		defect.Raise("launch.ModelFamily.Accept", "the zero ModelFamily")
	}
}

func parseBareFamily(raw string) (ModelFamily, bool) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "claude":
		return ModelFamilyClaude(), true
	case "gpt":
		return ModelFamilyGPT(), true
	case "gemini":
		return ModelFamilyGemini(), true
	default:
		return ModelFamily{}, false
	}
}

func inferModelFamily(id string) opt.Option[ModelFamily] {
	s := strings.ToLower(strings.TrimSpace(id))
	switch {
	case strings.HasPrefix(s, "claude"):
		return opt.Some(ModelFamilyClaude())
	case strings.HasPrefix(s, "gemini"):
		return opt.Some(ModelFamilyGemini())
	case strings.HasPrefix(s, "gpt"):
		return opt.Some(ModelFamilyGPT())
	case len(s) > 1 && s[0] == 'o' && s[1] >= '0' && s[1] <= '9':
		return opt.Some(ModelFamilyGPT())
	default:
		return opt.None[ModelFamily]()
	}
}

// EdgeTier is how faithfully a channel serves a model over a protocol. The zero EdgeTier is unset.
type EdgeTier struct{ edgeTier uint8 }

// EdgeTierNative is the model's native protocol passed straight through.
func EdgeTierNative() EdgeTier { return EdgeTier{edgeTier: 1} }

// EdgeTierBridgedStable is a stable protocol translation.
func EdgeTierBridgedStable() EdgeTier { return EdgeTier{edgeTier: 2} }

// EdgeTierBridgedExperimental is an experimental protocol bridge with known gaps.
func EdgeTierBridgedExperimental() EdgeTier { return EdgeTier{edgeTier: 3} }

// IsBridged reports whether t is bridged (stable or experimental).
func (t EdgeTier) IsBridged() bool {
	if t.edgeTier == 0 {
		defect.Raise("launch.EdgeTier.IsBridged", "the zero EdgeTier")
	}
	return t.edgeTier == 2 || t.edgeTier == 3
}

// IsExperimental reports whether t is an experimental bridge.
func (t EdgeTier) IsExperimental() bool {
	if t.edgeTier == 0 {
		defect.Raise("launch.EdgeTier.IsExperimental", "the zero EdgeTier")
	}
	return t.edgeTier == 3
}

func (t EdgeTier) rank() int {
	switch t.edgeTier {
	case 1:
		return 0
	case 2:
		return 1
	case 3:
		return 2
	default:
		return 3
	}
}

// EdgeTierVisitor is told which tier an EdgeTier holds.
type EdgeTierVisitor interface {
	VisitEdgeNative()
	VisitEdgeBridgedStable()
	VisitEdgeBridgedExperimental()
}

// Accept tells v which tier t holds; the zero EdgeTier is a defect.
func (t EdgeTier) Accept(v EdgeTierVisitor) {
	switch t.edgeTier {
	case 1:
		v.VisitEdgeNative()
	case 2:
		v.VisitEdgeBridgedStable()
	case 3:
		v.VisitEdgeBridgedExperimental()
	default:
		defect.Raise("launch.EdgeTier.Accept", "the zero EdgeTier")
	}
}

// EffortWire is how a runtime or channel transmits thinking effort. The zero EffortWire is unset.
type EffortWire struct{ effortWire uint8 }

// EffortWireCLIFlag sends effort via CLI flag.
func EffortWireCLIFlag() EffortWire { return EffortWire{effortWire: 1} }

// EffortWireEnv sends effort via environment variable.
func EffortWireEnv() EffortWire { return EffortWire{effortWire: 2} }

// EffortWireACPConfig sends effort via per-session ACP config.
func EffortWireACPConfig() EffortWire { return EffortWire{effortWire: 3} }

// EffortWireModelSuffix folds effort onto the wire model ID as "<model>-<effort>".
func EffortWireModelSuffix() EffortWire { return EffortWire{effortWire: 4} }

// EffortWireNone means effort is not supported.
func EffortWireNone() EffortWire { return EffortWire{effortWire: 5} }

// EffortWireVisitor is told how effort is transmitted.
type EffortWireVisitor interface {
	VisitEffortWireCLIFlag()
	VisitEffortWireEnv()
	VisitEffortWireACPConfig()
	VisitEffortWireModelSuffix()
	VisitEffortWireNone()
}

// Accept tells v which EffortWire k holds; the zero EffortWire is a defect.
func (k EffortWire) Accept(v EffortWireVisitor) {
	switch k.effortWire {
	case 1:
		v.VisitEffortWireCLIFlag()
	case 2:
		v.VisitEffortWireEnv()
	case 3:
		v.VisitEffortWireACPConfig()
	case 4:
		v.VisitEffortWireModelSuffix()
	case 5:
		v.VisitEffortWireNone()
	default:
		defect.Raise("launch.EffortWire.Accept", "the zero EffortWire")
	}
}

// EffortPolicy is how a runtime handles an unsupported thinking effort (EffortWireNone or an unlisted level).
// The zero EffortPolicy is unset.
type EffortPolicy struct{ effortPolicy uint8 }

// EffortPolicyRefuseExplicit refuses an explicit unsupported effort while dropping non-explicit defaults.
func EffortPolicyRefuseExplicit() EffortPolicy { return EffortPolicy{effortPolicy: 1} }

// EffortPolicyDrop drops any unsupported effort (including explicit caller choices) without refusing the launch.
func EffortPolicyDrop() EffortPolicy { return EffortPolicy{effortPolicy: 2} }

// EffortPolicyPassthroughExplicit drops non-explicit defaults while keeping explicit effort verbatim for node validation.
func EffortPolicyPassthroughExplicit() EffortPolicy { return EffortPolicy{effortPolicy: 3} }

// EffortPolicyRequireSupported refuses unsupported explicit and inherited effort levels.
func EffortPolicyRequireSupported() EffortPolicy { return EffortPolicy{effortPolicy: 4} }

// EffortPolicyVisitor is told which unsupported-effort policy p holds.
type EffortPolicyVisitor interface {
	VisitEffortPolicyRefuseExplicit()
	VisitEffortPolicyDrop()
	VisitEffortPolicyPassthroughExplicit()
	VisitEffortPolicyRequireSupported()
}

// Accept tells v which EffortPolicy p holds; the zero EffortPolicy is a defect.
func (p EffortPolicy) Accept(v EffortPolicyVisitor) {
	switch p.effortPolicy {
	case 1:
		v.VisitEffortPolicyRefuseExplicit()
	case 2:
		v.VisitEffortPolicyDrop()
	case 3:
		v.VisitEffortPolicyPassthroughExplicit()
	case 4:
		v.VisitEffortPolicyRequireSupported()
	default:
		defect.Raise("launch.EffortPolicy.Accept", "the zero EffortPolicy")
	}
}

// UnhealthyPolicy controls how non-login channel health records affect resolution.
// The zero UnhealthyPolicy is unset; NewLaunchFactsBuilder defaults to UnhealthyPolicyRefuse.
type UnhealthyPolicy struct{ unhealthyPolicy uint8 }

// UnhealthyPolicyRefuse skips unhealthy pairs for unpinned requests and refuses pinned unhealthy pairs.
func UnhealthyPolicyRefuse() UnhealthyPolicy { return UnhealthyPolicy{unhealthyPolicy: 1} }

// UnhealthyPolicyPrefer still prefers healthy alternatives for unpinned requests (emitting
// pair_switched_unhealthy), and allows only explicitly deferrable non-login unhealthy pairs when
// pinned or when no healthy alternative exists on the machine (emitting pair_used_unhealthy).
// Native sign-in failures and non-deferrable failures still refuse.
func UnhealthyPolicyPrefer() UnhealthyPolicy { return UnhealthyPolicy{unhealthyPolicy: 2} }

// UnhealthyPolicyVisitor is told which unhealthy-pair policy p holds.
type UnhealthyPolicyVisitor interface {
	VisitUnhealthyPolicyRefuse()
	VisitUnhealthyPolicyPrefer()
}

// Accept tells v which UnhealthyPolicy p holds; the zero UnhealthyPolicy is a defect.
func (p UnhealthyPolicy) Accept(v UnhealthyPolicyVisitor) {
	switch p.unhealthyPolicy {
	case 1:
		v.VisitUnhealthyPolicyRefuse()
	case 2:
		v.VisitUnhealthyPolicyPrefer()
	default:
		defect.Raise("launch.UnhealthyPolicy.Accept", "the zero UnhealthyPolicy")
	}
}

// UnhealthyDeferral classifies whether an unhealthy pair may pass through under UnhealthyPolicyPrefer.
// The zero UnhealthyDeferral is unset.
type UnhealthyDeferral struct{ unhealthyDeferral uint8 }

// UnhealthyDeferralHard refuses the pair even under UnhealthyPolicyPrefer.
func UnhealthyDeferralHard() UnhealthyDeferral { return UnhealthyDeferral{unhealthyDeferral: 1} }

// UnhealthyDeferralAllowed permits fallback to the pair under UnhealthyPolicyPrefer when pinned or sole.
func UnhealthyDeferralAllowed() UnhealthyDeferral { return UnhealthyDeferral{unhealthyDeferral: 2} }

// UnhealthyDeferralVisitor is told which deferral policy d holds.
type UnhealthyDeferralVisitor interface {
	VisitUnhealthyDeferralHard()
	VisitUnhealthyDeferralAllowed()
}

// Accept tells v which UnhealthyDeferral d holds; the zero UnhealthyDeferral is a defect.
func (d UnhealthyDeferral) Accept(v UnhealthyDeferralVisitor) {
	switch d.unhealthyDeferral {
	case 1:
		v.VisitUnhealthyDeferralHard()
	case 2:
		v.VisitUnhealthyDeferralAllowed()
	default:
		defect.Raise("launch.UnhealthyDeferral.Accept", "the zero UnhealthyDeferral")
	}
}

// ChannelKind is how a channel reaches its upstream. The zero ChannelKind is unset.
type ChannelKind struct{ channelKind uint8 }

// ChannelKindNative is a runtime's own sign-in on a computer.
func ChannelKindNative() ChannelKind { return ChannelKind{channelKind: 1} }

// ChannelKindManaged is a hub-managed gateway or API.
func ChannelKindManaged() ChannelKind { return ChannelKind{channelKind: 2} }

// ChannelKindExternalShell is a computer's own shell launcher.
func ChannelKindExternalShell() ChannelKind { return ChannelKind{channelKind: 3} }

// ChannelKindVisitor is told which channel kind k holds.
type ChannelKindVisitor interface {
	VisitChannelNative()
	VisitChannelManaged()
	VisitChannelExternalShell()
}

// Accept tells v which kind k holds; the zero ChannelKind is a defect.
func (k ChannelKind) Accept(v ChannelKindVisitor) {
	switch k.channelKind {
	case 1:
		v.VisitChannelNative()
	case 2:
		v.VisitChannelManaged()
	case 3:
		v.VisitChannelExternalShell()
	default:
		defect.Raise("launch.ChannelKind.Accept", "the zero ChannelKind")
	}
}

// ModelPolicy is how a channel treats models not in its declared list. The zero ModelPolicy is unset.
type ModelPolicy struct{ modelPolicy uint8 }

// ModelPolicyFixed accepts only listed models.
func ModelPolicyFixed() ModelPolicy { return ModelPolicy{modelPolicy: 1} }

// ModelPolicyPassthrough accepts any valid model ID verbatim while recommending listed models.
func ModelPolicyPassthrough() ModelPolicy { return ModelPolicy{modelPolicy: 2} }

// ModelPolicyDiscover accepts models from its live discovered catalog.
func ModelPolicyDiscover() ModelPolicy { return ModelPolicy{modelPolicy: 3} }

// ModelPolicyVisitor is told which policy p holds.
type ModelPolicyVisitor interface {
	VisitModelPolicyFixed()
	VisitModelPolicyPassthrough()
	VisitModelPolicyDiscover()
}

// Accept tells v which policy p holds; the zero ModelPolicy is a defect.
func (p ModelPolicy) Accept(v ModelPolicyVisitor) {
	switch p.modelPolicy {
	case 1:
		v.VisitModelPolicyFixed()
	case 2:
		v.VisitModelPolicyPassthrough()
	case 3:
		v.VisitModelPolicyDiscover()
	default:
		defect.Raise("launch.ModelPolicy.Accept", "the zero ModelPolicy")
	}
}

// Capability is the unified capability tier ordered from lowest to highest: readonly < workspace < full.
// The zero Capability is unset.
type Capability struct{ capability uint8 }

// CapabilityReadonly permits reading files, searching, networked reads, and reporting to parent.
func CapabilityReadonly() Capability { return Capability{capability: 1} }

// CapabilityWorkspace permits readonly operations plus writing and running commands inside the workspace.
func CapabilityWorkspace() Capability { return Capability{capability: 2} }

// CapabilityFull permits all actions without prompting.
func CapabilityFull() Capability { return Capability{capability: 3} }

// ParseCapability parses a unified capability level ("readonly", "workspace", "full")
// or translates legacy permission modes ("plan", "default", "acceptEdits", "auto", "bypassPermissions").
func ParseCapability(raw string) (out outcome.Of[Capability, Fail]) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "readonly", "plan":
		return out.Ok(CapabilityReadonly())
	case "workspace", "default", "acceptedits", "auto":
		return out.Ok(CapabilityWorkspace())
	case "full", "bypasspermissions":
		return out.Ok(CapabilityFull())
	default:
		return out.Err(invalidOne("launch.capability.invalid", "capability"))
	}
}

// Exceeds reports whether c is strictly more privileged than ceiling.
func (c Capability) Exceeds(ceiling Capability) bool {
	if c.capability == 0 || ceiling.capability == 0 {
		defect.Raise("launch.Capability.Exceeds", "a zero Capability")
	}
	return c.capability > ceiling.capability
}

// CapabilityVisitor is told which capability tier c holds.
type CapabilityVisitor interface {
	VisitCapabilityReadonly()
	VisitCapabilityWorkspace()
	VisitCapabilityFull()
}

// Accept tells v which capability tier c holds; the zero Capability is a defect.
func (c Capability) Accept(v CapabilityVisitor) {
	switch c.capability {
	case 1:
		v.VisitCapabilityReadonly()
	case 2:
		v.VisitCapabilityWorkspace()
	case 3:
		v.VisitCapabilityFull()
	default:
		defect.Raise("launch.Capability.Accept", "the zero Capability")
	}
}

// LegacyPermission is the compatibility permission_mode sent to older nodes.
// The zero LegacyPermission is unset.
type LegacyPermission struct{ legacyPermission uint8 }

// LegacyPermissionPlan maps readonly to "plan".
func LegacyPermissionPlan() LegacyPermission { return LegacyPermission{legacyPermission: 1} }

// LegacyPermissionDefault maps workspace to "default".
func LegacyPermissionDefault() LegacyPermission { return LegacyPermission{legacyPermission: 2} }

// LegacyPermissionAcceptEdits maps a configured Claude workspace grant.
func LegacyPermissionAcceptEdits() LegacyPermission { return LegacyPermission{legacyPermission: 4} }

// LegacyPermissionBypass maps full to "bypassPermissions".
func LegacyPermissionBypass() LegacyPermission { return LegacyPermission{legacyPermission: 3} }

// LegacyPermissionVisitor is told which legacy permission mode m holds.
type LegacyPermissionVisitor interface {
	VisitLegacyPlan()
	VisitLegacyDefault()
	VisitLegacyAcceptEdits()
	VisitLegacyBypass()
}

// Accept tells v which legacy mode m holds; the zero LegacyPermission is a defect.
func (m LegacyPermission) Accept(v LegacyPermissionVisitor) {
	switch m.legacyPermission {
	case 1:
		v.VisitLegacyPlan()
	case 2:
		v.VisitLegacyDefault()
	case 3:
		v.VisitLegacyBypass()
	case 4:
		v.VisitLegacyAcceptEdits()
	default:
		defect.Raise("launch.LegacyPermission.Accept", "the zero LegacyPermission")
	}
}

func legacyModeOf(level Capability, runtime RuntimeName, source Source) LegacyPermission {
	switch level {
	case CapabilityReadonly():
		return LegacyPermissionPlan()
	case CapabilityFull():
		return LegacyPermissionBypass()
	default:
		if source != SourceLauncherDefault() && runtime.runtimeName == "claude" {
			return LegacyPermissionAcceptEdits()
		}
		return LegacyPermissionDefault()
	}
}

// Outbound controls whether an agent may perform outbound writes (push, mail, merge, external API mutations).
// The zero Outbound is unset.
type Outbound struct{ outbound uint8 }

// OutboundDenied disallows outbound writes.
func OutboundDenied() Outbound { return Outbound{outbound: 1} }

// OutboundAllowed allows outbound writes.
func OutboundAllowed() Outbound { return Outbound{outbound: 2} }

// OutboundVisitor is told whether outbound writes are allowed.
type OutboundVisitor interface {
	VisitOutboundDenied()
	VisitOutboundAllowed()
}

// Accept tells v which outbound policy p holds; the zero Outbound is a defect.
func (p Outbound) Accept(v OutboundVisitor) {
	switch p.outbound {
	case 1:
		v.VisitOutboundDenied()
	case 2:
		v.VisitOutboundAllowed()
	default:
		defect.Raise("launch.Outbound.Accept", "the zero Outbound")
	}
}

// Source records the provenance of a launch dimension, ordered by strict precedence:
// Explicit > Preset > SpaceDefault > ModelConfig > LauncherDefault.
// The zero Source is unset.
type Source struct{ source uint8 }

// SourceExplicit means the caller or user explicitly wrote this value; it is never silently replaced.
func SourceExplicit() Source { return Source{source: 1} }

// SourcePreset means the value came from expanding a named tier preset.
func SourcePreset() Source { return Source{source: 2} }

// SourceSpaceDefault means the value came from the calling space's SpaceProfile defaults.
func SourceSpaceDefault() Source { return Source{source: 3} }

// SourceModelConfig means the value came from Model configuration › Agents defaults.
func SourceModelConfig() Source { return Source{source: 4} }

// SourceLauncherDefault means the value came from the runtime or channel's own default.
func SourceLauncherDefault() Source { return Source{source: 5} }

// IsExplicit reports whether s came explicitly from the caller.
func (s Source) IsExplicit() bool {
	if s.source == 0 {
		defect.Raise("launch.Source.IsExplicit", "the zero Source")
	}
	return s.source == 1
}

// Outranks reports whether s has strictly higher precedence than other.
func (s Source) Outranks(other Source) bool {
	if s.source == 0 || other.source == 0 {
		defect.Raise("launch.Source.Outranks", "a zero Source")
	}
	return s.source < other.source
}

// SourceVisitor is told which precedence layer s represents.
type SourceVisitor interface {
	VisitSourceExplicit()
	VisitSourcePreset()
	VisitSourceSpaceDefault()
	VisitSourceModelConfig()
	VisitSourceLauncherDefault()
}

// Accept tells v which source layer s represents; the zero Source is a defect.
func (s Source) Accept(v SourceVisitor) {
	switch s.source {
	case 1:
		v.VisitSourceExplicit()
	case 2:
		v.VisitSourcePreset()
	case 3:
		v.VisitSourceSpaceDefault()
	case 4:
		v.VisitSourceModelConfig()
	case 5:
		v.VisitSourceLauncherDefault()
	default:
		defect.Raise("launch.Source.Accept", "the zero Source")
	}
}

// Host selects whether the agent runs inside a terminal engine or a companion runtime process.
// The zero Host is unset.
type Host struct{ host uint8 }

// HostEngine runs the agent inside the computer's default terminal engine.
func HostEngine() Host { return Host{host: 1} }

// HostCompanion runs the agent through a native companion runtime (such as Antigravity ACP).
func HostCompanion() Host { return Host{host: 2} }

// HostHerdr runs the agent inside the herdr terminal engine.
func HostHerdr() Host { return Host{host: 3} }

// HostOrca runs the agent inside the Orca engine.
func HostOrca() Host { return Host{host: 4} }

// HostTern runs the agent inside the Tern engine.
func HostTern() Host { return Host{host: 5} }

// HostPaseo runs the agent inside the Paseo engine.
func HostPaseo() Host { return Host{host: 6} }

// HostHerdrCore runs the agent inside the Herdr desktop app's runtime (herdr-core).
func HostHerdrCore() Host { return Host{host: 7} }

// HostRex runs the agent inside the Rex terminal engine.
func HostRex() Host { return Host{host: 8} }

// HostCindy runs the agent through Cindy's runtime bridge.
func HostCindy() Host { return Host{host: 9} }

// HostT3Code runs the agent as a T3 Code thread, through its runtime bridge.
func HostT3Code() Host { return Host{host: 10} }

// ParseHost parses a start host: "agy"/"companion", "engine", or any engine a computer can enable ("herdr",
// "herdr-core", "orca", "tern", "rex", "paseo", "cindy", "t3code"; proto.EngineHostIDs, docs/integrations/engines.md
// "Host sets").
func ParseHost(raw string) (out outcome.Of[Host, Fail]) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "engine":
		return out.Ok(HostEngine())
	case "agy", "companion":
		return out.Ok(HostCompanion())
	case "herdr":
		return out.Ok(HostHerdr())
	case "orca":
		return out.Ok(HostOrca())
	case "tern":
		return out.Ok(HostTern())
	case "paseo":
		return out.Ok(HostPaseo())
	case "herdr-core":
		return out.Ok(HostHerdrCore())
	case "rex":
		return out.Ok(HostRex())
	case "cindy":
		return out.Ok(HostCindy())
	case "t3code":
		return out.Ok(HostT3Code())
	default:
		return out.Err(invalidOne("launch.host.invalid", "host"))
	}
}

// HostVisitor is told which host kind h selects.
type HostVisitor interface {
	VisitHostEngine()
	VisitHostCompanion()
	VisitHostHerdr()
	VisitHostOrca()
	VisitHostTern()
	VisitHostPaseo()
	VisitHostHerdrCore()
	VisitHostRex()
	VisitHostCindy()
	VisitHostT3Code()
}

// Accept tells v which host kind h selects; the zero Host is a defect.
func (h Host) Accept(v HostVisitor) {
	switch h.host {
	case 1:
		v.VisitHostEngine()
	case 2:
		v.VisitHostCompanion()
	case 3:
		v.VisitHostHerdr()
	case 4:
		v.VisitHostOrca()
	case 5:
		v.VisitHostTern()
	case 6:
		v.VisitHostPaseo()
	case 7:
		v.VisitHostHerdrCore()
	case 8:
		v.VisitHostRex()
	case 9:
		v.VisitHostCindy()
	case 10:
		v.VisitHostT3Code()
	default:
		defect.Raise("launch.Host.Accept", "the zero Host")
	}
}

// Managed says whether a runtime runs on hub-managed channels. The zero Managed is unset.
type Managed struct{ managed uint8 }

// ManagedNo means the runtime runs only on native sign-in or shell channels.
func ManagedNo() Managed { return Managed{managed: 1} }

// ManagedYes means the runtime runs on hub-managed channels speaking its protocols.
func ManagedYes() Managed { return Managed{managed: 2} }

// FastSpeed says which faster speed tiers a runtime accepts. The zero FastSpeed is unset.
type FastSpeed struct{ fastSpeed uint8 }

// FastSpeedUnsupported means only standard speed is supported by this runtime.
func FastSpeedUnsupported() FastSpeed { return FastSpeed{fastSpeed: 1} }

// FastSpeedSupported means standard and fast speeds are supported by this runtime.
func FastSpeedSupported() FastSpeed { return FastSpeed{fastSpeed: 2} }

// FastSpeedUltrafast means standard, fast, and ultrafast speeds are supported by this runtime.
func FastSpeedUltrafast() FastSpeed { return FastSpeed{fastSpeed: 3} }

func (f FastSpeed) supportsSpeed(s Speed) bool {
	switch s {
	case SpeedStandard():
		return true
	case SpeedFast():
		return f == FastSpeedSupported() || f == FastSpeedUltrafast()
	case SpeedUltrafast():
		return f == FastSpeedUltrafast()
	default:
		return false
	}
}

// Readonly describes how a runtime enforces readonly capability. The zero Readonly is unset.
type Readonly struct{ readonly uint8 }

// ReadonlyEnforced means the runtime enforces read-only at tool/sandbox layer.
func ReadonlyEnforced() Readonly { return Readonly{readonly: 1} }

// ReadonlyPromptOnly means the runtime only offers prompt-level soft read-only restraint.
func ReadonlyPromptOnly() Readonly { return Readonly{readonly: 2} }

// ReadonlyUnsupported means the runtime cannot run read-only at all.
func ReadonlyUnsupported() Readonly { return Readonly{readonly: 3} }

// PromptReadonly says whether prompt-only read-only runtimes are permitted (assistant.readonly_mode).
// The zero PromptReadonly is unset.
type PromptReadonly struct{ promptReadonly uint8 }

// PromptReadonlyDenied refuses runtimes that cannot enforce read-only at the tool/sandbox layer.
func PromptReadonlyDenied() PromptReadonly { return PromptReadonly{promptReadonly: 1} }

// PromptReadonlyAllowed permits prompt-only read-only runtimes when requested.
func PromptReadonlyAllowed() PromptReadonly { return PromptReadonly{promptReadonly: 2} }

// MachineStatus says whether a computer is currently connected to the hub. The zero MachineStatus is unset.
type MachineStatus struct{ machineStatus uint8 }

// MachineStatusOffline means the computer is offline.
func MachineStatusOffline() MachineStatus { return MachineStatus{machineStatus: 1} }

// MachineStatusOnline means the computer is online.
func MachineStatusOnline() MachineStatus { return MachineStatus{machineStatus: 2} }

// Readiness says whether the hub has observed the computer's launchers. The zero Readiness is unset.
type Readiness struct{ readiness uint8 }

// ReadinessUnknown means the hub has not yet received a launcher inventory from the computer.
func ReadinessUnknown() Readiness { return Readiness{readiness: 1} }

// ReadinessKnown means the hub holds the computer's reported launcher inventory.
func ReadinessKnown() Readiness { return Readiness{readiness: 2} }

// ModelDefault says whether a model offer is marked as the channel/launcher default. The zero ModelDefault is unset.
type ModelDefault struct{ modelDefault uint8 }

// ModelDefaultNo means the offer is not marked as default.
func ModelDefaultNo() ModelDefault { return ModelDefault{modelDefault: 1} }

// ModelDefaultYes means the offer is marked as default.
func ModelDefaultYes() ModelDefault { return ModelDefault{modelDefault: 2} }

// ModelRecommended says whether a model offer is recommended in everyday listings. The zero ModelRecommended is unset.
type ModelRecommended struct{ modelRecommended uint8 }

// ModelRecommendedNo means the offer is not recommended (for example an experimental bridge).
func ModelRecommendedNo() ModelRecommended { return ModelRecommended{modelRecommended: 1} }

// ModelRecommendedYes means the offer is recommended.
func ModelRecommendedYes() ModelRecommended { return ModelRecommended{modelRecommended: 2} }

// IsRecommended reports whether r is recommended.
func (r ModelRecommended) IsRecommended() bool {
	if r.modelRecommended == 0 {
		defect.Raise("launch.ModelRecommended.IsRecommended", "the zero ModelRecommended")
	}
	return r.modelRecommended == 2
}

// CatalogState says whether the live model catalog for a (machine, runtime, channel) pair was readable.
// The zero CatalogState is unset.
type CatalogState struct{ catalogState uint8 }

// CatalogStateKnown means the candidate list is known.
func CatalogStateKnown() CatalogState { return CatalogState{catalogState: 1} }

// CatalogStateUnknown means the candidate list could not be read.
func CatalogStateUnknown() CatalogState { return CatalogState{catalogState: 2} }

// WorkReadonly says whether a work record requests read-only execution. The zero WorkReadonly is unset.
type WorkReadonly struct{ workReadonly uint8 }

// WorkReadonlyNo means the work record does not restrict to read-only.
func WorkReadonlyNo() WorkReadonly { return WorkReadonly{workReadonly: 1} }

// WorkReadonlyYes means the work record requires read-only execution.
func WorkReadonlyYes() WorkReadonly { return WorkReadonly{workReadonly: 2} }

// Feature is a binary presence flag for payload options (secret_env, ultracode, model_aliases).
// The zero Feature is unset.
type Feature struct{ feature uint8 }

// FeatureOff means the option is off.
func FeatureOff() Feature { return Feature{feature: 1} }

// FeatureOn means the option is on.
func FeatureOn() Feature { return Feature{feature: 2} }

// Folded says whether thinking effort was folded onto the wire model ID as a suffix.
// The zero Folded is unset.
type Folded struct{ folded uint8 }

// FoldedNo means the effort is sent separately from the wire model ID.
func FoldedNo() Folded { return Folded{folded: 1} }

// FoldedYes means the effort is folded onto the wire model ID suffix and wire effort is omitted.
func FoldedYes() Folded { return Folded{folded: 2} }

// IsFolded reports whether f is folded.
func (f Folded) IsFolded() bool { return f.folded == 2 }

// ExecSpec is the canonical four-dimension execution identity (runtime, channel, model, effort).
// The zero ExecSpec is an empty spec setting no dimension.
type ExecSpec struct {
	runtime opt.Option[RuntimeName]
	channel opt.Option[ChannelName]
	model   opt.Option[ModelID]
	effort  opt.Option[Effort]
}

// NewExecSpec constructs an ExecSpec from its four optional dimensions.
func NewExecSpec(
	runtime opt.Option[RuntimeName],
	channel opt.Option[ChannelName],
	model opt.Option[ModelID],
	effort opt.Option[Effort],
) ExecSpec {
	return ExecSpec{runtime: runtime, channel: channel, model: model, effort: effort}
}

// ExecSpecVisitor is told the four dimensions of an ExecSpec.
type ExecSpecVisitor interface {
	VisitExecSpec(
		runtime opt.Option[RuntimeName],
		channel opt.Option[ChannelName],
		model opt.Option[ModelID],
		effort opt.Option[Effort],
	)
}

// Accept tells v the four dimensions of s.
func (s ExecSpec) Accept(v ExecSpecVisitor) {
	v.VisitExecSpec(s.runtime, s.channel, s.model, s.effort)
}

// ExecAlternative is one runnable (runtime, channel) pair offered as an alternative when a launch is blocked.
// The zero ExecAlternative is no alternative; NewExecAlternative never makes one.
type ExecAlternative struct {
	runtime RuntimeName
	channel ChannelName
	tier    EdgeTier
}

// NewExecAlternative constructs a validated ExecAlternative; any zero part is a defect.
func NewExecAlternative(runtime RuntimeName, channel ChannelName, tier EdgeTier) ExecAlternative {
	if runtime == (RuntimeName{}) {
		defect.Raise("launch.NewExecAlternative", "the zero RuntimeName")
	}
	if channel == (ChannelName{}) {
		defect.Raise("launch.NewExecAlternative", "the zero ChannelName")
	}
	if tier == (EdgeTier{}) {
		defect.Raise("launch.NewExecAlternative", "the zero EdgeTier")
	}
	return ExecAlternative{runtime: runtime, channel: channel, tier: tier}
}

// ExecAlternativeVisitor is told an alternative (runtime, channel, tier).
type ExecAlternativeVisitor interface {
	VisitExecAlternative(runtime RuntimeName, channel ChannelName, tier EdgeTier)
}

// Accept tells v the alternative's runtime, channel, and edge tier; the zero ExecAlternative is a defect.
func (a ExecAlternative) Accept(v ExecAlternativeVisitor) {
	if a.runtime == (RuntimeName{}) {
		defect.Raise("launch.ExecAlternative.Accept", "the zero ExecAlternative")
	}
	v.VisitExecAlternative(a.runtime, a.channel, a.tier)
}

// --- Internal validation and normalization helpers ---

func invalidOne(code, part string) Fail {
	return invalidFailure{fail.NewInvalids(fail.NewInvalid(fail.NewCode(code), fail.NewPart(part)))}
}

func wrong(parts []fail.Invalid, ok bool, code, part string) []fail.Invalid {
	if ok {
		return parts
	}
	return append(parts, fail.NewInvalid(fail.NewCode(code), fail.NewPart(part)))
}

func invalidParts(parts []fail.Invalid) Fail {
	all := fail.NewInvalids(parts[0])
	for _, p := range parts[1:] {
		all = all.With(p)
	}
	return invalidFailure{all}
}

func isASCIIAlnum(c byte) bool {
	return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9'
}

func validModelIDString(id string) bool {
	if id == "" || len(id) > maxModelIDLen {
		return false
	}
	for i := 0; i < len(id); i++ {
		c := id[i]
		switch {
		case isASCIIAlnum(c):
		case i == 0 && c == '~' && len(id) > 1 && isASCIIAlnum(id[1]):
		case i > 0 && (c == '.' || c == '_' || c == '-' || c == '/' || c == ':' || c == '@' || c == '[' || c == ']'):
		default:
			return false
		}
	}
	return true
}

func validProtocolString(s string) bool {
	if len(s) == 0 || len(s) > maxProtocolLen {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !(c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '_') {
			return false
		}
	}
	return true
}

func validToken(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !(isASCIIAlnum(c) || c == '-' || c == '_' || c == '.') {
			return false
		}
	}
	return true
}

func validChannelName(s string) bool {
	return s != "" && !strings.ContainsAny(s, " \t\r\n")
}

func trimModelWindow(id string) string {
	s := strings.TrimSpace(id)
	if strings.HasSuffix(strings.ToLower(s), oneMillionSuffix) {
		return s[:len(s)-len(oneMillionSuffix)]
	}
	return s
}

func normalizeKey(s string) string {
	base := strings.ToLower(trimModelWindow(s))
	var b strings.Builder
	b.Grow(len(base))
	for i := 0; i < len(base); i++ {
		c := base[i]
		if c == '-' || c == '_' || c == '.' || c == '/' || c == ' ' {
			continue
		}
		b.WriteByte(c)
	}
	return b.String()
}

func stripFamilyPrefixKey(key string) string {
	for _, prefix := range []string{"claude", "gemini", "gpt"} {
		if strings.HasPrefix(key, prefix) && len(key) > len(prefix) {
			return key[len(prefix):]
		}
	}
	return key
}

func splitEffortSuffix(id string) (string, Effort, bool) {
	i := strings.LastIndexByte(id, '-')
	if i <= 0 {
		return "", Effort{}, false
	}
	raw := id[i+1:]
	e, ok := parseEffortWord(raw)
	if !ok || e == EffortNone() || e == EffortAuto() {
		return "", Effort{}, false
	}
	return id[:i], e, true
}

func containsEffort(list []Effort, target Effort) bool {
	return slices.Contains(list, target)
}
