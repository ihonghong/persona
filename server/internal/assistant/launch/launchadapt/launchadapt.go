package launchadapt

import (
	"maps"
	"slices"
	"strings"

	"github.com/nwverse/persona/server/internal/agentref"
	"github.com/nwverse/persona/server/internal/assistant/launch"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/domainkit/opt"
	"github.com/nwverse/persona/server/internal/domainkit/outcome"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/wireids"
)

// Facts gathers runtime declarations, channel supplies, launcher aliases, machine readiness, and per-(machine, runtime, channel)
// live model catalogs from application state into a launch.LaunchFacts snapshot. Entries that do not parse are skipped.
// The zero Facts holds nothing.
type Facts struct {
	signedInStandIn     *assistantwire.LaunchMachineFlagInput
	runtimes            []launch.RuntimeDecl
	channels            []launch.ChannelDecl
	launchers           []launch.LauncherBinding
	machines            []proto.MachineReadiness
	notLoggedIn         map[string][]launch.ChannelName
	pools               map[string][]launch.PoolName
	pairOffers          map[string][]launch.MachinePairOffer
	unhealthy           map[string][]launch.UnhealthyPair
	readonlyUnsupported map[string][]launch.LauncherAlias
	presets             []launch.PresetDecl
	spaceDefaults       launch.DefaultsLayer
	modelDefaults       launch.DefaultsLayer
	caller              launch.CallerAuthority
	hasCaller           bool
	preferHealthy       bool
}

// AddRuntime adds one runtime capability declaration with default host/policy context.
func (f *Facts) AddRuntime(cap proto.RuntimeCapability) {
	f.addRuntimeFor(cap, assistantwire.LaunchFactsSnapshot{})
}

func (f *Facts) addRuntimeFor(cap proto.RuntimeCapability, snap assistantwire.LaunchFactsSnapshot) {
	rt, rf := outcome.Unpack(launch.ParseRuntimeName(cap.Runtime))
	if rf != nil {
		return
	}
	var protocols []launch.Protocol
	for _, p := range cap.Protocols {
		if lp, pf := outcome.Unpack(launch.ParseProtocol(string(p))); pf == nil {
			protocols = append(protocols, lp)
		}
	}
	managed := launch.ManagedNo()
	if cap.Managed {
		managed = launch.ManagedYes()
	}
	var efforts []launch.Effort
	for _, e := range cap.Efforts {
		if le, ef := outcome.Unpack(launch.ParseEffort(e)); ef == nil {
			efforts = append(efforts, le)
		}
	}
	var families []launch.ModelFamily
	for _, fam := range cap.Families {
		if lf, ff := outcome.Unpack(launch.ParseModelFamily(fam)); ff == nil {
			families = append(families, lf)
		}
	}
	fast := launch.FastSpeedUnsupported()
	switch rt.Wire() {
	case "claude":
		fast = launch.FastSpeedSupported()
	case "codex":
		fast = launch.FastSpeedUltrafast()
	}
	// Claude Code, Codex, and Cursor have hook/sandbox or native plan-mode enforcement for dispatch readonly starts;
	// prompt-only work agents (agy, pi, etc.) do not. Other runtimes keep their existing declaration here and may still
	// be refused by the node's own start-time readonly argument checks.
	ro := launch.ReadonlyEnforced()
	if rt.Wire() == "agy" || (proto.IsWorkAgentType(rt.Wire()) && rt.Wire() != "cursor") {
		ro = launch.ReadonlyPromptOnly()
	}
	effortVia := toEffortWire(cap.EffortVia)
	effortPolicy := launch.EffortPolicyRefuseExplicit()
	switch {
	case proto.IsWorkAgentType(rt.Wire()):
		if cap.EffortVia == "" && len(efforts) == 0 {
			effortVia = launch.EffortWireNone()
		}
		effortPolicy = launch.EffortPolicyDrop()
	case proto.IsNoModeAgentType(rt.Wire()) && effortVia == launch.EffortWireNone():
		nonNativeHost := snap.EffectiveHost != "" && snap.EffectiveHost != proto.EngineHerdr && snap.EffectiveHost != proto.EngineOrca
		if nonNativeHost {
			effortVia = launch.EffortWireCLIFlag()
		} else if snap.DeferNoModeExplicitEffort {
			effortPolicy = launch.EffortPolicyPassthroughExplicit()
		}
	case snap.RequireCompatibleEffort:
		effortPolicy = launch.EffortPolicyRequireSupported()
	}
	decl, df := outcome.Unpack(
		launch.NewRuntimeDeclBuilder(rt).
			WithProtocols(launch.NewProtocolList(protocols), managed).
			WithEfforts(effortVia, launch.NewEffortList(efforts)).
			WithEffortPolicy(effortPolicy).
			WithCapabilities(launch.NewModelFamilyList(families), fast, ro).
			Build(),
	)
	if df == nil {
		f.runtimes = append(f.runtimes, decl)
	}
}

