// Package launchtest provides test-only visitors and snapshots for inspecting launch domain values in black-box tests.
//
//persona:layer testkit
package launchtest

import (
	"github.com/nwverse/persona/server/internal/agentref"
	"github.com/nwverse/persona/server/internal/assistant/launch"
	"github.com/nwverse/persona/server/internal/domainkit/opt"
)

// MatchSnapshot captures a launch.ModelMatch as plain values for assertions.
type MatchSnapshot struct {
	Canonical      string
	WireModel      string
	RuntimeDefault bool
	Effort         string
	Step           string
	Verification   string
	Tier           string
	EffortWire     string
}

// ReadMatch extracts a MatchSnapshot from m via its visitor.
func ReadMatch(m launch.ModelMatch) MatchSnapshot {
	v := &matchVisitor{}
	m.Accept(v)
	return v.out
}

type matchVisitor struct{ out MatchSnapshot }

func (v *matchVisitor) VisitModelMatchIdentity(
	canonical opt.Option[launch.ModelID],
	wireModel opt.Option[launch.ModelID],
	target launch.ModelTarget,
	matchedEffort opt.Option[launch.Effort],
) {
	v.out.Canonical = optModelID(canonical)
	v.out.WireModel = optModelID(wireModel)
	v.out.RuntimeDefault = target.IsRuntimeDefault()
	v.out.Effort = optEffort(matchedEffort)
}

func (v *matchVisitor) VisitModelMatchMeta(
	step launch.MatchStep,
	verification launch.Verification,
	tier launch.EdgeTier,
	effortWire launch.EffortWire,
) {
	v.out.Step = readStep(step)
	v.out.Verification = readVerification(verification)
	v.out.Tier = readTier(tier)
	v.out.EffortWire = readEffortWire(effortWire)
}

// NoticeSnapshot captures one launch.ResolutionNotice for assertions.
type NoticeSnapshot struct {
	Kind           string
	Original       string
	Replacement    string
	DroppedEffort  string
	SkippedRuntime string
	SkippedChannel string
}

// ResolvedSnapshot captures a launch.ResolvedLaunch for assertions.
type ResolvedSnapshot struct {
	Machine        string
	Runtime        string
	Channel        string
	Model          string
	Effort         string
	RuntimeSource  string
	ChannelSource  string
	ModelSource    string
	EffortSource   string
	SpeedSource    string
	CapSource      string
	WireModel      string
	WireEffort     string
	Folded         bool
	Tier           string
	Speed          string
	Host           string
	Workdir        string
	Branch         string
	Capability     string
	Outbound       string
	PlanThen       string
	LegacyLauncher string
	LegacyMode     string
	ParentMachine  string
	ParentSession  string
	Todo           string
	Preset         string
	Notices        []NoticeSnapshot
}

// ReadResolved extracts a ResolvedSnapshot from r via its visitor.
func ReadResolved(r launch.ResolvedLaunch) ResolvedSnapshot {
	v := &resolvedVisitor{}
	r.Accept(v)
	return v.out
}

type resolvedVisitor struct{ out ResolvedSnapshot }

func (v *resolvedVisitor) VisitResolvedTarget(
	machine agentref.MachineID,
	spec launch.ExecSpec,
	sources launch.DimensionSources,
	preset opt.Option[launch.PresetName],
) {
	v.out.Machine = machine.Wire()
	sv := &specVisitor{}
	spec.Accept(sv)
	v.out.Runtime = sv.runtime
	v.out.Channel = sv.channel
	v.out.Model = sv.model
	v.out.Effort = sv.effort

	srcv := &sourcesVisitor{}
	sources.Accept(srcv)
	v.out.RuntimeSource = srcv.runtime
	v.out.ChannelSource = srcv.channel
	v.out.ModelSource = srcv.model
	v.out.EffortSource = srcv.effort
	v.out.SpeedSource = srcv.speed
	v.out.CapSource = srcv.capability

	preset.Match(func(p launch.PresetName) { v.out.Preset = p.Wire() }, func() {})
}

