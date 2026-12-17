package placement

import (
	"context"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/wireids"
)

func dispatchSnapshot(id string, hub bool, state, osName, arch string) ResourceSnapshot {
	facts := NewMachineFacts(id, id, UnknownFact("not_applicable"))
	facts.SetState(state, UnknownFact("test"))
	kind := "remote"
	if hub {
		kind = "local"
	}
	device := assistantwire.Device{ID: id, Name: id, Kind: kind, Home: "/tmp/home", Online: state == "online", Reachable: state == "online", ScratchWorkspace: true}
	summary := assistantwire.MachineResourceSummary{ID: wireids.MachineID(id), Name: id, State: assistantwire.MachineResourceState(state), Online: state == "online", IsHub: hub}
	machine := &proto.Machine{ID: id, Name: id, Kind: kind, OS: osName, Arch: arch, System: &proto.System{OS: osName, Arch: arch, Cores: 8}}
	return NewResourceSnapshot(facts, summary, device, machine)
}

func dispatchReview(machineID string, _ *int, _ bool) ResourceReview {
	memory := int64(16 * giB)
	if machineID == "worker-a" {
		memory = 32 * giB
	}
	headroom, score := BuildHeadroomAndScore(machineID, memory, 64*giB, i64(200*giB), i64(500*giB), "/", intPtr(0), 0, 8, f64(0.5))
	return NewResourceReview(headroom, score, nil)
}

func dispatchHooks() DispatchHooks {
	return NewDispatchHooks(
		func(id string) string { return id },
		func(context.Context, string) (string, error) { return "fast", nil },
		func(context.Context, string, string) bool { return true },
		func(context.Context, string, string) (string, bool) { return "", false },
		func(assistantwire.Device, string) bool { return false },
		func(context.Context, string, string) string { return "" },
	)
}

func dispatchRec(t *testing.T, response assistantwire.PlacementRecommendResponse, id string) assistantwire.MachinePlacementRecommendation {
	t.Helper()
	for _, rec := range response.Recommendations {
		if string(rec.MachineID) == id {
			return rec
		}
	}
	t.Fatalf("machine %q missing from %+v", id, response.Recommendations)
	return assistantwire.MachinePlacementRecommendation{}
}

func dispatchExclusion(t *testing.T, rec assistantwire.MachinePlacementRecommendation, key string) assistantwire.MachinePlacementExclusion {
	t.Helper()
	for _, exclusion := range rec.Exclusions {
		if exclusion.Key == key {
			return exclusion
		}
	}
	t.Fatalf("exclusion %q missing from %+v", key, rec)
	return assistantwire.MachinePlacementExclusion{}
}

func TestBuildDispatchRecommendationsExcludesHubAndRanksWorkers(t *testing.T) {
	snaps := []ResourceSnapshot{
		dispatchSnapshot("worker-b", false, "online", "linux", "amd64"),
		dispatchSnapshot("hub", true, "online", "linux", "amd64"),
		dispatchSnapshot("worker-a", false, "online", "linux", "amd64"),
	}
	response := BuildDispatchRecommendations(context.Background(), snaps, assistantwire.PlacementRecommendRequest{}, i18n.En, false, dispatchReview, dispatchHooks())
	if response.AutoMachineID != "worker-a" || response.AutoMachineName != "worker-a" || response.HubFallback || response.PinnedLocal || response.AutoReason == "" {
		t.Fatalf("automatic choice = %+v", response)
	}
	if rec := response.Recommendations[0]; rec.MachineID != "worker-a" || rec.Rank != 1 {
		t.Fatalf("rank 1 = %+v", rec)
	}
	dispatchExclusion(t, dispatchRec(t, response, "hub"), "hub_excluded")
}

func TestBuildDispatchRecommendationsRequiresHubWithoutMarkingFallback(t *testing.T) {
	snaps := []ResourceSnapshot{dispatchSnapshot("worker", false, "online", "linux", "amd64"), dispatchSnapshot("hub", true, "online", "linux", "amd64")}
	response := BuildDispatchRecommendations(context.Background(), snaps, assistantwire.PlacementRecommendRequest{RequireHub: true}, i18n.En, false, dispatchReview, dispatchHooks())
	if response.AutoMachineID != "hub" || response.HubFallback || !response.PinnedLocal || response.PinnedReason != "require_hub" {
		t.Fatalf("required hub response = %+v", response)
	}
	dispatchExclusion(t, dispatchRec(t, response, "worker"), "hub_required")
}

