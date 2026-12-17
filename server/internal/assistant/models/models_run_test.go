package models

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"testing"

	"github.com/nwverse/persona/server/internal/ai"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

// Several turns go to the CLI as one transcript (tools/launcher_run_input).
func TestGoldenLauncherRunInput(t *testing.T) {
	golden(t, "launcher_run_input", runPrompt([]ai.Message{{Role: ai.RoleUser, Content: "first"}, {Role: ai.RoleAssistant, Content: "reply"}, {Role: ai.RoleUser, Content: "second"}}))
}

// Runtime provenance (#12043 P1): only the verified built-in Antigravity companion (or shell/PATH/managed CLIs) is
// offered in provider_ids and admitted by apiConfig; external agy runtimes and other runtimes advertising agy or codex
// are excluded from provider_ids, apiConfig, and modelLauncherCompatible.
// Moved from the root's models_run_test.go: which launchers a purpose offers is this component's.
func TestAPIPurposeRuntimeProvenanceFiltering(t *testing.T) {
	s, f, _ := modelService(t)
	ctx := context.Background()
	byMachine := map[string][]proto.Launcher{
		"server": {
			{Name: "agy", Source: "agy", Agent: "agy", BuiltinCompanion: true},
			{Name: "ext-agy", Source: "agy", Agent: "agy", BuiltinCompanion: false},
			// An external companion the node verified to be its own agy sign-in (#28936).
			{Name: "local-agy", Source: "agy", Agent: "agy", ModelRun: true},
			{Name: "paseo-agy", Source: "paseo", Agent: "agy"},
			{Name: "paseo-codex", Source: "paseo", Agent: "codex"},
			{Name: "codex", Source: "zshrc", Agent: "codex"},
		},
		"m2": {
			{Name: "mixed-agy", Source: "agy", Agent: "agy", BuiltinCompanion: true},
		},
	}
	f.devices = []assistantwire.Device{{ID: "server", Name: "server", Online: true}, {ID: "m2", Name: "m2", Online: true}}
	f.sessions["m2"] = nil
	f.hello.Assistant.Machines = []string{"server", "m2"}
	f.answerNode(assistantwire.DeviceLaunchersList, func(device string, _ json.RawMessage) (any, error) {
		return map[string]any{"launchers": byMachine[device]}, nil
	})

	p := purposeOf(t, s, "kb")
	for _, want := range []string{"launcher.agy", "launcher.local-agy", "launcher.codex"} {
		if !slices.Contains(p.ProviderIDs, want) {
			t.Fatalf("expected %s in provider_ids, got %v", want, p.ProviderIDs)
		}
	}
	for _, reject := range []string{"launcher.ext-agy", "launcher.paseo-agy", "launcher.paseo-codex", "launcher.mixed-agy"} {
		if slices.Contains(p.ProviderIDs, reject) {
			t.Fatalf("unsupported runtime provider %s offered in provider_ids: %v", reject, p.ProviderIDs)
		}
		if _, err := s.ApiConfig(ctx, assistantwire.ModelBinding{Provider: reject}); err == nil {
			t.Fatalf("apiConfig unexpectedly admitted %s", reject)
		}
		if r := modelRequest(s, http.MethodPatch, "kb", fmt.Sprintf(`{"revision":%d,"provider":%q}`, p.Revision, reject)); r.Code != http.StatusBadRequest {
			t.Fatalf("PATCH unexpectedly admitted %s: %d %s", reject, r.Code, r.Body.String())
		}
	}

	// Built-in Antigravity companion is accepted by apiConfig and PATCH.
	if c, err := s.ApiConfig(ctx, assistantwire.ModelBinding{Provider: "launcher.agy"}); err != nil || c.RunLauncher != "agy" {
		t.Fatalf("apiConfig for built-in agy companion: %+v %v", c, err)
	}
	if r := modelRequest(s, http.MethodPatch, "kb", fmt.Sprintf(`{"revision":%d,"provider":"launcher.agy"}`, p.Revision)); r.Code != http.StatusOK {
		t.Fatalf("PATCH built-in agy companion: %d %s", r.Code, r.Body.String())
	}
	// So is an external companion the node reports model_run for: the node runs its own agy for it.
	if c, err := s.ApiConfig(ctx, assistantwire.ModelBinding{Provider: "launcher.local-agy"}); err != nil || c.RunLauncher != "local-agy" || c.ViaMachine != "server" {
		t.Fatalf("apiConfig for model_run agy companion: %+v %v", c, err)
	}
	p = purposeOf(t, s, "kb")
	if r := modelRequest(s, http.MethodPatch, "kb", fmt.Sprintf(`{"revision":%d,"provider":"launcher.local-agy"}`, p.Revision)); r.Code != http.StatusOK {
		t.Fatalf("PATCH model_run agy companion: %d %s", r.Code, r.Body.String())
	}

	// modelLauncherCompatible also rejects external agy and runtime-backed codex for API purposes while admitting
	// built-in companion agy and shell codex.
	apiPurpose, err := s.ModelPurposeDef(ctx, "kb")
	if err != nil {
		t.Fatal(err)
	}
	apiPurpose.MachineID = "server"
	for _, tc := range []struct {
		name string
		l    assistantwire.ConfiguredLauncher
		want bool
	}{
		{"builtin agy companion", assistantwire.ConfiguredLauncher{Launcher: proto.Launcher{Name: "agy", Source: "agy", Agent: "agy", BuiltinCompanion: true}}, true},
		{"external agy runtime", assistantwire.ConfiguredLauncher{Launcher: proto.Launcher{Name: "agy", Source: "agy", Agent: "agy", BuiltinCompanion: false}}, false},
		{"external agy runtime on the node's agy sign-in", assistantwire.ConfiguredLauncher{Launcher: proto.Launcher{Name: "agy", Source: "agy", Agent: "agy", ModelRun: true}}, true},
		{"paseo agy runtime", assistantwire.ConfiguredLauncher{Launcher: proto.Launcher{Name: "paseo-agy", Source: "paseo", Agent: "agy"}}, false},
		{"paseo codex runtime", assistantwire.ConfiguredLauncher{Launcher: proto.Launcher{Name: "paseo-codex", Source: "paseo", Agent: "codex"}}, false},
		{"zshrc codex launcher", assistantwire.ConfiguredLauncher{Launcher: proto.Launcher{Name: "codex", Source: "zshrc", Agent: "codex"}}, true},
	} {
		if got := s.ModelLauncherCompatible(apiPurpose, tc.l, nil); got != tc.want {
			t.Errorf("modelLauncherCompatible(%s) = %v, want %v", tc.name, got, tc.want)
		}
	}

	// Multi-machine provenance: same launcher name backed by external runtime on "server" and built-in companion on "m2"
	// is excluded when the main chat machine is "server", and admitted only when the main chat machine is "m2".
	t.Run("multi-machine provenance", func(t *testing.T) {
		ms, mf, _ := modelService(t)
		multi := map[string][]proto.Launcher{
			"server": {{Name: "shared-agy", Source: "agy", Agent: "agy", BuiltinCompanion: false}},
			"m2":     {{Name: "shared-agy", Source: "agy", Agent: "agy", BuiltinCompanion: true}},
		}
		mf.devices = []assistantwire.Device{{ID: "server", Name: "server", Online: true}, {ID: "m2", Name: "m2", Online: true}}
		mf.sessions["m2"] = nil
		mf.hello.Assistant.Machines = []string{"server", "m2"}
		mf.answerNode(assistantwire.DeviceLaunchersList, func(device string, _ json.RawMessage) (any, error) {
			return map[string]any{"launchers": multi[device]}, nil
		})
		if p := purposeOf(t, ms, "kb"); slices.Contains(p.ProviderIDs, "launcher.shared-agy") {
			t.Fatalf("external runtime on main machine server should not be offered: %v", p.ProviderIDs)
		}
		if _, err := ms.ApiConfig(ctx, assistantwire.ModelBinding{Provider: "launcher.shared-agy"}); err == nil {
			t.Fatal("apiConfig admitted external runtime on main machine server")
		}
		mf.hello.Assistant.MachineID = "m2"
		mf.ProfileChanged(ctx)
		if p := purposeOf(t, ms, "kb"); !slices.Contains(p.ProviderIDs, "launcher.shared-agy") {
			t.Fatalf("built-in companion on main machine m2 should be offered: %v", p.ProviderIDs)
		}
		if c, err := ms.ApiConfig(ctx, assistantwire.ModelBinding{Provider: "launcher.shared-agy"}); err != nil || c.RunLauncher != "shared-agy" || c.ViaMachine != "m2" {
			t.Fatalf("apiConfig for built-in companion on m2: %+v %v", c, err)
		}
	})
}
