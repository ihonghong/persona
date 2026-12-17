package assistantwire

import (
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

const (
	CandidatePolicyPace    = "pace"    // the default: linear weekly/short-window pacing
	CandidatePolicyOrdered = "ordered" // strict declared order until a window reaches its reserve
)

// Delegation modes: how the assistant should hand work to a role. Prefer is the default and stored as ""; always
// means the work a role covers is handed to an Agent on that role instead of being done in the conversation.
const (
	DelegationModePrefer = "prefer"
	DelegationModeAlways = "always"
)

// Quota classes of a tier (ModelTier.QuotaClass).
const (
	QuotaClassExecution = "execution"
	QuotaClassJudgment  = "judgment"
)

// deepTierNames are the tier names and aliases that have always meant the deepest preset.
var deepTierNames = []string{"core", "strong", "deep", "heavy", "max"}

// CanonicalQuotaClass is the stored spelling of a quota class: "" (derive it), execution or judgment.
func CanonicalQuotaClass(v string) (string, bool) {
	switch v = strings.TrimSpace(v); v {
	case "", QuotaClassExecution, QuotaClassJudgment:
		return v, true
	}
	return "", false
}

// QuotaClassFor is the quota class of the tier stored under name: the one it states, else judgment for a review
// stage, a read-only role, the supervision role and a tier whose name or alias is one of the deep presets, and
// execution for every other.
func (t ModelTier) QuotaClassFor(name string) string {
	if class, ok := CanonicalQuotaClass(t.QuotaClass); ok && class != "" {
		return class
	}
	name = strings.TrimPrefix(strings.TrimSpace(name), "@")
	if t.PipelineKind == RolePipelineStageKindReview || t.Readonly || name == SuperviseRole || slices.Contains(deepTierNames, name) ||
		slices.ContainsFunc(t.Aliases, func(a string) bool { return slices.Contains(deepTierNames, strings.TrimSpace(a)) }) {
		return QuotaClassJudgment
	}
	return QuotaClassExecution
}

// CollaborationRoleHandle names a collaboration role. Owners can define new handles.
type CollaborationRoleHandle string

// SuperviseRole is the built-in role used by automated supervision turns.
const SuperviseRole = "supervise"

// ModelProfile is one profile: what it sets, and nothing else (a category or field it leaves out stays as it is).
type ModelProfile struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
	// Purposes: a category's choice (its record in the model configuration) by category id; an empty binding is
	// "follow the default". The profile the main chat's new conversations start in is not a profile's.
	Purposes map[string]ModelBinding `json:"purposes,omitempty"`
	// Launchers: model fields of providers added in Persona, by provider name.
	Launchers map[string]LauncherModels `json:"launchers,omitempty"`
	// Tiers: what an Agent started on a tier runs on (agent_start's and task_plan's tier).
	Tiers map[string]ModelTier `json:"tiers,omitempty"`
	// DefaultRole is the optional dispatch fallback when collaboration roles are enabled.
	DefaultRole CollaborationRoleHandle `json:"default_role,omitempty"`
	UpdatedAt   time.Time               `json:"updated_at"`
}

// LauncherMachineKey is one computer's own key for a provider, sealed like the provider's. It is the persisted
// launchers.machine_keys settings contract; selection and opening stay in the assistant.
type LauncherMachineKey struct {
	Launcher  string `json:"launcher"`
	Machine   string `json:"machine"`
	KeySealed string `json:"key_sealed"`
}

// LauncherModels are the model fields of a managed launcher a profile sets: nil leaves a field as it is, "" clears it
// (the launcher's own default then applies; the main model cannot be cleared).
type LauncherModels struct {
	Model         *string `json:"model,omitempty"`
	SmallModel    *string `json:"small_model,omitempty"`
	SubagentModel *string `json:"subagent_model,omitempty"`
	OpusModel     *string `json:"opus_model,omitempty"`
	SonnetModel   *string `json:"sonnet_model,omitempty"`
	HaikuModel    *string `json:"haiku_model,omitempty"`
	FableModel    *string `json:"fable_model,omitempty"`
	Effort        *string `json:"effort,omitempty"`
}