func TestBuildDispatchRecommendationsFallsBackOnlyWithoutStructuralNonHub(t *testing.T) {
	t.Run("offline worker permits fallback", func(t *testing.T) {
		snaps := []ResourceSnapshot{dispatchSnapshot("worker", false, "offline", "linux", "amd64"), dispatchSnapshot("hub", true, "online", "linux", "amd64")}
		response := BuildDispatchRecommendations(context.Background(), snaps, assistantwire.PlacementRecommendRequest{}, i18n.En, false, dispatchReview, dispatchHooks())
		if response.AutoMachineID != "hub" || !response.HubFallback || response.PinnedLocal || response.AutoReason == "" {
			t.Fatalf("fallback response = %+v", response)
		}
	})

	t.Run("hard OS mismatch permits fallback only to a matching hub", func(t *testing.T) {
		snaps := []ResourceSnapshot{dispatchSnapshot("worker", false, "online", "darwin", "arm64"), dispatchSnapshot("hub", true, "online", "linux", "amd64")}
		response := BuildDispatchRecommendations(context.Background(), snaps, assistantwire.PlacementRecommendRequest{OS: "linux"}, i18n.En, false, dispatchReview, dispatchHooks())
		if response.AutoMachineID != "hub" || !response.HubFallback {
			t.Fatalf("OS fallback response = %+v", response)
		}
		dispatchExclusion(t, dispatchRec(t, response, "worker"), "os_mismatch")
	})

	t.Run("unhealthy worker keeps hub protected", func(t *testing.T) {
		hooks := dispatchHooks()
		hooks.launcherUnusable = func(_ context.Context, machine, _ string) (string, bool) { return "quota", machine == "worker" }
		snaps := []ResourceSnapshot{dispatchSnapshot("worker", false, "online", "linux", "amd64"), dispatchSnapshot("hub", true, "online", "linux", "amd64")}
		response := BuildDispatchRecommendations(context.Background(), snaps, assistantwire.PlacementRecommendRequest{}, i18n.En, false, dispatchReview, hooks)
		if response.AutoMachineID != "" || response.HubFallback {
			t.Fatalf("unhealthy worker must not cause fallback: %+v", response)
		}
		dispatchExclusion(t, dispatchRec(t, response, "worker"), "launcher_unhealthy")
		dispatchExclusion(t, dispatchRec(t, response, "hub"), "hub_excluded")
	})

	t.Run("capacity-only refusal keeps hub protected", func(t *testing.T) {
		review := func(id string, working *int, exclude bool) ResourceReview {
			result := dispatchReview(id, working, exclude)
			if id == "worker" {
				result.score = nil
				result.exclusions = []Hit{NewHit("assistant-tasks.admission_memory", nil)}
			}
			return result
		}
		snaps := []ResourceSnapshot{dispatchSnapshot("worker", false, "online", "linux", "amd64"), dispatchSnapshot("hub", true, "online", "linux", "amd64")}
		response := BuildDispatchRecommendations(context.Background(), snaps, assistantwire.PlacementRecommendRequest{}, i18n.En, false, review, dispatchHooks())
		if response.AutoMachineID != "" || response.HubFallback {
			t.Fatalf("capacity refusal must not cause fallback: %+v", response)
		}
		optedIn := BuildDispatchRecommendations(context.Background(), snaps, assistantwire.PlacementRecommendRequest{}, i18n.En, false, review, dispatchHooks().WithHubAsWorker(true))
		if optedIn.AutoMachineID != "hub" || optedIn.HubFallback {
			t.Fatalf("expected an ordinary hub selection with the switch on: %+v", optedIn)
		}
		dispatchExclusion(t, dispatchRec(t, optedIn, "worker"), "assistant-tasks.admission_memory")
	})
}

