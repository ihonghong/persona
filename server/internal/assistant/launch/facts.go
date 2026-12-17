package launch

import (
	"slices"

	"github.com/nwverse/persona/server/internal/agentref"
	"github.com/nwverse/persona/server/internal/domainkit/fail"
	"github.com/nwverse/persona/server/internal/domainkit/opt"
	"github.com/nwverse/persona/server/internal/domainkit/outcome"
)

// RuntimeDecl declares one agent runtime's capabilities (protocols, effort handling, families, speed, readonly support).
// The zero RuntimeDecl is unset; only RuntimeDeclBuilder.Build makes one.
type RuntimeDecl struct {
	name             RuntimeName
	protocols        ProtocolList
	effortVia        EffortWire
	efforts          EffortList
	effortPolicy     EffortPolicy
	families         ModelFamilyList
	managed          Managed
	fastSpeed        FastSpeed
	enforcesReadonly Readonly
}

// RuntimeDeclBuilder builds a RuntimeDecl. The zero RuntimeDeclBuilder is an incomplete builder that Build refuses.
type RuntimeDeclBuilder struct{ runtimeDeclBuilder RuntimeDecl }

// NewRuntimeDeclBuilder starts a RuntimeDecl with conservative defaults (non-managed, CLI flag effort, no fast speed, enforced readonly).
func NewRuntimeDeclBuilder(name RuntimeName) RuntimeDeclBuilder {
	return RuntimeDeclBuilder{
		runtimeDeclBuilder: RuntimeDecl{
			name:             name,
			effortVia:        EffortWireCLIFlag(),
			effortPolicy:     EffortPolicyRefuseExplicit(),
			managed:          ManagedNo(),
			fastSpeed:        FastSpeedUnsupported(),
			enforcesReadonly: ReadonlyEnforced(),
		},
	}
}

// WithProtocols sets the wire protocols this runtime speaks and whether it runs on managed channels.
func (b RuntimeDeclBuilder) WithProtocols(protocols ProtocolList, managed Managed) RuntimeDeclBuilder {
	r := b.runtimeDeclBuilder
	r.protocols = protocols
	r.managed = managed
	return RuntimeDeclBuilder{runtimeDeclBuilder: r}
}

// WithEfforts sets how the runtime accepts effort and which effort levels it supports (weakest first).
func (b RuntimeDeclBuilder) WithEfforts(via EffortWire, efforts EffortList) RuntimeDeclBuilder {
	r := b.runtimeDeclBuilder
	r.effortVia = via
	r.efforts = efforts
	return RuntimeDeclBuilder{runtimeDeclBuilder: r}
}

// WithEffortPolicy sets how the runtime handles an unsupported thinking effort.
func (b RuntimeDeclBuilder) WithEffortPolicy(policy EffortPolicy) RuntimeDeclBuilder {
	r := b.runtimeDeclBuilder
	r.effortPolicy = policy
	return RuntimeDeclBuilder{runtimeDeclBuilder: r}
}

// WithCapabilities sets the runtime's native model families, fast speed support, and readonly enforcement level.
func (b RuntimeDeclBuilder) WithCapabilities(
	families ModelFamilyList,
	fastSpeed FastSpeed,
	readonly Readonly,
) RuntimeDeclBuilder {
	r := b.runtimeDeclBuilder
	r.families = families
	r.fastSpeed = fastSpeed
	r.enforcesReadonly = readonly
	return RuntimeDeclBuilder{runtimeDeclBuilder: r}
}