// ModelTier is what an Agent started on a tier (an Agent preset) runs on: a launcher, and its model, effort, start
// speed and permission mode ("" for its defaults). Description says when to use it (Paseo's "When to use"): the
// assistant reads it to pick a tier, the New Agent form shows it. Host applies to the whole tier.
//
// A tier may list several ordered candidates (#14700): the hub picks one at dispatch (pickTierCandidate), in the
// user's order. The flat fields are always candidate 0, so an older client that reads or writes only them keeps
// working; Candidates is empty for a tier with one candidate, which behaves exactly as a tier did before. Aliases are
// older names the tier still answers to (strong for core, standard for dev): a stored plan task, a start-defaults
// preset or an older client naming one resolves to this tier.
type ModelTier struct {
	Launcher       string `json:"launcher"`
	Model          string `json:"model,omitempty"`
	Effort         string `json:"effort,omitempty"`
	Speed          string `json:"speed,omitempty"`
	PermissionMode string `json:"permission_mode,omitempty"`
	// CandidatePolicy is "ordered" to prefer this tier's candidates strictly in declared order while every
	// applicable window remains above its reserve. The default pace policy is stored as "".
	CandidatePolicy string `json:"candidate_policy,omitempty"`
	// DelegationMode is "always" when the assistant must hand the work this role covers to an Agent on the role
	// rather than doing it in the conversation. The default "prefer" is stored as "".
	DelegationMode string `json:"delegation_mode,omitempty"`
	// Readonly is a hard role constraint: every dispatch on this role runs read-only. An explicit write request is
	// refused at dispatch; a dispatch that asks for nothing is locked to the read-only capability and Plan mode.
	// It is role-level, so it is not a candidate's permission mode.
	Readonly bool `json:"readonly,omitempty"`
	// Balanced makes a paced tier with two or more candidates a balanced pool: every launcher family competes by quota
	// headroom alone (no replacement order, no Codex-as-fallback rule), and a candidate without a quota window acts as
	// overflow. When the profile in use has one, an Agent start that names no preset, launcher or model joins it
	// (models.DefaultBalancedTier). false, the default, changes nothing.
	Balanced bool `json:"balanced,omitempty"`
	// QuotaClass says how the tier's work draws on quota (docs/assistant/model-profiles.md "Quota routing"):
	// "execution" for work that may spread over whatever has room, "judgment" for work that stays on the candidates
	// the owner listed. Empty derives it from the role (QuotaClassFor).
	QuotaClass  string          `json:"quota_class,omitempty"`
	Host        *string         `json:"host,omitempty"` // tier-wide start host. A profile edit can omit it to keep it or send "" to clear it.
	Description string          `json:"description,omitempty"`
	DisplayName string          `json:"display_name,omitempty"`
	Prompt      string          `json:"prompt,omitempty"`
	Candidates  []TierCandidate `json:"candidates,omitempty"`
	Aliases     []string        `json:"aliases,omitempty"`
	// Runtime and Channel are candidate 0's runtime and channel (docs/assistant/execution-spec.md): given with no
	// launcher, a save fills the launcher alias that runs them. The launcher is what runs.
	Runtime string `json:"runtime,omitempty"`
	// Channel: see Runtime.
	Channel      string                   `json:"channel,omitempty"`
	Orchestrator proto.OrchestratorConfig `json:"orchestrator,omitzero"`
	// PipelineKind, PipelineWorktree and PipelineContract are the stage defaults a collaboration pipeline reads
	// from this role (docs/assistant/collaboration-roles.md). They are optional and pure additions: omitted keeps
	// the value, and a role with none takes the defaults of its handle and its read-only constraint.
	PipelineKind     RolePipelineStageKind      `json:"pipeline_kind,omitempty"`
	PipelineWorktree *OptionalBool              `json:"pipeline_worktree,omitempty"`
	PipelineContract *RolePipelineStageContract `json:"pipeline_contract,omitempty"`
}

// TierCandidate is one launcher a tier may run on, with its model, effort, start speed and permission mode.
type TierCandidate struct {
	Launcher       string `json:"launcher"`
	Model          string `json:"model,omitempty"`
	Effort         string `json:"effort,omitempty"`
	Speed          string `json:"speed,omitempty"`
	PermissionMode string `json:"permission_mode,omitempty"`
	// Runtime and Channel are the candidate's runtime and channel, as ModelTier's.
	Runtime string `json:"runtime,omitempty"`
	// Channel: see Runtime.
	Channel      string                   `json:"channel,omitempty"`
	Orchestrator proto.OrchestratorConfig `json:"orchestrator,omitzero"`
}

// First is candidate 0: the flat fields.
func (t ModelTier) First() TierCandidate {
	return TierCandidate{Launcher: t.Launcher, Model: t.Model, Effort: t.Effort, Speed: t.Speed, PermissionMode: t.PermissionMode,
		Runtime: t.Runtime, Channel: t.Channel, Orchestrator: t.Orchestrator}
}

// List is every candidate in the user's order; one (the flat fields) for a tier that lists none.
func (t ModelTier) List() []TierCandidate {
	if len(t.Candidates) == 0 {
		return []TierCandidate{t.First()}
	}
	return t.Candidates
}