func (v *resolvedVisitor) VisitResolvedWire(
	wireModel opt.Option[launch.ModelID],
	wireEffort opt.Option[launch.Effort],
	folded launch.Folded,
	tier launch.EdgeTier,
) {
	v.out.WireModel = optModelID(wireModel)
	v.out.WireEffort = optEffort(wireEffort)
	v.out.Folded = folded.IsFolded()
	v.out.Tier = readTier(tier)
}

func (v *resolvedVisitor) VisitResolvedNodeOptions(
	speed launch.Speed,
	host opt.Option[launch.Host],
	workdir opt.Option[launch.WorkdirPath],
	branch opt.Option[launch.BranchName],
) {
	v.out.Speed = readSpeed(speed)
	host.Match(func(h launch.Host) { v.out.Host = readHost(h) }, func() {})
	workdir.Match(func(w launch.WorkdirPath) { v.out.Workdir = w.Wire() }, func() {})
	branch.Match(func(b launch.BranchName) { v.out.Branch = b.Wire() }, func() {})
}

func (v *resolvedVisitor) VisitResolvedAuthority(
	capability launch.Capability,
	outbound launch.Outbound,
	planThen opt.Option[launch.Capability],
	legacyMode launch.LegacyPermission,
) {
	v.out.Capability = readCapability(capability)
	v.out.Outbound = readOutbound(outbound)
	planThen.Match(func(c launch.Capability) { v.out.PlanThen = readCapability(c) }, func() {})
	v.out.LegacyMode = readLegacyPermission(legacyMode)
}

func (v *resolvedVisitor) VisitResolvedLinks(
	legacyLauncher opt.Option[launch.LauncherAlias],
	parent opt.Option[agentref.Ref],
	todo opt.Option[launch.TodoRef],
	notices launch.NoticeList,
) {
	legacyLauncher.Match(func(l launch.LauncherAlias) { v.out.LegacyLauncher = l.Wire() }, func() {})
	parent.Match(func(ref agentref.Ref) {
		rv := &refVisitor{}
		ref.Accept(rv)
		v.out.ParentMachine = rv.machine
		v.out.ParentSession = rv.session
	}, func() {})
	todo.Match(func(t launch.TodoRef) { v.out.Todo = t.Wire() }, func() {})
	nv := &noticeListVisitor{}
	notices.Accept(nv)
	v.out.Notices = nv.items
}

// AlternativeSnapshot captures one ExecAlternative for assertions.
type AlternativeSnapshot struct {
	Runtime string
	Channel string
	Tier    string
}

// FailureSnapshot captures a structured launch.FailureDetail for assertions.
type FailureSnapshot struct {
	Kind             string
	Query            string
	Candidates       []string
	RefusalModels    []string
	RefusalOverflow  int
	Alternatives     []AlternativeSnapshot
	Machine          string
	Runtime          string
	Channel          string
	MachineReason    string
	RuntimeReason    string
	ChannelReason    string
	RequestedCap     string
	CeilingCap       string
	RequestedEffort  string
	SupportedEfforts []string
}

// ReadFailure inspects f via launch.InspectFailure and returns a FailureSnapshot.
func ReadFailure(f launch.Fail) FailureSnapshot {
	detail := launch.InspectFailure(f)
	v := &failureVisitor{}
	detail.Accept(v)
	return v.out
}

type failureVisitor struct{ out FailureSnapshot }

func (v *failureVisitor) VisitFailureSummary(
	kind launch.FailureKind,
	query opt.Option[launch.ModelQuery],
	candidates launch.ModelIDList,
	alternatives launch.ExecAlternativeList,
) {
	v.out.Kind = readFailureKind(kind)
	query.Match(func(q launch.ModelQuery) { v.out.Query = q.Wire() }, func() {})
	cv := &modelIDListVisitor{}
	candidates.Accept(cv)
	v.out.Candidates = cv.items
	av := &altListVisitor{}
	alternatives.Accept(av)
	v.out.Alternatives = av.items
}