// Build validates and returns the RuntimeDecl.
func (b RuntimeDeclBuilder) Build() (out outcome.Of[RuntimeDecl, Fail]) {
	r := b.runtimeDeclBuilder
	var parts []fail.Invalid
	parts = wrong(parts, r.name != (RuntimeName{}), "launch.runtime.no_name", "runtime")
	parts = wrong(parts, r.effortVia != (EffortWire{}), "launch.runtime.no_effort_via", "effortVia")
	parts = wrong(parts, r.effortPolicy != (EffortPolicy{}), "launch.runtime.no_effort_policy", "effortPolicy")
	parts = wrong(parts, r.managed != (Managed{}), "launch.runtime.no_managed", "managed")
	parts = wrong(parts, r.fastSpeed != (FastSpeed{}), "launch.runtime.no_fast_speed", "fastSpeed")
	parts = wrong(parts, r.enforcesReadonly != (Readonly{}), "launch.runtime.no_readonly", "readonly")
	if len(parts) > 0 {
		return out.Err(invalidParts(parts))
	}
	return out.Ok(r)
}

func (r RuntimeDecl) speaksAny(endpoints []Protocol) bool {
	for _, rp := range r.protocols.protocolList {
		for _, ep := range endpoints {
			if rp == ep {
				return true
			}
		}
	}
	return false
}

func (r RuntimeDecl) primaryFamily() opt.Option[ModelFamily] {
	if len(r.families.modelFamilyList) == 0 {
		return opt.None[ModelFamily]()
	}
	return opt.Some(r.families.modelFamilyList[0])
}

// ChannelDecl declares one upstream channel (native sign-in, managed gateway/API, or external shell launcher).
// The zero ChannelDecl is unset; only ChannelDeclBuilder.Build makes one.
type ChannelDecl struct {
	name          ChannelName
	displayName   opt.Option[LabelText]
	kind          ChannelKind
	runtime       opt.Option[RuntimeName]
	endpoints     ProtocolList
	policy        ModelPolicy
	offers        ModelOfferList
	defaultModel  opt.Option[ModelID]
	defaultEffort opt.Option[Effort]
}

// ChannelDeclBuilder builds a ChannelDecl. The zero ChannelDeclBuilder is an incomplete builder that Build refuses.
type ChannelDeclBuilder struct{ channelDeclBuilder ChannelDecl }

// NewChannelDeclBuilder starts a ChannelDecl with name, kind, and model policy.
func NewChannelDeclBuilder(name ChannelName, kind ChannelKind, policy ModelPolicy) ChannelDeclBuilder {
	return ChannelDeclBuilder{
		channelDeclBuilder: ChannelDecl{
			name:   name,
			kind:   kind,
			policy: policy,
		},
	}
}

// WithDisplayName sets the human-readable channel label.
func (b ChannelDeclBuilder) WithDisplayName(label LabelText) ChannelDeclBuilder {
	c := b.channelDeclBuilder
	c.displayName = opt.Some(label)
	return ChannelDeclBuilder{channelDeclBuilder: c}
}

// WithRuntime binds this channel to a specific runtime (required for native and external shell channels).
func (b ChannelDeclBuilder) WithRuntime(runtime RuntimeName) ChannelDeclBuilder {
	c := b.channelDeclBuilder
	c.runtime = opt.Some(runtime)
	return ChannelDeclBuilder{channelDeclBuilder: c}
}

// WithEndpoints sets the wire protocols this channel serves.
func (b ChannelDeclBuilder) WithEndpoints(endpoints ProtocolList) ChannelDeclBuilder {
	c := b.channelDeclBuilder
	c.endpoints = endpoints
	return ChannelDeclBuilder{channelDeclBuilder: c}
}

// WithOffers sets the declared model offers and optional channel default model and effort.
func (b ChannelDeclBuilder) WithOffers(
	offers ModelOfferList,
	defaultModel opt.Option[ModelID],
	defaultEffort opt.Option[Effort],
) ChannelDeclBuilder {
	c := b.channelDeclBuilder
	c.offers = offers
	c.defaultModel = defaultModel
	c.defaultEffort = defaultEffort
	return ChannelDeclBuilder{channelDeclBuilder: c}
}

