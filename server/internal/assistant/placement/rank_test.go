package placement

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

func i64(v int64) *int64     { return &v }
func f64(v float64) *float64 { return &v }
func intPtr(v int) *int      { return &v }

func TestEffectiveDiskFree(t *testing.T) {
	free, total, mount := EffectiveDiskFree([]proto.DiskSpace{
		{Mount: "/", Free: 200 * giB, Total: 500 * giB},
		{Mount: "/workspace", Free: 12 * giB, Total: 250 * giB},
		{Mount: "/zero", Free: 0, Total: 0},
	}, 100*giB, 500*giB)
	if free == nil || total == nil || *free != 12*giB || *total != 250*giB || mount != "/workspace" {
		t.Fatalf("got (%v, %v, %q), want (12GiB, 250GiB, /workspace)", free, total, mount)
	}

	free, total, mount = EffectiveDiskFree(nil, 350*giB, 500*giB)
	if free == nil || total == nil || *free != 150*giB || *total != 500*giB || mount != "" {
		t.Fatalf("system fallback got (%v, %v, %q), want (150GiB, 500GiB, \"\")", free, total, mount)
	}

	for name, tc := range map[string]struct {
		used, total int64
	}{
		"unreported": {0, 0},
		"zero-used":  {0, 500 * giB},
		"over-total": {600 * giB, 500 * giB},
	} {
		free, total, mount = EffectiveDiskFree(nil, tc.used, tc.total)
		if free != nil || total != nil || mount != "" {
			t.Fatalf("%s: got (%v, %v, %q), want nil", name, free, total, mount)
		}
	}
}

func TestScoreCandidateAndCompareDiskAware(t *testing.T) {
	t.Run("healthy-disk-beats-ample-ram-low-disk", func(t *testing.T) {
		lowDisk, ok := ScoreCandidate("ram-rich-low-disk", 64*giB, i64(6*giB), 0, f64(0.1), 16)
		if !ok {
			t.Fatal("expected score for ram-rich-low-disk")
		}
		healthy, ok := ScoreCandidate("balanced-healthy", 16*giB, i64(200*giB), 1, f64(2.0), 8)
		if !ok {
			t.Fatal("expected score for balanced-healthy")
		}
		if CompareScores(healthy, lowDisk) >= 0 {
			t.Fatalf("healthy disk %+v should rank ahead of low disk %+v", healthy, lowDisk)
		}
	})

	t.Run("disk-constrained-effective-slots-raise-ratio", func(t *testing.T) {
		tight, _ := ScoreCandidate("tight-disk", 32*giB, i64(25*giB), 2, f64(0.5), 8)
		open, _ := ScoreCandidate("open-disk", 32*giB, i64(200*giB), 2, f64(2.0), 8)
		if CompareScores(open, tight) >= 0 {
			t.Fatalf("open-disk %+v should beat disk-constrained %+v", open, tight)
		}
	})

	t.Run("equal-memory-and-healthy-disk-prefers-more-disk", func(t *testing.T) {
		small, _ := ScoreCandidate("disk-50g", 16*giB, i64(50*giB), 0, f64(0.1), 8)
		large, _ := ScoreCandidate("disk-400g", 16*giB, i64(400*giB), 0, f64(2.0), 8)
		if CompareScores(large, small) >= 0 {
			t.Fatalf("400GiB disk %+v should beat 50GiB disk %+v on equal RAM/ratio", large, small)
		}
	})

	t.Run("unreported-disk-degrades-safely-and-preserves-transitivity", func(t *testing.T) {
		unreported, _ := ScoreCandidate("legacy-node", 16*giB, nil, 0, f64(0.2), 8)
		healthy, _ := ScoreCandidate("reported-healthy", 16*giB, i64(100*giB), 0, f64(0.5), 8)
		lowDisk, _ := ScoreCandidate("reported-low", 32*giB, i64(5*giB), 0, f64(0.1), 8)
		scores := []CandidateScore{lowDisk, unreported, healthy}
		slices.SortFunc(scores, CompareScores)
		got := []string{scores[0].MachineID(), scores[1].MachineID(), scores[2].MachineID()}
		want := []string{"reported-healthy", "legacy-node", "reported-low"}
		if !slices.Equal(got, want) {
			t.Fatalf("order = %v, want %v", got, want)
		}
		if !(CompareScores(scores[0], scores[1]) < 0 && CompareScores(scores[1], scores[2]) < 0 && CompareScores(scores[0], scores[2]) < 0) {
			t.Fatalf("strict weak ordering violated: %+v", scores)
		}
	})
}