func (v *failureVisitor) VisitFailureContext(
	refusalCatalog launch.ModelRefusalCatalog,
	machine opt.Option[agentref.MachineID],
	runtime opt.Option[launch.RuntimeName],
	channel opt.Option[launch.ChannelName],
) {
	rcv := &refusalCatalogVisitor{}
	refusalCatalog.Accept(rcv)
	v.out.RefusalModels = rcv.models
	v.out.RefusalOverflow = rcv.overflow
	machine.Match(func(m agentref.MachineID) { v.out.Machine = m.Wire() }, func() {})
	runtime.Match(func(r launch.RuntimeName) { v.out.Runtime = r.Wire() }, func() {})
	channel.Match(func(c launch.ChannelName) { v.out.Channel = c.Wire() }, func() {})
}

func (v *failureVisitor) VisitFailureConstraints(
	machineReason opt.Option[launch.MachineBlock],
	runtimeReason opt.Option[launch.RuntimeBlock],
	channelReason opt.Option[launch.ChannelBlock],
	requestedCap opt.Option[launch.Capability],
) {
	machineReason.Match(func(r launch.MachineBlock) { v.out.MachineReason = readMachineBlock(r) }, func() {})
	runtimeReason.Match(func(r launch.RuntimeBlock) { v.out.RuntimeReason = readRuntimeBlock(r) }, func() {})
	channelReason.Match(func(r launch.ChannelBlock) { v.out.ChannelReason = readChannelBlock(r) }, func() {})
	requestedCap.Match(func(c launch.Capability) { v.out.RequestedCap = readCapability(c) }, func() {})
}

func (v *failureVisitor) VisitFailureLimits(
	ceilingCap opt.Option[launch.Capability],
	requestedEff opt.Option[launch.Effort],
	supportedEffs launch.EffortList,
	requestedSpeed opt.Option[launch.Speed],
) {
	ceilingCap.Match(func(c launch.Capability) { v.out.CeilingCap = readCapability(c) }, func() {})
	v.out.RequestedEffort = optEffort(requestedEff)
	ev := &effortListVisitor{}
	supportedEffs.Accept(ev)
	v.out.SupportedEfforts = ev.items
	_ = requestedSpeed
}

// CatalogModelSnapshot captures one projected catalog model.
type CatalogModelSnapshot struct {
	Canonical     string
	DisplayName   string
	Efforts       []string
	DefaultEffort string
	Tier          string
	Recommended   bool
}

// ChannelCatalogSnapshot captures one projected channel under a runtime.
type ChannelCatalogSnapshot struct {
	Channel     string
	DisplayName string
	Kind        string
	Policy      string
	Models      []CatalogModelSnapshot
	Overflow    int
}

// RuntimeCatalogSnapshot captures one projected runtime on a computer.
type RuntimeCatalogSnapshot struct {
	Runtime  string
	Channels []ChannelCatalogSnapshot
}

// MachineCatalogSnapshot captures one projected online computer.
type MachineCatalogSnapshot struct {
	Machine     string
	DisplayName string
	Runtimes    []RuntimeCatalogSnapshot
}

// ReadCatalog extracts a full slice of MachineCatalogSnapshot from view.
func ReadCatalog(view launch.CatalogView) []MachineCatalogSnapshot {
	v := &catalogViewVisitor{}
	view.Accept(v)
	return v.machines
}

type catalogViewVisitor struct{ machines []MachineCatalogSnapshot }

func (v *catalogViewVisitor) VisitCatalogView(machines launch.MachineCatalogList) {
	mv := &machineCatalogListVisitor{}
	machines.Accept(mv)
	v.machines = mv.items
}

type machineCatalogListVisitor struct{ items []MachineCatalogSnapshot }

func (v *machineCatalogListVisitor) VisitMachineCatalogItem(mc launch.MachineCatalog) {
	one := &machineCatalogVisitor{}
	mc.Accept(one)
	v.items = append(v.items, one.out)
}

type machineCatalogVisitor struct{ out MachineCatalogSnapshot }

