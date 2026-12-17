package models

import (
	"cmp"
	"context"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/settings"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

const (
	modelRolesKey = "model_tiers"
	SuperviseRole = assistantwire.SuperviseRole
)

type modelRoleSettings struct {
	Revision    int64                                 `json:"revision"`
	Tiers       map[string]ModelTier                  `json:"tiers,omitempty"`
	Removed     []string                              `json:"removed,omitempty"`
	DefaultRole assistantwire.CollaborationRoleHandle `json:"default_role,omitempty"`
}

// EffectiveDefaultRole chooses the active dispatch fallback by canonical role handle.
func EffectiveDefaultRole(roles map[string]ModelTier, configuredDefault string) string {
	for _, id := range []string{configuredDefault, "dev", "daily"} {
		if configuredRole(roles, assistantwire.CollaborationRoleHandle(id)) != "" {
			return id
		}
	}
	for _, id := range slices.Sorted(maps.Keys(roles)) {
		if id != "" && id != SuperviseRole {
			return id
		}
	}
	return ""
}

func configuredRole(roles map[string]ModelTier, id assistantwire.CollaborationRoleHandle) assistantwire.CollaborationRoleHandle {
	if _, present := roles[string(id)]; present && id != "" && id != SuperviseRole {
		return id
	}
	return ""
}

// supervisionRole stores the fields without a counterpart in ModelBinding. The role's first
// candidate always comes from the purpose binding in the same record.
type supervisionRole struct {
	DisplayName string          `json:"display_name,omitempty"`
	Description string          `json:"description,omitempty"`
	Prompt      string          `json:"prompt,omitempty"`
	Speed       string          `json:"speed,omitempty"`
	Fallbacks   []TierCandidate `json:"fallbacks,omitempty"`
}

func (c *Component) defaultLiveRoles(ctx context.Context) (map[string]ModelTier, error) {
	main, err := c.ResolveModel(ctx, PurposeMain)
	if err != nil {
		return nil, err
	}
	dev, err := c.ResolveModel(ctx, "agent.new")
	if err != nil {
		return nil, err
	}
	lang := c.RequestCtxLang(ctx)
	makeRole := func(id string, binding assistantwire.ModelBinding) ModelTier {
		t := ModelTier{
			DisplayName: i18n.T(lang, "assistant-model_profiles.role_"+id+"_name"),
			Description: i18n.T(lang, "assistant-model_profiles.role_"+id+"_description"),
		}
		candidate := tierCandidateForBinding(binding)
		candidate.PermissionMode = ""
		if candidate.Launcher == "" || proto.IsExternalLauncher(candidate.Launcher) {
			candidate = TierCandidate{Launcher: "claude"}
		}
		t.SetFirst(candidate)
		return t
	}
	fast := makeRole("fast", main)
	for _, launcher := range c.StoredLaunchers(ctx) {
		if launcher.Name == fast.Launcher && launcher.SmallModel != "" && proto.ValidModelID(launcher.SmallModel) {
			fast.Model, fast.Effort, fast.Orchestrator = launcher.SmallModel, "", proto.OrchestratorConfig{}
			break
		}
	}
	daily, development := makeRole("daily", main), makeRole("dev", dev)
	daily.Aliases = []string{"core", "strong"}
	development.Aliases = seededTierAliases("dev")
	return map[string]ModelTier{
		"fast": fast, "daily": daily, "dev": development,
		"review": makeRole("review", dev), "writing": makeRole("writing", main),
	}, nil
}

func tierCandidateForBinding(binding assistantwire.ModelBinding) TierCandidate {
	name, ok := strings.CutPrefix(binding.Provider, "launcher.")
	if !ok {
		name = ""
	}
	model := binding.Model
	if !proto.ValidModelID(model) {
		model = ""
	}
	return TierCandidate{Launcher: name, Model: model, Effort: binding.Effort, PermissionMode: binding.PermissionMode,
		Orchestrator: binding.Orchestrator}
}

func bindingForTierCandidate(candidate TierCandidate) assistantwire.ModelBinding {
	return assistantwire.ModelBinding{Provider: LauncherProvider(candidate.Launcher), Model: candidate.Model,
		Effort: candidate.Effort, PermissionMode: candidate.PermissionMode, Orchestrator: candidate.Orchestrator}
}

func (c *Component) readLiveRoleSettings(ctx context.Context) (modelRoleSettings, error) {
	var stored modelRoleSettings
	if st := c.host.Store(); st != nil {
		_, err := st.Setting(ctx, modelRolesKey, &stored)
		return stored, err
	}
	return stored, nil
}

func (c *Component) standaloneRoleTiers(ctx context.Context, stored modelRoleSettings) (map[string]ModelTier, error) {
	tiers, err := c.defaultLiveRoles(ctx)
	if err != nil {
		return nil, err
	}
	for _, id := range stored.Removed {
		delete(tiers, id)
	}
	maps.Copy(tiers, stored.Tiers)
	return tiers, nil
}

// recordLiveRoles saves only differences from the installation's role defaults. Untouched roles
// continue to follow their configured purposes and the requested interface language.
func (c *Component) recordLiveRoles(ctx context.Context, revision int64, profile *ModelProfile) (modelRoleSettings, error) {
	defaults, err := c.defaultLiveRoles(ctx)
	if err != nil {
		return modelRoleSettings{}, err
	}
	record := modelRoleSettings{Revision: revision + 1, Tiers: map[string]ModelTier{}, DefaultRole: profile.DefaultRole}
	for id, tier := range profile.Tiers {
		if base, ok := defaults[id]; !ok || !tier.Equal(base) {
			record.Tiers[id] = tier
		}
	}
	for _, id := range slices.Sorted(maps.Keys(defaults)) {
		if _, ok := profile.Tiers[id]; !ok {
			record.Removed = append(record.Removed, id)
		}
	}
	return record, nil
}

func (c *Component) supervisionTier(ctx context.Context, record ModelRecord) (ModelTier, error) {
	binding, err := c.ResolveModelRecord(ctx, PurposeSupervise, &record)
	if err != nil {
		return ModelTier{}, err
	}
	lang := c.RequestCtxLang(ctx)
	tier := ModelTier{
		DisplayName: i18n.T(lang, "assistant-model_profiles.role_supervise_name"),
		Description: i18n.T(lang, "assistant-model_profiles.role_supervise_description"),
	}
	first := tierCandidateForBinding(binding)
	first.Launcher = cmp.Or(first.Launcher, "claude")
	if role := record.Role; role != nil {
		tier.DisplayName = cmp.Or(role.DisplayName, tier.DisplayName)
		tier.Description = cmp.Or(role.Description, tier.Description)
		tier.Prompt, first.Speed = role.Prompt, role.Speed
		if len(role.Fallbacks) > 0 {
			tier.Candidates = append([]TierCandidate{first}, role.Fallbacks...)
			tier.CandidatePolicy = CandidatePolicyOrdered
		}
	}
	tier.SetFirst(first)
	return tier, nil
}

// ActiveTiers is the execution catalog in use. With the trial off, only the active model profile provides tiers.
func (c *Component) ActiveTiers(ctx context.Context) (*ModelProfile, error) {
	profile, _, err := c.executionTierCatalog(ctx)
	return profile, err
}

func (c *Component) collaborationRolesEnabled(ctx context.Context) bool {
	return c.host.Settings(ctx).collaborationRoles
}

func (c *Component) executionTierCatalog(ctx context.Context) (*ModelProfile, string, error) {
	if !c.collaborationRolesEnabled(ctx) {
		profile, active, err := c.ActiveModelProfile(ctx)
		if profile != nil {
			active = ""
		}
		return profile, active, err
	}
	return c.activeRoleCatalog(ctx)
}

// activeRoleCatalog also says which selected profile is gone. Its catalog contains only
// supervision, whose purpose has a separate binding and remains usable.
func (c *Component) activeRoleCatalog(ctx context.Context) (*ModelProfile, string, error) {
	var profile *ModelProfile
	var dangling string
	if OwnerProfilePlanFrom(ctx) != nil {
		catalog, err := c.loadRoleCatalog(ctx)
		if err != nil {
			return nil, "", err
		}
		if catalog.activeProfileIndex() < 0 {
			dangling = catalog.state.Active
		}
		profile, err := c.allRoles(ctx, catalog)
		return profile, dangling, err
	}
	if c.host.Store() != nil {
		var active string
		var err error
		profile, active, err = c.ActiveModelProfile(ctx)
		if err != nil {
			return nil, "", err
		}
		if profile == nil && active != "" {
			dangling = active
			profile = &ModelProfile{ID: active}
		}
	}
	var roles modelRoleSettings
	if profile == nil {
		var err error
		roles, err = c.readLiveRoleSettings(ctx)
		if err != nil {
			return nil, "", err
		}
	}
	record, err := c.ModelRecord(ctx, PurposeSupervise)
	if err != nil {
		return nil, "", err
	}
	profile, err = c.activeTiers(ctx, profile, roles, record)
	return profile, dangling, err
}

func missingRoleProfile(id string) error {
	return i18n.ErrEnglish("assistant-model_profiles.err_active_profile_missing", i18n.Args{"profile": i18n.Verbatim(id)})
}

func (c *Component) activeTiers(ctx context.Context, profile *ModelProfile, roles modelRoleSettings, record ModelRecord) (*ModelProfile, error) {
	if profile == nil {
		tiers, err := c.standaloneRoleTiers(ctx, roles)
		if err != nil {
			return nil, err
		}
		profile = &ModelProfile{Name: i18n.T(c.RequestCtxLang(ctx), "assistant-model_profiles.roles_name"), Tiers: tiers, DefaultRole: roles.DefaultRole}
	} else {
		copy := CloneModelProfile(*profile)
		if copy.Tiers == nil {
			copy.Tiers = map[string]ModelTier{}
		}
		profile = &copy
	}
	supervise, err := c.supervisionTier(ctx, record)
	if err != nil {
		return nil, err
	}
	profile.Tiers[SuperviseRole] = supervise
	profile.DefaultRole = configuredRole(profile.Tiers, profile.DefaultRole)
	return profile, nil
}

// RolePolicy returns the role a dispatch would use, by name or alias, and its tier contract (its read-only hard
// constraint, delegation mode and role-level permission default). An empty handle names the effective default role
// when collaboration roles are enabled; with the experiment off an unnamed dispatch uses the Agents binding rather
// than a role, so it has no role policy. An unknown role and a missing catalog are found false with no error: the
// start itself names that failure.
func (c *Component) RolePolicy(ctx context.Context, handle string) (name string, tier ModelTier, found bool, err error) {
	profile, err := c.ActiveTiers(ctx)
	if err != nil || profile == nil {
		return "", ModelTier{}, false, err
	}
	name = strings.TrimPrefix(strings.TrimSpace(handle), "@")
	if name == "" {
		if !c.collaborationRolesEnabled(ctx) {
			return "", ModelTier{}, false, nil
		}
		name = EffectiveDefaultRole(profile.Tiers, string(profile.DefaultRole))
		if name == "" {
			return "", ModelTier{}, false, nil
		}
	}
	own, ok := profile.LookupTier(name)
	if !ok {
		return "", ModelTier{}, false, nil
	}
	return own, profile.Tiers[own], true, nil
}

// RoleSnapshot enriches the live catalog with known model and effort defaults without probing nodes.
func (c *Component) RoleSnapshot(ctx context.Context) (*ModelProfile, error) {
	profile, err := c.ActiveTiers(ctx)
	if err != nil || profile == nil {
		return nil, err
	}
	stored := c.StoredLaunchers(ctx)
	decl := c.ExecDecl(ctx)
	for id, role := range profile.Tiers {
		profile.Tiers[id] = c.resolveTierCandidatesDisplay(ctx, "", role, stored, decl)
	}
	return profile, nil
}

type modelRolesView struct {
	Revision             int64                                  `json:"revision"`
	Roles                map[string]modelRoleView               `json:"roles"`
	DefaultRole          assistantwire.CollaborationRoleHandle  `json:"default_role,omitempty"`
	EffectiveDefaultRole *assistantwire.CollaborationRoleHandle `json:"effective_default_role,omitempty"`
}

type modelRoleView struct {
	ModelTier
	RoleKind          string           `json:"role_kind,omitempty"`
	BuiltIn           bool             `json:"built_in,omitempty"`
	Inherited         bool             `json:"inherited,omitempty"`
	EffectiveResolved *resolvedBinding `json:"effective_resolved,omitempty"`
}

type liveRoleCatalog struct {
	profiles       ModelProfiles
	state          ModelProfileState
	standalone     modelRoleSettings
	supervision    ModelRecord
	parentRevision int64
}

func (v liveRoleCatalog) revision() int64 {
	return v.profiles.Revision + v.state.RoleRevision + v.standalone.Revision + v.supervision.Revision + v.parentRevision
}

func (v liveRoleCatalog) activeProfileIndex() int {
	return slices.IndexFunc(v.profiles.Profiles, func(p ModelProfile) bool { return p.ID == v.state.Active })
}

func (c *Component) loadRoleCatalog(ctx context.Context) (liveRoleCatalog, error) {
	var v liveRoleCatalog
	var err error
	v.profiles, err = c.ModelProfilesLocked(ctx)
	if err != nil {
		return v, err
	}
	v.state, err = c.ReadModelProfileState(ctx)
	if err != nil {
		return v, err
	}
	v.standalone, err = c.readLiveRoleSettings(ctx)
	if err != nil {
		return v, err
	}
	v.supervision, err = c.ModelRecord(ctx, PurposeSupervise)
	if err != nil {
		return v, err
	}
	for _, purpose := range []string{"assistant", PurposeMain, "agent.new"} {
		parent, err := c.ModelRecord(ctx, purpose)
		if err != nil {
			return v, err
		}
		v.parentRevision += parent.Revision
	}
	return v, nil
}

func (c *Component) allRoles(ctx context.Context, catalog liveRoleCatalog) (*ModelProfile, error) {
	var profile *ModelProfile
	if i := catalog.activeProfileIndex(); i >= 0 {
		profile = &catalog.profiles.Profiles[i]
	} else if catalog.state.Active != "" {
		profile = &ModelProfile{ID: catalog.state.Active}
	}
	return c.activeTiers(ctx, profile, catalog.standalone, catalog.supervision)
}

func (c *Component) modelRolesView(ctx context.Context) (modelRolesView, error) {
	c.models.Mu.Lock()
	catalog, err := c.loadRoleCatalog(ctx)
	if err != nil {
		c.models.Mu.Unlock()
		return modelRolesView{}, err
	}
	profile, err := c.allRoles(ctx, catalog)
	c.models.Mu.Unlock()
	if err != nil {
		return modelRolesView{}, err
	}
	stored, err := c.ReadStoredLaunchers(ctx)
	if err != nil {
		return modelRolesView{}, err
	}
	ctx = WithManagedSnapshot(ctx, stored)
	providers := c.ModelProviders(ctx)
	lang := c.RequestCtxLang(ctx)
	effectiveDefault := assistantwire.CollaborationRoleHandle(EffectiveDefaultRole(profile.Tiers, string(profile.DefaultRole)))
	out := modelRolesView{
		Revision: catalog.revision(), Roles: make(map[string]modelRoleView, len(profile.Tiers)),
		DefaultRole: profile.DefaultRole, EffectiveDefaultRole: &effectiveDefault,
	}
	for id, role := range profile.Tiers {
		resolved := c.resolveProfileTierBinding(ctx, lang, id, role, providers, stored)
		row := modelRoleView{ModelTier: role, RoleKind: "worker", EffectiveResolved: &resolved}
		if id == SuperviseRole {
			row.BuiltIn = true
			row.RoleKind = "system"
			row.Inherited = catalog.supervision.Binding == (assistantwire.ModelBinding{})
		}
		out.Roles[id] = row
	}
	return out, nil
}

func (c *Component) saveRoleTier(ctx context.Context, catalog *liveRoleCatalog, next *ModelProfile, changed []string, actor ProfileActor) error {
	delete(next.Tiers, SuperviseRole)
	next.DefaultRole = configuredRole(next.Tiers, next.DefaultRole)
	if i := catalog.activeProfileIndex(); i >= 0 {
		// Older profiles could use this handle before it was reserved. Keep their
		// saved tier across edits to other roles.
		if legacy, ok := catalog.profiles.Profiles[i].Tiers[SuperviseRole]; ok {
			next.Tiers[SuperviseRole] = legacy
		}
		profile := &catalog.profiles.Profiles[i]
		if next.DefaultRole != profile.DefaultRole {
			changed = append(changed, "default_role")
		}
		profile.Tiers, profile.DefaultRole, profile.UpdatedAt = next.Tiers, next.DefaultRole, time.Now().UTC()
		catalog.profiles.Revision++
		catalog.state.record(ModelProfileEvent{At: profile.UpdatedAt, Action: "save", To: profile.ID, By: actor, Changed: changed})
		return c.putModelProfileSettings(ctx, map[string]any{ModelProfilesKey: catalog.profiles, ModelProfileStateKey: catalog.state})
	}
	if catalog.state.Active != "" {
		return missingRoleProfile(catalog.state.Active)
	}
	record, err := c.recordLiveRoles(ctx, catalog.standalone.Revision, next)
	if err != nil {
		return err
	}
	return c.putModelProfileSettings(ctx, map[string]any{modelRolesKey: record})
}

func customTierCount(tiers map[string]ModelTier) int {
	if _, ok := tiers[SuperviseRole]; ok {
		return len(tiers) - 1
	}
	return len(tiers)
}

func (c *Component) checkRoleTiers(ctx context.Context, tiers map[string]ModelTier, id string, original *ModelTier) error {
	if id != SuperviseRole && id != "" && slices.Contains(tiers[id].Aliases, SuperviseRole) {
		return i18n.Err("assistant-model_profiles.err_tier_alias", i18n.Args{"tier": id, "alias": SuperviseRole})
	}
	if err := c.ProjectTiers(ctx, tiers); err != nil {
		return modelProfileBadInputError{err}
	}
	if err := c.CheckModelProfileTiers(ctx, tiers); err != nil {
		return modelProfileBadInputError{err}
	}
	if id != "" {
		if err := CheckTierModel(id, tiers[id], original); err != nil {
			return modelProfileBadInputError{err}
		}
	}
	return nil
}

func (c *Component) editRole(ctx context.Context, catalog *liveRoleCatalog, id string, input modelRoleInput, remove bool, actor ProfileActor) error {
	profile, err := c.allRoles(ctx, *catalog)
	if err != nil {
		return err
	}
	tiers := profile.Tiers
	was, found := tiers[id]
	if id == SuperviseRole {
		if remove || input.PreviousID != "" && input.PreviousID != id {
			return i18n.Err("assistant-model_profiles.err_role_builtin")
		}
		if input.Default != nil && *input.Default {
			return i18n.Err("assistant-model_profiles.err_role_default_supervise")
		}
		if input.Readonly || strings.TrimSpace(input.DelegationMode) == assistantwire.DelegationModeAlways {
			return i18n.Err("assistant-model_profiles.err_role_system_constraint", i18n.Args{"tier": SuperviseRole})
		}
		return c.saveSupervisionRole(ctx, catalog.supervision, input)
	}
	if input.Inherit {
		return i18n.Err("assistant-model_profiles.err_role_inherit")
	}
	if remove {
		if !found {
			return errRoleNotFound
		}
		delete(tiers, id)
		return c.saveRoleTier(ctx, catalog, profile, []string{"tiers." + id}, actor)
	}
	var previous *ModelTier
	changed := []string{"tiers." + id}
	if input.PreviousID != "" && input.PreviousID != id {
		if input.PreviousID == SuperviseRole {
			return i18n.Err("assistant-model_profiles.err_role_builtin")
		}
		if found {
			return i18n.Err("assistant-model_profiles.err_role_taken", i18n.Args{"tier": id})
		}
		old, ok := tiers[input.PreviousID]
		if !ok {
			return errRoleNotFound
		}
		previous = &old
		delete(tiers, input.PreviousID)
		changed = append(changed, "tiers."+input.PreviousID)
		if string(profile.DefaultRole) == input.PreviousID {
			profile.DefaultRole = assistantwire.CollaborationRoleHandle(id)
		}
	} else if found {
		previous = &was
	}
	if !settings.ValidTierName(id) {
		return i18n.Err("assistant-model_profiles.err_tier_name", i18n.Args{"tier": id})
	}
	tier := input.ModelTier
	tier.Normalize()
	if previous != nil {
		// The focused role editor may omit the older preset-only fields.
		if tier.Host == nil {
			tier.Host = previous.Host
		}
		if input.Aliases == nil {
			tier.Aliases = previous.Aliases
		}
		if !input.candidatePolicySent {
			tier.CandidatePolicy = previous.CandidatePolicy
		}
		if !input.delegationModeSent {
			tier.DelegationMode = previous.DelegationMode
		}
		if !input.readonlySent {
			tier.Readonly = previous.Readonly
		}
		if tier.QuotaClass == "" { // the role editor does not show the quota class
			tier.QuotaClass = previous.QuotaClass
		}
		if !input.pipelineKindSent {
			tier.PipelineKind = previous.PipelineKind
		}
		if !input.pipelineWorktreeSent {
			tier.PipelineWorktree = previous.PipelineWorktree
		}
		if !input.pipelineContractSent {
			tier.PipelineContract = previous.PipelineContract
		}
		tier.Balanced = tier.Balanced || keepBalanced(tier, *previous) // the role editor does not show balanced pools

	}
	// Older clients add candidates without a policy and expect the ordered fallback they always got. A client that
	// sends the field (the Web editor always does) states its own choice, pace included.
	if len(tier.Candidates) > 1 && tier.CandidatePolicy == "" && !input.candidatePolicySent && (previous == nil || len(previous.Candidates) < 2) {
		tier.CandidatePolicy = CandidatePolicyOrdered
	}
	tiers[id] = tier
	if err := c.checkRoleTiers(ctx, tiers, id, previous); err != nil {
		return err
	}
	if input.Default != nil {
		if *input.Default {
			profile.DefaultRole = assistantwire.CollaborationRoleHandle(id)
		} else if string(profile.DefaultRole) == id {
			profile.DefaultRole = ""
		}
	}
	return c.saveRoleTier(ctx, catalog, profile, changed, actor)
}

func (c *Component) saveSupervisionRole(ctx context.Context, record ModelRecord, input modelRoleInput) error {
	tier := input.ModelTier
	tier.Normalize()
	if err := checkTierText(SuperviseRole, &tier); err != nil {
		return err
	}
	role := &supervisionRole{DisplayName: tier.DisplayName, Description: tier.Description, Prompt: tier.Prompt}
	binding := assistantwire.ModelBinding{}
	if !input.Inherit {
		current, err := c.supervisionTier(ctx, record)
		if err != nil {
			return err
		}
		set := map[string]ModelTier{SuperviseRole: tier}
		if err := c.checkRoleTiers(ctx, set, SuperviseRole, &current); err != nil {
			return err
		}
		tier = set[SuperviseRole]
		first := tier.First()
		binding = bindingForTierCandidate(first)
		providers := c.ModelProviders(ctx)
		purpose, err := c.ModelPurpose(ctx, PurposeSupervise, providers)
		if err != nil {
			return err
		}
		base, _, err := c.ModelBaseline(ctx, purpose)
		if err != nil {
			return err
		}
		for _, candidate := range tier.List() {
			effective := EffectiveModel(purpose, base, bindingForTierCandidate(candidate))
			if err := c.ValidateModel(ctx, purpose, effective, providers); err != nil {
				return modelProfileBadInputError{err}
			}
		}
		role.Speed = first.Speed
		role.Fallbacks = slices.Clone(tier.List()[1:])
	}
	record.Revision++
	record.Binding, record.Role = binding, role
	return c.putModelProfileSettings(ctx, map[string]any{ModelRecordKey(PurposeSupervise): record})
}

// ListTierEditCatalog shows the live roles alongside any saved profiles.
func (c *Component) ListTierEditCatalog(ctx context.Context) (string, []ModelProfile, error) {
	c.models.Mu.Lock()
	defer c.models.Mu.Unlock()
	if !c.collaborationRolesEnabled(ctx) {
		ps, err := c.ModelProfilesLocked(ctx)
		if err != nil {
			return "", nil, err
		}
		state, err := c.ReadModelProfileState(ctx)
		return state.Active, ps.Profiles, err
	}
	catalog, err := c.loadRoleCatalog(ctx)
	if err != nil {
		return "", nil, err
	}
	live, err := c.tierEditProfile(ctx, catalog)
	if err != nil {
		return "", nil, err
	}
	return catalog.state.Active, append([]ModelProfile{live}, catalog.profiles.Profiles...), nil
}

// ReadTierEditCatalog keeps explicitly named profile edits on the saved catalog. Without
// an active profile the default target is the live catalog. Supervision always lives there.
func (c *Component) ReadTierEditCatalog(ctx context.Context, target string) (int64, []ModelProfile, error) {
	c.models.Mu.Lock()
	defer c.models.Mu.Unlock()
	if target == "" || !c.collaborationRolesEnabled(ctx) {
		ps, err := c.ModelProfilesLocked(ctx)
		return ps.Revision, ps.Profiles, err
	}
	catalog, err := c.loadRoleCatalog(ctx)
	if err != nil {
		return 0, nil, err
	}
	if target != SuperviseRole && catalog.state.Active != "" {
		if catalog.activeProfileIndex() < 0 {
			return 0, nil, missingRoleProfile(catalog.state.Active)
		}
		return catalog.profiles.Revision, catalog.profiles.Profiles, nil
	}
	live, err := c.tierEditProfile(ctx, catalog)
	if err != nil {
		return 0, nil, err
	}
	return catalog.revision(), []ModelProfile{live}, nil
}

func (c *Component) tierEditProfile(ctx context.Context, catalog liveRoleCatalog) (ModelProfile, error) {
	profile, err := c.allRoles(ctx, catalog)
	if err != nil {
		return ModelProfile{}, err
	}
	profile.ID, profile.Name = settings.LiveTierProfileID, i18n.T(c.RequestCtxLang(ctx), "assistant-model_profiles.roles_name")
	return *profile, nil
}

// CheckSettingsRoleTiers allows the built-in role in addition to the ordinary tier limit.
func (c *Component) CheckSettingsRoleTiers(ctx context.Context, tiers map[string]ModelTier, edited string, before *ModelTier) error {
	ordinary := maps.Clone(tiers)
	delete(ordinary, SuperviseRole)
	delete(ordinary, edited)
	if tier, ok := tiers[edited]; ok {
		ordinary[edited] = tier
	}
	if err := c.checkRoleTiers(ctx, ordinary, "", nil); err != nil {
		return err
	}
	if t, ok := ordinary[edited]; ok {
		tiers[edited] = t
		if err := CheckTierModel(edited, t, before); err != nil {
			return err
		}
		decl := sync.OnceValue(func() ExecDecl { return c.ExecDecl(ctx) })
		var previous []TierCandidate
		if before != nil {
			previous = before.List()
		}
		for i, cand := range t.List() {
			if cand.Effort == "" || slices.ContainsFunc(previous, func(old TierCandidate) bool {
				return old.Launcher == cand.Launcher && old.Model == cand.Model && old.Runtime == cand.Runtime &&
					old.Channel == cand.Channel && old.Effort == cand.Effort
			}) {
				continue
			}
			if levels, _ := decl().tierModelEfforts("", cand, cand.Model); len(levels) > 0 && !slices.Contains(levels, cand.Effort) {
				return profileEffortErr(candidateWhere(edited, i), cand.Effort, levels)
			}
		}
	}
	return nil
}

// SaveLiveTiers applies only the exact role changes checked by the settings approval.
func (c *Component) SaveLiveTiers(ctx context.Context, edit func(int64, []ModelProfile, time.Time) ([]string, error)) (string, error) {
	c.models.Mu.Lock()
	active, err := c.saveLiveTiersLocked(ctx, edit)
	c.models.Mu.Unlock()
	if err == nil {
		c.host.ProfileChanged(ctx)
		c.ProfileEvent(ctx, active)
	}
	return active, err
}

func (c *Component) saveLiveTiersLocked(ctx context.Context, edit func(int64, []ModelProfile, time.Time) ([]string, error)) (string, error) {
	if !c.collaborationRolesEnabled(ctx) {
		return "", i18n.Err("assistant-model_profiles.err_roles_disabled")
	}
	catalog, err := c.loadRoleCatalog(ctx)
	if err != nil {
		return "", err
	}
	live, err := c.tierEditProfile(ctx, catalog)
	if err != nil {
		return "", err
	}
	profiles := []ModelProfile{live}
	paths, err := edit(catalog.revision(), profiles, time.Now().UTC())
	if err != nil {
		return "", err
	}
	if len(paths) == 0 {
		return catalog.state.Active, nil
	}
	old := live.Tiers[SuperviseRole]
	next := profiles[0].Tiers[SuperviseRole]
	if !old.Equal(next) {
		// Editing text alone keeps the prior configuration or inheritance.
		if old.First() == next.First() && slices.Equal(old.Candidates, next.Candidates) {
			catalog.supervision.Revision++
			role := &supervisionRole{}
			if catalog.supervision.Role != nil {
				*role = *catalog.supervision.Role
			}
			role.DisplayName, role.Description, role.Prompt = next.DisplayName, next.Description, next.Prompt
			catalog.supervision.Role = role
			err = c.putModelProfileSettings(ctx, map[string]any{ModelRecordKey(PurposeSupervise): catalog.supervision})
		} else {
			err = c.saveSupervisionRole(ctx, catalog.supervision, modelRoleInput{ModelTier: next})
		}
		return catalog.state.Active, err
	}
	return catalog.state.Active, c.saveRoleTier(ctx, &catalog, &profiles[0], paths, ProfileActor{Kind: "assistant"})
}
