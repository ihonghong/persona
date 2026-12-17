package hub

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"slices"
	"sync/atomic"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

type batchAssistantStore struct {
	*assistantStore
}

func (s *batchAssistantStore) PutSettings(ctx context.Context, values map[string]any) error {
	for k, v := range values {
		if err := s.PutSetting(ctx, k, v); err != nil {
			return err
		}
	}
	return nil
}

func setupModelPolicyHub(t *testing.T) (*Hub, http.Handler, *atomic.Int32) {
	t.Helper()
	// No ~/.zshrc launchers: plain claude alone, as a node with Claude Code installed lists it (node
	// mergeLaunchers), plus the managed channels. An empty answer would be no list (assistant LaunchersHere).
	return setupModelPolicyHubWithLaunchers(t, []any{map[string]any{"name": "claude", "display_name": "Claude Code"}})
}

func setupModelPolicyHubWithLaunchers(t *testing.T, nodeLaunchers []any) (*Hub, http.Handler, *atomic.Int32) {
	t.Helper()
	h := newTestHub(t)
	h.store = &batchAssistantStore{assistantStore: &assistantStore{memStore: newMemStore(), cfg: assistant.Settings{MachineID: "box"}}}
	m := newMachine(h, MachineConfig{ID: "box", Name: "Work Box"})
	h.byID["box"] = m
	h.machines = append(h.machines, m)

	hubIn, nodeOut := io.Pipe()
	nodeIn, hubOut := io.Pipe()
	hubPeer, nodePeer := rpc.New("h", hubOut), rpc.New("n", nodeOut)

	var starts atomic.Int32
	nodePeer.OnRequest = func(_ context.Context, method string, params json.RawMessage) (any, error) {
		switch method {
		case "launchers.list":
			return map[string]any{"launchers": nodeLaunchers}, nil
		case "launchers.models":
			var req struct {
				Name string `json:"name"`
			}
			_ = json.Unmarshal(params, &req)
			switch req.Name {
			case "synth-fixed-claude":
				return proto.LauncherModels{
					Agent: "claude",
					Models: []proto.AgentModel{
						{ID: "synth-alpha", Name: "Synth Alpha", Efforts: []string{"low", "high"}},
						{ID: "synth-beta", Name: "Synth Beta", Efforts: []string{"medium"}},
					},
				}, nil
			case "synth-pass-claude":
				return proto.LauncherModels{
					Agent: "claude",
					Models: []proto.AgentModel{
						{ID: "synth-rec", Name: "Synth Rec", Efforts: []string{"low", "medium", "high"}},
					},
				}, nil
			case "claude":
				return proto.LauncherModels{
					Agent:  "claude",
					Models: []proto.AgentModel{{ID: "opus", Name: "Opus", Efforts: []string{"low", "medium", "high", "max"}}},
				}, nil
			default:
				return nil, &rpc.Error{Code: "not_found", Message: "unknown launcher"}
			}
		case "assistant.send":
			starts.Add(1)
			return map[string]any{"session_id": "conv-new"}, nil
		case "session.start":
			starts.Add(1)
			return map[string]any{"session": proto.Session{MachineID: "box", SessionID: "sess-new"}}, nil
		case "session.send":
			starts.Add(1)
			return map[string]any{"ok": true}, nil
		}
		return map[string]any{"ok": true}, nil
	}

	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	go func() { _ = hubPeer.Serve(ctx, hubIn) }()
	go func() { _ = nodePeer.Serve(ctx, nodeIn) }()

	m.mu.Lock()
	m.peer, m.online = hubPeer, true
	m.info.Home = "/home/u"
	m.info.ClaudeVersion = "2.1.0"
	m.sessions = []proto.Session{
		{SessionID: "conv-1", Launcher: "synth-fixed-claude", Assistant: true, Cwd: "/home/u/.persona/assistant"},
	}
	m.mu.Unlock()

	connectAssistant(t, h)
	mux := h.routes()

	fixedBody, _ := json.Marshal(proto.ChannelConfig{
		DisplayName: "Synth Fixed",
		BaseURL:     "https://fixed.example.com/v1",
		APIKey:      "test-fixed-key",
		Endpoints:   []proto.ChannelEndpoint{{Protocol: proto.ProtocolAnthropicMessages}},
		Models: []proto.ChannelModel{
			{Canonical: "synth-alpha", Name: "Synth Alpha", Efforts: []string{"low", "high"}},
			{Canonical: "synth-beta", Name: "Synth Beta", Efforts: []string{"medium"}},
		},
		ModelPolicy: &proto.ModelPolicy{Mode: proto.ModelPolicyFixed},
	})
	if code, out := call(t, mux, http.MethodPut, "/api/v1/execution/channels/synth-fixed", h.cfg.Token, string(fixedBody)); code != http.StatusOK {
		t.Fatalf("save fixed channel: %d %v", code, out)
	}

	passBody, _ := json.Marshal(proto.ChannelConfig{
		DisplayName: "Synth Passthrough",
		BaseURL:     "https://pass.example.com/v1",
		APIKey:      "test-pass-key",
		Endpoints:   []proto.ChannelEndpoint{{Protocol: proto.ProtocolAnthropicMessages}},
		Models: []proto.ChannelModel{
			{Canonical: "synth-rec", Name: "Synth Rec", Efforts: []string{"low", "medium", "high"}},
		},
		ModelPolicy: &proto.ModelPolicy{Mode: proto.ModelPolicyPassthrough},
	})
	if code, out := call(t, mux, http.MethodPut, "/api/v1/execution/channels/synth-pass", h.cfg.Token, string(passBody)); code != http.StatusOK {
		t.Fatalf("save passthrough channel: %d %v", code, out)
	}

	return h, mux, &starts
}

