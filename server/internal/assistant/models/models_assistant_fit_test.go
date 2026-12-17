package models

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestModelConfigSaveRefusalUsesConfigWording(t *testing.T) {
	req := func(s *Component, method, id, body, lang string) (int, string) {
		res, err := serveHTTP(context.Background(), s.host.(*serviceHost), assistantwire.HTTPRequest{
			Method: method,
			Path:   "/api/v1/model-config/purposes/" + id,
			Body:   []byte(body),
			Header: map[string][]string{"Accept-Language": {lang}},
		}, nil)
		if err != nil {
			t.Fatal(err)
		}
		return res.Status, string(res.Body)
	}

	t.Run("plain refusal in en and zh-Hans", func(t *testing.T) {
		s, f, _ := modelService(t)
		f.launcherList = []proto.Launcher{
			{Name: "claude"},
			{Name: "agy", Source: "zshrc", Agent: "agy", DisplayName: "Antigravity CLI"},
		}
		cur := purposeOf(t, s, "assistant")
		body := fmt.Sprintf(`{"revision":%d,"provider":"launcher.agy"}`, cur.Revision)
		for _, tc := range []struct {
			lang, want, forbid string
		}{
			{"en", "Choose another one.", "wasn’t sent"},
			{"zh-Hans", "请换一个。", "没有发出"},
		} {
			code, got := req(s, http.MethodPatch, "assistant", body, tc.lang)
			if code != http.StatusBadRequest {
				t.Fatalf("%s: status = %d %s", tc.lang, code, got)
			}
			if !strings.Contains(got, tc.want) || strings.Contains(got, tc.forbid) {
				t.Fatalf("%s: unexpected refusal %q (want %q, forbid %q)", tc.lang, got, tc.want, tc.forbid)
			}
		}
	})

	t.Run("instead variant names assistant companion", func(t *testing.T) {
		s, f, _ := modelService(t)
		f.launcherList = []proto.Launcher{
			{Name: "claude"},
			{Name: "grok", Source: "paseo", Agent: "grok", DisplayName: "Grok"},
			{Name: "grok-chat", Source: "grok-chat", Agent: "grok", DisplayName: "Grok Assistant", Assistant: true, AssistantFor: "grok"},
		}
		cur := purposeOf(t, s, "assistant")
		body := fmt.Sprintf(`{"revision":%d,"provider":"launcher.grok"}`, cur.Revision)
		code, got := req(s, http.MethodPatch, "assistant", body, "zh-Hans")
		if code != http.StatusBadRequest {
			t.Fatalf("status = %d %s", code, got)
		}
		if !strings.Contains(got, "Grok Assistant") || !strings.Contains(got, "助手对话请选") || strings.Contains(got, "没有发出") {
			t.Fatalf("unexpected instead refusal: %q", got)
		}
	})
}