func (v *machineCatalogVisitor) VisitMachineCatalog(
	machine agentref.MachineID,
	displayName opt.Option[launch.LabelText],
	runtimes launch.RuntimeCatalogList,
) {
	v.out.Machine = machine.Wire()
	displayName.Match(func(l launch.LabelText) { v.out.DisplayName = l.Wire() }, func() {})
	rv := &runtimeCatalogListVisitor{}
	runtimes.Accept(rv)
	v.out.Runtimes = rv.items
}

type runtimeCatalogListVisitor struct{ items []RuntimeCatalogSnapshot }

func (v *runtimeCatalogListVisitor) VisitRuntimeCatalogItem(rt launch.RuntimeCatalog) {
	one := &runtimeCatalogVisitor{}
	rt.Accept(one)
	v.items = append(v.items, one.out)
}

type runtimeCatalogVisitor struct{ out RuntimeCatalogSnapshot }

func (v *runtimeCatalogVisitor) VisitRuntimeCatalog(runtime launch.RuntimeName, channels launch.ChannelCatalogList) {
	v.out.Runtime = runtime.Wire()
	cv := &channelCatalogListVisitor{}
	channels.Accept(cv)
	v.out.Channels = cv.items
}

type channelCatalogListVisitor struct{ items []ChannelCatalogSnapshot }

func (v *channelCatalogListVisitor) VisitChannelCatalogItem(ch launch.ChannelCatalog) {
	one := &channelCatalogVisitor{}
	ch.Accept(one)
	v.items = append(v.items, one.out)
}

type channelCatalogVisitor struct{ out ChannelCatalogSnapshot }

func (v *channelCatalogVisitor) VisitChannelCatalogMeta(
	channel launch.ChannelName,
	displayName opt.Option[launch.LabelText],
	kind launch.ChannelKind,
	policy launch.ModelPolicy,
) {
	v.out.Channel = channel.Wire()
	displayName.Match(func(l launch.LabelText) { v.out.DisplayName = l.Wire() }, func() {})
	v.out.Kind = readChannelKind(kind)
	v.out.Policy = readModelPolicy(policy)
}

func (v *channelCatalogVisitor) VisitChannelCatalogModels(models launch.CatalogModelList, overflow launch.Count) {
	mv := &catalogModelListVisitor{}
	models.Accept(mv)
	v.out.Models = mv.items
	v.out.Overflow = overflow.Wire()
}

type catalogModelListVisitor struct{ items []CatalogModelSnapshot }

func (v *catalogModelListVisitor) VisitCatalogModelItem(m launch.CatalogModel) {
	one := &catalogModelVisitor{}
	m.Accept(one)
	v.items = append(v.items, one.out)
}

type catalogModelVisitor struct{ out CatalogModelSnapshot }

func (v *catalogModelVisitor) VisitCatalogModelIdentity(canonical launch.ModelID, displayName opt.Option[launch.LabelText]) {
	v.out.Canonical = canonical.Wire()
	displayName.Match(func(l launch.LabelText) { v.out.DisplayName = l.Wire() }, func() {})
}

func (v *catalogModelVisitor) VisitCatalogModelCapabilities(
	efforts launch.EffortList,
	defaultEffort opt.Option[launch.Effort],
	tier launch.EdgeTier,
	recommended launch.ModelRecommended,
) {
	ev := &effortListVisitor{}
	efforts.Accept(ev)
	v.out.Efforts = ev.items
	v.out.DefaultEffort = optEffort(defaultEffort)
	v.out.Tier = readTier(tier)
	v.out.Recommended = recommended.IsRecommended()
}

// --- Small helper visitors ---

type specVisitor struct{ runtime, channel, model, effort string }

func (v *specVisitor) VisitExecSpec(
	runtime opt.Option[launch.RuntimeName],
	channel opt.Option[launch.ChannelName],
	model opt.Option[launch.ModelID],
	effort opt.Option[launch.Effort],
) {
	runtime.Match(func(r launch.RuntimeName) { v.runtime = r.Wire() }, func() {})
	channel.Match(func(c launch.ChannelName) { v.channel = c.Wire() }, func() {})
	v.model = optModelID(model)
	v.effort = optEffort(effort)
}