func TestStartModelPolicyAndLauncherRefusals(t *testing.T) {
	h, mux, starts := setupModelPolicyHub(t)

	t.Run("launcher model endpoints expose model_policy", func(t *testing.T) {
		for path, want := range map[string]string{
			"/api/v1/machines/box/launchers/synth-fixed-claude/models":          string(proto.ModelPolicyFixed),
			"/api/v1/model-config/providers/launcher.synth-fixed-claude/models": string(proto.ModelPolicyFixed),
			"/api/v1/machines/box/launchers/synth-pass-claude/models":           string(proto.ModelPolicyPassthrough),
			"/api/v1/model-config/providers/launcher.synth-pass-claude/models":  string(proto.ModelPolicyPassthrough),
		} {
			code, out := call(t, mux, http.MethodGet, path, h.cfg.Token, "")
			if code != http.StatusOK || out["model_policy"] != want {
				t.Fatalf("GET %s = %d %v, want model_policy=%q", path, code, out, want)
			}
		}
	})

	t.Run("assistant conversation start rejects fixed-channel unlisted model with available_models", func(t *testing.T) {
		before := starts.Load()
		code, out := call(t, mux, http.MethodPost, "/api/v1/assistant/conversations", h.cfg.Token,
			`{"purpose":"lark.agent","machine_id":"box","launcher":"synth-fixed-claude","model":"synth-missing","prompt":"hello"}`)
		if code != http.StatusConflict || out["code"] != proto.CodeModelNotOffered {
			t.Fatalf("fixed unlisted start = %d %v", code, out)
		}
		if out["launcher"] != "synth-fixed-claude" || out["model"] != "synth-missing" {
			t.Fatalf("expected launcher/model metadata, got %v", out)
		}
		avail := stringSlice(out["available_models"])
		if !slices.Equal(avail, []string{"synth-alpha", "synth-beta"}) {
			t.Fatalf("available_models = %v, want [synth-alpha synth-beta]", avail)
		}
		if starts.Load() != before {
			t.Fatalf("node start RPC must not run when model is refused")
		}
	})

	t.Run("assistant conversation start accepts listed model, empty model, and passthrough custom model", func(t *testing.T) {
		for _, body := range []string{
			`{"purpose":"lark.agent","machine_id":"box","launcher":"synth-fixed-claude","model":"synth-alpha","prompt":"hello"}`,
			`{"purpose":"lark.agent","machine_id":"box","launcher":"synth-fixed-claude","prompt":"hello"}`,
			`{"purpose":"lark.agent","machine_id":"box","launcher":"synth-pass-claude","model":"synth-custom-99","prompt":"hello"}`,
		} {
			code, out := call(t, mux, http.MethodPost, "/api/v1/assistant/conversations", h.cfg.Token, body)
			if code != http.StatusOK {
				t.Fatalf("POST /assistant/conversations %s = %d %v", body, code, out)
			}
		}
	})

	t.Run("assistant conversation start rejects nonexistent launcher with launcher_missing and available_launchers", func(t *testing.T) {
		before := starts.Load()
		code, out := call(t, mux, http.MethodPost, "/api/v1/assistant/conversations", h.cfg.Token,
			`{"purpose":"lark.agent","machine_id":"box","launcher":"no-such-launcher","model":"synth-alpha","prompt":"hello"}`)
		if code != http.StatusConflict || out["code"] != proto.CodeLauncherMissing {
			t.Fatalf("missing launcher start = %d %v", code, out)
		}
		if out["launcher"] != "no-such-launcher" {
			t.Fatalf("launcher = %v, want no-such-launcher", out["launcher"])
		}
		avail := stringSlice(out["available_launchers"])
		if !slices.Contains(avail, "synth-fixed-claude") || !slices.Contains(avail, "claude") {
			t.Fatalf("available_launchers = %v, want managed and builtin launchers", avail)
		}
		if starts.Load() != before {
			t.Fatalf("node start RPC must not run for nonexistent launcher")
		}
	})

	t.Run("direct session start rejects fixed unlisted model and missing launcher without affecting passthrough or default", func(t *testing.T) {
		code, out := call(t, mux, http.MethodPost, "/api/v1/sessions", h.cfg.Token,
			`{"machine_id":"box","launcher":"synth-fixed-claude","model":"synth-missing","prompt":"hello"}`)
		if code != http.StatusConflict || out["code"] != proto.CodeModelNotOffered {
			t.Fatalf("POST /sessions fixed unlisted = %d %v", code, out)
		}
		if avail := stringSlice(out["available_models"]); !slices.Equal(avail, []string{"synth-alpha", "synth-beta"}) {
			t.Fatalf("POST /sessions available_models = %v", avail)
		}

		code, out = call(t, mux, http.MethodPost, "/api/v1/sessions", h.cfg.Token,
			`{"machine_id":"box","launcher":"no-such-launcher","prompt":"hello"}`)
		if code != http.StatusConflict || out["code"] != proto.CodeLauncherMissing {
			t.Fatalf("POST /sessions missing launcher = %d %v", code, out)
		}
		if avail := stringSlice(out["available_launchers"]); !slices.Contains(avail, "synth-fixed-claude") {
			t.Fatalf("POST /sessions available_launchers = %v", avail)
		}

		for _, body := range []string{
			`{"machine_id":"box","launcher":"synth-pass-claude","model":"synth-custom-99","prompt":"hello"}`,
			`{"machine_id":"box","launcher":"synth-fixed-claude","prompt":"hello"}`,
		} {
			code, out = call(t, mux, http.MethodPost, "/api/v1/sessions", h.cfg.Token, body)
			if code != http.StatusOK && code != http.StatusCreated {
				t.Fatalf("POST /sessions %s = %d %v", body, code, out)
			}
		}
	})

	t.Run("continuation message rejects explicit fixed-channel unlisted model and missing launcher", func(t *testing.T) {
		code, out := call(t, mux, http.MethodPost, "/api/v1/sessions/box/conv-1/messages", h.cfg.Token,
			`{"text":"hi","launcher":"synth-fixed-claude","model":"synth-missing"}`)
		if code != http.StatusConflict || out["code"] != proto.CodeModelNotOffered {
			t.Fatalf("continuation fixed unlisted = %d %v", code, out)
		}
		code, out = call(t, mux, http.MethodPost, "/api/v1/sessions/box/conv-1/messages", h.cfg.Token,
			`{"text":"hi","launcher":"no-such-launcher"}`)
		if code != http.StatusConflict || out["code"] != proto.CodeLauncherMissing {
			t.Fatalf("continuation missing launcher = %d %v", code, out)
		}
	})
}