// AddChannel adds one channel supply declaration.
func (f *Facts) AddChannel(ch proto.ChannelSupply) {
	name, nf := outcome.Unpack(launch.ParseChannelName(ch.Name))
	if nf != nil {
		return
	}
	b := launch.NewChannelDeclBuilder(name, toChannelKind(ch.Kind), toModelPolicy(ch.ModelPolicy, ch.Models))
	if label, lf := outcome.Unpack(launch.ParseLabelText(ch.DisplayName)); lf == nil {
		b = b.WithDisplayName(label)
	}
	if rt, rf := outcome.Unpack(launch.ParseRuntimeName(ch.Runtime)); rf == nil {
		b = b.WithRuntime(rt)
	}
	var endpoints []launch.Protocol
	for _, ep := range ch.Endpoints {
		if lp, pf := outcome.Unpack(launch.ParseProtocol(string(ep))); pf == nil {
			endpoints = append(endpoints, lp)
		}
	}
	if len(endpoints) > 0 {
		b = b.WithEndpoints(launch.NewProtocolList(endpoints))
	}
	offers := toModelOffers(ch.Models, nil)
	if len(offers) > 0 {
		b = b.WithOffers(launch.NewModelOfferList(offers), opt.None[launch.ModelID](), opt.None[launch.Effort]())
	}
	decl, df := outcome.Unpack(b.Build())
	if df == nil {
		f.channels = append(f.channels, decl)
	}
}

// AddAlias adds one legacy launcher alias mapping.
func (f *Facts) AddAlias(alias proto.LauncherAlias) {
	la, af := outcome.Unpack(launch.ParseLauncherAlias(alias.Launcher))
	rt, rf := outcome.Unpack(launch.ParseRuntimeName(alias.Spec.Runtime))
	ch, cf := outcome.Unpack(launch.ParseChannelName(alias.Spec.Channel))
	if af != nil || rf != nil || cf != nil {
		return
	}
	var defModel opt.Option[launch.ModelQuery]
	if mq, mf := outcome.Unpack(launch.ParseModelQuery(alias.Spec.Model)); mf == nil {
		defModel = opt.Some(mq)
	}
	binding, bf := outcome.Unpack(launch.NewLauncherBinding(la, rt, ch, defModel))
	if bf != nil {
		return
	}
	if eff, ef := outcome.Unpack(launch.ParseEffort(alias.Spec.Effort)); ef == nil {
		binding = binding.WithDefaultEffort(eff)
	}
	f.launchers = append(f.launchers, binding)
}

// AddMachine adds one computer's readiness record.
func (f *Facts) AddMachine(mr proto.MachineReadiness) {
	if _, mf := outcome.Unpack(agentref.ParseMachineID(mr.Machine)); mf != nil {
		return
	}
	f.machines = append(f.machines, mr)
}

// MarkNotLoggedIn records that a native channel on machine is in neutral not-logged-in state.
func (f *Facts) MarkNotLoggedIn(machine, channel string) {
	ch, cf := outcome.Unpack(launch.ParseChannelName(channel))
	if cf != nil || strings.TrimSpace(machine) == "" {
		return
	}
	if f.notLoggedIn == nil {
		f.notLoggedIn = map[string][]launch.ChannelName{}
	}
	f.notLoggedIn[machine] = append(f.notLoggedIn[machine], ch)
}

// AddMachinePool records that machine belongs to execution pool.
func (f *Facts) AddMachinePool(machine, pool string) {
	p, pf := outcome.Unpack(launch.ParsePoolName(pool))
	if pf != nil || strings.TrimSpace(machine) == "" {
		return
	}
	if f.pools == nil {
		f.pools = map[string][]launch.PoolName{}
	}
	f.pools[machine] = append(f.pools[machine], p)
}

// MarkUnhealthyPair records an actively failing (optional runtime, channel) pair on machine
// from the same health source as machines_list failing_launchers.
func (f *Facts) MarkUnhealthyPair(machine, runtime, channel string) {
	f.markUnhealthyPair(machine, runtime, channel, false)
}

// MarkDeferrableUnhealthyPair records an actively failing pair that UnhealthyPolicyPrefer may
// fall back to when pinned or when no healthy alternative exists on machine.
func (f *Facts) MarkDeferrableUnhealthyPair(machine, runtime, channel string) {
	f.markUnhealthyPair(machine, runtime, channel, true)
}

func (f *Facts) markUnhealthyPair(machine, runtime, channel string, deferrable bool) {
	ch, cf := outcome.Unpack(launch.ParseChannelName(channel))
	if cf != nil || strings.TrimSpace(machine) == "" {
		return
	}
	var rt opt.Option[launch.RuntimeName]
	if strings.TrimSpace(runtime) != "" {
		parsed, rf := outcome.Unpack(launch.ParseRuntimeName(runtime))
		if rf != nil {
			return
		}
		rt = opt.Some(parsed)
	}
	pair, pf := outcome.Unpack(launch.NewUnhealthyPair(rt, ch))
	if pf != nil {
		return
	}
	if deferrable {
		pair = pair.Deferrable()
	}
	if f.unhealthy == nil {
		f.unhealthy = map[string][]launch.UnhealthyPair{}
	}
	f.unhealthy[machine] = append(f.unhealthy[machine], pair)
}

