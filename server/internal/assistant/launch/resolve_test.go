package launch_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/agentref"
	"github.com/nwverse/persona/server/internal/assistant/launch"
	"github.com/nwverse/persona/server/internal/assistant/launch/launchadapt"
	"github.com/nwverse/persona/server/internal/assistant/launch/launchtest"
	"github.com/nwverse/persona/server/internal/domainkit/domaintest"
	"github.com/nwverse/persona/server/internal/domainkit/opt"
	"github.com/nwverse/persona/server/internal/domainkit/outcome"
)

func mustMachine(t *testing.T, raw string) agentref.MachineID {
	t.Helper()
	return domaintest.Ok(t, agentref.ParseMachineID(raw))
}

func mustProtocol(t *testing.T, raw string) launch.Protocol {
	t.Helper()
	return domaintest.Ok(t, launch.ParseProtocol(raw))
}

func mustAlias(t *testing.T, raw string) launch.LauncherAlias {
	t.Helper()
	return domaintest.Ok(t, launch.ParseLauncherAlias(raw))
}

func mustPresetName(t *testing.T, raw string) launch.PresetName {
	t.Helper()
	return domaintest.Ok(t, launch.ParsePresetName(raw))
}

func mustPool(t *testing.T, raw string) launch.PoolName {
	t.Helper()
	return domaintest.Ok(t, launch.ParsePoolName(raw))
}

func mustLabel(t *testing.T, raw string) launch.LabelText {
	t.Helper()
	return domaintest.Ok(t, launch.ParseLabelText(raw))
}

func mustWorkdir(t *testing.T, raw string) launch.WorkdirPath {
	t.Helper()
	return domaintest.Ok(t, launch.ParseWorkdirPath(raw))
}

func syntheticFacts(t *testing.T, callerCeiling launch.Capability, promptRO launch.PromptReadonly, blockedOnAlpha ...launch.LauncherAlias) launch.LaunchFacts {
	t.Helper()

	pAnthropic := mustProtocol(t, "anthropic_messages")
	pOpenAI := mustProtocol(t, "openai_responses")
	pGemini := mustProtocol(t, "gemini_native")

	rtClaude := domaintest.Ok(t, launch.NewRuntimeDeclBuilder(mustRuntime(t, "claude")).
		WithProtocols(launch.NewProtocolList([]launch.Protocol{pAnthropic}), launch.ManagedYes()).
		WithEfforts(launch.EffortWireCLIFlag(), launch.NewEffortList([]launch.Effort{
			launch.EffortLow(), launch.EffortMedium(), launch.EffortHigh(), launch.EffortMax(),
		})).
		WithCapabilities(
			launch.NewModelFamilyList([]launch.ModelFamily{launch.ModelFamilyClaude()}),
			launch.FastSpeedSupported(),
			launch.ReadonlyEnforced(),
		).Build())

	rtCodex := domaintest.Ok(t, launch.NewRuntimeDeclBuilder(mustRuntime(t, "codex")).
		WithProtocols(launch.NewProtocolList([]launch.Protocol{pOpenAI}), launch.ManagedYes()).
		WithEfforts(launch.EffortWireCLIFlag(), launch.NewEffortList([]launch.Effort{
			launch.EffortLow(), launch.EffortMedium(), launch.EffortHigh(), launch.EffortXHigh(),
		})).
		WithCapabilities(
			launch.NewModelFamilyList([]launch.ModelFamily{launch.ModelFamilyGPT()}),
			launch.FastSpeedUnsupported(),
			launch.ReadonlyEnforced(),
		).Build())

	rtAgy := domaintest.Ok(t, launch.NewRuntimeDeclBuilder(mustRuntime(t, "agy")).
		WithProtocols(launch.NewProtocolList([]launch.Protocol{pGemini}), launch.ManagedYes()).
		WithEfforts(launch.EffortWireACPConfig(), launch.NewEffortList([]launch.Effort{
			launch.EffortLow(), launch.EffortMedium(), launch.EffortHigh(),
		})).
		WithCapabilities(
			launch.NewModelFamilyList([]launch.ModelFamily{launch.ModelFamilyGemini()}),
			launch.FastSpeedUnsupported(),
			launch.ReadonlyPromptOnly(),
		).Build())

	efforts3 := []launch.Effort{launch.EffortLow(), launch.EffortMedium(), launch.EffortHigh()}

	chGateway := domaintest.Ok(t, launch.NewChannelDeclBuilder(
		mustChannel(t, "gw-alpha"),
		launch.ChannelKindManaged(),
		launch.ModelPolicyFixed(),
	).
		WithDisplayName(mustLabel(t, "Gateway Alpha")).
		WithEndpoints(launch.NewProtocolList([]launch.Protocol{pAnthropic, pOpenAI, pGemini})).
		WithOffers(launch.NewModelOfferList([]launch.ModelOffer{
			mustOffer(t, "claude-opus-5-5", efforts3, launch.ModelDefaultYes()),
			mustOffer(t, "gpt-6.2-sol", efforts3, launch.ModelDefaultNo()),
			mustOffer(t, "gpt-6.2-astra", efforts3, launch.ModelDefaultNo()),
			domaintest.Ok(t, launch.NewModelOfferBuilder(mustModelID(t, "gemini-4-neon")).
				WithEfforts(launch.NewEffortList(efforts3), opt.Some(launch.EffortHigh())).
				WithWire(launch.EdgeTierBridgedStable(), opt.None[launch.ModelID](), launch.EffortWireModelSuffix()).
				WithFlags(launch.ModelDefaultNo(), launch.ModelRecommendedYes()).Build()),
		}), opt.Some(mustModelID(t, "claude-opus-5-5")), opt.Some(launch.EffortMedium())).Build())

	chNativeCodex := domaintest.Ok(t, launch.NewChannelDeclBuilder(
		mustChannel(t, "native:codex"),
		launch.ChannelKindNative(),
		launch.ModelPolicyFixed(),
	).
		WithRuntime(mustRuntime(t, "codex")).
		WithOffers(launch.NewModelOfferList([]launch.ModelOffer{
			mustOffer(t, "gpt-6.2-sol", efforts3, launch.ModelDefaultYes()),
			mustOffer(t, "gpt-6.1-sol", efforts3, launch.ModelDefaultNo()),
		}), opt.Some(mustModelID(t, "gpt-6.2-sol")), opt.Some(launch.EffortHigh())).Build())

	chNativeAgy := domaintest.Ok(t, launch.NewChannelDeclBuilder(
		mustChannel(t, "native:agy"),
		launch.ChannelKindNative(),
		launch.ModelPolicyFixed(),
	).
		WithRuntime(mustRuntime(t, "agy")).
		WithOffers(launch.NewModelOfferList([]launch.ModelOffer{
			mustOffer(t, "gemini-4-neon", efforts3, launch.ModelDefaultYes()),
		}), opt.Some(mustModelID(t, "gemini-4-neon")), opt.None[launch.Effort]()).Build())

	launchers := launch.NewLauncherBindingList([]launch.LauncherBinding{
		domaintest.Ok(t, launch.NewLauncherBinding(
			mustAlias(t, "gw-claude"),
			mustRuntime(t, "claude"),
			mustChannel(t, "gw-alpha"),
			opt.Some(mustQuery(t, "claude-opus-5-5")),
		)),
		domaintest.Ok(t, launch.NewLauncherBinding(
			mustAlias(t, "gw-codex"),
			mustRuntime(t, "codex"),
			mustChannel(t, "gw-alpha"),
			opt.Some(mustQuery(t, "gpt-6.2-sol")),
		)),
	})

	// alpha: online, has claude + codex + agy, gw-alpha + native:codex + native:agy
	mAlpha := domaintest.Ok(t, launch.NewMachineFactBuilder(
		mustMachine(t, "alpha"),
		launch.MachineStatusOnline(),
		launch.ReadinessKnown(),
	).
		WithDisplayName(mustLabel(t, "Machine Alpha")).
		WithReadonlyUnsupported(launch.NewLauncherAliasList(blockedOnAlpha)).
		WithInventory(
			launch.NewRuntimeNameList([]launch.RuntimeName{
				mustRuntime(t, "claude"), mustRuntime(t, "codex"), mustRuntime(t, "agy"),
			}),
			launch.NewChannelNameList([]launch.ChannelName{
				mustChannel(t, "gw-alpha"), mustChannel(t, "native:codex"), mustChannel(t, "native:agy"),
			}),
			launch.NewChannelNameList(nil),
		).
		WithPools(launch.NewPoolNameList([]launch.PoolName{mustPool(t, "build-pool")})).
		Build())

	// beta: online, has claude + codex (NO agy), gw-alpha ready, native:codex is not_logged_in,
	// and beta's gw-alpha codex pair only lists gpt-6.1-sol (not gpt-6.2-sol).
	mBeta := domaintest.Ok(t, launch.NewMachineFactBuilder(
		mustMachine(t, "beta"),
		launch.MachineStatusOnline(),
		launch.ReadinessKnown(),
	).
		WithDisplayName(mustLabel(t, "Machine Beta")).
		WithInventory(
			launch.NewRuntimeNameList([]launch.RuntimeName{
				mustRuntime(t, "claude"), mustRuntime(t, "codex"),
			}),
			launch.NewChannelNameList([]launch.ChannelName{mustChannel(t, "gw-alpha")}),
			launch.NewChannelNameList([]launch.ChannelName{mustChannel(t, "native:codex")}),
		).
		WithPools(launch.NewPoolNameList([]launch.PoolName{mustPool(t, "build-pool")})).
		WithPairOffers(launch.NewMachinePairOfferList([]launch.MachinePairOffer{
			domaintest.Ok(t, launch.NewMachinePairOffer(
				mustRuntime(t, "codex"),
				mustChannel(t, "gw-alpha"),
				launch.CatalogStateKnown(),
				launch.NewModelOfferList([]launch.ModelOffer{
					mustOffer(t, "gpt-6.1-sol", efforts3, launch.ModelDefaultYes()),
				}),
			)),
		})).
		Build())

	// gamma: offline
	mGamma := domaintest.Ok(t, launch.NewMachineFactBuilder(
		mustMachine(t, "gamma"),
		launch.MachineStatusOffline(),
		launch.ReadinessKnown(),
	).Build())

	presetCore := domaintest.Ok(t, launch.NewPresetDeclBuilder(mustPresetName(t, "core")).
		WithExecution(
			opt.Some(mustRuntime(t, "claude")),
			opt.Some(mustChannel(t, "gw-alpha")),
			opt.Some(mustQuery(t, "claude-opus-5-5")),
			opt.Some(launch.EffortHigh()),
		).
		WithOptions(
			opt.Some(launch.SpeedFast()),
			opt.Some(launch.CapabilityFull()),
			opt.Some(launch.HostEngine()),
			opt.Some(mustLabel(t, "Primary engineering preset")),
		).Build())

	presetFast := domaintest.Ok(t, launch.NewPresetDeclBuilder(mustPresetName(t, "fast")).
		WithExecution(
			opt.Some(mustRuntime(t, "codex")),
			opt.Some(mustChannel(t, "gw-alpha")),
			opt.Some(mustQuery(t, "gpt-6.2-sol")),
			opt.Some(launch.EffortMedium()),
		).Build())

	spaceDefaults := domaintest.Ok(t, launch.NewDefaultsLayerBuilder().
		WithPlacement(launch.NewPlacementMachine(mustMachine(t, "alpha")), opt.Some(mustWorkdir(t, "/work/space-a"))).
		WithExecution(
			opt.None[launch.RuntimeName](),
			opt.None[launch.ChannelName](),
			opt.None[launch.ModelQuery](),
			opt.Some(launch.EffortLow()),
		).Build())

	modelDefaults := domaintest.Ok(t, launch.NewDefaultsLayerBuilder().
		WithExecution(
			opt.Some(mustRuntime(t, "claude")),
			opt.Some(mustChannel(t, "gw-alpha")),
			opt.Some(mustQuery(t, "claude-opus-5-5")),
			opt.Some(launch.EffortMedium()),
		).Build())

	parent := domaintest.Ok(t, agentref.ParseRef("alpha", "session-parent"))
	caller := domaintest.Ok(t, launch.NewCallerAuthority(
		callerCeiling,
		opt.Some(parent),
		launch.OutboundAllowed(),
		promptRO,
	))

	return domaintest.Ok(t, launch.NewLaunchFactsBuilder().
		WithDeclarations(
			launch.NewRuntimeDeclList([]launch.RuntimeDecl{rtClaude, rtCodex, rtAgy}),
			launch.NewChannelDeclList([]launch.ChannelDecl{chGateway, chNativeCodex, chNativeAgy}),
			launchers,
		).
		WithMachines(launch.NewMachineFactList([]launch.MachineFact{mAlpha, mBeta, mGamma})).
		WithPresets(launch.NewPresetDeclList([]launch.PresetDecl{presetCore, presetFast})).
		WithDefaults(spaceDefaults, modelDefaults).
		WithCaller(caller).
		Build())
}