// Build validates and returns the ChannelDecl.
func (b ChannelDeclBuilder) Build() (out outcome.Of[ChannelDecl, Fail]) {
	c := b.channelDeclBuilder
	var parts []fail.Invalid
	parts = wrong(parts, c.name != (ChannelName{}), "launch.channel.no_name", "channel")
	parts = wrong(parts, c.kind != (ChannelKind{}), "launch.channel.no_kind", "kind")
	parts = wrong(parts, c.policy != (ModelPolicy{}), "launch.channel.no_policy", "policy")
	if len(parts) > 0 {
		return out.Err(invalidParts(parts))
	}
	return out.Ok(c)
}

// LauncherBinding maps a legacy launcher alias to a (runtime, channel) pair with optional alias defaults.
// The zero LauncherBinding is unset; only NewLauncherBinding makes one.
type LauncherBinding struct {
	alias         LauncherAlias
	runtime       RuntimeName
	channel       ChannelName
	defaultModel  opt.Option[ModelQuery]
	defaultEffort opt.Option[Effort]
}

// NewLauncherBinding constructs a validated LauncherBinding.
func NewLauncherBinding(
	alias LauncherAlias,
	runtime RuntimeName,
	channel ChannelName,
	defaultModel opt.Option[ModelQuery],
) (out outcome.Of[LauncherBinding, Fail]) {
	var parts []fail.Invalid
	parts = wrong(parts, alias != (LauncherAlias{}), "launch.binding.no_alias", "alias")
	parts = wrong(parts, runtime != (RuntimeName{}), "launch.binding.no_runtime", "runtime")
	parts = wrong(parts, channel != (ChannelName{}), "launch.binding.no_channel", "channel")
	if len(parts) > 0 {
		return out.Err(invalidParts(parts))
	}
	return out.Ok(LauncherBinding{alias: alias, runtime: runtime, channel: channel, defaultModel: defaultModel})
}

// WithDefaultEffort attaches an alias-level default effort.
func (b LauncherBinding) WithDefaultEffort(effort Effort) LauncherBinding {
	b.defaultEffort = opt.Some(effort)
	return b
}

// MachinePairOffer holds the live/cached model catalog observed on one computer for one (runtime, channel) pair.
// The zero MachinePairOffer is unset; only NewMachinePairOffer makes one.
type MachinePairOffer struct {
	runtime        RuntimeName
	channel        ChannelName
	state          CatalogState
	offers         ModelOfferList
	runtimeAliases ModelQueryList
}

// NewMachinePairOffer builds a validated per-machine (runtime, channel) live catalog snapshot.
func NewMachinePairOffer(
	runtime RuntimeName,
	channel ChannelName,
	state CatalogState,
	offers ModelOfferList,
) (out outcome.Of[MachinePairOffer, Fail]) {
	var parts []fail.Invalid
	parts = wrong(parts, runtime != (RuntimeName{}), "launch.pairoffer.no_runtime", "runtime")
	parts = wrong(parts, channel != (ChannelName{}), "launch.pairoffer.no_channel", "channel")
	parts = wrong(parts, state != (CatalogState{}), "launch.pairoffer.no_state", "state")
	if len(parts) > 0 {
		return out.Err(invalidParts(parts))
	}
	return out.Ok(MachinePairOffer{runtime: runtime, channel: channel, state: state, offers: offers})
}

// WithRuntimeAliases attaches the names the pair's runtime resolves itself on this computer and the catalog pins to
// no model (ModelCandidatesBuilder.WithRuntimeAliases).
func (o MachinePairOffer) WithRuntimeAliases(aliases ModelQueryList) MachinePairOffer {
	o.runtimeAliases = aliases
	return o
}

// UnhealthyPair marks one (optional runtime, channel) pair on a computer as actively failing (same source as
// machines_list failing_launchers). When runtime is None, the entire channel is unhealthy on that computer.
// By default a pair is hard-refused even under UnhealthyPolicyPrefer unless marked Deferrable.
// The zero UnhealthyPair is unset; only NewUnhealthyPair makes one.
type UnhealthyPair struct {
	runtime  opt.Option[RuntimeName]
	channel  ChannelName
	deferral UnhealthyDeferral
}