type sourcesVisitor struct{ runtime, channel, model, effort, speed, capability string }

func (v *sourcesVisitor) VisitExecutionSources(runtime, channel, model, effort launch.Source) {
	v.runtime = readSource(runtime)
	v.channel = readSource(channel)
	v.model = readSource(model)
	v.effort = readSource(effort)
}

func (v *sourcesVisitor) VisitControlSources(speed, capability launch.Source) {
	v.speed = readSource(speed)
	v.capability = readSource(capability)
}

type refVisitor struct{ machine, session string }

func (v *refVisitor) VisitRef(machine agentref.MachineID, session agentref.SessionID) {
	v.machine = machine.Wire()
	v.session = session.Wire()
}

type noticeListVisitor struct{ items []NoticeSnapshot }

func (v *noticeListVisitor) VisitNoticeItem(n launch.ResolutionNotice) {
	one := &noticeVisitor{}
	n.Accept(one)
	v.items = append(v.items, one.out)
}

type noticeVisitor struct{ out NoticeSnapshot }

func (v *noticeVisitor) VisitResolutionNotice(
	kind launch.NoticeKind,
	original opt.Option[launch.ModelQuery],
	replacement opt.Option[launch.ModelID],
	droppedEffort opt.Option[launch.Effort],
) {
	v.out.Kind = readNoticeKind(kind)
	original.Match(func(q launch.ModelQuery) { v.out.Original = q.Wire() }, func() {})
	v.out.Replacement = optModelID(replacement)
	v.out.DroppedEffort = optEffort(droppedEffort)
}

func (v *noticeVisitor) VisitResolutionNoticeSwitch(
	skippedRuntime opt.Option[launch.RuntimeName],
	skippedChannel opt.Option[launch.ChannelName],
) {
	skippedRuntime.Match(func(r launch.RuntimeName) { v.out.SkippedRuntime = r.Wire() }, func() {})
	skippedChannel.Match(func(c launch.ChannelName) { v.out.SkippedChannel = c.Wire() }, func() {})
}

type modelIDListVisitor struct{ items []string }

func (v *modelIDListVisitor) VisitModelIDItem(id launch.ModelID) {
	v.items = append(v.items, id.Wire())
}

type altListVisitor struct{ items []AlternativeSnapshot }

func (v *altListVisitor) VisitAlternativeItem(alt launch.ExecAlternative) {
	one := &altVisitor{}
	alt.Accept(one)
	v.items = append(v.items, one.out)
}

type altVisitor struct{ out AlternativeSnapshot }

func (v *altVisitor) VisitExecAlternative(runtime launch.RuntimeName, channel launch.ChannelName, tier launch.EdgeTier) {
	v.out = AlternativeSnapshot{Runtime: runtime.Wire(), Channel: channel.Wire(), Tier: readTier(tier)}
}

type refusalCatalogVisitor struct {
	models   []string
	overflow int
}

func (v *refusalCatalogVisitor) VisitModelRefusalCatalog(shown launch.ModelOfferList, overflow launch.Count) {
	ov := &offerListVisitor{}
	shown.Accept(ov)
	v.models = ov.ids
	v.overflow = overflow.Wire()
}

type offerListVisitor struct{ ids []string }

func (v *offerListVisitor) VisitModelOfferItem(offer launch.ModelOffer) {
	one := &offerIDVisitor{}
	offer.Accept(one)
	v.ids = append(v.ids, one.id)
}

type offerIDVisitor struct{ id string }

func (v *offerIDVisitor) VisitModelOfferIdentity(canonical launch.ModelID, _ opt.Option[launch.LabelText], _ opt.Option[launch.ModelFamily]) {
	v.id = canonical.Wire()
}

func (v *offerIDVisitor) VisitModelOfferCapabilities(_ launch.EffortList, _ opt.Option[launch.Effort], _ launch.EdgeTier, _ launch.ModelRecommended) {
}

type effortListVisitor struct{ items []string }

func (v *effortListVisitor) VisitEffortItem(e launch.Effort) {
	v.items = append(v.items, readEffort(e))
}