func TestResolvePresetExpansionWithExplicitOverrides(t *testing.T) {
	facts := syntheticFacts(t, launch.CapabilityFull(), launch.PromptReadonlyDenied())

	// Preset "core" provides claude / gw-alpha / claude-opus-5-5 / high / fast / full.
	// Caller explicitly overrides runtime=codex and model=gpt6.2sol -> explicit fields win,
	// channel (gw-alpha) and effort (high) come from preset, and preset's fast speed downgrades on codex with notice.
	exec := domaintest.Ok(t, launch.NewExecutionDraftBuilder().
		WithRuntime(mustRuntime(t, "codex")).
		WithModel(mustQuery(t, "gpt6.2sol")).
		Build())
	draft := domaintest.Ok(t, launch.NewLaunchDraftBuilder().
		WithPlacement(launch.NewPlacementMachine(mustMachine(t, "alpha"))).
		WithPreset(mustPresetName(t, "core")).
		WithExecution(exec).
		Build())

	resolved := domaintest.Ok(t, launch.Resolve(draft, facts))
	got := launchtest.ReadResolved(resolved)
	if got.Machine != "alpha" || got.Runtime != "codex" || got.Channel != "gw-alpha" || got.Model != "gpt-6.2-sol" || got.Effort != "high" {
		t.Fatalf("unexpected resolved spec: %+v", got)
	}
	if got.RuntimeSource != "explicit" || got.ModelSource != "explicit" || got.ChannelSource != "preset" || got.EffortSource != "preset" {
		t.Fatalf("unexpected sources: %+v", got)
	}
	if got.Speed != "standard" || got.LegacyLauncher != "gw-codex" || got.LegacyMode != "bypassPermissions" {
		t.Fatalf("unexpected speed/legacy: %+v", got)
	}
	if len(got.Notices) != 1 || got.Notices[0].Kind != "default_speed_downgraded" {
		t.Fatalf("notices = %+v, want [default_speed_downgraded]", got.Notices)
	}
}

func TestResolveExplicitModelNeverSilentlyReplaced(t *testing.T) {
	facts := syntheticFacts(t, launch.CapabilityWorkspace(), launch.PromptReadonlyDenied())

	// On machine beta, codex + gw-alpha only has gpt-6.1-sol; explicit gpt-6.2-sol MUST fail, never silently degrade!
	exec := domaintest.Ok(t, launch.NewExecutionDraftBuilder().
		WithRuntime(mustRuntime(t, "codex")).
		WithChannel(mustChannel(t, "gw-alpha")).
		WithModel(mustQuery(t, "gpt-6.2-sol")).
		Build())
	draft := domaintest.Ok(t, launch.NewLaunchDraftBuilder().
		WithPlacement(launch.NewPlacementMachine(mustMachine(t, "beta"))).
		WithExecution(exec).
		Build())

	res := launch.Resolve(draft, facts)
	if code := domaintest.Fails(t, res); code != "missing launch.model.not_found" {
		t.Fatalf("got %q, want missing launch.model.not_found", code)
	}
	_, errFail := outcome.Unpack(res)
	detail := launchtest.ReadFailure(errFail)
	if detail.Kind != "model_not_found" || detail.Query != "gpt-6.2-sol" || !slices.Equal(detail.RefusalModels, []string{"gpt-6.1-sol"}) {
		t.Fatalf("unexpected failure detail: %+v", detail)
	}
}

func TestResolvePresetDefaultModelFallbackWithNotice(t *testing.T) {
	facts := syntheticFacts(t, launch.CapabilityWorkspace(), launch.PromptReadonlyDenied())

	// Preset "fast" specifies gpt-6.2-sol on codex/gw-alpha, which is not on beta.
	// Because the model came from a preset (not explicit), Resolve falls back to beta's default (gpt-6.1-sol) WITH notice.
	draft := domaintest.Ok(t, launch.NewLaunchDraftBuilder().
		WithPlacement(launch.NewPlacementMachine(mustMachine(t, "beta"))).
		WithPreset(mustPresetName(t, "fast")).
		Build())

	resolved := domaintest.Ok(t, launch.Resolve(draft, facts))
	got := launchtest.ReadResolved(resolved)
	if got.Model != "gpt-6.1-sol" || got.ModelSource != "launcher_default" {
		t.Fatalf("got model=%q source=%q, want gpt-6.1-sol launcher_default", got.Model, got.ModelSource)
	}
	if len(got.Notices) != 1 || got.Notices[0].Kind != "default_model_replaced" ||
		got.Notices[0].Original != "gpt-6.2-sol" || got.Notices[0].Replacement != "gpt-6.1-sol" {
		t.Fatalf("notices = %+v, want default_model_replaced gpt-6.2-sol -> gpt-6.1-sol", got.Notices)
	}
}

func TestResolveCrossMachineCapabilityAndChannelErrors(t *testing.T) {
	facts := syntheticFacts(t, launch.CapabilityWorkspace(), launch.PromptReadonlyDenied())

	t.Run("runtime not installed on target machine", func(t *testing.T) {
		exec := domaintest.Ok(t, launch.NewExecutionDraftBuilder().
			WithRuntime(mustRuntime(t, "agy")).
			Build())
		draft := domaintest.Ok(t, launch.NewLaunchDraftBuilder().
			WithPlacement(launch.NewPlacementMachine(mustMachine(t, "beta"))).
			WithExecution(exec).
			Build())
		res := launch.Resolve(draft, facts)
		if code := domaintest.Fails(t, res); code != "refused launch.runtime.not_installed" {
			t.Fatalf("got %q, want refused launch.runtime.not_installed", code)
		}
		_, errFail := outcome.Unpack(res)
		detail := launchtest.ReadFailure(errFail)
		if detail.RuntimeReason != "not_installed" || detail.Runtime != "agy" || detail.Machine != "beta" || len(detail.Alternatives) == 0 {
			t.Fatalf("unexpected detail: %+v", detail)
		}
	})

	t.Run("channel not logged in on target machine", func(t *testing.T) {
		exec := domaintest.Ok(t, launch.NewExecutionDraftBuilder().
			WithRuntime(mustRuntime(t, "codex")).
			WithChannel(mustChannel(t, "native:codex")).
			Build())
		draft := domaintest.Ok(t, launch.NewLaunchDraftBuilder().
			WithPlacement(launch.NewPlacementMachine(mustMachine(t, "beta"))).
			WithExecution(exec).
			Build())
		res := launch.Resolve(draft, facts)
		if code := domaintest.Fails(t, res); code != "refused launch.channel.not_logged_in" {
			t.Fatalf("got %q, want refused launch.channel.not_logged_in", code)
		}
		_, errFail := outcome.Unpack(res)
		detail := launchtest.ReadFailure(errFail)
		if detail.ChannelReason != "not_logged_in" || detail.Channel != "native:codex" || len(detail.Alternatives) == 0 {
			t.Fatalf("unexpected detail: %+v", detail)
		}
	})

	t.Run("offline machine refused", func(t *testing.T) {
		draft := domaintest.Ok(t, launch.NewLaunchDraftBuilder().
			WithPlacement(launch.NewPlacementMachine(mustMachine(t, "gamma"))).
			Build())
		res := launch.Resolve(draft, facts)
		if code := domaintest.Fails(t, res); code != "refused launch.machine.offline" {
			t.Fatalf("got %q, want refused launch.machine.offline", code)
		}
	})

	t.Run("pool placement selects the online machine that satisfies the explicit model", func(t *testing.T) {
		exec := domaintest.Ok(t, launch.NewExecutionDraftBuilder().
			WithRuntime(mustRuntime(t, "codex")).
			WithModel(mustQuery(t, "gpt-6.2-sol")).
			Build())
		draft := domaintest.Ok(t, launch.NewLaunchDraftBuilder().
			WithPlacement(launch.NewPlacementPool(mustPool(t, "build-pool"))).
			WithExecution(exec).
			Build())
		resolved := domaintest.Ok(t, launch.Resolve(draft, facts))
		got := launchtest.ReadResolved(resolved)
		if got.Machine != "alpha" || got.Model != "gpt-6.2-sol" {
			t.Fatalf("pool picked %+v, want alpha with gpt-6.2-sol", got)
		}
	})
}

func TestResolveEffortSuffixWireFoldingAndEffortValidation(t *testing.T) {
	facts := syntheticFacts(t, launch.CapabilityWorkspace(), launch.PromptReadonlyDenied())

	// gemini-4-neon on gw-alpha uses EffortWireModelSuffix -> wireModel gets "-high", wireEffort cleared, folded=true.
	exec := domaintest.Ok(t, launch.NewExecutionDraftBuilder().
		WithRuntime(mustRuntime(t, "agy")).
		WithChannel(mustChannel(t, "gw-alpha")).
		WithModel(mustQuery(t, "gemini-4-neon")).
		WithEffort(launch.EffortHigh()).
		Build())
	draft := domaintest.Ok(t, launch.NewLaunchDraftBuilder().
		WithPlacement(launch.NewPlacementMachine(mustMachine(t, "alpha"))).
		WithExecution(exec).
		Build())

	resolved := domaintest.Ok(t, launch.Resolve(draft, facts))
	got := launchtest.ReadResolved(resolved)
	if got.Model != "gemini-4-neon" || got.WireModel != "gemini-4-neon-high" || got.WireEffort != "" || !got.Folded {
		t.Fatalf("suffix fold got %+v", got)
	}

	// Explicit unsupported effort fails.
	badExec := domaintest.Ok(t, launch.NewExecutionDraftBuilder().
		WithRuntime(mustRuntime(t, "agy")).
		WithChannel(mustChannel(t, "gw-alpha")).
		WithModel(mustQuery(t, "gemini-4-neon")).
		WithEffort(launch.EffortUltra()).
		Build())
	badDraft := domaintest.Ok(t, launch.NewLaunchDraftBuilder().
		WithPlacement(launch.NewPlacementMachine(mustMachine(t, "alpha"))).
		WithExecution(badExec).
		Build())
	if code := domaintest.Fails(t, launch.Resolve(badDraft, facts)); code != "refused launch.effort.unsupported" {
		t.Fatalf("unsupported explicit effort = %q", code)
	}
}

func TestResolveRuntimeEffortPolicyDeclarative(t *testing.T) {
	buildFacts := func(t *testing.T, policy launch.EffortPolicy) launch.LaunchFacts {
		t.Helper()
		rt := domaintest.Ok(t, launch.NewRuntimeDeclBuilder(mustRuntime(t, "customrt")).
			WithEfforts(launch.EffortWireNone(), launch.NewEffortList(nil)).
			WithEffortPolicy(policy).
			Build())
		ch := domaintest.Ok(t, launch.NewChannelDeclBuilder(
			mustChannel(t, "native:customrt"),
			launch.ChannelKindNative(),
			launch.ModelPolicyPassthrough(),
		).WithRuntime(mustRuntime(t, "customrt")).Build())
		m := domaintest.Ok(t, launch.NewMachineFactBuilder(mustMachine(t, "alpha"), launch.MachineStatusOnline(), launch.ReadinessKnown()).
			WithInventory(
				launch.NewRuntimeNameList([]launch.RuntimeName{mustRuntime(t, "customrt")}),
				launch.NewChannelNameList([]launch.ChannelName{mustChannel(t, "native:customrt")}),
				launch.NewChannelNameList(nil),
			).Build())
		caller := domaintest.Ok(t, launch.NewCallerAuthority(
			launch.CapabilityFull(),
			opt.None[agentref.Ref](),
			launch.OutboundAllowed(),
			launch.PromptReadonlyDenied(),
		))
		modelDefaults := domaintest.Ok(t, launch.NewDefaultsLayerBuilder().
			WithExecution(
				opt.Some(mustRuntime(t, "customrt")),
				opt.Some(mustChannel(t, "native:customrt")),
				opt.None[launch.ModelQuery](),
				opt.Some(launch.EffortHigh()),
			).Build())
		return domaintest.Ok(t, launch.NewLaunchFactsBuilder().
			WithDeclarations(
				launch.NewRuntimeDeclList([]launch.RuntimeDecl{rt}),
				launch.NewChannelDeclList([]launch.ChannelDecl{ch}),
				launch.NewLauncherBindingList(nil),
			).
			WithMachines(launch.NewMachineFactList([]launch.MachineFact{m})).
			WithPresets(launch.NewPresetDeclList(nil)).
			WithDefaults(domaintest.Ok(t, launch.NewDefaultsLayerBuilder().Build()), modelDefaults).
			WithCaller(caller).
			Build())
	}

	explicitDraft := domaintest.Ok(t, launch.NewLaunchDraftBuilder().
		WithPlacement(launch.NewPlacementMachine(mustMachine(t, "alpha"))).
		WithExecution(domaintest.Ok(t, launch.NewExecutionDraftBuilder().
			WithRuntime(mustRuntime(t, "customrt")).
			WithEffort(launch.EffortLow()).
			Build())).
		Build())
	defaultDraft := domaintest.Ok(t, launch.NewLaunchDraftBuilder().
		WithPlacement(launch.NewPlacementMachine(mustMachine(t, "alpha"))).
		Build())

	t.Run("refuse explicit and drop default", func(t *testing.T) {
		facts := buildFacts(t, launch.EffortPolicyRefuseExplicit())
		if code := domaintest.Fails(t, launch.Resolve(explicitDraft, facts)); code != "refused launch.effort.unsupported" {
			t.Fatalf("explicit effort = %q, want refused launch.effort.unsupported", code)
		}
		got := launchtest.ReadResolved(domaintest.Ok(t, launch.Resolve(defaultDraft, facts)))
		if got.Effort != "" || got.WireEffort != "" || len(got.Notices) != 1 || got.Notices[0].Kind != "default_effort_dropped" {
			t.Fatalf("default effort got %+v", got)
		}
	})

	t.Run("drop explicit and default without runtime name check", func(t *testing.T) {
		facts := buildFacts(t, launch.EffortPolicyDrop())
		got := launchtest.ReadResolved(domaintest.Ok(t, launch.Resolve(explicitDraft, facts)))
		if got.Effort != "" || got.WireEffort != "" || len(got.Notices) != 1 || got.Notices[0].Kind != "default_effort_dropped" {
			t.Fatalf("drop policy explicit got %+v", got)
		}
	})

	t.Run("passthrough explicit and drop default", func(t *testing.T) {
		facts := buildFacts(t, launch.EffortPolicyPassthroughExplicit())
		gotExplicit := launchtest.ReadResolved(domaintest.Ok(t, launch.Resolve(explicitDraft, facts)))
		if gotExplicit.Effort != "low" || gotExplicit.WireEffort != "low" || gotExplicit.Folded {
			t.Fatalf("passthrough policy explicit got %+v", gotExplicit)
		}
		gotDefault := launchtest.ReadResolved(domaintest.Ok(t, launch.Resolve(defaultDraft, facts)))
		if gotDefault.Effort != "" || gotDefault.WireEffort != "" || len(gotDefault.Notices) != 1 || gotDefault.Notices[0].Kind != "default_effort_dropped" {
			t.Fatalf("passthrough policy default got %+v", gotDefault)
		}
	})
}