// NewUnhealthyPair builds a validated UnhealthyPair; an unset channel is invalid.
func NewUnhealthyPair(runtime opt.Option[RuntimeName], channel ChannelName) (out outcome.Of[UnhealthyPair, Fail]) {
	if channel == (ChannelName{}) {
		return out.Err(invalidOne("launch.unhealthy.no_channel", "channel"))
	}
	return out.Ok(UnhealthyPair{runtime: runtime, channel: channel, deferral: UnhealthyDeferralHard()})
}

// Deferrable returns a copy of u that UnhealthyPolicyPrefer may fall back to when pinned or sole.
func (u UnhealthyPair) Deferrable() UnhealthyPair {
	u.deferral = UnhealthyDeferralAllowed()
	return u
}

func (u UnhealthyPair) matches(r RuntimeName, c ChannelName) bool {
	if u.channel != c {
		return false
	}
	if u.runtime.IsNone() {
		return true
	}
	return unwrapRuntimeName(u.runtime) == r
}

// LauncherAliasList holds launcher aliases. The zero LauncherAliasList is empty.
type LauncherAliasList struct{ launcherAliasList []LauncherAlias }

// NewLauncherAliasList makes an independent copy of the launcher aliases.
func NewLauncherAliasList(items []LauncherAlias) LauncherAliasList {
	return LauncherAliasList{launcherAliasList: slices.Clone(items)}
}

// MachineFact captures one computer's live readiness, installed runtimes, ready/not-logged-in channels, pools, catalogs, and unhealthy pairs.
// The zero MachineFact is unset; only MachineFactBuilder.Build makes one.
type MachineFact struct {
	id                  agentref.MachineID
	displayName         opt.Option[LabelText]
	online              MachineStatus
	readiness           Readiness
	runtimes            RuntimeNameList
	channels            ChannelNameList
	notLoggedInChannels ChannelNameList
	signedInStandIn     opt.Option[ChannelName]
	pools               PoolNameList
	pairOffers          MachinePairOfferList
	unhealthyPairs      UnhealthyPairList
	readonlyUnsupported LauncherAliasList
}

// MachineFactBuilder builds a MachineFact. The zero MachineFactBuilder is an incomplete builder that Build refuses.
type MachineFactBuilder struct{ machineFactBuilder MachineFact }

// NewMachineFactBuilder starts a MachineFact for id with online and readiness state.
func NewMachineFactBuilder(
	id agentref.MachineID,
	online MachineStatus,
	readiness Readiness,
) MachineFactBuilder {
	return MachineFactBuilder{
		machineFactBuilder: MachineFact{
			id:        id,
			online:    online,
			readiness: readiness,
		},
	}
}

// WithDisplayName sets the computer's human-readable name.
func (b MachineFactBuilder) WithDisplayName(label LabelText) MachineFactBuilder {
	m := b.machineFactBuilder
	m.displayName = opt.Some(label)
	return MachineFactBuilder{machineFactBuilder: m}
}

// WithInventory sets the installed runtimes, ready/in-scope channels, and channels in neutral not-logged-in state.
func (b MachineFactBuilder) WithInventory(
	runtimes RuntimeNameList,
	channels ChannelNameList,
	notLoggedIn ChannelNameList,
) MachineFactBuilder {
	m := b.machineFactBuilder
	m.runtimes = runtimes
	m.channels = channels
	m.notLoggedInChannels = notLoggedIn
	return MachineFactBuilder{machineFactBuilder: m}
}

// WithPools sets the execution pools this computer belongs to.
func (b MachineFactBuilder) WithPools(pools PoolNameList) MachineFactBuilder {
	m := b.machineFactBuilder
	m.pools = pools
	return MachineFactBuilder{machineFactBuilder: m}
}