// AddPreset adds one named preset candidate (tier) to the facts snapshot.
func (f *Facts) AddPreset(in assistantwire.LaunchPresetInput) {
	name, nf := outcome.Unpack(launch.ParsePresetName(in.Name))
	if nf != nil {
		return
	}
	b := launch.NewPresetDeclBuilder(name).WithExecution(
		optRuntime(in.Runtime),
		optChannel(in.Channel),
		optModelQuery(in.Model),
		optEffortParse(in.Effort),
	)
	if la, af := outcome.Unpack(launch.ParseLauncherAlias(in.Launcher)); af == nil {
		b = b.WithLauncher(la)
	}
	b = b.WithOptions(
		optSpeed(in.Speed),
		optCapability(in.Capability),
		optHost(in.Host),
		optLabelParse(in.Description),
	)
	if decl, df := outcome.Unpack(b.Build()); df == nil {
		f.presets = append(f.presets, decl)
	}
}

// SetSpaceDefaults sets the SpaceProfile defaults layer (higher priority than ModelConfig).
func (f *Facts) SetSpaceDefaults(in assistantwire.LaunchDefaultsInput) {
	if layer, ok := buildDefaultsLayer(in); ok {
		f.spaceDefaults = layer
	}
}

// SetModelDefaults sets the Model configuration › Agents defaults layer.
func (f *Facts) SetModelDefaults(in assistantwire.LaunchDefaultsInput) {
	if layer, ok := buildDefaultsLayer(in); ok {
		f.modelDefaults = layer
	}
}

// SetCaller sets the caller's proven authority ceiling, parent session, outbound policy, and prompt-readonly policy.
func (f *Facts) SetCaller(in assistantwire.LaunchCallerInput) {
	ceiling, cf := outcome.Unpack(parseCapabilityString(in.Ceiling))
	if cf != nil {
		ceiling = launch.CapabilityReadonly()
	}
	var parent opt.Option[agentref.Ref]
	if strings.TrimSpace(in.ParentMachine) != "" && strings.TrimSpace(in.ParentSession) != "" {
		if ref, rf := outcome.Unpack(agentref.ParseRef(in.ParentMachine, in.ParentSession)); rf == nil {
			parent = opt.Some(ref)
		}
	}
	outbound := launch.OutboundAllowed()
	if strings.EqualFold(strings.TrimSpace(in.Outbound), "denied") {
		outbound = launch.OutboundDenied()
	}
	promptRO := launch.PromptReadonlyDenied()
	if in.PromptReadonly {
		promptRO = launch.PromptReadonlyAllowed()
	}
	if auth, af := outcome.Unpack(launch.NewCallerAuthority(ceiling, parent, outbound, promptRO)); af == nil {
		f.caller = auth
		f.hasCaller = true
	}
}

// AddPairCatalog attaches the per-machine live/hydrated model catalog for one (runtime, channel) pair, with the
// runtime's own model aliases: each offer takes the aliases that stand for it, and the ones pinned to no listed model
// stay the runtime's to resolve.
func (f *Facts) AddPairCatalog(pc assistantwire.LaunchPairCatalogInput) {
	rt, rf := outcome.Unpack(launch.ParseRuntimeName(pc.Runtime))
	ch, cf := outcome.Unpack(launch.ParseChannelName(pc.Channel))
	if rf != nil || cf != nil || strings.TrimSpace(pc.Machine) == "" {
		return
	}
	state := launch.CatalogStateUnknown()
	if pc.Known {
		state = launch.CatalogStateKnown()
	}
	offers := toModelOffers(pc.Supply.Models, pc.ModelAliases)
	po, pf := outcome.Unpack(launch.NewMachinePairOffer(rt, ch, state, launch.NewModelOfferList(offers)))
	if pf != nil {
		return
	}
	if own := toModelQueries(pc.RuntimeAliases); len(own) > 0 {
		po = po.WithRuntimeAliases(launch.NewModelQueryList(own))
	}
	if f.pairOffers == nil {
		f.pairOffers = map[string][]launch.MachinePairOffer{}
	}
	f.pairOffers[pc.Machine] = append(f.pairOffers[pc.Machine], po)
}

// MarkReadonlyUnsupported records a launcher whose node cannot enforce read-only.
func (f *Facts) MarkReadonlyUnsupported(machine, name string) {
	alias, err := outcome.Unpack(launch.ParseLauncherAlias(name))
	if err != nil {
		return
	}
	if f.readonlyUnsupported == nil {
		f.readonlyUnsupported = make(map[string][]launch.LauncherAlias)
	}
	f.readonlyUnsupported[machine] = append(f.readonlyUnsupported[machine], alias)
}