func optModelID(o opt.Option[launch.ModelID]) string {
	return opt.Fold(o, func(m launch.ModelID) string { return m.Wire() }, func() string { return "" })
}

func optEffort(o opt.Option[launch.Effort]) string {
	return opt.Fold(o, func(e launch.Effort) string { return readEffort(e) }, func() string { return "" })
}

type effortWord struct{ s string }

func (w *effortWord) VisitEffortAuto()    { w.s = "auto" }
func (w *effortWord) VisitEffortNone()    { w.s = "none" }
func (w *effortWord) VisitEffortMinimal() { w.s = "minimal" }
func (w *effortWord) VisitEffortLow()     { w.s = "low" }
func (w *effortWord) VisitEffortMedium()  { w.s = "medium" }
func (w *effortWord) VisitEffortHigh()    { w.s = "high" }
func (w *effortWord) VisitEffortXHigh()   { w.s = "xhigh" }
func (w *effortWord) VisitEffortMax()     { w.s = "max" }
func (w *effortWord) VisitEffortUltra()   { w.s = "ultra" }

func readEffort(e launch.Effort) string {
	var w effortWord
	e.Accept(&w)
	return w.s
}

type stepWord struct{ s string }

func (w *stepWord) VisitMatchStepExact()         { w.s = "exact" }
func (w *stepWord) VisitMatchStepNormalized()    { w.s = "normalized" }
func (w *stepWord) VisitMatchStepKey()           { w.s = "key" }
func (w *stepWord) VisitMatchStepEffortSuffix()  { w.s = "effort_suffix" }
func (w *stepWord) VisitMatchStepUniquePrefix()  { w.s = "unique_prefix" }
func (w *stepWord) VisitMatchStepBareFamily()    { w.s = "bare_family" }
func (w *stepWord) VisitMatchStepDisambiguated() { w.s = "disambiguated" }
func (w *stepWord) VisitMatchStepPassthrough()   { w.s = "passthrough" }

func readStep(s launch.MatchStep) string {
	var w stepWord
	s.Accept(&w)
	return w.s
}

type verificationWord struct{ s string }

func (w *verificationWord) VisitVerificationVerified()    { w.s = "verified" }
func (w *verificationWord) VisitVerificationUnverified()  { w.s = "unverified" }
func (w *verificationWord) VisitVerificationPassthrough() { w.s = "passthrough" }

func readVerification(v launch.Verification) string {
	var w verificationWord
	v.Accept(&w)
	return w.s
}

type tierWord struct{ s string }

func (w *tierWord) VisitEdgeNative()              { w.s = "native" }
func (w *tierWord) VisitEdgeBridgedStable()       { w.s = "bridged_stable" }
func (w *tierWord) VisitEdgeBridgedExperimental() { w.s = "bridged_experimental" }

func readTier(t launch.EdgeTier) string {
	var w tierWord
	t.Accept(&w)
	return w.s
}

type effortWireWord struct{ s string }

func (w *effortWireWord) VisitEffortWireCLIFlag()     { w.s = "cli_flag" }
func (w *effortWireWord) VisitEffortWireEnv()         { w.s = "env" }
func (w *effortWireWord) VisitEffortWireACPConfig()   { w.s = "acp_config" }
func (w *effortWireWord) VisitEffortWireModelSuffix() { w.s = "model_suffix" }
func (w *effortWireWord) VisitEffortWireNone()        { w.s = "none" }

func readEffortWire(k launch.EffortWire) string {
	var w effortWireWord
	k.Accept(&w)
	return w.s
}

type sourceWord struct{ s string }

func (w *sourceWord) VisitSourceExplicit()        { w.s = "explicit" }
func (w *sourceWord) VisitSourcePreset()          { w.s = "preset" }
func (w *sourceWord) VisitSourceSpaceDefault()    { w.s = "space_default" }
func (w *sourceWord) VisitSourceModelConfig()     { w.s = "model_config" }
func (w *sourceWord) VisitSourceLauncherDefault() { w.s = "launcher_default" }

