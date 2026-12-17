package launchadapt

import (
	"github.com/nwverse/persona/server/internal/agentref"
	"github.com/nwverse/persona/server/internal/assistant/launch"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/domainkit/opt"
	"github.com/nwverse/persona/server/internal/wireids"
)

// WireResolved converts a launch.ResolvedLaunch into its contract wire representation for execution and Custody storage.
func WireResolved(r launch.ResolvedLaunch) assistantwire.ResolvedLaunchWire {
	var vis resolvedVisitor
	r.Accept(&vis)
	return vis.out
}

type resolvedVisitor struct {
	out assistantwire.ResolvedLaunchWire
}

func (v *resolvedVisitor) VisitResolvedTarget(
	machine agentref.MachineID,
	spec launch.ExecSpec,
	sources launch.DimensionSources,
	preset opt.Option[launch.PresetName],
) {
	v.out.Machine = wireids.MachineID(machine.Wire())
	var sv execSpecVisitor
	spec.Accept(&sv)
	v.out.Runtime = sv.runtime
	v.out.Channel = sv.channel
	v.out.Model = sv.model
	v.out.Effort = sv.effort

	var srcv sourcesVisitor
	sources.Accept(&srcv)
	v.out.Sources = srcv.out

	preset.Match(func(p launch.PresetName) { v.out.Preset = p.Wire() }, func() {})
}

func (v *resolvedVisitor) VisitResolvedWire(
	wireModel opt.Option[launch.ModelID],
	wireEffort opt.Option[launch.Effort],
	folded launch.Folded,
	tier launch.EdgeTier,
) {
	wireModel.Match(func(m launch.ModelID) { v.out.WireModel = m.Wire() }, func() {})
	v.out.WireEffort = optEffort(wireEffort)
	v.out.Folded = folded.IsFolded()
	v.out.Tier = readEdgeTier(tier)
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
		var rv parentRefVisitor
		ref.Accept(&rv)
		v.out.ParentMachine = wireids.MachineID(rv.machine)
		v.out.ParentSession = wireids.SessionID(rv.session)
	}, func() {})
	todo.Match(func(t launch.TodoRef) { v.out.Todo = t.Wire() }, func() {})
	var nv noticeListVisitor
	notices.Accept(&nv)
	v.out.Notices = nv.items
}

type execSpecVisitor struct{ runtime, channel, model, effort string }

func (v *execSpecVisitor) VisitExecSpec(
	runtime opt.Option[launch.RuntimeName],
	channel opt.Option[launch.ChannelName],
	model opt.Option[launch.ModelID],
	effort opt.Option[launch.Effort],
) {
	runtime.Match(func(r launch.RuntimeName) { v.runtime = r.Wire() }, func() {})
	channel.Match(func(c launch.ChannelName) { v.channel = c.Wire() }, func() {})
	model.Match(func(m launch.ModelID) { v.model = m.Wire() }, func() {})
	v.effort = optEffort(effort)
}

type sourcesVisitor struct {
	out assistantwire.LaunchSourcesWire
}

func (v *sourcesVisitor) VisitExecutionSources(runtime, channel, model, effort launch.Source) {
	v.out.Runtime = readSource(runtime)
	v.out.Channel = readSource(channel)
	v.out.Model = readSource(model)
	v.out.Effort = readSource(effort)
}

func (v *sourcesVisitor) VisitControlSources(speed, capability launch.Source) {
	v.out.Speed = readSource(speed)
	v.out.Capability = readSource(capability)
}

type parentRefVisitor struct{ machine, session string }

func (v *parentRefVisitor) VisitRef(machine agentref.MachineID, session agentref.SessionID) {
	v.machine = machine.Wire()
	v.session = session.Wire()
}

type noticeListVisitor struct {
	items []assistantwire.LaunchNoticeWire
}

func (v *noticeListVisitor) VisitNoticeItem(n launch.ResolutionNotice) {
	var one noticeVisitor
	n.Accept(&one)
	v.items = append(v.items, one.out)
}

type noticeVisitor struct {
	out assistantwire.LaunchNoticeWire
}

func (v *noticeVisitor) VisitResolutionNotice(
	kind launch.NoticeKind,
	original opt.Option[launch.ModelQuery],
	replacement opt.Option[launch.ModelID],
	droppedEffort opt.Option[launch.Effort],
) {
	v.out.Kind = readNoticeKind(kind)
	original.Match(func(q launch.ModelQuery) { v.out.Original = q.Wire() }, func() {})
	replacement.Match(func(m launch.ModelID) { v.out.Replacement = m.Wire() }, func() {})
	v.out.DroppedEffort = optEffort(droppedEffort)
}

func (v *noticeVisitor) VisitResolutionNoticeSwitch(
	skippedRuntime opt.Option[launch.RuntimeName],
	skippedChannel opt.Option[launch.ChannelName],
) {
	skippedRuntime.Match(func(r launch.RuntimeName) { v.out.SkippedRuntime = r.Wire() }, func() {})
	skippedChannel.Match(func(c launch.ChannelName) { v.out.SkippedChannel = c.Wire() }, func() {})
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

type noticeKindWord struct {
	s assistantwire.LaunchNoticeKind
}

func (w *noticeKindWord) VisitNoticeModelUnverified() {
	w.s = assistantwire.LaunchNoticeModelUnverified
}
func (w *noticeKindWord) VisitNoticeDefaultModelReplaced() {
	w.s = assistantwire.LaunchNoticeDefaultModelReplaced
}
func (w *noticeKindWord) VisitNoticeDefaultEffortDropped() {
	w.s = assistantwire.LaunchNoticeDefaultEffortDropped
}
func (w *noticeKindWord) VisitNoticeDefaultSpeedDowngraded() {
	w.s = assistantwire.LaunchNoticeDefaultSpeedDowngraded
}
func (w *noticeKindWord) VisitNoticeCapabilityClamped() {
	w.s = assistantwire.LaunchNoticeCapabilityClamped
}
func (w *noticeKindWord) VisitNoticeBridgedExperimental() {
	w.s = assistantwire.LaunchNoticeBridgedExperimental
}
func (w *noticeKindWord) VisitNoticePairSwitchedReadonly() {
	w.s = assistantwire.LaunchNoticePairSwitchedReadonly
}
func (w *noticeKindWord) VisitNoticePairSwitchedSignedOut() {
	w.s = assistantwire.LaunchNoticePairSwitchedSignedOut
}
func (w *noticeKindWord) VisitNoticePairSwitchedUnhealthy() {
	w.s = assistantwire.LaunchNoticePairSwitchedUnhealthy
}
func (w *noticeKindWord) VisitNoticePairUsedUnhealthy() {
	w.s = assistantwire.LaunchNoticePairUsedUnhealthy
}

func readNoticeKind(k launch.NoticeKind) assistantwire.LaunchNoticeKind {
	var w noticeKindWord
	k.Accept(&w)
	return w.s
}