// Moved from the root's models_assistant_fit_test.go: which launchers a purpose offers is this component's.
func TestModelConfigAssistantFitFiltersIncompatibleLaunchers(t *testing.T) {
	ctx := context.Background()

	t.Run("plain agy and omp omitted from assistant purposes but kept for agent.new", func(t *testing.T) {
		s, f, _ := modelService(t)
		f.answerNode(assistantwire.DeviceLaunchersList, func(string, json.RawMessage) (any, error) {
			return map[string]any{"launchers": []proto.Launcher{
				{Name: "claude"},
				{Name: "agy", Source: "zshrc", Agent: "agy", DisplayName: "Antigravity CLI"},
				{Name: "omp", Source: "zshrc", Agent: "omp", DisplayName: "Oh My Pi"},
			}}, nil
		})
		for _, id := range []string{"assistant", PurposeMain, PurposeSupervise, "schedule"} {
			p := purposeOf(t, s, id)
			if slices.Contains(p.ProviderIDs, "launcher.agy") || slices.Contains(p.ProviderIDs, "launcher.omp") {
				t.Fatalf("%s offered incompatible launchers: %v", id, p.ProviderIDs)
			}
		}
		agents := purposeOf(t, s, "agent.new")
		if !slices.Contains(agents.ProviderIDs, "launcher.agy") || !slices.Contains(agents.ProviderIDs, "launcher.omp") {
			t.Fatalf("agent.new missing agy/omp: %v", agents.ProviderIDs)
		}
	})

	t.Run("multi-machine provenance tracks which machine has assistant companion", func(t *testing.T) {
		s, f, _ := modelService(t)
		multi := map[string][]proto.Launcher{
			"server": {{Name: "claude"}, {Name: "agy", Source: "zshrc", Agent: "agy", DisplayName: "Antigravity CLI"}},
			"m2":     {{Name: "claude"}, {Name: "agy", Source: "agy", Agent: "agy", Assistant: true}},
		}
		f.devices = []assistantwire.Device{{ID: "server", Name: "server", Online: true}, {ID: "m2", Name: "m2", Online: true}}
		f.sessions["m2"] = nil
		f.hello.Assistant.Machines = []string{"server", "m2"}
		f.answerNode(assistantwire.DeviceLaunchersList, func(device string, _ json.RawMessage) (any, error) {
			return map[string]any{"launchers": multi[device]}, nil
		})
		if p := purposeOf(t, s, "assistant"); slices.Contains(p.ProviderIDs, "launcher.agy") {
			t.Fatalf("plain agy on server should not be offered for assistant: %v", p.ProviderIDs)
		}
		f.hello.Assistant.MachineID = "m2"
		f.ProfileChanged(ctx)
		if p := purposeOf(t, s, "assistant"); !slices.Contains(p.ProviderIDs, "launcher.agy") {
			t.Fatalf("companion agy on m2 should be offered for assistant: %v", p.ProviderIDs)
		}
	})

	t.Run("managed agy follows assistant machine companion and managed omp stays omitted", func(t *testing.T) {
		s, f, _ := modelService(t)
		putLaunchers(t, s,
			StoredLauncher{ManagedLauncher: proto.ManagedLauncher{Name: "agy-gw", Agent: "agy", BaseURL: "https://gw.example", Model: "m1"}},
			StoredLauncher{ManagedLauncher: proto.ManagedLauncher{Name: "omp-gw", Agent: "omp", BaseURL: "https://gw.example", Model: "m1"}},
		)
		// Unscanned machine (no catalog yet) keeps managed agy open, while managed omp is always rejected.
		if p := purposeOf(t, s, "assistant"); !slices.Contains(p.ProviderIDs, "launcher.agy-gw") || slices.Contains(p.ProviderIDs, "launcher.omp-gw") {
			t.Fatalf("unscanned machine managed compatibility mismatch: %v", p.ProviderIDs)
		}

		var m2Launchers = []proto.Launcher{{Name: "claude"}}
		f.answerNode(assistantwire.DeviceLaunchersList, func(string, json.RawMessage) (any, error) {
			return map[string]any{"launchers": m2Launchers}, nil
		})
		s.ZshrcLaunchers(ctx, true)
		if p := purposeOf(t, s, "assistant"); slices.Contains(p.ProviderIDs, "launcher.agy-gw") {
			t.Fatalf("managed agy offered with empty-source fallback catalog and no agy companion: %v", p.ProviderIDs)
		}

		m2Launchers = []proto.Launcher{{Name: "claude"}, {Name: "agy", Source: "zshrc", Agent: "agy"}}
		s.InvalidateLauncherListCache("server")
		s.ZshrcLaunchers(ctx, true)
		if p := purposeOf(t, s, "assistant"); slices.Contains(p.ProviderIDs, "launcher.agy-gw") {
			t.Fatalf("managed agy offered without agy companion on machine: %v", p.ProviderIDs)
		}

		m2Launchers = []proto.Launcher{{Name: "claude"}, {Name: "agy", Source: "agy", Agent: "agy", Assistant: true}}
		s.InvalidateLauncherListCache("server")
		s.ZshrcLaunchers(ctx, true)
		if p := purposeOf(t, s, "assistant"); !slices.Contains(p.ProviderIDs, "launcher.agy-gw") {
			t.Fatalf("managed agy omitted despite agy companion on machine: %v", p.ProviderIDs)
		}
	})

	t.Run("disconnected companion marks existing agy binding incompatible", func(t *testing.T) {
		s, f, _ := modelService(t)
		list := []proto.Launcher{{Name: "claude"}, {Name: "agy", Source: "agy", Agent: "agy", Assistant: true}}
		f.answerNode(assistantwire.DeviceLaunchersList, func(string, json.RawMessage) (any, error) {
			return map[string]any{"launchers": list}, nil
		})
		cur := purposeOf(t, s, "assistant")
		body := fmt.Sprintf(`{"revision":%d,"provider":"launcher.agy"}`, cur.Revision)
		if r := modelRequest(s, http.MethodPatch, "assistant", body); r.Code != http.StatusOK {
			t.Fatalf("save launcher.agy with companion: %d %s", r.Code, r.Body.String())
		}

		list = []proto.Launcher{{Name: "claude"}, {Name: "agy", Source: "zshrc", Agent: "agy", DisplayName: "Antigravity CLI"}}
		s.InvalidateLauncherListCache("server")
		s.ZshrcLaunchers(ctx, true)

		after := purposeOf(t, s, "assistant")
		if after.Status != "供应商不存在或不兼容" && !strings.Contains(after.Status, "incompatible") {
			t.Fatalf("expected incompatible status when companion disconnects, got %q", after.Status)
		}
		if slices.Contains(after.ProviderIDs, "launcher.agy") {
			t.Fatalf("disconnected agy remained in ProviderIDs: %v", after.ProviderIDs)
		}
	})
}