// WithPairOffers sets per-(runtime, channel) live model catalogs observed on this computer.
func (b MachineFactBuilder) WithPairOffers(offers MachinePairOfferList) MachineFactBuilder {
	m := b.machineFactBuilder
	m.pairOffers = offers
	return MachineFactBuilder{machineFactBuilder: m}
}

// WithSignedInStandIn supplies the New Agent pick for a signed-out default.
func (b MachineFactBuilder) WithSignedInStandIn(ch ChannelName) MachineFactBuilder {
	b.machineFactBuilder.signedInStandIn = opt.Some(ch)
	return b
}

// WithUnhealthyPairs sets actively failing (runtime, channel) pairs on this computer so default candidate selection skips them.
func (b MachineFactBuilder) WithUnhealthyPairs(unhealthy UnhealthyPairList) MachineFactBuilder {
	m := b.machineFactBuilder
	m.unhealthyPairs = unhealthy
	return MachineFactBuilder{machineFactBuilder: m}
}

// WithReadonlyUnsupported sets the launchers that cannot enforce read-only on this computer.
func (b MachineFactBuilder) WithReadonlyUnsupported(aliases LauncherAliasList) MachineFactBuilder {
	m := b.machineFactBuilder
	m.readonlyUnsupported = aliases
	return MachineFactBuilder{machineFactBuilder: m}
}

// Build validates and returns the MachineFact.
func (b MachineFactBuilder) Build() (out outcome.Of[MachineFact, Fail]) {
	m := b.machineFactBuilder
	var noMachine agentref.MachineID
	var parts []fail.Invalid
	parts = wrong(parts, m.id != noMachine, "launch.machine.no_id", "machine")
	parts = wrong(parts, m.online != (MachineStatus{}), "launch.machine.no_online", "online")
	parts = wrong(parts, m.readiness != (Readiness{}), "launch.machine.no_readiness", "readiness")
	if len(parts) > 0 {
		return out.Err(invalidParts(parts))
	}
	return out.Ok(m)
}

func (m MachineFact) hasRuntime(r RuntimeName) bool {
	for _, x := range m.runtimes.runtimeNameList {
		if x == r {
			return true
		}
	}
	return false
}

func (m MachineFact) hasChannel(c ChannelName) bool {
	for _, x := range m.channels.channelNameList {
		if x == c {
			return true
		}
	}
	return false
}

func (m MachineFact) isNotLoggedIn(c ChannelName) bool {
	for _, x := range m.notLoggedInChannels.channelNameList {
		if x == c {
			return true
		}
	}
	return false
}

func (m MachineFact) inPool(p PoolName) bool {
	for _, x := range m.pools.poolNameList {
		if x == p {
			return true
		}
	}
	return false
}

func (m MachineFact) findPairOffer(r RuntimeName, c ChannelName) (MachinePairOffer, bool) {
	for _, po := range m.pairOffers.machinePairOfferList {
		if po.runtime == r && po.channel == c {
			return po, true
		}
	}
	return MachinePairOffer{}, false
}

func (m MachineFact) isPairUnhealthy(r RuntimeName, c ChannelName) bool {
	for _, up := range m.unhealthyPairs.unhealthyPairList {
		if up.matches(r, c) {
			return true
		}
	}
	return false
}

func (m MachineFact) isPairDeferrable(r RuntimeName, c ChannelName) bool {
	matched := false
	for _, up := range m.unhealthyPairs.unhealthyPairList {
		if up.matches(r, c) {
			if up.deferral != UnhealthyDeferralAllowed() {
				return false
			}
			matched = true
		}
	}
	return matched
}

// PresetDecl is one named tier preset shortcut (expands defaults without ever overriding explicit draft values).
// The zero PresetDecl is unset; only PresetDeclBuilder.Build makes one.
type PresetDecl struct {
	name        PresetName
	runtime     opt.Option[RuntimeName]
	channel     opt.Option[ChannelName]
	launcher    opt.Option[LauncherAlias]
	model       opt.Option[ModelQuery]
	effort      opt.Option[Effort]
	speed       opt.Option[Speed]
	capability  opt.Option[Capability]
	host        opt.Option[Host]
	description opt.Option[LabelText]
}