// hub_as_worker ranks the hub with the workers: it wins when it ranks best, as an ordinary choice rather than a hub
// fallback, and its own exclusions and the task's hard constraints still apply.
func TestBuildDispatchRecommendationsHubAsWorker(t *testing.T) {
	hubBest := func(id string, working *int, exclude bool) ResourceReview {
		if id != "hub" {
			return dispatchReview(id, working, exclude)
		}
		headroom, score := BuildHeadroomAndScore(id, 48*giB, 64*giB, i64(400*giB), i64(500*giB), "/", intPtr(0), 0, 16, f64(0.2))
		return NewResourceReview(headroom, score, nil)
	}
	snaps := func() []ResourceSnapshot {
		return []ResourceSnapshot{
			dispatchSnapshot("worker-a", false, "online", "linux", "amd64"),
			dispatchSnapshot("hub", true, "online", "linux", "amd64"),
		}
	}

	t.Run("off keeps the idle hub excluded", func(t *testing.T) {
		response := BuildDispatchRecommendations(context.Background(), snaps(), assistantwire.PlacementRecommendRequest{}, i18n.En, false, hubBest, dispatchHooks().WithHubAsWorker(false))
		if response.AutoMachineID != "worker-a" || response.HubFallback {
			t.Fatalf("switch off = %+v", response)
		}
		dispatchExclusion(t, dispatchRec(t, response, "hub"), "hub_excluded")
	})

	t.Run("on picks the best-ranked hub without marking a fallback", func(t *testing.T) {
		response := BuildDispatchRecommendations(context.Background(), snaps(), assistantwire.PlacementRecommendRequest{}, i18n.En, false, hubBest, dispatchHooks().WithHubAsWorker(true))
		if response.AutoMachineID != "hub" || response.HubFallback || response.PinnedLocal {
			t.Fatalf("switch on = %+v", response)
		}
		if rec := dispatchRec(t, response, "hub"); !rec.Eligible || len(rec.Exclusions) != 0 {
			t.Fatalf("hub recommendation = %+v", rec)
		}
		if worker := dispatchRec(t, response, "worker-a"); !worker.Eligible {
			t.Fatalf("worker must stay eligible: %+v", worker)
		}
	})

	t.Run("on still ranks a better worker first", func(t *testing.T) {
		response := BuildDispatchRecommendations(context.Background(), snaps(), assistantwire.PlacementRecommendRequest{}, i18n.En, false, dispatchReview, dispatchHooks().WithHubAsWorker(true))
		if response.AutoMachineID != "worker-a" || !dispatchRec(t, response, "hub").Eligible {
			t.Fatalf("switch on with a better worker = %+v", response)
		}
	})

	t.Run("on skips a hub over its own lines", func(t *testing.T) {
		review := func(id string, working *int, exclude bool) ResourceReview {
			result := hubBest(id, working, exclude)
			if id == "hub" {
				result.score = nil
				result.exclusions = []Hit{NewHit("assistant-tasks.admission_procs", nil)}
			}
			return result
		}
		response := BuildDispatchRecommendations(context.Background(), snaps(), assistantwire.PlacementRecommendRequest{}, i18n.En, false, review, dispatchHooks().WithHubAsWorker(true))
		if response.AutoMachineID != "worker-a" || response.HubFallback {
			t.Fatalf("hub over its lines = %+v", response)
		}
		dispatchExclusion(t, dispatchRec(t, response, "hub"), "assistant-tasks.admission_procs")
	})

	t.Run("on keeps the task's hard constraints", func(t *testing.T) {
		req := assistantwire.PlacementRecommendRequest{CandidateMachines: []string{"worker-a"}}
		response := BuildDispatchRecommendations(context.Background(), snaps(), req, i18n.En, false, hubBest, dispatchHooks().WithHubAsWorker(true))
		if response.AutoMachineID != "worker-a" {
			t.Fatalf("candidate_machines response = %+v", response)
		}
		dispatchExclusion(t, dispatchRec(t, response, "hub"), "not_candidate")

		darwin := BuildDispatchRecommendations(context.Background(), snaps(), assistantwire.PlacementRecommendRequest{OS: "darwin"}, i18n.En, false, hubBest, dispatchHooks().WithHubAsWorker(true))
		if darwin.AutoMachineID != "" {
			t.Fatalf("os constraint response = %+v", darwin)
		}
		dispatchExclusion(t, dispatchRec(t, darwin, "hub"), "os_mismatch")
	})
}