// On is t run on candidate c alone: c's fields with t's description, no other candidate and no alias. A start uses it,
// so the code after the pick sees the one-candidate tier it always did.
func (t ModelTier) On(c TierCandidate) ModelTier {
	return ModelTier{Launcher: c.Launcher, Model: c.Model, Effort: c.Effort, Speed: c.Speed, PermissionMode: c.PermissionMode, Host: t.Host, Description: t.Description,
		DisplayName: t.DisplayName, Prompt: t.Prompt, Readonly: t.Readonly, DelegationMode: t.DelegationMode, QuotaClass: t.QuotaClass,
		Runtime: c.Runtime, Channel: c.Channel, Orchestrator: c.Orchestrator,
		PipelineKind: t.PipelineKind, PipelineWorktree: t.PipelineWorktree, PipelineContract: t.PipelineContract}
}

// SetFirst replaces candidate 0 with c and keeps the others.
func (t *ModelTier) SetFirst(c TierCandidate) {
	t.Launcher, t.Model, t.Effort, t.Speed, t.PermissionMode = c.Launcher, c.Model, c.Effort, c.Speed, c.PermissionMode
	t.Runtime, t.Channel, t.Orchestrator = c.Runtime, c.Channel, c.Orchestrator
	if len(t.Candidates) > 0 {
		t.Candidates = slices.Clone(t.Candidates)
		t.Candidates[0] = c
	}
}

// Normalize makes the flat fields candidate 0 and drops a list of one (the flat fields say it all), so a tier with
// one candidate is stored exactly as before. Aliases are trimmed, in order, without repeats.
func (t *ModelTier) Normalize() {
	t.Orchestrator = t.Orchestrator.Value()
	if policy, ok := CanonicalCandidatePolicy(t.CandidatePolicy); ok {
		t.CandidatePolicy = policy
	}
	if mode, ok := CanonicalDelegationMode(t.DelegationMode); ok {
		t.DelegationMode = mode
	}
	if class, ok := CanonicalQuotaClass(t.QuotaClass); ok {
		t.QuotaClass = class
	}
	t.PipelineKind = RolePipelineStageKind(strings.TrimSpace(string(t.PipelineKind)))
	if t.PipelineWorktree != nil && bool(*t.PipelineWorktree) &&
		(t.Readonly || t.PipelineKind == RolePipelineStageKindReview || t.PipelineKind == RolePipelineStageKindVerify) {
		t.PipelineWorktree = OptionalBoolPtr(false)
	}
	if t.PipelineContract != nil && *t.PipelineContract == (RolePipelineStageContract{}) {
		t.PipelineContract = nil
	}
	if t.Host != nil {
		if host := strings.TrimSpace(*t.Host); host != "" {
			t.Host = &host
		} else {
			t.Host = nil
		}
	}
	switch len(t.Candidates) {
	case 0:
		t.Candidates = nil
	case 1:
		c := t.Candidates[0]
		c.Orchestrator = c.Orchestrator.Value()
		t.Candidates = nil
		t.SetFirst(c)
	default:
		t.Candidates = slices.Clone(t.Candidates)
		for i := range t.Candidates {
			t.Candidates[i].Orchestrator = t.Candidates[i].Orchestrator.Value()
		}
		t.SetFirst(t.Candidates[0])
	}
	var aliases []string
	for _, a := range t.Aliases {
		if a = strings.TrimSpace(a); a != "" && !slices.Contains(aliases, a) {
			aliases = append(aliases, a)
		}
	}
	t.Aliases = aliases
}

// Equal reports whether two tiers have the same configuration.
func (t ModelTier) Equal(o ModelTier) bool {
	return t.First() == o.First() && t.StartHost() == o.StartHost() && t.Description == o.Description && slices.Equal(t.Candidates, o.Candidates) &&
		slices.Equal(t.Aliases, o.Aliases) && t.CandidatePolicy == o.CandidatePolicy && t.Balanced == o.Balanced && t.DisplayName == o.DisplayName && t.Prompt == o.Prompt &&
		t.DelegationMode == o.DelegationMode && t.Readonly == o.Readonly && t.PipelineKind == o.PipelineKind && t.QuotaClass == o.QuotaClass &&
		equalOptionalBool(t.PipelineWorktree, o.PipelineWorktree) && equalPipelineContract(t.PipelineContract, o.PipelineContract)
}

func equalOptionalBool(a, b *OptionalBool) bool {
	if a == nil || b == nil {
		return a == b
	}
	return *a == *b
}