// Build validates and returns the assembled launch.LaunchFacts.
func (f *Facts) Build() outcome.Of[launch.LaunchFacts, launch.Fail] {
	var machines []launch.MachineFact
	for _, mr := range f.machines {
		id, mf := outcome.Unpack(agentref.ParseMachineID(mr.Machine))
		if mf != nil {
			continue
		}
		online := launch.MachineStatusOffline()
		if mr.Online {
			online = launch.MachineStatusOnline()
		}
		readiness := launch.ReadinessUnknown()
		if mr.Known {
			readiness = launch.ReadinessKnown()
		}
		var rts []launch.RuntimeName
		for _, r := range mr.Runtimes {
			if lr, rf := outcome.Unpack(launch.ParseRuntimeName(r)); rf == nil {
				rts = append(rts, lr)
			}
		}
		var chs []launch.ChannelName
		for _, c := range mr.Channels {
			if lc, cf := outcome.Unpack(launch.ParseChannelName(c)); cf == nil {
				chs = append(chs, lc)
			}
		}
		b := launch.NewMachineFactBuilder(id, online, readiness).
			WithReadonlyUnsupported(launch.NewLauncherAliasList(f.readonlyUnsupported[mr.Machine])).
			WithInventory(
				launch.NewRuntimeNameList(rts),
				launch.NewChannelNameList(chs),
				launch.NewChannelNameList(f.notLoggedIn[mr.Machine]),
			)
		if label, lf := outcome.Unpack(launch.ParseLabelText(mr.Name)); lf == nil {
			b = b.WithDisplayName(label)
		}
		if pools := f.pools[mr.Machine]; len(pools) > 0 {
			b = b.WithPools(launch.NewPoolNameList(pools))
		}
		if offers := f.pairOffers[mr.Machine]; len(offers) > 0 {
			b = b.WithPairOffers(launch.NewMachinePairOfferList(offers))
		}
		if pref := f.signedInStandIn; pref != nil && pref.Machine == mr.Machine {
			if ch, err := outcome.Unpack(launch.ParseChannelName(pref.Channel)); err == nil {
				b = b.WithSignedInStandIn(ch)
			}
		}
		if unhealthy := f.unhealthy[mr.Machine]; len(unhealthy) > 0 {
			b = b.WithUnhealthyPairs(launch.NewUnhealthyPairList(unhealthy))
		}
		built, bf := outcome.Unpack(b.Build())
		if bf == nil {
			machines = append(machines, built)
		}
	}
	fb := launch.NewLaunchFactsBuilder().
		WithDeclarations(
			launch.NewRuntimeDeclList(f.runtimes),
			launch.NewChannelDeclList(f.channels),
			launch.NewLauncherBindingList(f.launchers),
		).
		WithMachines(launch.NewMachineFactList(machines)).
		WithPresets(launch.NewPresetDeclList(f.presets)).
		WithDefaults(f.spaceDefaults, f.modelDefaults)
	if f.hasCaller {
		fb = fb.WithCaller(f.caller)
	}
	if f.preferHealthy {
		fb = fb.WithUnhealthyPolicy(launch.UnhealthyPolicyPrefer())
	}
	return fb.Build()
}

// ProjectCatalog runs launch.ProjectCatalog with an optional single-computer filter.
// An invalid non-empty machine string yields an empty CatalogView.
func ProjectCatalog(facts launch.LaunchFacts, machine string) launch.CatalogView {
	trimmed := strings.TrimSpace(machine)
	if trimmed == "" {
		return launch.ProjectCatalog(facts, opt.None[agentref.MachineID]())
	}
	id, mf := outcome.Unpack(agentref.ParseMachineID(trimmed))
	if mf != nil {
		var empty launch.CatalogView
		return empty
	}
	return launch.ProjectCatalog(facts, opt.Some(id))
}

// WireCatalog converts a launch.CatalogView into contract wire structs for discovery outlets.
func WireCatalog(view launch.CatalogView) []assistantwire.LaunchCatalogMachine {
	var vis catalogViewVisitor
	view.Accept(&vis)
	if vis.machines == nil {
		return []assistantwire.LaunchCatalogMachine{}
	}
	return vis.machines
}

// InspectFailure converts a launch.Fail into a contract LaunchFailureDetail for refusal formatting.
func InspectFailure(f launch.Fail) assistantwire.LaunchFailureDetail {
	detail := launch.InspectFailure(f)
	var vis failureDetailVisitor
	detail.Accept(&vis)
	return vis.out
}

// --- Core -> Wire conversion helpers ---

// toModelQueries are names as model queries, in order, without the ones that are none.
func toModelQueries(names []string) []launch.ModelQuery {
	var out []launch.ModelQuery
	for _, name := range names {
		if q, qf := outcome.Unpack(launch.ParseModelQuery(name)); qf == nil {
			out = append(out, q)
		}
	}
	return out
}

