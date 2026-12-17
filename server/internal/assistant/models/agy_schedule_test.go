package models

import (
	"context"
	"encoding/json"
	"slices"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestAgyProfileHealthDetourStaysOnSelectedMachine(t *testing.T) {
	component, host := launcherHealthHub(t)
	ctx := t.Context()
	host.launcherList = []proto.Launcher{{Name: "agy@work", Agent: "agy", ProfileID: "work", Source: proto.AgyProfileSource, QuotaScope: "agy-profile:work"}}
	component.RecordHealth(ctx, "l4", "agy@work", HealthResult{Agent: "agy", Err: "unavailable", Source: HealthSourceCheck})
	component.RecordHealth(ctx, "server", "agy@work", HealthResult{Agent: "agy", Ok: true, Source: HealthSourceCheck})
	if alt, _, moved := component.HealthDetour(ctx, assistantwire.Device{ID: "l4"}, "agy@work"); moved || alt.ID != "l4" {
		t.Fatalf("moved to %s", alt.ID)
	}
	if _, moved := component.HealthyMachine(ctx, "agy@work", "l4"); moved {
		t.Fatal("task quota detour changed account")
	}
	choice := assistantwire.ResolvedLaunchWire{Machine: "l4", Runtime: "agy", LegacyLauncher: "agy@work", Channel: proto.ShellChannel("agy@work")}
	other := choice
	other.Machine = "server"
	if choice.SameExplicitChoices(other) || !choice.SameExplicitChoices(choice) {
		t.Fatal("launch comparison lost machine-local account identity")
	}
}

func TestAgyProfileFallbackOrderAndRevalidation(t *testing.T) {
	component, host := launcherHealthHub(t)
	devices := newFleetDevsT5()
	node := devices.add("l4", "l4")
	host.setDevsT5(devices)
	profiles := assistantwire.AgyProfiles{}
	for _, id := range []proto.AgyProfileID{"work", "home", "spare"} {
		profiles.Profiles = append(profiles.Profiles, assistantwire.AgyProfileView{
			ID: id, Launcher: "agy@" + string(id), Enabled: proto.BoolTrue, SignedIn: proto.BoolTrue,
		})
	}
	node.call = func(method string, _ json.RawMessage) (any, error) {
		if method != assistantwire.AgyProfilesListRPC || profiles.PoolMode == "" {
			return nil, context.DeadlineExceeded
		}
		return profiles, nil
	}
	current := ConversationExecution{Machine: "l4", Launcher: "agy@work"}
	configured := []string{"claude", "agy@spare", "codex", "agy@home"}
	allowedNow := func(name string, row proto.Session) (bool, bool) {
		return component.LimitFallbackStillAllowed(t.Context(), current, ConversationExecution{Machine: current.Machine, Launcher: name}, row)
	}
	for _, test := range []struct {
		mode     assistantwire.AgyPoolMode
		kind     string
		expected []string
		allowed  bool
	}{
		{assistantwire.AgyPoolExplicit, proto.TurnErrorUsageLimit, configured, false},
		{assistantwire.AgyPoolAutoFallback, proto.TurnErrorUsageLimit, []string{"agy@spare", "agy@home", "claude", "codex"}, true},
		{assistantwire.AgyPoolPooled, proto.TurnErrorUsageLimit, []string{"agy@spare", "agy@home", "claude", "codex"}, true},
		{"", proto.TurnErrorUsageLimit, []string{"claude", "codex"}, false},
	} {
		profiles.PoolMode = test.mode
		row := proto.Session{Launcher: current.Launcher, TurnError: "failed", TurnErrorKind: test.kind}
		got := component.LimitFallbackOrder(t.Context(), current, configured, test.kind == proto.TurnErrorUsageLimit, false, 8, nil)
		if !slices.Equal(got, test.expected) {
			t.Errorf("%s %s: order %v, want %v", test.mode, test.kind, got, test.expected)
		}
		allowed, known := allowedNow("agy@home", row)
		if allowed != test.allowed || known != (test.mode != "") {
			t.Errorf("%s %s: allowed %t, known %t", test.mode, test.kind, allowed, known)
		}
	}
	profiles.PoolMode = assistantwire.AgyPoolAutoFallback
	profiles.Profiles[1].SignedIn = proto.BoolFalse
	if allowed, known := allowedNow("agy@home", proto.Session{Launcher: current.Launcher, TurnError: "failed", TurnErrorKind: proto.TurnErrorUsageLimit}); !known || allowed {
		t.Fatal("a signed-out account remained eligible")
	}
	profiles.Profiles[1].SignedIn = proto.BoolTrue
	for _, mode := range []assistantwire.AgyPoolMode{assistantwire.AgyPoolAutoFallback, assistantwire.AgyPoolPooled} {
		profiles.PoolMode = mode
		for _, kind := range []string{proto.TurnErrorModelRoute, proto.TurnErrorTransient} {
			row := proto.Session{Launcher: current.Launcher, TurnError: "failed", TurnErrorKind: kind}
			for _, saved := range [][]string{{"claude"}, {"claude", "agy@home"}} {
				setSettings(t, component, func(settings *rootSettings) { settings.LimitFallbacks = saved })
				got := component.LimitFallbackOrder(t.Context(), current, saved, false, false, 8, nil)
				if !slices.Equal(got, saved) {
					t.Errorf("%s %s: order %v, want %v", mode, kind, got, saved)
				}
				for _, target := range []string{"agy@home", "agy@spare"} {
					allowed, known := allowedNow(target, row)
					if !known || allowed != slices.Contains(saved, target) {
						t.Errorf("%s %s: %s allowed=%t known=%t with %v", mode, kind, target, allowed, known, saved)
					}
				}
			}
		}
	}
}

func TestAgyProfileTimeoutDoesNotEnableAutonomousFallback(t *testing.T) {
	component, host := launcherHealthHub(t)
	devices := newFleetDevsT5()
	node := devices.add("l4", "l4")
	host.setDevsT5(devices)
	node.call = func(string, json.RawMessage) (any, error) { return nil, context.DeadlineExceeded }
	current := ConversationExecution{Machine: "l4", Launcher: "agy"}
	available := func(context.Context) ([]proto.Launcher, error) {
		t.Fatal("profile timeout triggered autonomous launcher discovery")
		return nil, nil
	}
	if got := component.LimitFallbackOrder(t.Context(), current, nil, true, true, 8, available); len(got) != 0 {
		t.Fatalf("unexpected fallback on timeout: %v", got)
	}
}

func TestLimitFallbackAutonomousNativeAgy(t *testing.T) {
	component, host := launcherHealthHub(t)
	devices := newFleetDevsT5()
	node := devices.add("l4", "l4")
	host.setDevsT5(devices)
	available := func(context.Context) ([]proto.Launcher, error) {
		return []proto.Launcher{{Name: "agy"}, {Name: "agy@work"}, {Name: "claude"}}, nil
	}
	for _, profiles := range [][]assistantwire.AgyProfileView{nil, {{Launcher: "agy"}}} {
		node.call = func(string, json.RawMessage) (any, error) {
			return assistantwire.AgyProfiles{PoolMode: assistantwire.AgyPoolExplicit, Profiles: profiles}, nil
		}
		current := ConversationExecution{Machine: "l4", Launcher: "agy"}
		if got := component.LimitFallbackOrder(t.Context(), current, nil, true, true, 8, available); !slices.Equal(got, []string{"claude"}) {
			t.Fatalf("native AGY lost autonomous fallback: %v", got)
		}
	}
}

func TestAgyProfileQuotaSource(t *testing.T) {
	for _, row := range []struct {
		name, scope, want string
	}{
		{"agy", "", "runtime:agy"},
		{"agy@work", "agy-profile:work", "agy-profile:work"},
		{"agy@home", "agy-profile:home", "agy-profile:home"},
		{"agy@work", "agy-profile:home", ""},
		{"agy@work", "", ""},
		{"agy", "agy-profile:work", ""},
		{"agy-wrapper", "", proto.AgyLauncherUsageSource("agy-wrapper")},
	} {
		if got := localQuotaSource("antigravity", proto.Launcher{Name: row.name, QuotaScope: row.scope}); got != row.want {
			t.Errorf("%s %s got %q, want %q", row.name, row.scope, got, row.want)
		}
	}
}

func TestAgyProfileShownWithoutExternalLauncherOptIn(t *testing.T) {
	profile := proto.Launcher{Name: "agy@work", Agent: "agy", Source: proto.AgyProfileSource,
		ProfileID: "work", QuotaScope: proto.AgyProfileUsageSource("work")}
	if classifyDiscoveredEntry(profile) != entryClassCore || !StartableLauncher(profile) {
		t.Fatalf("registered native profile was treated as an external launcher")
	}
	profile.QuotaScope = proto.AgyProfileUsageSource("other")
	if classifyDiscoveredEntry(profile) == entryClassCore {
		t.Fatalf("inconsistent profile bypassed external opt-in")
	}
}

func TestAgyProfile429CoolsOnlyItsModel(t *testing.T) {
	session := proto.Session{Launcher: "agy@work", Model: "gemini-pro"}
	health := LauncherHealth{Launcher: session.Launcher, Kind: ErrKindUsageLimit, LimitModels: sessionLimitModels(session, "")}
	if !health.AgyQuota() {
		t.Fatal("profile quota classified as an account-wide limit")
	}
	if _, blocked := health.AgyModelQuota(session.Model); !blocked {
		t.Fatal("limited model is selectable")
	}
	if _, blocked := health.AgyModelQuota("gemini-flash"); blocked {
		t.Fatal("sibling model was blocked")
	}
}

func TestAgyScheduleUsesHeadroomThenConcurrencyThenPriority(t *testing.T) {
	full := candidateHeadroom{Known: true, H: 0.3}
	low := candidateHeadroom{Known: true, H: 0.1}
	accounts := []agyAccountRank{
		{launcher: "agy@unknown"},
		{launcher: "agy@busy", headroom: full, active: 3},
		{launcher: "agy@low", headroom: low},
		{launcher: "agy@later", headroom: full, active: 2, priority: 2},
		{launcher: "agy@first", headroom: full, active: 2, priority: 1},
	}
	slices.SortFunc(accounts, compareAgyAccounts)
	var names []string
	for _, account := range accounts {
		names = append(names, account.launcher)
	}
	if !slices.Equal(names, []string{"agy@first", "agy@later", "agy@busy", "agy@low", "agy@unknown"}) {
		t.Fatalf("dispatch order: %v", names)
	}
}