func readSource(s launch.Source) string {
	var w sourceWord
	s.Accept(&w)
	return w.s
}

type speedWord struct{ s string }

func (w *speedWord) VisitSpeedStandard()  { w.s = "standard" }
func (w *speedWord) VisitSpeedFast()      { w.s = "fast" }
func (w *speedWord) VisitSpeedUltrafast() { w.s = "ultrafast" }

func readSpeed(s launch.Speed) string {
	var w speedWord
	s.Accept(&w)
	return w.s
}

type hostWord struct{ s string }

func (w *hostWord) VisitHostEngine()    { w.s = "engine" }
func (w *hostWord) VisitHostCompanion() { w.s = "companion" }
func (w *hostWord) VisitHostHerdr()     { w.s = "herdr" }
func (w *hostWord) VisitHostOrca()      { w.s = "orca" }
func (w *hostWord) VisitHostTern()      { w.s = "tern" }
func (w *hostWord) VisitHostPaseo()     { w.s = "paseo" }
func (w *hostWord) VisitHostHerdrCore() { w.s = "herdr-core" }
func (w *hostWord) VisitHostRex()       { w.s = "rex" }
func (w *hostWord) VisitHostCindy()     { w.s = "cindy" }
func (w *hostWord) VisitHostT3Code()    { w.s = "t3code" }

func readHost(h launch.Host) string {
	var w hostWord
	h.Accept(&w)
	return w.s
}

type capWord struct{ s string }

func (w *capWord) VisitCapabilityReadonly()  { w.s = "readonly" }
func (w *capWord) VisitCapabilityWorkspace() { w.s = "workspace" }
func (w *capWord) VisitCapabilityFull()      { w.s = "full" }

func readCapability(c launch.Capability) string {
	var w capWord
	c.Accept(&w)
	return w.s
}

type outboundWord struct{ s string }

func (w *outboundWord) VisitOutboundDenied()  { w.s = "denied" }
func (w *outboundWord) VisitOutboundAllowed() { w.s = "allowed" }

func readOutbound(o launch.Outbound) string {
	var w outboundWord
	o.Accept(&w)
	return w.s
}

type legacyPermWord struct{ s string }

func (w *legacyPermWord) VisitLegacyPlan()        { w.s = "plan" }
func (w *legacyPermWord) VisitLegacyAcceptEdits() { w.s = "acceptEdits" }
func (w *legacyPermWord) VisitLegacyDefault()     { w.s = "default" }
func (w *legacyPermWord) VisitLegacyBypass()      { w.s = "bypassPermissions" }

func readLegacyPermission(p launch.LegacyPermission) string {
	var w legacyPermWord
	p.Accept(&w)
	return w.s
}

type noticeKindWord struct{ s string }

func (w *noticeKindWord) VisitNoticeModelUnverified()        { w.s = "model_unverified" }
func (w *noticeKindWord) VisitNoticeDefaultModelReplaced()   { w.s = "default_model_replaced" }
func (w *noticeKindWord) VisitNoticeDefaultEffortDropped()   { w.s = "default_effort_dropped" }
func (w *noticeKindWord) VisitNoticeDefaultSpeedDowngraded() { w.s = "default_speed_downgraded" }
func (w *noticeKindWord) VisitNoticeCapabilityClamped()      { w.s = "capability_clamped" }
func (w *noticeKindWord) VisitNoticeBridgedExperimental()    { w.s = "bridged_experimental" }
func (w *noticeKindWord) VisitNoticePairSwitchedReadonly()   { w.s = "pair_switched_readonly" }
func (w *noticeKindWord) VisitNoticePairSwitchedSignedOut()  { w.s = "pair_switched_signed_out" }
func (w *noticeKindWord) VisitNoticePairSwitchedUnhealthy()  { w.s = "pair_switched_unhealthy" }
func (w *noticeKindWord) VisitNoticePairUsedUnhealthy()      { w.s = "pair_used_unhealthy" }

func readNoticeKind(k launch.NoticeKind) string {
	var w noticeKindWord
	k.Accept(&w)
	return w.s
}