func TestResolveCapabilityCeilingInheritanceAndReadonlyEnforcement(t *testing.T) {
	facts := syntheticFacts(t, launch.CapabilityWorkspace(), launch.PromptReadonlyDenied())

	t.Run("no capability specified inherits caller ceiling instead of forcing plan", func(t *testing.T) {
		draft := domaintest.Ok(t, launch.NewLaunchDraftBuilder().
			WithPlacement(launch.NewPlacementMachine(mustMachine(t, "alpha"))).
			Build())
		resolved := domaintest.Ok(t, launch.Resolve(draft, facts))
		got := launchtest.ReadResolved(resolved)
		if got.Capability != "workspace" || got.LegacyMode != "default" || got.Outbound != "allowed" {
			t.Fatalf("inherited capability got %+v", got)
		}
	})

	t.Run("explicit capability exceeding caller ceiling fails", func(t *testing.T) {
		draft := domaintest.Ok(t, launch.NewLaunchDraftBuilder().
			WithPlacement(launch.NewPlacementMachine(mustMachine(t, "alpha"))).
			WithCapability(launch.NewCapabilityDraft(opt.Some(launch.CapabilityFull()), opt.None[launch.Outbound](), opt.None[launch.Capability]())).
			Build())
		if code := domaintest.Fails(t, launch.Resolve(draft, facts)); code != "refused launch.capability.exceeds_ceiling" {
			t.Fatalf("exceeding ceiling = %q", code)
		}
	})

	t.Run("preset capability exceeding ceiling is clamped with notice", func(t *testing.T) {
		draft := domaintest.Ok(t, launch.NewLaunchDraftBuilder().
			WithPlacement(launch.NewPlacementMachine(mustMachine(t, "alpha"))).
			WithPreset(mustPresetName(t, "core")). // core preset asks for CapabilityFull
			Build())
		resolved := domaintest.Ok(t, launch.Resolve(draft, facts))
		got := launchtest.ReadResolved(resolved)
		if got.Capability != "workspace" {
			t.Fatalf("clamped cap = %q, want workspace", got.Capability)
		}
		if len(got.Notices) != 1 || got.Notices[0].Kind != "capability_clamped" {
			t.Fatalf("notices = %+v, want [capability_clamped]", got.Notices)
		}
	})

	t.Run("planThen is clamped to caller ceiling", func(t *testing.T) {
		draft := domaintest.Ok(t, launch.NewLaunchDraftBuilder().
			WithPlacement(launch.NewPlacementMachine(mustMachine(t, "alpha"))).
			WithCapability(launch.NewCapabilityDraft(
				opt.Some(launch.CapabilityReadonly()),
				opt.None[launch.Outbound](),
				opt.Some(launch.CapabilityFull()),
			)).Build())
		resolved := domaintest.Ok(t, launch.Resolve(draft, facts))
		got := launchtest.ReadResolved(resolved)
		if got.Capability != "readonly" || got.PlanThen != "workspace" || got.Outbound != "denied" {
			t.Fatalf("planThen clamp got %+v", got)
		}
	})

	t.Run("prompt-only readonly runtime refused when policy denies, allowed when policy permits", func(t *testing.T) {
		exec := domaintest.Ok(t, launch.NewExecutionDraftBuilder().
			WithRuntime(mustRuntime(t, "agy")).
			WithChannel(mustChannel(t, "native:agy")).
			Build())
		draft := domaintest.Ok(t, launch.NewLaunchDraftBuilder().
			WithPlacement(launch.NewPlacementMachine(mustMachine(t, "alpha"))).
			WithExecution(exec).
			WithCapability(launch.NewCapabilityDraft(opt.Some(launch.CapabilityReadonly()), opt.None[launch.Outbound](), opt.None[launch.Capability]())).
			Build())

		resDenied := launch.Resolve(draft, facts)
		if code := domaintest.Fails(t, resDenied); code != "refused launch.runtime.readonly_unsupported" {
			t.Fatalf("prompt-only denied = %q", code)
		}

		factsAllowed := syntheticFacts(t, launch.CapabilityWorkspace(), launch.PromptReadonlyAllowed())
		resolved := domaintest.Ok(t, launch.Resolve(draft, factsAllowed))
		if got := launchtest.ReadResolved(resolved); got.Runtime != "agy" || got.Capability != "readonly" {
			t.Fatalf("prompt-only allowed got %+v", got)
		}
	})
}

func TestResolveReadonlyCodexLauncherConflicts(t *testing.T) {
	alias := mustAlias(t, "gw-codex")
	facts := syntheticFacts(t, launch.CapabilityFull(), launch.PromptReadonlyDenied(), alias)
	readonly := launch.NewCapabilityDraft(opt.Some(launch.CapabilityReadonly()), opt.None[launch.Outbound](), opt.None[launch.Capability]())
	explicit := domaintest.Ok(t, launch.NewExecutionDraftBuilder().WithLauncher(alias).Build())
	draft := launch.NewLaunchDraftBuilder().WithExecution(explicit).WithCapability(readonly)
	alpha := launch.NewPlacementMachine(mustMachine(t, "alpha"))
	blocked := domaintest.Ok(t, draft.WithPlacement(alpha).Build())
	if got := domaintest.Fails(t, launch.Resolve(blocked, facts)); got != "refused launch.runtime.readonly_unsupported" {
		t.Fatalf("explicit conflicting launcher = %s", got)
	}
	beta := launch.NewPlacementMachine(mustMachine(t, "beta"))
	usable := domaintest.Ok(t, draft.WithPlacement(beta).Build())
	if got := launchtest.ReadResolved(domaintest.Ok(t, launch.Resolve(usable, facts))); got.LegacyLauncher != "gw-codex" {
		t.Fatalf("the same launcher on another machine resolved to %+v", got)
	}
	preset := domaintest.Ok(t, launch.NewLaunchDraftBuilder().WithPlacement(alpha).
		WithPreset(mustPresetName(t, "fast")).WithCapability(readonly).Build())
	if got := launchtest.ReadResolved(domaintest.Ok(t, launch.Resolve(preset, facts))); got.LegacyLauncher != "codex" {
		t.Fatalf("read-only preset selected %+v", got)
	}
}

func TestResolveLegacyLauncherAliasAndSameExplicitChoices(t *testing.T) {
	facts := syntheticFacts(t, launch.CapabilityWorkspace(), launch.PromptReadonlyDenied())

	exec1 := domaintest.Ok(t, launch.NewExecutionDraftBuilder().
		WithLauncher(mustAlias(t, "gw-codex")).
		Build())
	draft1 := domaintest.Ok(t, launch.NewLaunchDraftBuilder().
		WithPlacement(launch.NewPlacementMachine(mustMachine(t, "alpha"))).
		WithExecution(exec1).
		Build())
	r1 := domaintest.Ok(t, launch.Resolve(draft1, facts))
	got1 := launchtest.ReadResolved(r1)
	if got1.Runtime != "codex" || got1.Channel != "gw-alpha" || got1.Model != "gpt-6.2-sol" {
		t.Fatalf("legacy launcher translation got %+v", got1)
	}

	// Explicit model alongside legacy launcher overrides the launcher's default model.
	execOverride := domaintest.Ok(t, launch.NewExecutionDraftBuilder().
		WithLauncher(mustAlias(t, "gw-codex")).
		WithModel(mustQuery(t, "gpt-6.2-astra")).
		Build())
	draftOverride := domaintest.Ok(t, launch.NewLaunchDraftBuilder().
		WithPlacement(launch.NewPlacementMachine(mustMachine(t, "alpha"))).
		WithExecution(execOverride).
		Build())
	rOverride := domaintest.Ok(t, launch.Resolve(draftOverride, facts))
	if gotO := launchtest.ReadResolved(rOverride); gotO.Runtime != "codex" || gotO.Model != "gpt-6.2-astra" || gotO.ModelSource != "explicit" {
		t.Fatalf("launcher + explicit model got %+v", gotO)
	}

	// Unknown explicit launcher fails cleanly.
	execBad := domaintest.Ok(t, launch.NewExecutionDraftBuilder().
		WithLauncher(mustAlias(t, "no-such-launcher")).
		Build())
	draftBad := domaintest.Ok(t, launch.NewLaunchDraftBuilder().
		WithPlacement(launch.NewPlacementMachine(mustMachine(t, "alpha"))).
		WithExecution(execBad).
		Build())
	if code := domaintest.Fails(t, launch.Resolve(draftBad, facts)); code != "missing launch.launcher.unknown" {
		t.Fatalf("unknown launcher = %q", code)
	}

	// Same explicit dimensions agree even if default model drifts.
	exec2 := domaintest.Ok(t, launch.NewExecutionDraftBuilder().
		WithRuntime(mustRuntime(t, "codex")).
		WithChannel(mustChannel(t, "gw-alpha")).
		WithModel(mustQuery(t, "gpt-6.2-astra")).
		Build())
	draft2 := domaintest.Ok(t, launch.NewLaunchDraftBuilder().
		WithPlacement(launch.NewPlacementMachine(mustMachine(t, "alpha"))).
		WithExecution(exec2).
		Build())
	r2 := domaintest.Ok(t, launch.Resolve(draft2, facts))
	if r1.SameExplicitChoices(r2) {
		t.Fatalf("expected SameExplicitChoices=false when explicit model differs")
	}
	if !r2.SameExplicitChoices(r2) {
		t.Fatalf("expected SameExplicitChoices=true for identical resolved launch")
	}
}