// toModelOffers are models as offers; aliases (a name to the canonical ID it stands for) go to the offer they name.
func toModelOffers(models []proto.ChannelModel, aliases map[string]string) []launch.ModelOffer {
	if len(models) == 0 {
		return nil
	}
	out := make([]launch.ModelOffer, 0, len(models))
	for _, m := range models {
		id, mf := outcome.Unpack(launch.ParseModelID(m.Canonical))
		if mf != nil {
			continue
		}
		b := launch.NewModelOfferBuilder(id)
		var named []string
		for _, alias := range slices.Sorted(maps.Keys(aliases)) {
			if aliases[alias] == m.Canonical {
				named = append(named, alias)
			}
		}
		if qs := toModelQueries(named); len(qs) > 0 {
			b = b.WithAliases(launch.NewModelQueryList(qs))
		}
		if label, lf := outcome.Unpack(launch.ParseLabelText(m.Name)); lf == nil {
			b = b.WithDisplayName(label)
		}
		if fam, ff := outcome.Unpack(launch.ParseModelFamily(m.Family)); ff == nil {
			b = b.WithFamily(fam)
		}
		var efforts []launch.Effort
		for _, e := range m.Efforts {
			if le, ef := outcome.Unpack(launch.ParseEffort(e)); ef == nil {
				efforts = append(efforts, le)
			}
		}
		var defEffort opt.Option[launch.Effort]
		if de, ef := outcome.Unpack(launch.ParseEffort(m.DefaultEffort)); ef == nil {
			defEffort = opt.Some(de)
		}
		if len(efforts) > 0 || !defEffort.IsNone() {
			b = b.WithEfforts(launch.NewEffortList(efforts), defEffort)
		}
		tier := launch.EdgeTierNative()
		var wireModel opt.Option[launch.ModelID]
		ew := launch.EffortWireCLIFlag()
		if len(m.Edges) > 0 {
			best := m.Edges[0]
			for _, edge := range m.Edges[1:] {
				if edge.Tier.Rank() < best.Tier.Rank() {
					best = edge
				}
			}
			tier = toEdgeTier(best.Tier)
			if wm, wf := outcome.Unpack(launch.ParseModelID(best.WireModel)); wf == nil {
				wireModel = opt.Some(wm)
			}
			if best.EffortVia != "" {
				ew = toEffortWire(best.EffortVia)
			}
		}
		if m.EffortWire != nil {
			ew = toEffortWire(m.EffortWire.Via)
			if len(m.EffortWire.Map) > 0 {
				keys := make([]string, 0, len(m.EffortWire.Map))
				for k := range m.EffortWire.Map {
					keys = append(keys, k)
				}
				slices.Sort(keys)
				var mappings []launch.EffortModelMapping
				for _, k := range keys {
					eff, ef := outcome.Unpack(launch.ParseEffort(k))
					mid, mf := outcome.Unpack(launch.ParseModelID(m.EffortWire.Map[k]))
					if ef == nil && mf == nil {
						mappings = append(mappings, launch.NewEffortModelMapping(eff, mid))
					}
				}
				if len(mappings) > 0 {
					b = b.WithEffortModels(launch.NewEffortModelList(mappings))
				}
			}
		}
		b = b.WithWire(tier, wireModel, ew)
		offer, of := outcome.Unpack(b.Build())
		if of == nil {
			out = append(out, offer)
		}
	}
	return out
}

func toChannelKind(k proto.ChannelKind) launch.ChannelKind {
	switch k {
	case proto.ChannelManaged:
		return launch.ChannelKindManaged()
	case proto.ChannelExternalShell:
		return launch.ChannelKindExternalShell()
	default:
		return launch.ChannelKindNative()
	}
}

func toModelPolicy(p *proto.ModelPolicy, models []proto.ChannelModel) launch.ModelPolicy {
	// Discovery fills the model list; it does not replace an explicit passthrough mode, whose list is only a recommendation.
	if p != nil && p.Mode == proto.ModelPolicyPassthrough {
		return launch.ModelPolicyPassthrough()
	}
	if p != nil && p.Discover != nil {
		return launch.ModelPolicyDiscover()
	}
	if proto.EffectiveModelPolicy(p, models) == proto.ModelPolicyFixed {
		return launch.ModelPolicyFixed()
	}
	return launch.ModelPolicyPassthrough()
}

func toEdgeTier(t proto.EdgeTier) launch.EdgeTier {
	switch t {
	case proto.EdgeBridgedStable:
		return launch.EdgeTierBridgedStable()
	case proto.EdgeBridgedExperimental:
		return launch.EdgeTierBridgedExperimental()
	default:
		return launch.EdgeTierNative()
	}
}

func toEffortWire(v proto.EffortVia) launch.EffortWire {
	switch v {
	case proto.EffortEnv:
		return launch.EffortWireEnv()
	case proto.EffortACPConfig:
		return launch.EffortWireACPConfig()
	case proto.EffortModelSuffix:
		return launch.EffortWireModelSuffix()
	case proto.EffortNone:
		return launch.EffortWireNone()
	default:
		return launch.EffortWireCLIFlag()
	}
}

// --- Visitors ---

type catalogViewVisitor struct {
	machines []assistantwire.LaunchCatalogMachine
}

func (v *catalogViewVisitor) VisitCatalogView(machines launch.MachineCatalogList) {
	var lv machineListVisitor
	machines.Accept(&lv)
	v.machines = lv.items
}

type machineListVisitor struct {
	items []assistantwire.LaunchCatalogMachine
}

func (v *machineListVisitor) VisitMachineCatalogItem(mc launch.MachineCatalog) {
	var one machineCatalogVisitor
	mc.Accept(&one)
	v.items = append(v.items, one.out)
}

type machineCatalogVisitor struct {
	out assistantwire.LaunchCatalogMachine
}

func (v *machineCatalogVisitor) VisitMachineCatalog(machine agentref.MachineID, displayName opt.Option[launch.LabelText], runtimes launch.RuntimeCatalogList) {
	var rv runtimeListVisitor
	runtimes.Accept(&rv)
	v.out = assistantwire.LaunchCatalogMachine{
		Machine:  wireids.MachineID(machine.Wire()),
		Name:     optLabel(displayName),
		Runtimes: rv.items,
	}
}