// PresetDeclBuilder constructs a PresetDecl. The zero PresetDeclBuilder is an incomplete builder that Build refuses.
type PresetDeclBuilder struct{ presetDeclBuilder PresetDecl }

// NewPresetDeclBuilder starts a PresetDecl for name.
func NewPresetDeclBuilder(name PresetName) PresetDeclBuilder {
	return PresetDeclBuilder{presetDeclBuilder: PresetDecl{name: name}}
}

// WithExecution sets the preset's optional runtime, channel, model query, and effort.
func (b PresetDeclBuilder) WithExecution(
	runtime opt.Option[RuntimeName],
	channel opt.Option[ChannelName],
	model opt.Option[ModelQuery],
	effort opt.Option[Effort],
) PresetDeclBuilder {
	p := b.presetDeclBuilder
	p.runtime = runtime
	p.channel = channel
	p.model = model
	p.effort = effort
	return PresetDeclBuilder{presetDeclBuilder: p}
}

// WithLauncher sets an optional legacy launcher alias for the preset.
func (b PresetDeclBuilder) WithLauncher(launcher LauncherAlias) PresetDeclBuilder {
	p := b.presetDeclBuilder
	p.launcher = opt.Some(launcher)
	return PresetDeclBuilder{presetDeclBuilder: p}
}

// WithOptions sets the preset's optional speed, capability level, host kind, and description.
func (b PresetDeclBuilder) WithOptions(
	speed opt.Option[Speed],
	capability opt.Option[Capability],
	host opt.Option[Host],
	description opt.Option[LabelText],
) PresetDeclBuilder {
	p := b.presetDeclBuilder
	p.speed = speed
	p.capability = capability
	p.host = host
	p.description = description
	return PresetDeclBuilder{presetDeclBuilder: p}
}

// Build validates and returns the PresetDecl.
func (b PresetDeclBuilder) Build() (out outcome.Of[PresetDecl, Fail]) {
	p := b.presetDeclBuilder
	if p.name == (PresetName{}) {
		return out.Err(invalidOne("launch.preset.no_name", "preset"))
	}
	return out.Ok(p)
}

// DefaultsLayer holds optional default values supplied by a SpaceProfile or Model configuration › Agents.
// The zero DefaultsLayer is an empty default layer.
type DefaultsLayer struct {
	placement  PlacementSpec
	workdir    opt.Option[WorkdirPath]
	runtime    opt.Option[RuntimeName]
	channel    opt.Option[ChannelName]
	launcher   opt.Option[LauncherAlias]
	model      opt.Option[ModelQuery]
	effort     opt.Option[Effort]
	speed      opt.Option[Speed]
	capability opt.Option[Capability]
	host       opt.Option[Host]
}

// DefaultsLayerBuilder builds a DefaultsLayer. The zero DefaultsLayerBuilder is an empty default layer builder.
type DefaultsLayerBuilder struct{ defaultsLayerBuilder DefaultsLayer }

// NewDefaultsLayerBuilder starts an empty DefaultsLayer.
func NewDefaultsLayerBuilder() DefaultsLayerBuilder { return DefaultsLayerBuilder{} }

// WithPlacement sets default placement and workdir.
func (b DefaultsLayerBuilder) WithPlacement(placement PlacementSpec, workdir opt.Option[WorkdirPath]) DefaultsLayerBuilder {
	l := b.defaultsLayerBuilder
	l.placement = placement
	l.workdir = workdir
	return DefaultsLayerBuilder{defaultsLayerBuilder: l}
}