func TestRecommendationOrderKeepsLegacyRatioInShadow(t *testing.T) {
	hIdle, sIdle := BuildHeadroomAndScore("idle", 15*giB, 32*giB, nil, nil, "/", intPtr(6), 0, 8, f64(0.5))
	hHeavy, sHeavy := BuildHeadroomAndScore("heavy", 20*giB, 32*giB, nil, nil, "/", intPtr(1), 0, 8, f64(6.0))
	recs := BuildRecommendations([]RecommendationInput{
		NewRecommendationInput("idle", "Idle", false, hIdle, sIdle, nil),
		NewRecommendationInput("heavy", "Heavy", false, hHeavy, sHeavy, nil),
	}, i18n.En)
	if len(recs) < 2 || recs[0].MachineID != "heavy" || recs[1].MachineID != "idle" {
		t.Fatalf("shadow recommendation order = [%s %s], want heavy then idle", recs[0].MachineID, recs[1].MachineID)
	}
}

func TestBuildRecommendationsAndAutoSelectionReason(t *testing.T) {
	hBest, sBest := BuildHeadroomAndScore("worker-a", 24*giB, 32*giB, i64(240*giB), i64(500*giB), "/", intPtr(1), 0, 8, f64(1.2))
	hLowDisk, sLowDisk := BuildHeadroomAndScore("worker-b", 48*giB, 64*giB, i64(6*giB), i64(100*giB), "/workspace", intPtr(0), 0, 16, f64(0.4))
	recs := BuildRecommendations([]RecommendationInput{
		NewRecommendationInput("offline-c", "Offline C", false, nil, nil, []Hit{NewHit("offline", nil)}),
		NewRecommendationInput("worker-b", "Worker B", false, hLowDisk, sLowDisk, nil),
		NewRecommendationInput("worker-a", "Worker A", false, hBest, sBest, nil),
	}, i18n.En)

	if len(recs) != 3 {
		t.Fatalf("len(recs) = %d, want 3", len(recs))
	}
	if recs[0].MachineID != "worker-a" || !recs[0].Eligible || recs[0].Rank != 1 {
		t.Fatalf("rank 1 = %+v, want eligible worker-a", recs[0])
	}
	for _, want := range []string{"24.0 GiB free RAM", "240.0 GiB free disk", "1 active", "load 1.2/8 cores"} {
		if !strings.Contains(recs[0].Summary, want) {
			t.Fatalf("rank 1 summary %q missing %q", recs[0].Summary, want)
		}
	}
	if recs[1].MachineID != "worker-b" || !recs[1].Eligible || recs[1].Rank != 2 {
		t.Fatalf("rank 2 = %+v, want eligible worker-b", recs[1])
	}
	if recs[2].MachineID != "offline-c" || recs[2].Eligible || recs[2].Rank != 0 || len(recs[2].Exclusions) != 1 || recs[2].Exclusions[0].Key != "offline" || recs[2].Exclusions[0].Args != nil {
		t.Fatalf("ineligible entry = %+v", recs[2])
	}

	typedRecs := BuildRecommendations([]RecommendationInput{
		NewRecommendationInput("busy-d", "Busy D", false, nil, nil, []Hit{
			NewHit("assistant-tasks.admission_disk", i18n.Args{"mount": "/workspace", "free": "6.0 GiB", "limit": "10.0 GiB"}),
			NewHit("assistant-tasks.admission_load", i18n.Args{"load": "9.2", "cores": 4, "multiplier": 2.0}),
			NewHit("launcher_unhealthy", i18n.Args{"launcher": "fast", "kind": "quota"}),
		}),
	}, i18n.En)
	if len(typedRecs) != 1 || len(typedRecs[0].Exclusions) != 3 {
		t.Fatalf("typed exclusions = %+v", typedRecs)
	}
	diskEx := typedRecs[0].Exclusions[0]
	if diskEx.Args == nil || diskEx.Args.Mount != "/workspace" || diskEx.Args.Free != "6.0 GiB" || diskEx.Args.Limit != "10.0 GiB" {
		t.Fatalf("disk exclusion args = %+v", diskEx.Args)
	}
	loadEx := typedRecs[0].Exclusions[1]
	if loadEx.Args == nil || loadEx.Args.Load != "9.2" || loadEx.Args.Cores == nil || *loadEx.Args.Cores != 4 || loadEx.Args.Multiplier == nil || *loadEx.Args.Multiplier != 2.0 {
		t.Fatalf("load exclusion args = %+v", loadEx.Args)
	}
	healthEx := typedRecs[0].Exclusions[2]
	if healthEx.Args == nil || healthEx.Args.Launcher != "fast" || healthEx.Args.HealthReason != "quota" {
		t.Fatalf("launcher_unhealthy args = %+v", healthEx.Args)
	}
	raw, err := json.Marshal(typedRecs[0].Exclusions)
	if err != nil {
		t.Fatalf("marshal exclusions: %v", err)
	}
	var decoded []assistantwire.MachinePlacementExclusion
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatalf("unmarshal exclusions: %v", err)
	}
	if len(decoded) != 3 || decoded[0].Args == nil || decoded[0].Args.Mount != "/workspace" || decoded[2].Args == nil || decoded[2].Args.HealthReason != "quota" {
		t.Fatalf("round-trip exclusions = %+v (json=%s)", decoded, string(raw))
	}

	for _, lang := range []i18n.Lang{i18n.En, i18n.ZhHans, i18n.Ja} {
		normal := FormatAutoSelectionReason(lang, false, hBest)
		hub := FormatAutoSelectionReason(lang, true, hBest)
		if !strings.Contains(normal, "24.0 GiB") || !strings.Contains(normal, "240.0 GiB") {
			t.Fatalf("lang=%s normal auto reason missing metrics: %q", lang, normal)
		}
		if !strings.Contains(hub, "24.0 GiB") || !strings.Contains(hub, "240.0 GiB") {
			t.Fatalf("lang=%s hub auto reason missing metrics: %q", lang, hub)
		}
	}

	// Without headroom figures the reason is the catalog's bare wording, in the reader's language.
	for _, lang := range []i18n.Lang{i18n.En, i18n.ZhHans, i18n.Ja} {
		for _, hubFallback := range []bool{false, true} {
			want := i18n.T(lang, "assistant-tasks.placement_auto_selected_bare")
			if hubFallback {
				want = i18n.T(lang, "assistant-tasks.placement_auto_selected_hub_bare")
			}
			if got := FormatAutoSelectionReason(lang, hubFallback, nil); got != want || strings.Contains(got, "hub") {
				t.Fatalf("lang=%s hubFallback=%v bare auto reason = %q, want %q", lang, hubFallback, got, want)
			}
		}
	}

	noDisk := &assistantwire.MachinePlacementHeadroom{
		MemoryAvailableBytes: i64(12 * giB),
		WorkingAgents:        intPtr(0),
	}
	got := FormatAutoSelectionReason(i18n.En, false, noDisk)
	if !strings.Contains(got, "12.0 GiB free RAM") || !strings.Contains(got, "0 active") || strings.Contains(got, "disk") {
		t.Fatalf("no-disk auto reason = %q", got)
	}
}