type failureKindWord struct{ s string }

func (w *failureKindWord) VisitFailureInvalid()            { w.s = "invalid" }
func (w *failureKindWord) VisitFailureModelNotFound()      { w.s = "model_not_found" }
func (w *failureKindWord) VisitFailureModelAmbiguous()     { w.s = "model_ambiguous" }
func (w *failureKindWord) VisitFailureEffortConflict()     { w.s = "effort_conflict" }
func (w *failureKindWord) VisitFailureEffortUnsupported()  { w.s = "effort_unsupported" }
func (w *failureKindWord) VisitFailureMachineUnavailable() { w.s = "machine_unavailable" }
func (w *failureKindWord) VisitFailureRuntimeUnavailable() { w.s = "runtime_unavailable" }
func (w *failureKindWord) VisitFailureChannelUnavailable() { w.s = "channel_unavailable" }
func (w *failureKindWord) VisitFailureCapabilityExceeded() { w.s = "capability_exceeded" }
func (w *failureKindWord) VisitFailureSpeedUnsupported()   { w.s = "speed_unsupported" }
func (w *failureKindWord) VisitFailurePresetUnknown()      { w.s = "preset_unknown" }
func (w *failureKindWord) VisitFailureLauncherUnknown()    { w.s = "launcher_unknown" }

func readFailureKind(k launch.FailureKind) string {
	var w failureKindWord
	k.Accept(&w)
	return w.s
}

type machineBlockWord struct{ s string }

func (w *machineBlockWord) VisitMachineUnknown()     { w.s = "unknown" }
func (w *machineBlockWord) VisitMachineOffline()     { w.s = "offline" }
func (w *machineBlockWord) VisitMachineNoCandidate() { w.s = "no_candidate" }

func readMachineBlock(r launch.MachineBlock) string {
	var w machineBlockWord
	r.Accept(&w)
	return w.s
}

type runtimeBlockWord struct{ s string }

func (w *runtimeBlockWord) VisitRuntimeUnknown()             { w.s = "unknown" }
func (w *runtimeBlockWord) VisitRuntimeNotInstalled()        { w.s = "not_installed" }
func (w *runtimeBlockWord) VisitRuntimeReadonlyUnsupported() { w.s = "readonly_unsupported" }

func readRuntimeBlock(r launch.RuntimeBlock) string {
	var w runtimeBlockWord
	r.Accept(&w)
	return w.s
}

type channelBlockWord struct{ s string }

func (w *channelBlockWord) VisitChannelUnknown()      { w.s = "unknown" }
func (w *channelBlockWord) VisitChannelNotLoggedIn()  { w.s = "not_logged_in" }
func (w *channelBlockWord) VisitChannelOutOfScope()   { w.s = "out_of_scope" }
func (w *channelBlockWord) VisitChannelNotReady()     { w.s = "not_ready" }
func (w *channelBlockWord) VisitChannelUnhealthy()    { w.s = "unhealthy" }
func (w *channelBlockWord) VisitChannelIncompatible() { w.s = "incompatible" }

func readChannelBlock(r launch.ChannelBlock) string {
	var w channelBlockWord
	r.Accept(&w)
	return w.s
}

type channelKindWord struct{ s string }

func (w *channelKindWord) VisitChannelNative()        { w.s = "native" }
func (w *channelKindWord) VisitChannelManaged()       { w.s = "managed" }
func (w *channelKindWord) VisitChannelExternalShell() { w.s = "external_shell" }

func readChannelKind(k launch.ChannelKind) string {
	var w channelKindWord
	k.Accept(&w)
	return w.s
}

type modelPolicyWord struct{ s string }

func (w *modelPolicyWord) VisitModelPolicyFixed()       { w.s = "fixed" }
func (w *modelPolicyWord) VisitModelPolicyPassthrough() { w.s = "passthrough" }
func (w *modelPolicyWord) VisitModelPolicyDiscover()    { w.s = "discover" }

func readModelPolicy(p launch.ModelPolicy) string {
	var w modelPolicyWord
	p.Accept(&w)
	return w.s
}