// WithExecution sets default runtime, channel, model, and effort.
func (b DefaultsLayerBuilder) WithExecution(
	runtime opt.Option[RuntimeName],
	channel opt.Option[ChannelName],
	model opt.Option[ModelQuery],
	effort opt.Option[Effort],
) DefaultsLayerBuilder {
	l := b.defaultsLayerBuilder
	l.runtime = runtime
	l.channel = channel
	l.model = model
	l.effort = effort
	return DefaultsLayerBuilder{defaultsLayerBuilder: l}
}

// WithLauncher sets a default legacy launcher alias.
func (b DefaultsLayerBuilder) WithLauncher(launcher LauncherAlias) DefaultsLayerBuilder {
	l := b.defaultsLayerBuilder
	l.launcher = opt.Some(launcher)
	return DefaultsLayerBuilder{defaultsLayerBuilder: l}
}

// WithOptions sets default speed, capability, and host kind.
func (b DefaultsLayerBuilder) WithOptions(
	speed opt.Option[Speed],
	capability opt.Option[Capability],
	host opt.Option[Host],
) DefaultsLayerBuilder {
	l := b.defaultsLayerBuilder
	l.speed = speed
	l.capability = capability
	l.host = host
	return DefaultsLayerBuilder{defaultsLayerBuilder: l}
}

// Build returns the DefaultsLayer.
func (b DefaultsLayerBuilder) Build() (out outcome.Of[DefaultsLayer, Fail]) {
	return out.Ok(b.defaultsLayerBuilder)
}

// CallerAuthority carries the caller's proven capability ceiling, optional custody parent session,
// outbound policy, and whether prompt-only read-only runtimes are permitted.
// The zero CallerAuthority is unset; only NewCallerAuthority makes one.
type CallerAuthority struct {
	ceiling        Capability
	parent         opt.Option[agentref.Ref]
	outbound       Outbound
	promptReadonly PromptReadonly
}

// NewCallerAuthority validates and constructs a CallerAuthority.
func NewCallerAuthority(
	ceiling Capability,
	parent opt.Option[agentref.Ref],
	outbound Outbound,
	promptReadonly PromptReadonly,
) (out outcome.Of[CallerAuthority, Fail]) {
	var parts []fail.Invalid
	parts = wrong(parts, ceiling != (Capability{}), "launch.caller.no_ceiling", "ceiling")
	parts = wrong(parts, outbound != (Outbound{}), "launch.caller.no_outbound", "outbound")
	parts = wrong(parts, promptReadonly != (PromptReadonly{}), "launch.caller.no_prompt_readonly", "promptReadonly")
	if len(parts) > 0 {
		return out.Err(invalidParts(parts))
	}
	return out.Ok(CallerAuthority{
		ceiling:        ceiling,
		parent:         parent,
		outbound:       outbound,
		promptReadonly: promptReadonly,
	})
}

// LaunchFacts holds the complete pre-fetched snapshot of declarations, machine readiness, presets,
// defaults, and caller authority needed for pure, IO-free resolution and catalog projection.
// The zero LaunchFacts is empty and has no caller authority.
type LaunchFacts struct {
	runtimes        RuntimeDeclList
	channels        ChannelDeclList
	launchers       LauncherBindingList
	machines        MachineFactList
	presets         PresetDeclList
	spaceDefaults   DefaultsLayer
	modelDefaults   DefaultsLayer
	caller          CallerAuthority
	unhealthyPolicy UnhealthyPolicy
}

// LaunchFactsBuilder constructs a LaunchFacts snapshot. The zero LaunchFactsBuilder is an incomplete builder without caller authority.
type LaunchFactsBuilder struct{ launchFactsBuilder LaunchFacts }

// NewLaunchFactsBuilder starts a LaunchFacts with conservative caller authority (readonly ceiling, outbound denied, prompt-only denied).
func NewLaunchFactsBuilder() LaunchFactsBuilder {
	return LaunchFactsBuilder{
		launchFactsBuilder: LaunchFacts{
			caller: CallerAuthority{
				ceiling:        CapabilityReadonly(),
				outbound:       OutboundDenied(),
				promptReadonly: PromptReadonlyDenied(),
			},
			unhealthyPolicy: UnhealthyPolicyRefuse(),
		},
	}
}