type runtimeListVisitor struct {
	items []assistantwire.LaunchCatalogRuntime
}

func (v *runtimeListVisitor) VisitRuntimeCatalogItem(rt launch.RuntimeCatalog) {
	var one runtimeCatalogVisitor
	rt.Accept(&one)
	v.items = append(v.items, one.out)
}

type runtimeCatalogVisitor struct {
	out assistantwire.LaunchCatalogRuntime
}

func (v *runtimeCatalogVisitor) VisitRuntimeCatalog(runtime launch.RuntimeName, channels launch.ChannelCatalogList) {
	var cv channelListVisitor
	channels.Accept(&cv)
	v.out = assistantwire.LaunchCatalogRuntime{
		Runtime:  runtime.Wire(),
		Channels: cv.items,
	}
}

type channelListVisitor struct {
	items []assistantwire.LaunchCatalogChannel
}

func (v *channelListVisitor) VisitChannelCatalogItem(ch launch.ChannelCatalog) {
	var one channelCatalogVisitor
	ch.Accept(&one)
	v.items = append(v.items, one.out)
}

type channelCatalogVisitor struct {
	out assistantwire.LaunchCatalogChannel
}

func (v *channelCatalogVisitor) VisitChannelCatalogMeta(channel launch.ChannelName, displayName opt.Option[launch.LabelText], kind launch.ChannelKind, policy launch.ModelPolicy) {
	v.out.Channel = channel.Wire()
	v.out.Name = optLabel(displayName)
	v.out.Kind = readChannelKind(kind)
	v.out.Policy = readModelPolicy(policy)
}

func (v *channelCatalogVisitor) VisitChannelCatalogModels(models launch.CatalogModelList, overflow launch.Count) {
	var mv catalogModelListVisitor
	models.Accept(&mv)
	v.out.Models = mv.items
	v.out.MoreModels = overflow.Wire()
}

type catalogModelListVisitor struct {
	items []assistantwire.LaunchCatalogModel
}

func (v *catalogModelListVisitor) VisitCatalogModelItem(m launch.CatalogModel) {
	var one catalogModelVisitor
	m.Accept(&one)
	v.items = append(v.items, one.out)
}

type catalogModelVisitor struct {
	out assistantwire.LaunchCatalogModel
}

func (v *catalogModelVisitor) VisitCatalogModelIdentity(canonical launch.ModelID, displayName opt.Option[launch.LabelText]) {
	v.out.Canonical = canonical.Wire()
	v.out.Name = optLabel(displayName)
}

func (v *catalogModelVisitor) VisitCatalogModelCapabilities(efforts launch.EffortList, defaultEffort opt.Option[launch.Effort], tier launch.EdgeTier, recommended launch.ModelRecommended) {
	v.out.Efforts = readEffortList(efforts)
	v.out.DefaultEffort = optEffort(defaultEffort)
	v.out.Tier = readEdgeTier(tier)
	v.out.Bridged = tier.IsBridged()
	v.out.Recommended = recommended.IsRecommended()
}

// --- Failure detail visitors ---

type failureDetailVisitor struct {
	out assistantwire.LaunchFailureDetail
}

func (v *failureDetailVisitor) VisitFailureSummary(
	kind launch.FailureKind,
	query opt.Option[launch.ModelQuery],
	candidates launch.ModelIDList,
	alternatives launch.ExecAlternativeList,
) {
	v.out.Code = readFailureKind(kind)
	v.out.Query = opt.Fold(query, func(q launch.ModelQuery) string { return q.Wire() }, func() string { return "" })
	var cv modelIDListVisitor
	candidates.Accept(&cv)
	v.out.Candidates = cv.ids
	var av altListVisitor
	alternatives.Accept(&av)
	v.out.Alternatives = av.items
}

func (v *failureDetailVisitor) VisitFailureContext(
	refusalCatalog launch.ModelRefusalCatalog,
	machine opt.Option[agentref.MachineID],
	runtime opt.Option[launch.RuntimeName],
	channel opt.Option[launch.ChannelName],
) {
	var rv refusalCatalogVisitor
	refusalCatalog.Accept(&rv)
	v.out.Available = rv.models
	v.out.MoreModels = rv.overflow
	v.out.Machine = opt.Fold(machine, func(m agentref.MachineID) wireids.MachineID { return wireids.MachineID(m.Wire()) }, func() wireids.MachineID { return "" })
	v.out.Runtime = opt.Fold(runtime, func(r launch.RuntimeName) string { return r.Wire() }, func() string { return "" })
	v.out.Channel = opt.Fold(channel, func(c launch.ChannelName) string { return c.Wire() }, func() string { return "" })
}

func (v *failureDetailVisitor) VisitFailureConstraints(
	machineReason opt.Option[launch.MachineBlock],
	runtimeReason opt.Option[launch.RuntimeBlock],
	channelReason opt.Option[launch.ChannelBlock],
	requestedCap opt.Option[launch.Capability],
) {
	if !machineReason.IsNone() {
		v.out.BlockReason = opt.Fold(machineReason, readMachineBlock, func() string { return "" })
	}
	if !runtimeReason.IsNone() {
		v.out.BlockReason = opt.Fold(runtimeReason, readRuntimeBlock, func() string { return "" })
	}
	if !channelReason.IsNone() {
		v.out.BlockReason = opt.Fold(channelReason, readChannelBlock, func() string { return "" })
	}
	v.out.RequestedCap = opt.Fold(requestedCap, readCapability, func() string { return "" })
}