func TestBuildDispatchRecommendationsFiltersTaskConstraints(t *testing.T) {
	snaps := []ResourceSnapshot{
		dispatchSnapshot("wrong-os", false, "online", "darwin", "arm64"),
		dispatchSnapshot("wrong-arch", false, "online", "linux", "arm64"),
		dispatchSnapshot("not-candidate", false, "online", "linux", "amd64"),
		dispatchSnapshot("chosen", false, "online", "linux", "amd64"),
		dispatchSnapshot("hub", true, "online", "darwin", "arm64"),
	}
	req := assistantwire.PlacementRecommendRequest{OS: "linux", Capabilities: []string{"amd64"}, CandidateMachines: []string{"chosen", "wrong-os", "wrong-arch", "hub"}}
	response := BuildDispatchRecommendations(context.Background(), snaps, req, i18n.En, false, dispatchReview, dispatchHooks())
	if response.AutoMachineID != "chosen" || response.HubFallback {
		t.Fatalf("constraint response = %+v", response)
	}
	dispatchExclusion(t, dispatchRec(t, response, "wrong-os"), "os_mismatch")
	dispatchExclusion(t, dispatchRec(t, response, "wrong-arch"), "capability_mismatch")
	dispatchExclusion(t, dispatchRec(t, response, "not-candidate"), "not_candidate")
	dispatchExclusion(t, dispatchRec(t, response, "hub"), "hub_excluded")
}

func TestBuildDispatchRecommendationsLauncherPresenceMatchesFallbackPasses(t *testing.T) {
	snaps := []ResourceSnapshot{dispatchSnapshot("worker", false, "online", "linux", "amd64"), dispatchSnapshot("hub", true, "online", "linux", "amd64")}
	hooks := dispatchHooks()
	hooks.launcherOn = func(context.Context, string, string) bool { return false }

	explicit := BuildDispatchRecommendations(context.Background(), snaps, assistantwire.PlacementRecommendRequest{Launcher: "fast"}, i18n.En, false, dispatchReview, hooks)
	if explicit.AutoMachineID != "" {
		t.Fatalf("explicit missing launcher selected %+v", explicit)
	}
	dispatchExclusion(t, dispatchRec(t, explicit, "worker"), "launcher_missing")

	relaxed := BuildDispatchRecommendations(context.Background(), snaps, assistantwire.PlacementRecommendRequest{}, i18n.En, false, dispatchReview, hooks)
	if relaxed.AutoMachineID != "worker" || relaxed.HubFallback {
		t.Fatalf("default launcher swap response = %+v", relaxed)
	}
}

func TestBuildDispatchRecommendationsCwdProbeIsOptIn(t *testing.T) {
	snaps := []ResourceSnapshot{dispatchSnapshot("missing", false, "online", "linux", "amd64"), dispatchSnapshot("chosen", false, "online", "linux", "amd64")}
	hooks := dispatchHooks()
	hooks.directoryStatus = func(_ context.Context, machine, _ string) string {
		if machine == "missing" {
			return "directory_missing"
		}
		return ""
	}
	unchecked := BuildDispatchRecommendations(context.Background(), snaps, assistantwire.PlacementRecommendRequest{Cwd: "/tmp/repo"}, i18n.En, false, dispatchReview, hooks)
	if unchecked.AutoMachineID == "" {
		t.Fatalf("check_cwd=false must not probe: %+v", unchecked)
	}

	hooks.assistantWorkspace = func(d assistantwire.Device, _ string) bool { return d.ID == "assistant" }
	checked := BuildDispatchRecommendations(context.Background(), snaps, assistantwire.PlacementRecommendRequest{Cwd: "/tmp/repo", CheckCwd: true}, i18n.En, false, dispatchReview, hooks)
	if checked.AutoMachineID != "chosen" {
		t.Fatalf("checked cwd response = %+v", checked)
	}
	dispatchExclusion(t, dispatchRec(t, checked, "missing"), "directory_missing")
}