// WithDeclarations sets the four-dimension runtime declarations, channel declarations, and legacy launcher bindings.
func (b LaunchFactsBuilder) WithDeclarations(
	runtimes RuntimeDeclList,
	channels ChannelDeclList,
	launchers LauncherBindingList,
) LaunchFactsBuilder {
	f := b.launchFactsBuilder
	f.runtimes = runtimes
	f.channels = channels
	f.launchers = launchers
	return LaunchFactsBuilder{launchFactsBuilder: f}
}

// WithMachines sets the live computer readiness facts.
func (b LaunchFactsBuilder) WithMachines(machines MachineFactList) LaunchFactsBuilder {
	f := b.launchFactsBuilder
	f.machines = machines
	return LaunchFactsBuilder{launchFactsBuilder: f}
}

// WithPresets sets the named tier presets from the active model profile.
func (b LaunchFactsBuilder) WithPresets(presets PresetDeclList) LaunchFactsBuilder {
	f := b.launchFactsBuilder
	f.presets = presets
	return LaunchFactsBuilder{launchFactsBuilder: f}
}

// WithDefaults sets the SpaceProfile default layer and Model configuration › Agents default layer.
func (b LaunchFactsBuilder) WithDefaults(spaceDefaults, modelDefaults DefaultsLayer) LaunchFactsBuilder {
	f := b.launchFactsBuilder
	f.spaceDefaults = spaceDefaults
	f.modelDefaults = modelDefaults
	return LaunchFactsBuilder{launchFactsBuilder: f}
}

// WithCaller sets the caller's proven authority and capability ceiling.
func (b LaunchFactsBuilder) WithCaller(caller CallerAuthority) LaunchFactsBuilder {
	f := b.launchFactsBuilder
	f.caller = caller
	return LaunchFactsBuilder{launchFactsBuilder: f}
}

// WithUnhealthyPolicy controls whether non-login unhealthy pairs refuse or act as a preference only.
func (b LaunchFactsBuilder) WithUnhealthyPolicy(policy UnhealthyPolicy) LaunchFactsBuilder {
	f := b.launchFactsBuilder
	f.unhealthyPolicy = policy
	return LaunchFactsBuilder{launchFactsBuilder: f}
}

// Build validates and returns LaunchFacts.
func (b LaunchFactsBuilder) Build() (out outcome.Of[LaunchFacts, Fail]) {
	f := b.launchFactsBuilder
	if f.caller.ceiling == (Capability{}) {
		return out.Err(invalidOne("launch.facts.no_caller", "caller"))
	}
	return out.Ok(f)
}

func (f LaunchFacts) findRuntime(name RuntimeName) (RuntimeDecl, bool) {
	for _, r := range f.runtimes.runtimeDeclList {
		if r.name == name {
			return r, true
		}
	}
	return RuntimeDecl{}, false
}

func (f LaunchFacts) findChannel(name ChannelName) (ChannelDecl, bool) {
	for _, c := range f.channels.channelDeclList {
		if c.name == name {
			return c, true
		}
	}
	return ChannelDecl{}, false
}

func (f LaunchFacts) findLauncher(alias LauncherAlias) (LauncherBinding, bool) {
	for _, b := range f.launchers.launcherBindingList {
		if b.alias == alias {
			return b, true
		}
	}
	return LauncherBinding{}, false
}

func (f LaunchFacts) findMachine(id agentref.MachineID) (MachineFact, bool) {
	for _, m := range f.machines.machineFactList {
		if m.id == id {
			return m, true
		}
	}
	return MachineFact{}, false
}

func (f LaunchFacts) findPreset(name PresetName) (PresetDecl, bool) {
	for _, p := range f.presets.presetDeclList {
		if p.name == name {
			return p, true
		}
	}
	return PresetDecl{}, false
}