func TestResolveReadonlyCapabilityFiltersSelectBestPair(t *testing.T) {
	// Scenario: no model/space default runtime/channel; user asks for gemini-4-neon in readonly mode.
	// agy+native:agy is native (rank 0) for gemini-4-neon, but agy cannot enforce readonly.
	// selectBestPair must skip agy and route to claude+gw-alpha (bridged_stable) with pair_switched_readonly notice.
	base := syntheticFacts(t, launch.CapabilityWorkspace(), launch.PromptReadonlyDenied())
	emptyDefaults := domaintest.Ok(t, launch.NewDefaultsLayerBuilder().Build())
	factsNoDefaults := factsWithDefaults(t, launch.CapabilityWorkspace(), launch.PromptReadonlyDenied(), emptyDefaults, emptyDefaults, nil)
	_ = base

	t.Run("no runtime/channel skips non-readonly agy and routes gemini-4-neon to claude+gw-alpha with notice", func(t *testing.T) {
		exec := domaintest.Ok(t, launch.NewExecutionDraftBuilder().
			WithModel(mustQuery(t, "gemini-4-neon")).
			Build())
		draft := domaintest.Ok(t, launch.NewLaunchDraftBuilder().
			WithPlacement(launch.NewPlacementMachine(mustMachine(t, "alpha"))).
			WithExecution(exec).
			WithCapability(launch.NewCapabilityDraft(opt.Some(launch.CapabilityReadonly()), opt.None[launch.Outbound](), opt.None[launch.Capability]())).
			Build())

		resolved := domaintest.Ok(t, launch.Resolve(draft, factsNoDefaults))
		got := launchtest.ReadResolved(resolved)
		if got.Runtime != "claude" || got.Channel != "gw-alpha" || got.Model != "gemini-4-neon" || got.Capability != "readonly" {
			t.Fatalf("readonly reroute got %+v, want claude+gw-alpha gemini-4-neon readonly", got)
		}
		if len(got.Notices) != 1 || got.Notices[0].Kind != "pair_switched_readonly" ||
			got.Notices[0].SkippedRuntime != "agy" || got.Notices[0].SkippedChannel != "native:agy" {
			t.Fatalf("notices = %+v, want pair_switched_readonly(agy, native:agy)", got.Notices)
		}
	})

	t.Run("default agy pair is switched when readonly is requested", func(t *testing.T) {
		agyDefaults := domaintest.Ok(t, launch.NewDefaultsLayerBuilder().
			WithExecution(
				opt.Some(mustRuntime(t, "agy")),
				opt.Some(mustChannel(t, "native:agy")),
				opt.None[launch.ModelQuery](),
				opt.None[launch.Effort](),
			).Build())
		facts := factsWithDefaults(t, launch.CapabilityWorkspace(), launch.PromptReadonlyDenied(), emptyDefaults, agyDefaults, nil)

		exec := domaintest.Ok(t, launch.NewExecutionDraftBuilder().
			WithModel(mustQuery(t, "gemini-4-neon")).
			Build())
		draft := domaintest.Ok(t, launch.NewLaunchDraftBuilder().
			WithPlacement(launch.NewPlacementMachine(mustMachine(t, "alpha"))).
			WithExecution(exec).
			WithCapability(launch.NewCapabilityDraft(opt.Some(launch.CapabilityReadonly()), opt.None[launch.Outbound](), opt.None[launch.Capability]())).
			Build())

		resolved := domaintest.Ok(t, launch.Resolve(draft, facts))
		got := launchtest.ReadResolved(resolved)
		if got.Runtime != "claude" || got.Channel != "gw-alpha" || got.Model != "gemini-4-neon" {
			t.Fatalf("default agy switch got %+v", got)
		}
		if len(got.Notices) != 1 || got.Notices[0].Kind != "pair_switched_readonly" || got.Notices[0].SkippedRuntime != "agy" {
			t.Fatalf("notices = %+v, want pair_switched_readonly(agy)", got.Notices)
		}
	})

	t.Run("explicit runtime=agy without channel still fails readonly_unsupported", func(t *testing.T) {
		exec := domaintest.Ok(t, launch.NewExecutionDraftBuilder().
			WithRuntime(mustRuntime(t, "agy")).
			WithModel(mustQuery(t, "gemini-4-neon")).
			Build())
		draft := domaintest.Ok(t, launch.NewLaunchDraftBuilder().
			WithPlacement(launch.NewPlacementMachine(mustMachine(t, "alpha"))).
			WithExecution(exec).
			WithCapability(launch.NewCapabilityDraft(opt.Some(launch.CapabilityReadonly()), opt.None[launch.Outbound](), opt.None[launch.Capability]())).
			Build())
		res := launch.Resolve(draft, factsNoDefaults)
		if code := domaintest.Fails(t, res); code != "refused launch.runtime.readonly_unsupported" {
			t.Fatalf("explicit agy readonly = %q, want refused launch.runtime.readonly_unsupported", code)
		}
	})

	t.Run("explicit model unavailable on any readonly-capable pair is never silently replaced", func(t *testing.T) {
		exec := domaintest.Ok(t, launch.NewExecutionDraftBuilder().
			WithModel(mustQuery(t, "gemini-9-exclusive")).
			Build())
		draft := domaintest.Ok(t, launch.NewLaunchDraftBuilder().
			WithPlacement(launch.NewPlacementMachine(mustMachine(t, "alpha"))).
			WithExecution(exec).
			WithCapability(launch.NewCapabilityDraft(opt.Some(launch.CapabilityReadonly()), opt.None[launch.Outbound](), opt.None[launch.Capability]())).
			Build())
		res := launch.Resolve(draft, factsNoDefaults)
		if code := domaintest.Fails(t, res); code != "missing launch.model.not_found" {
			t.Fatalf("unavailable explicit model = %q, want missing launch.model.not_found", code)
		}
	})
}

// A named tier preset that selects a runtime unable to enforce the requested read-only capability must fail
// closed with launch.runtime.readonly_unsupported and the machine's strong-read-only alternatives, exactly
// like an explicit launcher. The preset's pair is the caller's named selection, so the default-layer reroute
// with a pair_switched_readonly notice must not apply to it.
func TestResolvePresetNamedReadonlyIncompatiblePairFailsClosed(t *testing.T) {
	pAnthropic := mustProtocol(t, "anthropic_messages")
	pGemini := mustProtocol(t, "gemini_native")
	efforts3 := []launch.Effort{launch.EffortLow(), launch.EffortMedium(), launch.EffortHigh()}

	rtClaude := domaintest.Ok(t, launch.NewRuntimeDeclBuilder(mustRuntime(t, "claude")).
		WithProtocols(launch.NewProtocolList([]launch.Protocol{pAnthropic}), launch.ManagedYes()).
		WithCapabilities(
			launch.NewModelFamilyList([]launch.ModelFamily{launch.ModelFamilyClaude()}),
			launch.FastSpeedSupported(),
			launch.ReadonlyEnforced(),
		).Build())
	rtAgy := domaintest.Ok(t, launch.NewRuntimeDeclBuilder(mustRuntime(t, "agy")).
		WithProtocols(launch.NewProtocolList([]launch.Protocol{pGemini}), launch.ManagedYes()).
		WithCapabilities(
			launch.NewModelFamilyList([]launch.ModelFamily{launch.ModelFamilyGemini()}),
			launch.FastSpeedUnsupported(),
			launch.ReadonlyPromptOnly(),
		).Build())

	chNativeClaude := domaintest.Ok(t, launch.NewChannelDeclBuilder(
		mustChannel(t, "native:claude"), launch.ChannelKindNative(), launch.ModelPolicyFixed(),
	).WithRuntime(mustRuntime(t, "claude")).
		WithOffers(launch.NewModelOfferList([]launch.ModelOffer{
			mustOffer(t, "claude-opus-5-5", efforts3, launch.ModelDefaultYes()),
		}), opt.Some(mustModelID(t, "claude-opus-5-5")), opt.Some(launch.EffortMedium())).Build())
	chNativeAgy := domaintest.Ok(t, launch.NewChannelDeclBuilder(
		mustChannel(t, "native:agy"), launch.ChannelKindNative(), launch.ModelPolicyFixed(),
	).WithRuntime(mustRuntime(t, "agy")).
		WithOffers(launch.NewModelOfferList([]launch.ModelOffer{
			mustOffer(t, "gemini-4-neon", efforts3, launch.ModelDefaultYes()),
		}), opt.Some(mustModelID(t, "gemini-4-neon")), opt.None[launch.Effort]()).Build())

	agyBinding := domaintest.Ok(t, launch.NewLauncherBinding(
		mustAlias(t, "agy"), mustRuntime(t, "agy"), mustChannel(t, "native:agy"),
		opt.Some(mustQuery(t, "gemini-4-neon"))))

	mAlpha := domaintest.Ok(t, launch.NewMachineFactBuilder(
		mustMachine(t, "alpha"), launch.MachineStatusOnline(), launch.ReadinessKnown(),
	).WithInventory(
		launch.NewRuntimeNameList([]launch.RuntimeName{mustRuntime(t, "claude"), mustRuntime(t, "agy")}),
		launch.NewChannelNameList([]launch.ChannelName{mustChannel(t, "native:claude"), mustChannel(t, "native:agy")}),
		launch.NewChannelNameList(nil),
	).Build())

	presetSimple := domaintest.Ok(t, launch.NewPresetDeclBuilder(mustPresetName(t, "simple")).
		WithLauncher(mustAlias(t, "agy")).Build())

	emptyDefaults := domaintest.Ok(t, launch.NewDefaultsLayerBuilder().Build())
	caller := domaintest.Ok(t, launch.NewCallerAuthority(
		launch.CapabilityWorkspace(), opt.None[agentref.Ref](), launch.OutboundAllowed(), launch.PromptReadonlyDenied()))
	facts := domaintest.Ok(t, launch.NewLaunchFactsBuilder().
		WithDeclarations(
			launch.NewRuntimeDeclList([]launch.RuntimeDecl{rtClaude, rtAgy}),
			launch.NewChannelDeclList([]launch.ChannelDecl{chNativeClaude, chNativeAgy}),
			launch.NewLauncherBindingList([]launch.LauncherBinding{agyBinding}),
		).
		WithMachines(launch.NewMachineFactList([]launch.MachineFact{mAlpha})).
		WithPresets(launch.NewPresetDeclList([]launch.PresetDecl{presetSimple})).
		WithDefaults(emptyDefaults, emptyDefaults).
		WithCaller(caller).
		Build())

	draft := domaintest.Ok(t, launch.NewLaunchDraftBuilder().
		WithPlacement(launch.NewPlacementMachine(mustMachine(t, "alpha"))).
		WithPreset(mustPresetName(t, "simple")).
		WithCapability(launch.NewCapabilityDraft(opt.Some(launch.CapabilityReadonly()), opt.None[launch.Outbound](), opt.None[launch.Capability]())).
		Build())

	res := launch.Resolve(draft, facts)
	if code := domaintest.Fails(t, res); code != "refused launch.runtime.readonly_unsupported" {
		t.Fatalf("preset agy readonly = %q, want refused launch.runtime.readonly_unsupported", code)
	}
	_, errFail := outcome.Unpack(res)
	detail := launchtest.ReadFailure(errFail)
	if detail.Runtime != "agy" || detail.RuntimeReason != "readonly_unsupported" {
		t.Fatalf("failure detail = %+v, want runtime agy reason readonly_unsupported", detail)
	}
	var hasClaudeAlt bool
	for _, alt := range detail.Alternatives {
		if alt.Runtime == "claude" {
			hasClaudeAlt = true
		}
	}
	if !hasClaudeAlt {
		t.Fatalf("alternatives = %+v, want a strong-readonly claude alternative", detail.Alternatives)
	}
}

func TestResolveUnhealthyPairExcludedFromDefaultCandidates(t *testing.T) {
	emptyDefaults := domaintest.Ok(t, launch.NewDefaultsLayerBuilder().Build())
	unhealthyClaudeGW := []launch.UnhealthyPair{
		domaintest.Ok(t, launch.NewUnhealthyPair(opt.Some(mustRuntime(t, "claude")), mustChannel(t, "gw-alpha"))),
	}

	t.Run("default claude+gw-alpha marked unhealthy switches to healthy codex+gw-alpha with notice", func(t *testing.T) {
		modelDefaults := domaintest.Ok(t, launch.NewDefaultsLayerBuilder().
			WithExecution(
				opt.Some(mustRuntime(t, "claude")),
				opt.Some(mustChannel(t, "gw-alpha")),
				opt.None[launch.ModelQuery](),
				opt.None[launch.Effort](),
			).Build())
		facts := factsWithDefaults(t, launch.CapabilityWorkspace(), launch.PromptReadonlyDenied(), emptyDefaults, modelDefaults, unhealthyClaudeGW)

		exec := domaintest.Ok(t, launch.NewExecutionDraftBuilder().
			WithModel(mustQuery(t, "gemini-4-neon")).
			Build())
		draft := domaintest.Ok(t, launch.NewLaunchDraftBuilder().
			WithPlacement(launch.NewPlacementMachine(mustMachine(t, "alpha"))).
			WithExecution(exec).
			WithCapability(launch.NewCapabilityDraft(opt.Some(launch.CapabilityReadonly()), opt.None[launch.Outbound](), opt.None[launch.Capability]())).
			Build())

		resolved := domaintest.Ok(t, launch.Resolve(draft, facts))
		got := launchtest.ReadResolved(resolved)
		if got.Runtime != "codex" || got.Channel != "gw-alpha" || got.Model != "gemini-4-neon" {
			t.Fatalf("unhealthy fallback got %+v, want codex+gw-alpha", got)
		}
		if len(got.Notices) != 1 || got.Notices[0].Kind != "pair_switched_unhealthy" ||
			got.Notices[0].SkippedRuntime != "claude" || got.Notices[0].SkippedChannel != "gw-alpha" {
			t.Fatalf("notices = %+v, want pair_switched_unhealthy(claude, gw-alpha)", got.Notices)
		}
	})

	t.Run("whole-channel unhealthy excludes all pairs on that channel", func(t *testing.T) {
		unhealthyWholeGW := []launch.UnhealthyPair{
			domaintest.Ok(t, launch.NewUnhealthyPair(opt.None[launch.RuntimeName](), mustChannel(t, "gw-alpha"))),
		}
		facts := factsWithDefaults(t, launch.CapabilityWorkspace(), launch.PromptReadonlyDenied(), emptyDefaults, emptyDefaults, unhealthyWholeGW)

		exec := domaintest.Ok(t, launch.NewExecutionDraftBuilder().
			WithModel(mustQuery(t, "gpt-6.2-sol")).
			Build())
		draft := domaintest.Ok(t, launch.NewLaunchDraftBuilder().
			WithPlacement(launch.NewPlacementMachine(mustMachine(t, "alpha"))).
			WithExecution(exec).
			Build())

		resolved := domaintest.Ok(t, launch.Resolve(draft, facts))
		got := launchtest.ReadResolved(resolved)
		if got.Runtime != "codex" || got.Channel != "native:codex" {
			t.Fatalf("whole-channel unhealthy fallback got %+v, want codex+native:codex", got)
		}
	})

	t.Run("explicit unhealthy pair refuses before start", func(t *testing.T) {
		facts := factsWithDefaults(t, launch.CapabilityWorkspace(), launch.PromptReadonlyDenied(), emptyDefaults, emptyDefaults, unhealthyClaudeGW)
		exec := domaintest.Ok(t, launch.NewExecutionDraftBuilder().
			WithRuntime(mustRuntime(t, "claude")).
			WithChannel(mustChannel(t, "gw-alpha")).
			Build())
		draft := domaintest.Ok(t, launch.NewLaunchDraftBuilder().
			WithPlacement(launch.NewPlacementMachine(mustMachine(t, "alpha"))).
			WithExecution(exec).
			Build())

		if code := domaintest.Fails(t, launch.Resolve(draft, facts)); code != "refused launch.channel.unhealthy" {
			t.Fatalf("unexpected refusal %q", code)
		}
	})
}

