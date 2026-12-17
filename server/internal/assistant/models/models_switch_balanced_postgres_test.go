package models

import (
	"encoding/json"
	"net/http"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/launch/launchadapt"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

func addCodexLauncher(r *overrideRig) {
	list := []proto.Launcher{
		{Name: "claude", Source: "builtin", Agent: "claude"},
		{Name: "codex", Source: "zshrc", Agent: "codex"},
	}
	r.h.mu.Lock()
	r.h.launcherList = list
	r.h.mu.Unlock()
	r.launchers("server", list...)
	r.launchers("inbox", list...)
	r.put(LaunchersZshrcKey, map[string][]proto.Launcher{"server": list, "inbox": list})
}

func TestSwitchSourcesAdvertisesBalanced(t *testing.T) {
	r := newOverrideRig(t)
	addCodexLauncher(r)
	w := r.request(http.MethodGet, assistantwire.ModelSwitchSourcesPath, r.h.manager, "full", "en", nil)
	requireOverrideStatus(t, w, http.StatusOK, "")
	var out assistantwire.ModelSwitchSources
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	if !out.Balanced {
		t.Fatalf("switch-sources balanced = false, want true: %+v", out)
	}
	if !out.BackgroundOptIn {
		t.Fatalf("switch-sources background_opt_in = false, want true: %+v", out)
	}
	if len(out.Sources) < 2 {
		t.Fatalf("sources = %+v", out.Sources)
	}
}

// Balanced mode with no active model profile previews creating a "balanced" profile, atomically creates and activates
// it with paced cross-family balanced pools on apply, and Undo deletes the created profile and restores the defaults.
func TestSwitchAllBalancedCreatesProfileAndUndoesCleanly(t *testing.T) {
	r := newOverrideRig(t)
	addCodexLauncher(r)
	r.binding("assistant", assistantwire.ModelBinding{Provider: "launcher.claude", Model: "claude-old"})
	r.binding("agent.new", assistantwire.ModelBinding{Provider: "launcher.claude", Model: "claude-old", Effort: "low"})
	beforeAssistant := r.row("assistant")
	beforeAgent := r.row("agent.new")

	catalog := r.catalog()
	req := assistantwire.ModelSwitchAllRequest{
		Provider: "launcher.claude",
		Sources: []assistantwire.ModelSwitchSourceTarget{
			{Provider: "launcher.claude", Model: "claude-new"},
			{Provider: "launcher.codex", Model: "gpt-5.4"},
		},
		DryRun:           true,
		ExpectedRevision: catalog.OverridesRevision,
	}
	preview := r.switchResult(r.switchAll(req))
	if preview.Applied || preview.UndoReceipt != "" || !preview.WillCreateProfile || preview.ActiveProfileID != "balanced" || preview.CreatedProfile {
		t.Fatalf("preview = %+v", preview)
	}
	if len(preview.Sources) != 2 || preview.Sources[0].Provider != "launcher.claude" || preview.Sources[1].Provider != "launcher.codex" {
		t.Fatalf("preview sources = %+v", preview.Sources)
	}
	for _, tierName := range []string{"core", "dev", "economy"} {
		ch, ok := switchChange(preview, assistantwire.ModelSwitchTargetKindPreset, tierName)
		if !ok || !ch.Balanced || len(ch.AfterCandidates) != 2 {
			t.Fatalf("preview tier %s = %+v (found=%v)", tierName, ch, ok)
		}
		if ch.AfterCandidates[0].Provider != "launcher.claude" || ch.AfterCandidates[1].Provider != "launcher.codex" {
			t.Fatalf("preview tier %s candidates = %+v", tierName, ch.AfterCandidates)
		}
	}
	// Dry run wrote nothing.
	if ps, _, _ := r.c.ReadModelProfiles(t.Context()); len(ps.Profiles) != 0 {
		t.Fatalf("dry run created profiles = %+v", ps.Profiles)
	}
	r.unchanged("assistant", beforeAssistant)
	r.unchanged("agent.new", beforeAgent)

	// Apply creates and activates "balanced" atomically with the defaults.
	req.DryRun = false
	applied := r.switchResult(r.switchAll(req))
	if !applied.Applied || applied.UndoReceipt == "" || !applied.WillCreateProfile || !applied.CreatedProfile || applied.ActiveProfileID != "balanced" {
		t.Fatalf("applied = %+v", applied)
	}
	ps, _, err := r.c.ReadModelProfiles(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if len(ps.Profiles) != 1 || ps.Profiles[0].ID != "balanced" {
		t.Fatalf("profiles after apply = %+v", ps.Profiles)
	}
	state, err := r.c.ReadModelProfileState(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if state.Active != "balanced" {
		t.Fatalf("active profile = %q, want balanced", state.Active)
	}
	for _, tierName := range []string{"core", "dev", "economy"} {
		tier, ok := ps.Profiles[0].Tiers[tierName]
		if !ok || !workingBalancedPool(tier) {
			t.Fatalf("tier %s is not a working balanced pool: %+v", tierName, tier)
		}
		if len(tier.List()) != 2 || tier.List()[0].Launcher != "claude" || tier.List()[1].Launcher != "codex" {
			t.Fatalf("tier %s candidates = %+v", tierName, tier.List())
		}
	}
	if got := r.c.DefaultBalancedTier(t.Context()); got != "dev" {
		t.Fatalf("DefaultBalancedTier = %q, want dev", got)
	}

	// Undo removes the auto-created profile, clears active state, and restores defaults.
	w := r.restore(applied.UndoReceipt)
	requireOverrideStatus(t, w, http.StatusOK, "")
	var restored assistantwire.ModelOverrideRestoreResult
	if err := json.Unmarshal(w.Body.Bytes(), &restored); err != nil {
		t.Fatal(err)
	}
	if restored.Restored == nil {
		t.Fatalf("restored slice is nil: %s", w.Body)
	}
	ps, _, err = r.c.ReadModelProfiles(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if len(ps.Profiles) != 0 {
		t.Fatalf("profiles after undo = %+v, want empty", ps.Profiles)
	}
	state, err = r.c.ReadModelProfileState(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if state.Active != "" {
		t.Fatalf("active profile after undo = %q, want empty", state.Active)
	}
	if got := r.c.DefaultBalancedTier(t.Context()); got != "" {
		t.Fatalf("DefaultBalancedTier after undo = %q, want empty", got)
	}
	if b := r.row("assistant").record.Binding; b.Model != "claude-old" {
		t.Fatalf("assistant after undo = %+v", b)
	}
	if b := r.row("agent.new").record.Binding; b.Model != "claude-old" || b.Effort != "low" {
		t.Fatalf("agent.new after undo = %+v", b)
	}
	// Replay conflicts.
	requireOverrideStatus(t, r.restore(applied.UndoReceipt), http.StatusConflict, "")
}

// Balanced mode with an active profile updates its existing presets into cross-family balanced pools (skipping a 3rd
// direct-API source for tiers while allowing it for API purposes), reports already_matches on repeat, and restores
// presets on Undo.
func TestSwitchAllBalancedUpdatesActiveProfileAndUndoes(t *testing.T) {
	r := newOverrideRig(t)
	addCodexLauncher(r)
	r.put(ModelProfilesKey, ModelProfiles{Revision: 2, Profiles: []ModelProfile{{
		ID: "daily", Name: "Daily", UpdatedAt: time.Unix(0, 0).UTC(),
		Tiers: map[string]ModelTier{
			"core": {Launcher: "claude", Model: "claude-old", Effort: "xhigh"},
			"dev":  {Launcher: "claude", Model: "claude-old", Effort: "medium"},
		},
	}}})
	r.put(ModelProfileStateKey, ModelProfileState{Active: "daily"})
	catalog := r.catalog()
	req := assistantwire.ModelSwitchAllRequest{
		Provider: "launcher.claude",
		Sources: []assistantwire.ModelSwitchSourceTarget{
			{Provider: "launcher.claude", Model: "claude-new"},
			{Provider: "launcher.codex", Model: "gpt-5.4"},
			{Provider: "legacy.ai", Model: "claude-configured"},
		},
		DryRun:           false,
		ExpectedRevision: catalog.OverridesRevision,
	}
	applied := r.switchResult(r.switchAll(req))
	if !applied.Applied || applied.WillCreateProfile || applied.CreatedProfile || applied.ActiveProfileID != "daily" {
		t.Fatalf("applied = %+v", applied)
	}
	ps, _, err := r.c.ReadModelProfiles(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	tiers := ps.Profiles[0].Tiers
	for _, name := range []string{"core", "dev"} {
		if !workingBalancedPool(tiers[name]) || len(tiers[name].List()) != 2 {
			t.Fatalf("tier %s after balanced switch = %+v", name, tiers[name])
		}
	}
	// Repeating the same balanced switch skips presets as already_matches.
	req.DryRun, req.ExpectedRevision = true, r.catalog().OverridesRevision
	repeat := r.switchResult(r.switchAll(req))
	for _, name := range []string{"core", "dev"} {
		if skip, ok := switchSkip(repeat, assistantwire.ModelSwitchTargetKindPreset, name); !ok || skip.Code != assistantwire.ModelSwitchSkipCodeAlreadyMatches {
			t.Fatalf("repeat preset %s skip = %+v (found=%v)", name, skip, ok)
		}
	}

	// Undo puts the original single-model presets back.
	w := r.restore(applied.UndoReceipt)
	requireOverrideStatus(t, w, http.StatusOK, "")
	var restored assistantwire.ModelOverrideRestoreResult
	if err := json.Unmarshal(w.Body.Bytes(), &restored); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(restored.RestoredPresets, []string{"core", "dev"}) {
		t.Fatalf("restored_presets = %+v", restored.RestoredPresets)
	}
	ps, _, _ = r.c.ReadModelProfiles(t.Context())
	if core := ps.Profiles[0].Tiers["core"]; core.Balanced || len(core.Candidates) != 0 || core.Model != "claude-old" || core.Effort != "xhigh" {
		t.Fatalf("core after undo = %+v", core)
	}
}

// Balanced mode picks a unique ID ("balanced-2") when an inactive "balanced" profile already exists, and Undo removes
// only the auto-created profile while conflicting if profile state changed after apply.
func TestSwitchAllBalancedUniqueIDAndUndoConflict(t *testing.T) {
	r := newOverrideRig(t)
	addCodexLauncher(r)
	r.put(ModelProfilesKey, ModelProfiles{Revision: 1, Profiles: []ModelProfile{{
		ID: "balanced", Name: "Existing Balanced", UpdatedAt: time.Unix(0, 0).UTC(),
		Tiers: map[string]ModelTier{"core": {Launcher: "claude", Model: "claude-old"}},
	}}})
	req := assistantwire.ModelSwitchAllRequest{
		Provider: "launcher.claude",
		Sources: []assistantwire.ModelSwitchSourceTarget{
			{Provider: "launcher.claude", Model: "claude-new"},
			{Provider: "launcher.codex", Model: "gpt-5.4"},
		},
		DryRun:           false,
		ExpectedRevision: r.catalog().OverridesRevision,
	}
	applied := r.switchResult(r.switchAll(req))
	if !applied.CreatedProfile || applied.ActiveProfileID != "balanced-2" {
		t.Fatalf("applied = %+v, want balanced-2", applied)
	}
	// Changing active profile state before undo makes undo conflict (409).
	r.put(ModelProfileStateKey, ModelProfileState{Active: "balanced"})
	requireOverrideStatus(t, r.restore(applied.UndoReceipt), http.StatusConflict, "")
}

func TestSwitchAllBalancedValidation(t *testing.T) {
	r := newOverrideRig(t)
	addCodexLauncher(r)
	rev := r.catalog().OverridesRevision
	for name, body := range map[string]any{
		"tiers without sources":    map[string]any{"provider": "launcher.claude", "balanced_tiers": []string{"dev"}, "dry_run": true, "expected_revision": rev},
		"tiers only without tiers": map[string]any{"provider": "launcher.claude", "tiers_only": true, "dry_run": true, "expected_revision": rev},
		"empty tier":               map[string]any{"provider": "launcher.claude", "balanced_tiers": []string{"dev", "  "}, "sources": []map[string]any{{"provider": "launcher.claude"}, {"provider": "launcher.codex"}}, "dry_run": true, "expected_revision": rev},
		"too few sources": map[string]any{
			"provider": "launcher.claude", "sources": []map[string]any{{"provider": "launcher.claude"}},
			"dry_run": true, "expected_revision": rev,
		},
		"too many sources": map[string]any{
			"provider": "launcher.claude",
			"sources": []map[string]any{
				{"provider": "launcher.claude"}, {"provider": "launcher.codex"}, {"provider": "legacy.ai"}, {"provider": "extra"},
			},
			"dry_run": true, "expected_revision": rev,
		},
		"duplicate provider": map[string]any{
			"provider": "launcher.claude",
			"sources":  []map[string]any{{"provider": "launcher.claude"}, {"provider": "launcher.claude"}},
			"dry_run":  true, "expected_revision": rev,
		},
		"provider mismatch": map[string]any{
			"provider": "launcher.codex",
			"sources":  []map[string]any{{"provider": "launcher.claude"}, {"provider": "launcher.codex"}},
			"dry_run":  true, "expected_revision": rev,
		},
	} {
		t.Run(name, func(t *testing.T) {
			requireOverrideStatus(t, r.request(http.MethodPost, assistantwire.ModelSwitchAllPath, r.h.manager, "full", "en", body), http.StatusBadRequest, "")
		})
	}
	// Fewer than 2 launcher sources (1 launcher + 1 API) is refused as incompatible (422).
	requireOverrideStatus(t, r.switchAll(assistantwire.ModelSwitchAllRequest{
		Provider: "launcher.claude",
		Sources: []assistantwire.ModelSwitchSourceTarget{
			{Provider: "launcher.claude"},
			{Provider: "legacy.ai"},
		},
		DryRun:           true,
		ExpectedRevision: rev,
	}), http.StatusUnprocessableEntity, "")
}

func TestSwitchAllBalancedTierScope(t *testing.T) {
	r := newOverrideRig(t)
	withRootHostL2(r.h.serviceHost)
	addCodexLauncher(r)
	const memory = "extension.example-memory"
	r.h.modelExts = []assistantwire.ModelExtension{{ID: "example-memory", Name: "Example memory"}}
	r.binding("assistant", assistantwire.ModelBinding{Provider: "launcher.claude", Model: "claude-old"})
	r.binding(PurposeMain, assistantwire.ModelBinding{Provider: "launcher.claude", Model: "claude-opus-5-5"})
	r.binding(memory, assistantwire.ModelBinding{Provider: "legacy.ai", Model: "claude-memory"})
	r.binding("task.morning", assistantwire.ModelBinding{Model: "claude-morning"})
	routine := r.row("task.morning")
	picks := map[string]ModelPick{"session-1": {MachineID: "server", Launcher: "claude", Model: "claude-selected", At: time.Unix(10, 0).UTC()}}
	r.put(ModelPicksKey, picks)
	main, ext, parent := r.row(PurposeMain), r.row(memory), r.row("assistant")
	r.put(ModelProfilesKey, ModelProfiles{Revision: 2, Profiles: []ModelProfile{{
		ID: "performance", Name: "Performance", UpdatedAt: time.Unix(0, 0).UTC(),
		Tiers: map[string]ModelTier{
			"core":  {Launcher: "claude", Model: "claude-opus-5-5", Effort: "high"},
			"dev":   {Launcher: "claude", Model: "claude-old"},
			"mixed": {Launcher: "claude", Model: "claude-other"},
		},
	}}})
	r.put(ModelProfileStateKey, ModelProfileState{Active: "performance"})
	read := func() map[string]ModelTier {
		ps, _, err := r.c.ReadModelProfiles(t.Context())
		if err != nil || len(ps.Profiles) != 1 {
			t.Fatalf("profiles = %+v, err = %v", ps, err)
		}
		return ps.Profiles[0].Tiers
	}
	before := read()
	checkProtected := func() {
		t.Helper()
		r.unchanged("task.morning", routine)
		var stored map[string]ModelPick
		if _, err := r.db.Setting(t.Context(), ModelPicksKey, &stored); err != nil || !reflect.DeepEqual(stored, picks) {
			t.Fatalf("conversation picks = %+v, err = %v", stored, err)
		}
		r.unchanged(PurposeMain, main)
		r.unchanged(memory, ext)
		r.unchanged("assistant", parent)
		if got := read()["core"]; !reflect.DeepEqual(got, before["core"]) {
			t.Fatalf("core changed: %+v", got)
		}
	}
	req := assistantwire.ModelSwitchAllRequest{
		Provider: "launcher.claude", Sources: []assistantwire.ModelSwitchSourceTarget{{Provider: "launcher.claude", Model: "claude-new"}, {Provider: "launcher.codex", Model: "gpt-5.4"}},
		TiersOnly: true, BalancedTiers: []string{" dev ", "mixed", "dev", "missing"}, IncludeOverrides: true, ClearRoutineOverrides: true, FollowDefaults: true,
		DryRun: true, ExpectedRevision: r.catalog().OverridesRevision,
	}
	preview := r.switchResult(r.switchAll(req))
	if preview.Applied || preview.UndoReceipt != "" || len(preview.Changes) != 2 || !reflect.DeepEqual(read(), before) {
		t.Fatalf("preview = %+v", preview)
	}
	if skip, ok := switchSkip(preview, assistantwire.ModelSwitchTargetKindPreset, "core"); !ok || skip.Reason == "" {
		t.Fatalf("missing core skip: %+v", preview.Skipped)
	}
	checkProtected()
	req.DryRun = false
	applied := r.switchResult(r.switchAll(req))
	if !applied.Applied || !reflect.DeepEqual(preview.Changes, applied.Changes) || len(applied.Conversations) != 0 {
		t.Fatalf("apply = %+v", applied)
	}
	undo, err := r.c.openOverrideUndo(applied.UndoReceipt, time.Now())
	if err != nil || len(undo.Rows) != 0 || undo.Tiers == nil || len(undo.Tiers.Before) != 2 {
		t.Fatalf("undo = %+v, err = %v", undo, err)
	}
	for _, name := range []string{"dev", "mixed"} {
		if _, ok := undo.Tiers.Before[name]; !ok || !workingBalancedPool(read()[name]) {
			t.Fatalf("unexpected tier %s: %+v", name, read())
		}
	}
	checkProtected()
	for _, entry := range []string{"agent_start", "task_plan"} {
		for _, preset := range []string{"", "core"} {
			launch := LaunchResolveReq{
				Draft:      assistantwire.LaunchDraftInput{Machine: "server", Preset: preset},
				EntryPoint: entry, DraftFn: launchadapt.DraftFromAgentStart,
				AllowUnlistedMachine: true, SkipPresenceCheck: true,
				Caller: assistantwire.LaunchCallerInput{Ceiling: "full", Outbound: "allowed"},
			}
			if entry == "task_plan" {
				launch.DraftFn, launch.TaskDispatch = launchadapt.DraftFromTaskPlan, true
			}
			got, _, err := r.c.ResolveLaunch(t.Context(), launch)
			if err != nil || preset == "" && got.Preset != "dev" || preset == "core" && (got.Preset != "core" || got.EffectiveModel() != before["core"].Model) {
				t.Fatalf("%s preset %q resolved to %q model %q: %v", entry, preset, got.Preset, got.EffectiveModel(), err)
			}
		}
	}
	requireOverrideStatus(t, r.restore(applied.UndoReceipt), http.StatusOK, "")
	checkProtected()
	if !reflect.DeepEqual(read(), before) {
		t.Fatalf("tiers after undo = %+v", read())
	}
}

func TestSwitchAllBalancedProtectsPurposeBindings(t *testing.T) {
	for _, explicit := range []bool{false, true} {
		r := newOverrideRig(t)
		addCodexLauncher(r)
		const memory = "extension.example-memory"
		r.h.modelExts = []assistantwire.ModelExtension{{ID: "example-memory", Name: "Example memory"}}
		r.binding("assistant", assistantwire.ModelBinding{Provider: "launcher.claude", Model: "claude-opus-5-5"})
		var main overrideRow
		if explicit {
			r.binding(PurposeMain, assistantwire.ModelBinding{Provider: "launcher.claude", Model: "claude-opus-5-5"})
			main = r.row(PurposeMain)
		}
		r.binding(memory, assistantwire.ModelBinding{Provider: "legacy.ai", Model: "claude-memory"})
		ext := r.row(memory)
		before := inheritanceTestRow(t, r.catalog(), PurposeMain).Effective
		req := assistantwire.ModelSwitchAllRequest{
			Provider: "launcher.codex",
			Sources: []assistantwire.ModelSwitchSourceTarget{
				{Provider: "launcher.codex", Model: "gpt-5.4"},
				{Provider: "launcher.claude", Model: "claude-new"},
			},
			IncludeBackground: true, IncludeOverrides: true, ExpectedRevision: r.catalog().OverridesRevision,
		}
		out := r.switchResult(r.switchAll(req))
		if skip, ok := switchSkip(out, assistantwire.ModelSwitchTargetKindOverride, memory); !ok || skip.Code != assistantwire.ModelSwitchSkipCodeIncompatible {
			t.Fatalf("memory skip = %+v", out.Skipped)
		}
		r.unchanged(memory, ext)
		if explicit {
			r.unchanged(PurposeMain, main)
		}
		if after := inheritanceTestRow(t, r.catalog(), PurposeMain).Effective; after != before {
			t.Fatalf("main changed from %+v to %+v", before, after)
		}
	}
}

func TestBalancedMemoryTargetCompatibility(t *testing.T) {
	for _, target := range []ModelProvider{
		{ID: "launcher.custom", Agent: "codex"},
		{Model: "gpt-5.4"},
		{Model: "default", ModelAliases: map[string]string{"default": "openai/gpt-5.4"}},
	} {
		if !codexTarget(target, "") {
			t.Errorf("missed incompatible target: %+v", target)
		}
	}
	if codexTarget(ModelProvider{Agent: "claude"}, "claude-small") || memoryPurpose("extension.curator") {
		t.Fatal("ordinary models and extensions should remain eligible")
	}
}

func TestBalancedSwitchProtectsInheritedMemory(t *testing.T) {
	r := newOverrideRig(t)
	addCodexLauncher(r)
	const memory = "extension.memory-store"
	r.binding("kb", assistantwire.ModelBinding{Provider: "launcher.claude", Model: "claude-library", Effort: "medium"})
	parent := r.row("kb")
	// The second source matches the current default so a compatible fallback
	// cannot introduce an unrelated change after the first source is refused.
	req := assistantwire.ModelSwitchAllRequest{
		Provider: "launcher.codex", Sources: []assistantwire.ModelSwitchSourceTarget{
			{Provider: "launcher.codex", Model: "gpt-6.3-fixture"},
			{Provider: "launcher.claude", Model: "claude-library"},
		}, IncludeBackground: true, IncludeOverrides: true, DryRun: true, ExpectedRevision: r.catalog().OverridesRevision,
	}
	preview := r.switchResult(r.switchAll(req))
	if change, ok := switchChange(preview, assistantwire.ModelSwitchTargetKindDefault, "kb"); !ok || change.After.Provider != "launcher.codex" {
		t.Fatalf("expected Codex without a memory extension, got %+v", preview)
	}
	r.h.modelExts = []assistantwire.ModelExtension{{ID: "memory-store", Name: "Memory store"}}
	catalog := r.catalog()
	before := inheritanceTestRow(t, catalog, memory).Effective
	if before.Model != "claude-library" {
		t.Fatalf("expected memory to inherit kb, got %+v", before)
	}
	req.DryRun = false
	req.ExpectedRevision = catalog.OverridesRevision
	out := r.switchResult(r.switchAll(req))
	if skip, ok := switchSkip(out, assistantwire.ModelSwitchTargetKindDefault, "kb"); !ok || skip.Code != assistantwire.ModelSwitchSkipCodeAlreadyMatches {
		t.Fatalf("expected kb to retain the second source, got %+v", out)
	}
	r.unchanged("kb", parent)
	if after := inheritanceTestRow(t, r.catalog(), memory).Effective; after != before {
		t.Fatalf("memory changed from %+v to %+v", before, after)
	}
	var raw json.RawMessage
	if found, err := r.db.Setting(t.Context(), ModelRecordKey(memory), &raw); err != nil || found {
		t.Fatalf("unexpected memory override: found=%v err=%v", found, err)
	}
}