func TestEmptyLauncherListDoesNotBlockStartsButEnforcesFixedCatalog(t *testing.T) {
	h, mux, starts := setupModelPolicyHubWithLaunchers(t, []any{})

	// Right after a hub restart, a node may answer an empty launcher list before reporting its shell catalog.
	// Explicit launchers are not refused on an empty list, while fixed-channel catalogs still enforce model_not_offered.
	code, out := call(t, mux, http.MethodPost, "/api/v1/sessions", h.cfg.Token,
		`{"machine_id":"box","launcher":"gateway","prompt":"hello"}`)
	if code != http.StatusOK && code != http.StatusCreated {
		t.Fatalf("POST /sessions with empty launcher list = %d %v, want success", code, out)
	}
	code, out = call(t, mux, http.MethodPost, "/api/v1/assistant/conversations", h.cfg.Token,
		`{"purpose":"lark.agent","machine_id":"box","launcher":"gateway","prompt":"hello"}`)
	if code != http.StatusOK {
		t.Fatalf("POST /assistant/conversations with empty launcher list = %d %v, want 200", code, out)
	}

	before := starts.Load()
	code, out = call(t, mux, http.MethodPost, "/api/v1/assistant/conversations", h.cfg.Token,
		`{"purpose":"lark.agent","machine_id":"box","launcher":"synth-fixed-claude","model":"synth-missing","prompt":"hello"}`)
	if code != http.StatusConflict || out["code"] != proto.CodeModelNotOffered {
		t.Fatalf("assistant start fixed unlisted with empty launcher list = %d %v", code, out)
	}
	if avail := stringSlice(out["available_models"]); !slices.Equal(avail, []string{"synth-alpha", "synth-beta"}) {
		t.Fatalf("available_models = %v, want [synth-alpha synth-beta]", avail)
	}
	code, out = call(t, mux, http.MethodPost, "/api/v1/sessions", h.cfg.Token,
		`{"machine_id":"box","launcher":"synth-fixed-claude","model":"synth-missing","prompt":"hello"}`)
	if code != http.StatusConflict || out["code"] != proto.CodeModelNotOffered {
		t.Fatalf("direct session fixed unlisted with empty launcher list = %d %v", code, out)
	}
	if starts.Load() != before {
		t.Fatalf("node start RPC must not run when fixed-channel model is refused")
	}
}

func stringSlice(v any) []string {
	raw, _ := v.([]any)
	out := make([]string, 0, len(raw))
	for _, x := range raw {
		if s, ok := x.(string); ok {
			out = append(out, s)
		}
	}
	return out
}