func TestResolveStartAuthNotLoggedInChannel(t *testing.T) {
	emptyDefaults := domaintest.Ok(t, launch.NewDefaultsLayerBuilder().Build())
	deadAgy := mustChannel(t, "native:agy")

	t.Run("explicit double-dimension dead auth channel refused with healthy alternatives", func(t *testing.T) {
		facts := factsWithDefaults(t, launch.CapabilityWorkspace(), launch.PromptReadonlyDenied(),
			emptyDefaults, emptyDefaults, nil, deadAgy)
		exec := domaintest.Ok(t, launch.NewExecutionDraftBuilder().
			WithRuntime(mustRuntime(t, "agy")).
			WithChannel(deadAgy).
			Build())
		draft := domaintest.Ok(t, launch.NewLaunchDraftBuilder().
			WithPlacement(launch.NewPlacementMachine(mustMachine(t, "alpha"))).
			WithExecution(exec).
			Build())

		res := launch.Resolve(draft, facts)
		if code := domaintest.Fails(t, res); code != "refused launch.channel.not_logged_in" {
			t.Fatalf("explicit dead-auth pair code = %q, want refused launch.channel.not_logged_in", code)
		}
		_, errFail := outcome.Unpack(res)
		detail := launchtest.ReadFailure(errFail)
		if detail.Kind != "channel_unavailable" || detail.ChannelReason != "not_logged_in" ||
			detail.Channel != "native:agy" || detail.Machine != "alpha" {
			t.Fatalf("refusal detail = %+v, want channel_unavailable/not_logged_in native:agy on alpha", detail)
		}
		if len(detail.Alternatives) == 0 {
			t.Fatal("the refusal must carry runnableAlternatives healthy choices")
		}
		seen := map[string]bool{}
		for _, alt := range detail.Alternatives {
			key := alt.Runtime + "/" + alt.Channel
			seen[key] = true
			if alt.Channel == "native:agy" {
				t.Fatalf("alternatives must not name the refused not-logged-in channel: %+v", detail.Alternatives)
			}
		}
		// The same-runtime healthy gateway combination is the nearest fallback and must be offered.
		if !seen["agy/gw-alpha"] {
			t.Fatalf("healthy same-machine agy/gw-alpha alternative missing: %+v", detail.Alternatives)
		}
	})

	t.Run("explicit channel-only dead auth channel refused with alternatives", func(t *testing.T) {
		// Only the channel is explicit; the runtime comes from the model default (agy). validatePairOnMachine
		// still reaches the not-logged-in check and refuses with the healthy alternatives list.
		modelDefaults := domaintest.Ok(t, launch.NewDefaultsLayerBuilder().
			WithExecution(
				opt.Some(mustRuntime(t, "agy")),
				opt.None[launch.ChannelName](),
				opt.None[launch.ModelQuery](),
				opt.None[launch.Effort](),
			).Build())
		facts := factsWithDefaults(t, launch.CapabilityWorkspace(), launch.PromptReadonlyDenied(),
			emptyDefaults, modelDefaults, nil, deadAgy)
		exec := domaintest.Ok(t, launch.NewExecutionDraftBuilder().
			WithChannel(deadAgy).
			Build())
		draft := domaintest.Ok(t, launch.NewLaunchDraftBuilder().
			WithPlacement(launch.NewPlacementMachine(mustMachine(t, "alpha"))).
			WithExecution(exec).
			Build())

		res := launch.Resolve(draft, facts)
		if code := domaintest.Fails(t, res); code != "refused launch.channel.not_logged_in" {
			t.Fatalf("channel-only explicit dead-auth code = %q, want refused launch.channel.not_logged_in", code)
		}
		_, errFail := outcome.Unpack(res)
		detail := launchtest.ReadFailure(errFail)
		if detail.Channel != "native:agy" || detail.ChannelReason != "not_logged_in" || len(detail.Alternatives) == 0 {
			t.Fatalf("channel-only refusal detail = %+v", detail)
		}
		for _, alt := range detail.Alternatives {
			if alt.Channel == "native:agy" {
				t.Fatalf("alternatives must not name the dead channel: %+v", detail.Alternatives)
			}
		}
	})

	t.Run("non-pinned default on dead auth channel switches to a healthy same-machine pair", func(t *testing.T) {
		modelDefaults := domaintest.Ok(t, launch.NewDefaultsLayerBuilder().
			WithExecution(
				opt.Some(mustRuntime(t, "agy")),
				opt.Some(deadAgy),
				opt.None[launch.ModelQuery](),
				opt.None[launch.Effort](),
			).Build())
		facts := factsWithDefaults(t, launch.CapabilityWorkspace(), launch.PromptReadonlyDenied(),
			emptyDefaults, modelDefaults, nil, deadAgy)
		draft := domaintest.Ok(t, launch.NewLaunchDraftBuilder().
			WithPlacement(launch.NewPlacementMachine(mustMachine(t, "alpha"))).
			Build())

		resolved := domaintest.Ok(t, launch.Resolve(draft, facts))
		got := launchtest.ReadResolved(resolved)
		if got.Machine != "alpha" {
			t.Fatalf("fallback left the target machine: %+v", got)
		}
		if got.Channel == "native:agy" {
			t.Fatalf("implicit fallback must leave the not-logged-in channel: %+v", got)
		}
	})

	t.Run("catalog projection omits the dead auth channel but keeps healthy pairs", func(t *testing.T) {
		facts := factsWithDefaults(t, launch.CapabilityWorkspace(), launch.PromptReadonlyDenied(),
			emptyDefaults, emptyDefaults, nil, deadAgy)
		catalog := launchtest.ReadCatalog(launch.ProjectCatalog(facts, opt.Some(mustMachine(t, "alpha"))))
		if len(catalog) != 1 || catalog[0].Machine != "alpha" {
			t.Fatalf("catalog shape = %+v, want one alpha machine", catalog)
		}
		var channels []string
		hasAgyGateway := false
		for _, rt := range catalog[0].Runtimes {
			for _, ch := range rt.Channels {
				channels = append(channels, rt.Runtime+"/"+ch.Channel)
				if rt.Runtime == "agy" && ch.Channel == "gw-alpha" {
					hasAgyGateway = true
				}
			}
		}
		for _, name := range channels {
			if strings.HasSuffix(name, "/native:agy") {
				t.Fatalf("the dead auth channel must be projected out of the catalog: %v", channels)
			}
		}
		if !hasAgyGateway {
			t.Fatalf("the healthy agy+gw-alpha pair must stay catalogued: %v", channels)
		}
	})
}

func TestResolvePresetUnhealthyNeverEscapesPreset(t *testing.T) {
	emptyDefaults := domaintest.Ok(t, launch.NewDefaultsLayerBuilder().Build())
	unhealthyClaudeGW := []launch.UnhealthyPair{
		domaintest.Ok(t, launch.NewUnhealthyPair(opt.Some(mustRuntime(t, "claude")), mustChannel(t, "gw-alpha"))),
	}

	buildFactsWithPresets := func(t *testing.T, unhealthy []launch.UnhealthyPair, presets []launch.PresetDecl) launch.LaunchFacts {
		t.Helper()
		pAnthropic := mustProtocol(t, "anthropic_messages")
		pOpenAI := mustProtocol(t, "openai_responses")
		pGemini := mustProtocol(t, "gemini_native")
		efforts3 := []launch.Effort{launch.EffortLow(), launch.EffortMedium(), launch.EffortHigh()}

		rtClaude := domaintest.Ok(t, launch.NewRuntimeDeclBuilder(mustRuntime(t, "claude")).
			WithProtocols(launch.NewProtocolList([]launch.Protocol{pAnthropic}), launch.ManagedYes()).
			WithEfforts(launch.EffortWireCLIFlag(), launch.NewEffortList(efforts3)).
			WithCapabilities(launch.NewModelFamilyList([]launch.ModelFamily{launch.ModelFamilyClaude()}), launch.FastSpeedSupported(), launch.ReadonlyEnforced()).Build())
		rtCodex := domaintest.Ok(t, launch.NewRuntimeDeclBuilder(mustRuntime(t, "codex")).
			WithProtocols(launch.NewProtocolList([]launch.Protocol{pOpenAI}), launch.ManagedYes()).
			WithEfforts(launch.EffortWireCLIFlag(), launch.NewEffortList(efforts3)).
			WithCapabilities(launch.NewModelFamilyList([]launch.ModelFamily{launch.ModelFamilyGPT()}), launch.FastSpeedUltrafast(), launch.ReadonlyEnforced()).Build())
		rtAgy := domaintest.Ok(t, launch.NewRuntimeDeclBuilder(mustRuntime(t, "agy")).
			WithProtocols(launch.NewProtocolList([]launch.Protocol{pGemini}), launch.ManagedYes()).
			WithEfforts(launch.EffortWireACPConfig(), launch.NewEffortList(efforts3)).
			WithCapabilities(launch.NewModelFamilyList([]launch.ModelFamily{launch.ModelFamilyGemini()}), launch.FastSpeedUnsupported(), launch.ReadonlyPromptOnly()).Build())

		chGateway := domaintest.Ok(t, launch.NewChannelDeclBuilder(mustChannel(t, "gw-alpha"), launch.ChannelKindManaged(), launch.ModelPolicyFixed()).
			WithDisplayName(mustLabel(t, "Gateway Alpha")).
			WithEndpoints(launch.NewProtocolList([]launch.Protocol{pAnthropic, pOpenAI})).
			WithOffers(launch.NewModelOfferList([]launch.ModelOffer{
				mustOffer(t, "claude-opus-5-5", efforts3, launch.ModelDefaultYes()),
				mustOffer(t, "gpt-6.2-sol", efforts3, launch.ModelDefaultNo()),
			}), opt.Some(mustModelID(t, "claude-opus-5-5")), opt.Some(launch.EffortMedium())).Build())
		chNativeCodex := domaintest.Ok(t, launch.NewChannelDeclBuilder(mustChannel(t, "native:codex"), launch.ChannelKindNative(), launch.ModelPolicyFixed()).
			WithRuntime(mustRuntime(t, "codex")).
			WithOffers(launch.NewModelOfferList([]launch.ModelOffer{
				mustOffer(t, "gpt-6.2-sol", efforts3, launch.ModelDefaultYes()),
			}), opt.Some(mustModelID(t, "gpt-6.2-sol")), opt.Some(launch.EffortHigh())).Build())
		chNativeAgy := domaintest.Ok(t, launch.NewChannelDeclBuilder(mustChannel(t, "native:agy"), launch.ChannelKindNative(), launch.ModelPolicyFixed()).
			WithRuntime(mustRuntime(t, "agy")).
			WithOffers(launch.NewModelOfferList([]launch.ModelOffer{
				mustOffer(t, "gemini-4-neon", efforts3, launch.ModelDefaultYes()),
			}), opt.Some(mustModelID(t, "gemini-4-neon")), opt.None[launch.Effort]()).Build())

		strictAlias := domaintest.Ok(t, launch.NewLauncherBinding(
			domaintest.Ok(t, launch.ParseLauncherAlias("strict-claude")),
			mustRuntime(t, "claude"),
			mustChannel(t, "gw-alpha"),
			opt.None[launch.ModelQuery](),
		))
		mb := launch.NewMachineFactBuilder(mustMachine(t, "alpha"), launch.MachineStatusOnline(), launch.ReadinessKnown()).
			WithDisplayName(mustLabel(t, "Machine Alpha")).
			WithInventory(
				launch.NewRuntimeNameList([]launch.RuntimeName{mustRuntime(t, "claude"), mustRuntime(t, "codex"), mustRuntime(t, "agy")}),
				launch.NewChannelNameList([]launch.ChannelName{mustChannel(t, "gw-alpha"), mustChannel(t, "native:codex"), mustChannel(t, "native:agy")}),
				launch.NewChannelNameList(nil),
			)
		if len(unhealthy) > 0 {
			mb = mb.WithUnhealthyPairs(launch.NewUnhealthyPairList(unhealthy))
		}
		caller := domaintest.Ok(t, launch.NewCallerAuthority(launch.CapabilityFull(), opt.None[agentref.Ref](), launch.OutboundAllowed(), launch.PromptReadonlyDenied()))
		return domaintest.Ok(t, launch.NewLaunchFactsBuilder().
			WithDeclarations(
				launch.NewRuntimeDeclList([]launch.RuntimeDecl{rtClaude, rtCodex, rtAgy}),
				launch.NewChannelDeclList([]launch.ChannelDecl{chGateway, chNativeCodex, chNativeAgy}),
				launch.NewLauncherBindingList([]launch.LauncherBinding{strictAlias}),
			).
			WithMachines(launch.NewMachineFactList([]launch.MachineFact{domaintest.Ok(t, mb.Build())})).
			WithPresets(launch.NewPresetDeclList(presets)).
			WithDefaults(emptyDefaults, emptyDefaults).
			WithCaller(caller).
			Build())
	}

	t.Run("unhealthy preset pair stays pinned without switching outside preset", func(t *testing.T) {
		preset := domaintest.Ok(t, launch.NewPresetDeclBuilder(domaintest.Ok(t, launch.ParsePresetName("strict-review"))).
			WithLauncher(domaintest.Ok(t, launch.ParseLauncherAlias("strict-claude"))).
			WithExecution(opt.None[launch.RuntimeName](), opt.None[launch.ChannelName](), opt.Some(mustQuery(t, "claude-opus-5-5")), opt.Some(launch.EffortHigh())).
			WithOptions(opt.None[launch.Speed](), opt.Some(launch.CapabilityReadonly()), opt.None[launch.Host](), opt.None[launch.LabelText]()).
			Build())
		facts := buildFactsWithPresets(t, unhealthyClaudeGW, []launch.PresetDecl{preset})
		draft := domaintest.Ok(t, launch.NewLaunchDraftBuilder().
			WithPlacement(launch.NewPlacementMachine(mustMachine(t, "alpha"))).
			WithPreset(domaintest.Ok(t, launch.ParsePresetName("strict-review"))).
			Build())

		if code := domaintest.Fails(t, launch.Resolve(draft, facts)); code != "refused launch.channel.unhealthy" {
			t.Fatalf("unexpected refusal %q", code)
		}
	})

	t.Run("preset pinning only unhealthy channel fails closed instead of switching channels", func(t *testing.T) {
		wholeGW := []launch.UnhealthyPair{
			domaintest.Ok(t, launch.NewUnhealthyPair(opt.None[launch.RuntimeName](), mustChannel(t, "gw-alpha"))),
		}
		preset := domaintest.Ok(t, launch.NewPresetDeclBuilder(domaintest.Ok(t, launch.ParsePresetName("gw-only"))).
			WithExecution(opt.None[launch.RuntimeName](), opt.Some(mustChannel(t, "gw-alpha")), opt.None[launch.ModelQuery](), opt.None[launch.Effort]()).
			Build())
		facts := buildFactsWithPresets(t, wholeGW, []launch.PresetDecl{preset})
		draft := domaintest.Ok(t, launch.NewLaunchDraftBuilder().
			WithPlacement(launch.NewPlacementMachine(mustMachine(t, "alpha"))).
			WithPreset(domaintest.Ok(t, launch.ParsePresetName("gw-only"))).
			Build())

		if code := domaintest.Fails(t, launch.Resolve(draft, facts)); !strings.HasPrefix(code, "refused launch.channel.") {
			t.Fatalf("unhealthy channel-only preset = %q, want refused launch.channel.*", code)
		}
	})

	t.Run("preset with readonly-unsupported runtime fails closed instead of switching runtimes", func(t *testing.T) {
		preset := domaintest.Ok(t, launch.NewPresetDeclBuilder(domaintest.Ok(t, launch.ParsePresetName("agy-only"))).
			WithExecution(opt.Some(mustRuntime(t, "agy")), opt.Some(mustChannel(t, "native:agy")), opt.None[launch.ModelQuery](), opt.None[launch.Effort]()).
			Build())
		facts := buildFactsWithPresets(t, nil, []launch.PresetDecl{preset})
		draft := domaintest.Ok(t, launch.NewLaunchDraftBuilder().
			WithPlacement(launch.NewPlacementMachine(mustMachine(t, "alpha"))).
			WithPreset(domaintest.Ok(t, launch.ParsePresetName("agy-only"))).
			WithCapability(launch.NewCapabilityDraft(opt.Some(launch.CapabilityReadonly()), opt.None[launch.Outbound](), opt.None[launch.Capability]())).
			Build())

		if code := domaintest.Fails(t, launch.Resolve(draft, facts)); code != "refused launch.runtime.readonly_unsupported" {
			t.Fatalf("readonly-unsupported preset = %q, want refused launch.runtime.readonly_unsupported", code)
		}
	})
}