func equalPipelineContract(a, b *RolePipelineStageContract) bool {
	if a == nil || b == nil {
		return a == b
	}
	return *a == *b
}

// CanonicalCandidatePolicy is the stored spelling: "pace" and "" are the default and stored as "". Ordered is the
// only opt-in policy.
func CanonicalCandidatePolicy(v string) (string, bool) {
	switch strings.TrimSpace(v) {
	case "", CandidatePolicyPace:
		return "", true
	case CandidatePolicyOrdered:
		return CandidatePolicyOrdered, true
	default:
		return "", false
	}
}

// Policy is the behaviour the tier asks for; an absent value is the default pace policy.
func (t ModelTier) Policy() string {
	if t.CandidatePolicy == CandidatePolicyOrdered {
		return CandidatePolicyOrdered
	}
	return CandidatePolicyPace
}

// CanonicalDelegationMode is the stored spelling: "prefer" and "" are the default and stored as "". Always is the
// only opt-in mode.
func CanonicalDelegationMode(v string) (string, bool) {
	switch strings.TrimSpace(v) {
	case "", DelegationModePrefer:
		return "", true
	case DelegationModeAlways:
		return DelegationModeAlways, true
	default:
		return "", false
	}
}

// Delegation is the behaviour the role asks for; an absent value is the default prefer mode.
func (t ModelTier) Delegation() string {
	if t.DelegationMode == DelegationModeAlways {
		return DelegationModeAlways
	}
	return DelegationModePrefer
}

func (t ModelTier) StartHost() string {
	if t.Host == nil {
		return ""
	}
	return *t.Host
}

// answersTo: name is t's alias.
func (t ModelTier) answersTo(name string) bool { return slices.Contains(t.Aliases, name) }

// Runs is what the tier runs on, in a line: candidate 0's launch settings followed by the tier's host, when set.
func (t ModelTier) Runs() string { return t.withHostLabel(t.First().Runs()) }

// AllRuns is every candidate in a line, in order (one candidate: runs).
func (t ModelTier) AllRuns() string {
	parts := make([]string, 0, len(t.List()))
	for _, c := range t.List() {
		parts = append(parts, c.Runs())
	}
	return t.withHostLabel(strings.Join(parts, " / "))
}

func (t ModelTier) withHostLabel(run string) string {
	if host := t.StartHost(); host != "" {
		return run + " · " + host
	}
	return run
}

func (c TierCandidate) Runs() string {
	parts := []string{c.Launcher}
	for _, v := range []string{c.Model, c.Effort} {
		if v != "" {
			parts = append(parts, v)
		}
	}
	if proto.FasterSpeed(c.Speed) {
		parts = append(parts, c.Speed)
	}
	if c.PermissionMode != "" {
		parts = append(parts, c.PermissionMode)
	}
	return strings.Join(parts, " · ")
}

// LookupTier is tier name of p, by its name, else by one of its aliases; with the tier's own name.
func (p *ModelProfile) LookupTier(name string) (string, bool) {
	name = strings.TrimPrefix(strings.TrimSpace(name), "@")
	if _, ok := p.Tiers[name]; ok {
		return name, true
	}
	for _, own := range slices.Sorted(maps.Keys(p.Tiers)) {
		if p.Tiers[own].answersTo(name) {
			return own, true
		}
	}
	return "", false
}

// ProfileQuotaWarning is one tier candidate with no dispatch headroom left, as model_profiles_list and
// model_profile_get show it in quota_warnings (docs/assistant/model-profiles.md). Percent is the dispatch headroom
// under the tier's policy, not the quota left on the account: Basis says what it measures, and UsedPercent,
// RemainingPercent and PaceDeficitPP, present only when a usage window reported them, say how much the account has
// actually used.
type ProfileQuotaWarning struct {
	Launcher   string  `json:"launcher"`
	Model      string  `json:"model,omitempty"`
	Percent    float64 `json:"percent"`
	RecoversAt string  `json:"recovers_at,omitempty"`
	// Basis is pace_headroom or reserve_headroom from a usage window, or capacity from a gateway's account list.
	Basis            string   `json:"basis,omitempty"`
	UsedPercent      *float64 `json:"used_percent,omitempty"`
	RemainingPercent *float64 `json:"remaining_percent,omitempty"`
	// PaceDeficitPP is how many percentage points use runs ahead of the pace line (pace_headroom only).
	PaceDeficitPP *float64 `json:"pace_deficit_pp,omitempty"`
}

// The bases of a ProfileQuotaWarning.
const (
	QuotaWarningBasisPace     = "pace_headroom"
	QuotaWarningBasisReserve  = "reserve_headroom"
	QuotaWarningBasisCapacity = "capacity"
)