func TestBuildDispatchRecommendationsRetainsScopedProcessRedaction(t *testing.T) {
	review := func(id string, working *int, exclude bool) ResourceReview {
		result := dispatchReview(id, working, exclude)
		result.score = nil
		result.exclusions = []Hit{NewHit(admissionProcsKey, i18n.Args{"count": 7, "limit": 4})}
		return result
	}
	snaps := []ResourceSnapshot{dispatchSnapshot("worker", false, "online", "linux", "amd64")}
	response := BuildDispatchRecommendations(context.Background(), snaps, assistantwire.PlacementRecommendRequest{RequireHub: true}, i18n.En, true, review, dispatchHooks())
	rec := dispatchRec(t, response, "worker")
	exclusion := dispatchExclusion(t, rec, admissionProcsKey)
	if exclusion.Args == nil || exclusion.Args.Count != nil || exclusion.Args.Limit != "4" || strings.Contains(exclusion.Reason, "7") || strings.Contains(rec.Summary, "7") {
		t.Fatalf("scoped exclusion leaked count: %+v summary %q", exclusion, rec.Summary)
	}
}

func TestBuildDispatchRecommendationsDedicatedMachineIsolation(t *testing.T) {
	snaps := []ResourceSnapshot{
		dispatchSnapshot("gpu-box", false, "online", "linux", "amd64").WithDedicatedCapabilities([]string{"GPU", "release-signing"}),
		dispatchSnapshot("shared", false, "online", "linux", "amd64"),
		dispatchSnapshot("hub", true, "online", "linux", "amd64"),
	}

	// 1. General dispatch skips dedicated computer and selects shared.
	general := BuildDispatchRecommendations(context.Background(), snaps, assistantwire.PlacementRecommendRequest{}, i18n.En, false, dispatchReview, dispatchHooks())
	if general.AutoMachineID != "shared" {
		t.Fatalf("general auto = %q, want shared (%+v)", general.AutoMachineID, general)
	}
	gpuRec := dispatchRec(t, general, "gpu-box")
	if gpuRec.Eligible {
		t.Fatalf("gpu-box must be ineligible for general task: %+v", gpuRec)
	}
	ex := dispatchExclusion(t, gpuRec, "dedicated_machine")
	if ex.Args == nil || ex.Args.Capabilities != "gpu, release-signing" || !strings.Contains(ex.Reason, "gpu, release-signing") {
		t.Fatalf("unexpected dedicated exclusion: %+v", ex)
	}

	// 2. Requesting any matching capability (case-insensitive) alongside built-in tags unlocks gpu-box.
	matched := BuildDispatchRecommendations(context.Background(), snaps, assistantwire.PlacementRecommendRequest{Capabilities: []string{"linux", "GPU"}}, i18n.En, false, dispatchReview, dispatchHooks())
	if !dispatchRec(t, matched, "gpu-box").Eligible {
		t.Fatalf("gpu-box must be eligible when matching capability requested: %+v", matched)
	}

	// 3. Explicit candidate_machines unlocks gpu-box without capability tags.
	explicit := BuildDispatchRecommendations(context.Background(), snaps, assistantwire.PlacementRecommendRequest{CandidateMachines: []string{"gpu-box"}}, i18n.En, false, dispatchReview, dispatchHooks())
	if explicit.AutoMachineID != "gpu-box" || !dispatchRec(t, explicit, "gpu-box").Eligible {
		t.Fatalf("explicit candidate_machines must unlock gpu-box: %+v", explicit)
	}

	// 4. General unconstrained recommendations (ApplyGeneralDedicatedIsolation) also exclude online dedicated hosts.
	baseInputs := BuildRecommendationInputs(snaps, false, dispatchReview)
	generalRecs := BuildScopedRecommendations(ApplyGeneralDedicatedIsolation(snaps, baseInputs), i18n.En, false)
	for _, rec := range generalRecs {
		if rec.MachineID == "gpu-box" {
			if rec.Eligible {
				t.Fatalf("ApplyGeneralDedicatedIsolation left gpu-box eligible: %+v", rec)
			}
			dispatchExclusion(t, rec, "dedicated_machine")
		}
	}
}