func TestResolveUltrafastSpeedAndHostParsing(t *testing.T) {
	emptyDefaults := domaintest.Ok(t, launch.NewDefaultsLayerBuilder().Build())
	facts := factsWithDefaults(t, launch.CapabilityWorkspace(), launch.PromptReadonlyDenied(), emptyDefaults, emptyDefaults, nil)

	// Host variants parse cleanly.
	for _, raw := range []string{"herdr", "herdr-core", "orca", "tern", "rex", "paseo", "cindy", "t3code", "engine", "companion", "agy"} {
		_ = domaintest.Ok(t, launch.ParseHost(raw))
	}

	// Claude supports fast but NOT ultrafast -> explicit ultrafast must fail.
	execBad := domaintest.Ok(t, launch.NewExecutionDraftBuilder().
		WithRuntime(mustRuntime(t, "claude")).
		WithChannel(mustChannel(t, "gw-alpha")).
		WithSpeed(launch.SpeedUltrafast()).
		Build())
	draftBad := domaintest.Ok(t, launch.NewLaunchDraftBuilder().
		WithPlacement(launch.NewPlacementMachine(mustMachine(t, "alpha"))).
		WithExecution(execBad).
		Build())
	if code := domaintest.Fails(t, launch.Resolve(draftBad, facts)); code != "refused launch.speed.unsupported" {
		t.Fatalf("claude ultrafast = %q, want refused launch.speed.unsupported", code)
	}
}

func factsWithDefaults(
	t *testing.T,
	callerCeiling launch.Capability,
	promptRO launch.PromptReadonly,
	spaceDefaults launch.DefaultsLayer,
	modelDefaults launch.DefaultsLayer,
	alphaUnhealthy []launch.UnhealthyPair,
	alphaNotLoggedIn ...launch.ChannelName,
) launch.LaunchFacts {
	t.Helper()
	pAnthropic := mustProtocol(t, "anthropic_messages")
	pOpenAI := mustProtocol(t, "openai_responses")
	pGemini := mustProtocol(t, "gemini_native")

	rtClaude := domaintest.Ok(t, launch.NewRuntimeDeclBuilder(mustRuntime(t, "claude")).
		WithProtocols(launch.NewProtocolList([]launch.Protocol{pAnthropic}), launch.ManagedYes()).
		WithEfforts(launch.EffortWireCLIFlag(), launch.NewEffortList([]launch.Effort{
			launch.EffortLow(), launch.EffortMedium(), launch.EffortHigh(), launch.EffortMax(),
		})).
		WithCapabilities(
			launch.NewModelFamilyList([]launch.ModelFamily{launch.ModelFamilyClaude()}),
			launch.FastSpeedSupported(),
			launch.ReadonlyEnforced(),
		).Build())

	rtCodex := domaintest.Ok(t, launch.NewRuntimeDeclBuilder(mustRuntime(t, "codex")).
		WithProtocols(launch.NewProtocolList([]launch.Protocol{pOpenAI}), launch.ManagedYes()).
		WithEfforts(launch.EffortWireCLIFlag(), launch.NewEffortList([]launch.Effort{
			launch.EffortLow(), launch.EffortMedium(), launch.EffortHigh(), launch.EffortXHigh(),
		})).
		WithCapabilities(
			launch.NewModelFamilyList([]launch.ModelFamily{launch.ModelFamilyGPT()}),
			launch.FastSpeedUltrafast(),
			launch.ReadonlyEnforced(),
		).Build())

	rtAgy := domaintest.Ok(t, launch.NewRuntimeDeclBuilder(mustRuntime(t, "agy")).
		WithProtocols(launch.NewProtocolList([]launch.Protocol{pGemini}), launch.ManagedYes()).
		WithEfforts(launch.EffortWireACPConfig(), launch.NewEffortList([]launch.Effort{
			launch.EffortLow(), launch.EffortMedium(), launch.EffortHigh(),
		})).
		WithCapabilities(
			launch.NewModelFamilyList([]launch.ModelFamily{launch.ModelFamilyGemini()}),
			launch.FastSpeedUnsupported(),
			launch.ReadonlyPromptOnly(),
		).Build())

	efforts3 := []launch.Effort{launch.EffortLow(), launch.EffortMedium(), launch.EffortHigh()}

	chGateway := domaintest.Ok(t, launch.NewChannelDeclBuilder(
		mustChannel(t, "gw-alpha"),
		launch.ChannelKindManaged(),
		launch.ModelPolicyFixed(),
	).
		WithDisplayName(mustLabel(t, "Gateway Alpha")).
		WithEndpoints(launch.NewProtocolList([]launch.Protocol{pAnthropic, pOpenAI, pGemini})).
		WithOffers(launch.NewModelOfferList([]launch.ModelOffer{
			mustOffer(t, "claude-opus-5-5", efforts3, launch.ModelDefaultYes()),
			mustOffer(t, "gpt-6.2-sol", efforts3, launch.ModelDefaultNo()),
			domaintest.Ok(t, launch.NewModelOfferBuilder(mustModelID(t, "gemini-4-neon")).
				WithEfforts(launch.NewEffortList(efforts3), opt.Some(launch.EffortHigh())).
				WithWire(launch.EdgeTierBridgedStable(), opt.None[launch.ModelID](), launch.EffortWireModelSuffix()).
				WithFlags(launch.ModelDefaultNo(), launch.ModelRecommendedYes()).Build()),
		}), opt.Some(mustModelID(t, "claude-opus-5-5")), opt.Some(launch.EffortMedium())).Build())

	chNativeCodex := domaintest.Ok(t, launch.NewChannelDeclBuilder(
		mustChannel(t, "native:codex"),
		launch.ChannelKindNative(),
		launch.ModelPolicyFixed(),
	).
		WithRuntime(mustRuntime(t, "codex")).
		WithOffers(launch.NewModelOfferList([]launch.ModelOffer{
			mustOffer(t, "gpt-6.2-sol", efforts3, launch.ModelDefaultYes()),
		}), opt.Some(mustModelID(t, "gpt-6.2-sol")), opt.Some(launch.EffortHigh())).Build())

	chNativeAgy := domaintest.Ok(t, launch.NewChannelDeclBuilder(
		mustChannel(t, "native:agy"),
		launch.ChannelKindNative(),
		launch.ModelPolicyFixed(),
	).
		WithRuntime(mustRuntime(t, "agy")).
		WithOffers(launch.NewModelOfferList([]launch.ModelOffer{
			mustOffer(t, "gemini-4-neon", efforts3, launch.ModelDefaultYes()),
		}), opt.Some(mustModelID(t, "gemini-4-neon")), opt.None[launch.Effort]()).Build())

	mb := launch.NewMachineFactBuilder(
		mustMachine(t, "alpha"),
		launch.MachineStatusOnline(),
		launch.ReadinessKnown(),
	).
		WithDisplayName(mustLabel(t, "Machine Alpha")).
		WithInventory(
			launch.NewRuntimeNameList([]launch.RuntimeName{
				mustRuntime(t, "claude"), mustRuntime(t, "codex"), mustRuntime(t, "agy"),
			}),
			launch.NewChannelNameList([]launch.ChannelName{
				mustChannel(t, "gw-alpha"), mustChannel(t, "native:codex"), mustChannel(t, "native:agy"),
			}),
			// Authentication-failure shape: a start-auth failure is projected as channelNotLoggedIn while the channel stays in the
			// machine's listed channels, exactly as ExecDecl.factsSnapshot emits it.
			launch.NewChannelNameList(alphaNotLoggedIn),
		)
	if len(alphaUnhealthy) > 0 {
		mb = mb.WithUnhealthyPairs(launch.NewUnhealthyPairList(alphaUnhealthy))
	}
	mAlpha := domaintest.Ok(t, mb.Build())

	caller := domaintest.Ok(t, launch.NewCallerAuthority(
		callerCeiling,
		opt.None[agentref.Ref](),
		launch.OutboundAllowed(),
		promptRO,
	))
	return domaintest.Ok(t, launch.NewLaunchFactsBuilder().
		WithDeclarations(
			launch.NewRuntimeDeclList([]launch.RuntimeDecl{rtClaude, rtCodex, rtAgy}),
			launch.NewChannelDeclList([]launch.ChannelDecl{chGateway, chNativeCodex, chNativeAgy}),
			launch.NewLauncherBindingList(nil),
		).
		WithMachines(launch.NewMachineFactList([]launch.MachineFact{mAlpha})).
		WithPresets(launch.NewPresetDeclList(nil)).
		WithDefaults(spaceDefaults, modelDefaults).
		WithCaller(caller).
		Build())
}