func (v *failureDetailVisitor) VisitFailureLimits(
	ceilingCap opt.Option[launch.Capability],
	requestedEff opt.Option[launch.Effort],
	supportedEffs launch.EffortList,
	requestedSpeed opt.Option[launch.Speed],
) {
	v.out.CeilingCap = opt.Fold(ceilingCap, readCapability, func() string { return "" })
	v.out.RequestedEffort = optEffort(requestedEff)
	v.out.SupportedEfforts = readEffortList(supportedEffs)
	if !requestedSpeed.IsNone() {
		v.out.BlockReason = opt.Fold(requestedSpeed, readSpeed, func() string { return "" })
	}
}

type modelIDListVisitor struct{ ids []string }

func (v *modelIDListVisitor) VisitModelIDItem(id launch.ModelID) {
	v.ids = append(v.ids, id.Wire())
}

type altListVisitor struct {
	items []assistantwire.LaunchAlternative
}

func (v *altListVisitor) VisitAlternativeItem(alt launch.ExecAlternative) {
	var one altVisitor
	alt.Accept(&one)
	v.items = append(v.items, one.out)
}

type altVisitor struct {
	out assistantwire.LaunchAlternative
}

func (v *altVisitor) VisitExecAlternative(runtime launch.RuntimeName, channel launch.ChannelName, tier launch.EdgeTier) {
	v.out = assistantwire.LaunchAlternative{
		Runtime: runtime.Wire(),
		Channel: channel.Wire(),
		Tier:    readEdgeTier(tier),
	}
}

type refusalCatalogVisitor struct {
	models   []assistantwire.LaunchCatalogModel
	overflow int
}

func (v *refusalCatalogVisitor) VisitModelRefusalCatalog(shown launch.ModelOfferList, overflow launch.Count) {
	var lv modelOfferListVisitor
	shown.Accept(&lv)
	v.models = lv.items
	v.overflow = overflow.Wire()
}

type modelOfferListVisitor struct {
	items []assistantwire.LaunchCatalogModel
}

func (v *modelOfferListVisitor) VisitModelOfferItem(offer launch.ModelOffer) {
	var one modelOfferVisitor
	offer.Accept(&one)
	v.items = append(v.items, one.out)
}

type modelOfferVisitor struct {
	out assistantwire.LaunchCatalogModel
}

func (v *modelOfferVisitor) VisitModelOfferIdentity(canonical launch.ModelID, displayName opt.Option[launch.LabelText], _ opt.Option[launch.ModelFamily]) {
	v.out.Canonical = canonical.Wire()
	v.out.Name = optLabel(displayName)
}

func (v *modelOfferVisitor) VisitModelOfferCapabilities(efforts launch.EffortList, defaultEffort opt.Option[launch.Effort], tier launch.EdgeTier, recommended launch.ModelRecommended) {
	v.out.Efforts = readEffortList(efforts)
	v.out.DefaultEffort = optEffort(defaultEffort)
	v.out.Tier = readEdgeTier(tier)
	v.out.Bridged = tier.IsBridged()
	v.out.Recommended = recommended.IsRecommended()
}

// --- Closed-set readers ---

func optLabel(o opt.Option[launch.LabelText]) string {
	return opt.Fold(o, func(l launch.LabelText) string { return l.Wire() }, func() string { return "" })
}

func optEffort(o opt.Option[launch.Effort]) string {
	return opt.Fold(o, readEffort, func() string { return "" })
}

type effortListVisitor struct{ items []string }

func (v *effortListVisitor) VisitEffortItem(e launch.Effort) {
	v.items = append(v.items, readEffort(e))
}

func readEffortList(list launch.EffortList) []string {
	var v effortListVisitor
	list.Accept(&v)
	return slices.Clone(v.items)
}

type effortWord struct{ s string }

func (w *effortWord) VisitEffortAuto() { w.s = "auto" }

func (w *effortWord) VisitEffortNone() { w.s = "none" }

func (w *effortWord) VisitEffortMinimal() { w.s = "minimal" }

func (w *effortWord) VisitEffortLow() { w.s = "low" }

func (w *effortWord) VisitEffortMedium() { w.s = "medium" }

func (w *effortWord) VisitEffortHigh() { w.s = "high" }

func (w *effortWord) VisitEffortXHigh() { w.s = "xhigh" }

func (w *effortWord) VisitEffortMax() { w.s = "max" }

func (w *effortWord) VisitEffortUltra() { w.s = "ultra" }

func readEffort(e launch.Effort) string {
	var w effortWord
	e.Accept(&w)
	return w.s
}

type edgeTierWord struct{ t proto.EdgeTier }

func (w *edgeTierWord) VisitEdgeNative() { w.t = proto.EdgeNative }

func (w *edgeTierWord) VisitEdgeBridgedStable() { w.t = proto.EdgeBridgedStable }

func (w *edgeTierWord) VisitEdgeBridgedExperimental() { w.t = proto.EdgeBridgedExperimental }