func TestBuildScopedRecommendationsRedactsAdmissionProcsCount(t *testing.T) {
	headroom := &assistantwire.MachinePlacementHeadroom{
		MemoryAvailableBytes: i64(16 * giB),
		WorkingAgents:        intPtr(1),
	}
	inputs := []RecommendationInput{
		NewRecommendationInput("busy-host", "Busy Host", false, headroom, nil, []Hit{
			NewHit(admissionProcsKey, i18n.Args{"count": 7, "limit": 4}),
		}),
	}

	for _, lang := range []i18n.Lang{i18n.En, i18n.ZhHans, i18n.Ja} {
		scoped := BuildScopedRecommendations(inputs, lang, true)
		if len(scoped) != 1 || scoped[0].Eligible || len(scoped[0].Exclusions) != 1 {
			t.Fatalf("lang=%s scoped = %+v", lang, scoped)
		}
		ex := scoped[0].Exclusions[0]
		if ex.Key != admissionProcsKey {
			t.Fatalf("lang=%s key = %q, want %q", lang, ex.Key, admissionProcsKey)
		}
		if ex.Args == nil || ex.Args.Count != nil || ex.Args.Limit != "4" {
			t.Fatalf("lang=%s scoped args = %+v, want nil count and limit 4", lang, ex.Args)
		}
		if strings.Contains(ex.Reason, "7") || strings.Contains(scoped[0].Summary, "7") {
			t.Fatalf("lang=%s scoped text leaked global count: reason=%q summary=%q", lang, ex.Reason, scoped[0].Summary)
		}
		if !strings.Contains(ex.Reason, "4") || strings.Contains(ex.Reason, "{") {
			t.Fatalf("lang=%s scoped reason = %q, want formatted limit 4 without placeholders", lang, ex.Reason)
		}

		unscoped := BuildScopedRecommendations(inputs, lang, false)
		if len(unscoped) != 1 || unscoped[0].Eligible || len(unscoped[0].Exclusions) != 1 {
			t.Fatalf("lang=%s unscoped = %+v", lang, unscoped)
		}
		uex := unscoped[0].Exclusions[0]
		if uex.Args == nil || uex.Args.Count == nil || *uex.Args.Count != 7 || uex.Args.Limit != "4" {
			t.Fatalf("lang=%s unscoped args = %+v, want count=7 limit=4", lang, uex.Args)
		}
		if !strings.Contains(uex.Reason, "7") || !strings.Contains(uex.Reason, "4") {
			t.Fatalf("lang=%s unscoped reason = %q, want count 7 and limit 4", lang, uex.Reason)
		}
	}

	noLimit := BuildScopedRecommendations([]RecommendationInput{
		NewRecommendationInput("busy-nolim", "Busy NoLimit", false, headroom, nil, []Hit{
			NewHit(admissionProcsKey, i18n.Args{"count": 7}),
		}),
	}, i18n.En, true)
	if len(noLimit) != 1 || len(noLimit[0].Exclusions) != 1 {
		t.Fatalf("no-limit scoped = %+v", noLimit)
	}
	if noLimit[0].Exclusions[0].Args != nil || strings.Contains(noLimit[0].Exclusions[0].Reason, "7") || strings.Contains(noLimit[0].Exclusions[0].Reason, "{") {
		t.Fatalf("no-limit exclusion = %+v", noLimit[0].Exclusions[0])
	}

	if got := ResolveWorkingCount(nil, 5, true, intPtr(5), true); got != nil {
		t.Fatalf("ResolveWorkingCount(excludeSpaces=true, summary=nil) = %v, want nil", *got)
	}
	if got := ResolveWorkingCount(nil, 0, false, intPtr(5), false); got == nil || *got != 5 {
		t.Fatalf("ResolveWorkingCount(excludeSpaces=false, claudeProcs=5) = %v, want 5", got)
	}
}