// nativePairFacts is one computer with Claude Code and Codex signed in, both channels passing model IDs on, and Model
// Settings on the Claude Code pair. Claude Code's catalog lists two Opus models, and opus is its own alias with no
// model pinned; codexOffers is what Codex's catalog lists (none: nobody read it).
func nativePairFacts(t *testing.T, codexOffers ...launch.ModelOffer) launch.LaunchFacts {
	t.Helper()
	runtimeOf := func(name string, protocol string, family launch.ModelFamily) launch.RuntimeDecl {
		return domaintest.Ok(t, launch.NewRuntimeDeclBuilder(mustRuntime(t, name)).
			WithProtocols(launch.NewProtocolList([]launch.Protocol{mustProtocol(t, protocol)}), launch.ManagedYes()).
			WithEfforts(launch.EffortWireCLIFlag(), launch.NewEffortList([]launch.Effort{launch.EffortLow(), launch.EffortHigh()})).
			WithCapabilities(launch.NewModelFamilyList([]launch.ModelFamily{family}), launch.FastSpeedUnsupported(), launch.ReadonlyEnforced()).
			Build())
	}
	channelOf := func(name, runtime string) launch.ChannelDecl {
		return domaintest.Ok(t, launch.NewChannelDeclBuilder(mustChannel(t, name), launch.ChannelKindNative(), launch.ModelPolicyPassthrough()).
			WithRuntime(mustRuntime(t, runtime)).Build())
	}
	codexState := launch.CatalogStateUnknown()
	if len(codexOffers) > 0 {
		codexState = launch.CatalogStateKnown()
	}
	machine := domaintest.Ok(t, launch.NewMachineFactBuilder(mustMachine(t, "alpha"), launch.MachineStatusOnline(), launch.ReadinessKnown()).
		WithInventory(
			launch.NewRuntimeNameList([]launch.RuntimeName{mustRuntime(t, "claude"), mustRuntime(t, "codex")}),
			launch.NewChannelNameList([]launch.ChannelName{mustChannel(t, "native:claude"), mustChannel(t, "native:codex")}),
			launch.NewChannelNameList(nil),
		).
		WithPairOffers(launch.NewMachinePairOfferList([]launch.MachinePairOffer{
			domaintest.Ok(t, launch.NewMachinePairOffer(mustRuntime(t, "claude"), mustChannel(t, "native:claude"), launch.CatalogStateKnown(),
				launch.NewModelOfferList([]launch.ModelOffer{
					mustOffer(t, "claude-opus-5-5", nil, launch.ModelDefaultNo()),
					mustOffer(t, "claude-opus-4-8", nil, launch.ModelDefaultNo()),
				}))).WithRuntimeAliases(launch.NewModelQueryList([]launch.ModelQuery{mustQuery(t, "opus")})),
			domaintest.Ok(t, launch.NewMachinePairOffer(mustRuntime(t, "codex"), mustChannel(t, "native:codex"), codexState,
				launch.NewModelOfferList(codexOffers))),
		})).
		Build())
	modelDefaults := domaintest.Ok(t, launch.NewDefaultsLayerBuilder().
		WithExecution(opt.Some(mustRuntime(t, "claude")), opt.Some(mustChannel(t, "native:claude")), opt.None[launch.ModelQuery](), opt.Some(launch.EffortHigh())).
		Build())
	caller := domaintest.Ok(t, launch.NewCallerAuthority(launch.CapabilityFull(), opt.None[agentref.Ref](), launch.OutboundAllowed(), launch.PromptReadonlyDenied()))
	return domaintest.Ok(t, launch.NewLaunchFactsBuilder().
		WithDeclarations(
			launch.NewRuntimeDeclList([]launch.RuntimeDecl{
				runtimeOf("claude", "anthropic_messages", launch.ModelFamilyClaude()),
				runtimeOf("codex", "openai_responses", launch.ModelFamilyGPT()),
			}),
			launch.NewChannelDeclList([]launch.ChannelDecl{channelOf("native:claude", "claude"), channelOf("native:codex", "codex")}),
			launch.NewLauncherBindingList(nil),
		).
		WithMachines(launch.NewMachineFactList([]launch.MachineFact{machine})).
		WithDefaults(domaintest.Ok(t, launch.NewDefaultsLayerBuilder().Build()), modelDefaults).
		WithCaller(caller).
		Build())
}

// An explicit model the default pair cannot place moves the start only to a pair whose catalog lists it. A pair that
// would merely pass the name on (a passthrough channel, a catalog nobody read) is no evidence that it serves the
// model, and does not take it: the default pair answers, with its match or its refusal (#26169).
func TestResolveExplicitModelLeavesTheDefaultPairOnlyForAPairThatListsIt(t *testing.T) {
	gpt := mustOffer(t, "gpt-6.2-sol", nil, launch.ModelDefaultYes())
	resolve := func(model string, codexOffers ...launch.ModelOffer) outcome.Of[launch.ResolvedLaunch, launch.Fail] {
		exec := domaintest.Ok(t, launch.NewExecutionDraftBuilder().WithModel(mustQuery(t, model)).Build())
		draft := domaintest.Ok(t, launch.NewLaunchDraftBuilder().
			WithPlacement(launch.NewPlacementMachine(mustMachine(t, "alpha"))).WithExecution(exec).Build())
		return launch.Resolve(draft, nativePairFacts(t, codexOffers...))
	}

	// Codex lists the model: the start goes there, with nothing of the default pair's effort.
	got := launchtest.ReadResolved(domaintest.Ok(t, resolve("gpt-6.2-sol", gpt)))
	if got.Runtime != "codex" || got.Channel != "native:codex" || got.Model != "gpt-6.2-sol" || got.Effort != "" {
		t.Fatalf("a model Codex lists resolved as %+v, want codex on native:codex", got)
	}
	// Claude Code's own alias stays on Claude Code and goes as it is, whether Codex's catalog was read or not.
	for _, codexOffers := range [][]launch.ModelOffer{{gpt}, nil} {
		got := launchtest.ReadResolved(domaintest.Ok(t, resolve("opus", codexOffers...)))
		if got.Runtime != "claude" || got.Channel != "native:claude" || got.Model != "opus" || got.WireModel != "opus" || got.Effort != "high" {
			t.Fatalf("Claude Code's alias with Codex offering %d resolved as %+v, want claude on native:claude with opus at high", len(codexOffers), got)
		}
	}
	// A name that fits several of Claude Code's models and that Codex does not list is refused on Claude Code.
	for _, codexOffers := range [][]launch.ModelOffer{{gpt}, nil} {
		if code := domaintest.Fails(t, resolve("claude-opus", codexOffers...)); code != "conflict launch.model.ambiguous" {
			t.Fatalf("an ambiguous name with Codex offering %d = %q, want conflict launch.model.ambiguous", len(codexOffers), code)
		}
	}
}

// When only runtime is explicit (e.g. runtime="agy") and the default channel is incompatible (e.g. native:codex),
// a readonly request for a prompt-only runtime with PromptReadonlyDenied must surface readonly_unsupported rather
// than the stale default channel's channel_unavailable (incompatible) error.
func TestResolveExplicitNonReadonlyRuntimeWithDefaultChannelReturnsReadonlyUnsupported(t *testing.T) {
	empty := domaintest.Ok(t, launch.NewDefaultsLayerBuilder().Build())
	modelDef := domaintest.Ok(t, launch.NewDefaultsLayerBuilder().
		WithExecution(opt.Some(mustRuntime(t, "codex")), opt.Some(mustChannel(t, "native:codex")), opt.None[launch.ModelQuery](), opt.None[launch.Effort]()).
		Build())
	facts := factsWithDefaults(t, launch.CapabilityFull(), launch.PromptReadonlyDenied(), empty, modelDef, nil)
	exec := domaintest.Ok(t, launch.NewExecutionDraftBuilder().
		WithRuntime(mustRuntime(t, "agy")).
		Build())
	draft := domaintest.Ok(t, launch.NewLaunchDraftBuilder().
		WithPlacement(launch.NewPlacementMachine(mustMachine(t, "alpha"))).
		WithExecution(exec).
		WithCapability(launch.NewCapabilityDraft(opt.Some(launch.CapabilityReadonly()), opt.None[launch.Outbound](), opt.None[launch.Capability]())).
		Build())
	got := launch.Resolve(draft, facts)
	code := domaintest.Fails(t, got)
	if code != "refused launch.runtime.readonly_unsupported" {
		t.Fatalf("explicit non-readonly runtime with default codex channel = %q, want refused launch.runtime.readonly_unsupported", code)
	}
}

func TestExplicitUnhealthyChannelFailsClosedWithAlternatives(t *testing.T) {
	empty := domaintest.Ok(t, launch.NewDefaultsLayerBuilder().Build())
	rt, ch := mustRuntime(t, "agy"), mustChannel(t, "native:agy")
	bad := domaintest.Ok(t, launch.NewUnhealthyPair(opt.Some(rt), ch))
	facts := factsWithDefaults(t, launch.CapabilityWorkspace(), launch.PromptReadonlyDenied(), empty, empty, []launch.UnhealthyPair{bad})
	for _, explicit := range []bool{false, true} {
		b := launch.NewExecutionDraftBuilder().WithChannel(ch)
		if explicit {
			b = b.WithRuntime(rt)
		}
		draft := domaintest.Ok(t, launch.NewLaunchDraftBuilder().WithPlacement(launch.NewPlacementMachine(mustMachine(t, "alpha"))).WithExecution(domaintest.Ok(t, b.Build())).Build())
		res := launch.Resolve(draft, facts)
		if code := domaintest.Fails(t, res); code != "refused launch.channel.unhealthy" {
			t.Fatalf("explicit runtime %v: %q", explicit, code)
		}
		_, failure := outcome.Unpack(res)
		d := launchtest.ReadFailure(failure)
		if d.ChannelReason != "unhealthy" || len(d.Alternatives) == 0 {
			t.Fatalf("missing alternatives: %+v", d)
		}
		for _, alt := range d.Alternatives {
			if alt.Channel == "native:agy" {
				t.Fatalf("unhealthy alternative %+v", alt)
			}
		}
		for _, lang := range []string{"en", "zh-Hans", "ja"} {
			msg := launchadapt.FormatFailure(failure, lang).Error()
			if !strings.Contains(msg, "native:agy") || !strings.Contains(msg, "alpha") || !strings.Contains(msg, d.Alternatives[0].Channel) {
				t.Fatalf("%s: %q", lang, msg)
			}
		}
	}
}

func TestOmittedChannelSkipsUnhealthyDefaultWithNotice(t *testing.T) {
	empty := domaintest.Ok(t, launch.NewDefaultsLayerBuilder().Build())
	rt, ch := mustRuntime(t, "agy"), mustChannel(t, "native:agy")
	defaults := domaintest.Ok(t, launch.NewDefaultsLayerBuilder().WithExecution(opt.Some(rt), opt.Some(ch), opt.None[launch.ModelQuery](), opt.None[launch.Effort]()).Build())
	bad := domaintest.Ok(t, launch.NewUnhealthyPair(opt.Some(rt), ch))
	for i, facts := range []launch.LaunchFacts{
		factsWithDefaults(t, launch.CapabilityWorkspace(), launch.PromptReadonlyDenied(), empty, defaults, []launch.UnhealthyPair{bad}),
		factsWithDefaults(t, launch.CapabilityWorkspace(), launch.PromptReadonlyDenied(), empty, defaults, nil, ch),
	} {
		for _, explicit := range []bool{false, true} {
			b := launch.NewLaunchDraftBuilder().WithPlacement(launch.NewPlacementMachine(mustMachine(t, "alpha")))
			if explicit {
				b = b.WithExecution(domaintest.Ok(t, launch.NewExecutionDraftBuilder().WithRuntime(rt).Build()))
			}
			resolved := domaintest.Ok(t, launch.Resolve(domaintest.Ok(t, b.Build()), facts))
			got := launchtest.ReadResolved(resolved)
			if got.Channel != "gw-alpha" || got.Runtime != "agy" || len(got.Notices) == 0 || got.Notices[0].SkippedChannel != "native:agy" {
				t.Fatalf("silent or invalid switch: %+v", got)
			}
			if got.Notices[0].Kind != []string{"pair_switched_unhealthy", "pair_switched_signed_out"}[i] {
				t.Fatalf("reason %+v", got.Notices)
			}
			for _, lang := range []string{"en", "zh-Hans", "ja"} {
				if note := launchadapt.FormatNoticesForReceipt(launchadapt.WireResolved(resolved), lang).Text; !strings.Contains(note, "native:agy") || i == 1 && !strings.Contains(note, map[string]string{"en": "not signed in", "zh-Hans": "未登录", "ja": "サインインしていない"}[lang]) { // i18n-ignore: localized receipt assertions
					t.Fatalf("%s launch note: %q", lang, note)
				}
			}
		}
	}
}