func readEdgeTier(t launch.EdgeTier) proto.EdgeTier {
	var w edgeTierWord
	t.Accept(&w)
	return w.t
}

type channelKindWord struct{ k proto.ChannelKind }

func (w *channelKindWord) VisitChannelNative() { w.k = proto.ChannelNative }

func (w *channelKindWord) VisitChannelManaged() { w.k = proto.ChannelManaged }

func (w *channelKindWord) VisitChannelExternalShell() { w.k = proto.ChannelExternalShell }

func readChannelKind(k launch.ChannelKind) proto.ChannelKind {
	var w channelKindWord
	k.Accept(&w)
	return w.k
}

type modelPolicyWord struct{ p proto.ModelPolicyMode }

func (w *modelPolicyWord) VisitModelPolicyFixed() { w.p = proto.ModelPolicyFixed }

func (w *modelPolicyWord) VisitModelPolicyPassthrough() { w.p = proto.ModelPolicyPassthrough }

func (w *modelPolicyWord) VisitModelPolicyDiscover() { w.p = proto.ModelPolicyFixed }

func readModelPolicy(p launch.ModelPolicy) proto.ModelPolicyMode {
	var w modelPolicyWord
	p.Accept(&w)
	return w.p
}

type failureKindWord struct {
	c assistantwire.LaunchFailureCode
}

func (w *failureKindWord) VisitFailureInvalid() { w.c = assistantwire.LaunchFailInvalid }

func (w *failureKindWord) VisitFailureModelNotFound() { w.c = assistantwire.LaunchFailModelNotFound }

func (w *failureKindWord) VisitFailureModelAmbiguous() { w.c = assistantwire.LaunchFailModelAmbiguous }

func (w *failureKindWord) VisitFailureEffortConflict() { w.c = assistantwire.LaunchFailEffortConflict }

func (w *failureKindWord) VisitFailureEffortUnsupported() {
	w.c = assistantwire.LaunchFailEffortUnsupported
}

func (w *failureKindWord) VisitFailureMachineUnavailable() {
	w.c = assistantwire.LaunchFailMachineUnavailable
}

func (w *failureKindWord) VisitFailureRuntimeUnavailable() {
	w.c = assistantwire.LaunchFailRuntimeUnavailable
}

func (w *failureKindWord) VisitFailureChannelUnavailable() {
	w.c = assistantwire.LaunchFailChannelUnavailable
}

func (w *failureKindWord) VisitFailureCapabilityExceeded() {
	w.c = assistantwire.LaunchFailCapabilityExceeded
}

func (w *failureKindWord) VisitFailureSpeedUnsupported() {
	w.c = assistantwire.LaunchFailSpeedUnsupported
}

func (w *failureKindWord) VisitFailurePresetUnknown() { w.c = assistantwire.LaunchFailPresetUnknown }

func (w *failureKindWord) VisitFailureLauncherUnknown() {
	w.c = assistantwire.LaunchFailLauncherUnknown
}

func readFailureKind(k launch.FailureKind) assistantwire.LaunchFailureCode {
	var w failureKindWord
	k.Accept(&w)
	return w.c
}

type machineBlockWord struct{ s string }

func (w *machineBlockWord) VisitMachineUnknown() { w.s = "unknown" }

func (w *machineBlockWord) VisitMachineOffline() { w.s = "offline" }

func (w *machineBlockWord) VisitMachineNoCandidate() { w.s = "no_candidate" }

func readMachineBlock(r launch.MachineBlock) string {
	var w machineBlockWord
	r.Accept(&w)
	return w.s
}

type runtimeBlockWord struct{ s string }

func (w *runtimeBlockWord) VisitRuntimeUnknown() { w.s = "unknown" }

func (w *runtimeBlockWord) VisitRuntimeNotInstalled() { w.s = "not_installed" }

func (w *runtimeBlockWord) VisitRuntimeReadonlyUnsupported() { w.s = "readonly_unsupported" }

func readRuntimeBlock(r launch.RuntimeBlock) string {
	var w runtimeBlockWord
	r.Accept(&w)
	return w.s
}

type channelBlockWord struct{ s string }

func (w *channelBlockWord) VisitChannelUnknown() { w.s = "unknown" }

func (w *channelBlockWord) VisitChannelNotLoggedIn() { w.s = "not_logged_in" }

func (w *channelBlockWord) VisitChannelOutOfScope() { w.s = "out_of_scope" }

func (w *channelBlockWord) VisitChannelNotReady() { w.s = "not_ready" }

func (w *channelBlockWord) VisitChannelUnhealthy()    { w.s = "unhealthy" }
func (w *channelBlockWord) VisitChannelIncompatible() { w.s = "incompatible" }

func readChannelBlock(r launch.ChannelBlock) string {
	var w channelBlockWord
	r.Accept(&w)
	return w.s
}

type capWord struct{ s string }

func (w *capWord) VisitCapabilityReadonly() { w.s = "readonly" }

func (w *capWord) VisitCapabilityWorkspace() { w.s = "workspace" }

func (w *capWord) VisitCapabilityFull() { w.s = "full" }

func readCapability(c launch.Capability) string {
	var w capWord
	c.Accept(&w)
	return w.s
}