func TestPinnedDimensionIgnoresConflictingDefault(t *testing.T) {
	empty := domaintest.Ok(t, launch.NewDefaultsLayerBuilder().Build())
	claude, agy := mustRuntime(t, "claude"), mustRuntime(t, "agy")
	def, dead := mustChannel(t, "native:claude"), mustChannel(t, "native:agy")
	defaults := domaintest.Ok(t, launch.NewDefaultsLayerBuilder().WithExecution(opt.Some(claude), opt.Some(def), opt.None[launch.ModelQuery](), opt.None[launch.Effort]()).Build())
	var runtimes []launch.RuntimeDecl
	var channels []launch.ChannelDecl
	for _, r := range []struct {
		name     launch.RuntimeName
		channel  launch.ChannelName
		family   launch.ModelFamily
		protocol string
	}{{claude, def, launch.ModelFamilyClaude(), "anthropic_messages"}, {agy, dead, launch.ModelFamilyGemini(), "gemini_native"}} {
		runtimes = append(runtimes, domaintest.Ok(t, launch.NewRuntimeDeclBuilder(r.name).WithEfforts(launch.EffortWireCLIFlag(), launch.NewEffortList([]launch.Effort{launch.EffortHigh()})).WithProtocols(launch.NewProtocolList([]launch.Protocol{mustProtocol(t, r.protocol)}), launch.ManagedYes()).WithCapabilities(launch.NewModelFamilyList([]launch.ModelFamily{r.family}), launch.FastSpeedUnsupported(), launch.ReadonlyEnforced()).Build()))
		channels = append(channels, domaintest.Ok(t, launch.NewChannelDeclBuilder(r.channel, launch.ChannelKindNative(), launch.ModelPolicyPassthrough()).WithRuntime(r.name).Build()))
	}
	caller := domaintest.Ok(t, launch.NewCallerAuthority(launch.CapabilityWorkspace(), opt.None[agentref.Ref](), launch.OutboundAllowed(), launch.PromptReadonlyDenied()))
	for _, reason := range []string{"unhealthy", "not_logged_in"} {
		var signedOut []launch.ChannelName
		builder := launch.NewMachineFactBuilder(mustMachine(t, "alpha"), launch.MachineStatusOnline(), launch.ReadinessKnown())
		if reason == "not_logged_in" {
			signedOut = []launch.ChannelName{dead}
		} else {
			builder = builder.WithUnhealthyPairs(launch.NewUnhealthyPairList([]launch.UnhealthyPair{domaintest.Ok(t, launch.NewUnhealthyPair(opt.Some(agy), dead))}))
		}
		machine := domaintest.Ok(t, builder.WithInventory(launch.NewRuntimeNameList([]launch.RuntimeName{claude, agy}), launch.NewChannelNameList([]launch.ChannelName{def, dead}), launch.NewChannelNameList(signedOut)).Build())
		facts := domaintest.Ok(t, launch.NewLaunchFactsBuilder().WithDeclarations(launch.NewRuntimeDeclList(runtimes), launch.NewChannelDeclList(channels), launch.NewLauncherBindingList(nil)).WithMachines(launch.NewMachineFactList([]launch.MachineFact{machine})).WithDefaults(empty, defaults).WithCaller(caller).Build())
		for _, b := range []launch.ExecutionDraftBuilder{launch.NewExecutionDraftBuilder().WithChannel(dead), launch.NewExecutionDraftBuilder().WithRuntime(agy)} {
			draft := domaintest.Ok(t, launch.NewLaunchDraftBuilder().WithPlacement(launch.NewPlacementMachine(mustMachine(t, "alpha"))).WithExecution(domaintest.Ok(t, b.Build())).Build())
			res := launch.Resolve(draft, facts)
			if code := domaintest.Fails(t, res); code != "refused launch.channel."+reason {
				t.Fatalf("wrong diagnosis %s, expected %s", code, reason)
			}
			_, failure := outcome.Unpack(res)
			got := launchtest.ReadFailure(failure)
			if got.Channel != "native:agy" || got.ChannelReason != reason || len(got.Alternatives) != 1 || got.Alternatives[0].Channel != "native:claude" {
				t.Fatalf("wrong alternatives %+v", got)
			}
		}
	}
}

func TestExplicitWorkspaceLauncherMode(t *testing.T) {
	facts := syntheticFacts(t, launch.CapabilityWorkspace(), launch.PromptReadonlyDenied())
	for alias, want := range map[string]string{"gw-claude": "acceptEdits", "gw-codex": "default"} {
		exec := domaintest.Ok(t, launch.NewExecutionDraftBuilder().WithLauncher(mustAlias(t, alias)).Build())
		draft := domaintest.Ok(t, launch.NewLaunchDraftBuilder().WithPlacement(launch.NewPlacementMachine(mustMachine(t, "alpha"))).WithExecution(exec).WithCapability(launch.NewCapabilityDraft(opt.Some(launch.CapabilityWorkspace()), opt.None[launch.Outbound](), opt.None[launch.Capability]())).Build())
		got := launchtest.ReadResolved(domaintest.Ok(t, launch.Resolve(draft, facts)))
		if got.LegacyMode != want {
			t.Errorf("%s received %q, want %q", alias, got.LegacyMode, want)
		}
	}
}

func TestUnhealthyPolicyPreferSwapsUnpinnedAndAllowsPinnedOrSolePair(t *testing.T) {
	empty := domaintest.Ok(t, launch.NewDefaultsLayerBuilder().Build())
	rtAgy, chNative, chGW := mustRuntime(t, "agy"), mustChannel(t, "native:agy"), mustChannel(t, "gw-alpha")
	defaults := domaintest.Ok(t, launch.NewDefaultsLayerBuilder().WithExecution(opt.Some(rtAgy), opt.Some(chNative), opt.None[launch.ModelQuery](), opt.None[launch.Effort]()).Build())
	badNative := domaintest.Ok(t, launch.NewUnhealthyPair(opt.Some(rtAgy), chNative))
	badGW := domaintest.Ok(t, launch.NewUnhealthyPair(opt.Some(rtAgy), chGW))

	buildPrefer := func(unhealthy []launch.UnhealthyPair, notLoggedIn ...launch.ChannelName) launch.LaunchFacts {
		pGemini := mustProtocol(t, "gemini_native")
		rt := domaintest.Ok(t, launch.NewRuntimeDeclBuilder(rtAgy).
			WithProtocols(launch.NewProtocolList([]launch.Protocol{pGemini}), launch.ManagedYes()).
			WithEfforts(launch.EffortWireCLIFlag(), launch.NewEffortList([]launch.Effort{launch.EffortHigh()})).
			WithCapabilities(launch.NewModelFamilyList([]launch.ModelFamily{launch.ModelFamilyGemini()}), launch.FastSpeedUnsupported(), launch.ReadonlyEnforced()).Build())
		ch1 := domaintest.Ok(t, launch.NewChannelDeclBuilder(chNative, launch.ChannelKindNative(), launch.ModelPolicyFixed()).WithRuntime(rtAgy).WithEndpoints(launch.NewProtocolList([]launch.Protocol{pGemini})).Build())
		ch2 := domaintest.Ok(t, launch.NewChannelDeclBuilder(chGW, launch.ChannelKindManaged(), launch.ModelPolicyFixed()).WithRuntime(rtAgy).WithEndpoints(launch.NewProtocolList([]launch.Protocol{pGemini})).Build())
		mb := launch.NewMachineFactBuilder(mustMachine(t, "alpha"), launch.MachineStatusOnline(), launch.ReadinessKnown()).
			WithInventory(launch.NewRuntimeNameList([]launch.RuntimeName{rtAgy}), launch.NewChannelNameList([]launch.ChannelName{chNative, chGW}), launch.NewChannelNameList(notLoggedIn))
		if len(unhealthy) > 0 {
			mb = mb.WithUnhealthyPairs(launch.NewUnhealthyPairList(unhealthy))
		}
		caller := domaintest.Ok(t, launch.NewCallerAuthority(launch.CapabilityWorkspace(), opt.None[agentref.Ref](), launch.OutboundAllowed(), launch.PromptReadonlyDenied()))
		return domaintest.Ok(t, launch.NewLaunchFactsBuilder().
			WithDeclarations(launch.NewRuntimeDeclList([]launch.RuntimeDecl{rt}), launch.NewChannelDeclList([]launch.ChannelDecl{ch1, ch2}), launch.NewLauncherBindingList(nil)).
			WithMachines(launch.NewMachineFactList([]launch.MachineFact{domaintest.Ok(t, mb.Build())})).
			WithDefaults(empty, defaults).
			WithCaller(caller).
			WithUnhealthyPolicy(launch.UnhealthyPolicyPrefer()).
			Build())
	}

	t.Run("unpinned default swaps to healthy pair with notice", func(t *testing.T) {
		facts := buildPrefer([]launch.UnhealthyPair{badNative})
		draft := domaintest.Ok(t, launch.NewLaunchDraftBuilder().WithPlacement(launch.NewPlacementMachine(mustMachine(t, "alpha"))).Build())
		got := launchtest.ReadResolved(domaintest.Ok(t, launch.Resolve(draft, facts)))
		if got.Runtime != "agy" || got.Channel != "gw-alpha" || len(got.Notices) == 0 || got.Notices[0].Kind != "pair_switched_unhealthy" || got.Notices[0].SkippedChannel != "native:agy" {
			t.Fatalf("expected healthy swap with pair_switched_unhealthy, got %+v", got)
		}
	})

	t.Run("unpinned default falls back when no healthy pair exists", func(t *testing.T) {
		facts := buildPrefer([]launch.UnhealthyPair{badNative.Deferrable(), badGW.Deferrable()})
		draft := domaintest.Ok(t, launch.NewLaunchDraftBuilder().WithPlacement(launch.NewPlacementMachine(mustMachine(t, "alpha"))).Build())
		got := launchtest.ReadResolved(domaintest.Ok(t, launch.Resolve(draft, facts)))
		if got.Runtime != "agy" || got.Channel != "native:agy" || len(got.Notices) == 0 || got.Notices[0].Kind != "pair_used_unhealthy" {
			t.Fatalf("expected sole/default deferrable unhealthy fallback with pair_used_unhealthy notice, got %+v", got)
		}
	})

	t.Run("pinned deferrable unhealthy pair is allowed through with notice", func(t *testing.T) {
		facts := buildPrefer([]launch.UnhealthyPair{badNative.Deferrable()})
		exec := domaintest.Ok(t, launch.NewExecutionDraftBuilder().WithRuntime(rtAgy).WithChannel(chNative).Build())
		draft := domaintest.Ok(t, launch.NewLaunchDraftBuilder().WithPlacement(launch.NewPlacementMachine(mustMachine(t, "alpha"))).WithExecution(exec).Build())
		got := launchtest.ReadResolved(domaintest.Ok(t, launch.Resolve(draft, facts)))
		if got.Runtime != "agy" || got.Channel != "native:agy" || len(got.Notices) == 0 || got.Notices[0].Kind != "pair_used_unhealthy" {
			t.Fatalf("expected pinned deferrable unhealthy pair allowed with pair_used_unhealthy notice, got %+v", got)
		}
	})

	t.Run("non-deferrable unhealthy pair still refuses under UnhealthyPolicyPrefer", func(t *testing.T) {
		facts := buildPrefer([]launch.UnhealthyPair{badNative, badGW})
		unpinned := domaintest.Ok(t, launch.NewLaunchDraftBuilder().WithPlacement(launch.NewPlacementMachine(mustMachine(t, "alpha"))).Build())
		if code := domaintest.Fails(t, launch.Resolve(unpinned, facts)); code != "refused launch.channel.unhealthy" {
			t.Fatalf("unpinned non-deferrable unhealthy pair = %q, want refused launch.channel.unhealthy", code)
		}
		exec := domaintest.Ok(t, launch.NewExecutionDraftBuilder().WithRuntime(rtAgy).WithChannel(chNative).Build())
		pinned := domaintest.Ok(t, launch.NewLaunchDraftBuilder().WithPlacement(launch.NewPlacementMachine(mustMachine(t, "alpha"))).WithExecution(exec).Build())
		if code := domaintest.Fails(t, launch.Resolve(pinned, facts)); code != "refused launch.channel.unhealthy" {
			t.Fatalf("pinned non-deferrable unhealthy pair = %q, want refused launch.channel.unhealthy", code)
		}
	})

	t.Run("native sign-out still refuses even under UnhealthyPolicyPrefer", func(t *testing.T) {
		facts := buildPrefer(nil, chNative)
		exec := domaintest.Ok(t, launch.NewExecutionDraftBuilder().WithRuntime(rtAgy).WithChannel(chNative).Build())
		draft := domaintest.Ok(t, launch.NewLaunchDraftBuilder().WithPlacement(launch.NewPlacementMachine(mustMachine(t, "alpha"))).WithExecution(exec).Build())
		if code := domaintest.Fails(t, launch.Resolve(draft, facts)); code != "refused launch.channel.not_logged_in" {
			t.Fatalf("expected not_logged_in refusal, got %q", code)
		}
	})
}
