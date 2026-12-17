package orcahost

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/agentexec/termhost/orcahost/orcaisotest"
	"github.com/nwverse/persona/server/internal/agentexec/termhost/orcahost/orcawire"
	"github.com/nwverse/persona/server/internal/orcart"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

const orcaStartHubID = "0d000000-0000-4000-8000-00000000c0de"

type startLocal struct{ BridgeLocal }

func (startLocal) StartID(id string) string               { return id }
func (startLocal) StartPrefix() string                    { return "persona-" }
func (startLocal) Images([]proto.Image) ([]string, error) { return nil, nil }
func (startLocal) NoteChat(orca, agent, provider, title string, tree Worktree, updated int64, now time.Time) (string, string, int64) {
	return orcaStartHubID, title, updated
}

// On an Orca whose agent.launch has no chat surface, a start goes through agentSession.create, its envelope naming no
// fence and its first message in the chat's body.
func TestOrcaBridgeStartCreatesOnAnOlderOrca(t *testing.T) {
	fake := orcaisotest.NewChats(t).Fake
	fake.SetStatus(map[string]any{"capabilities": orcaisotest.ControlsCaps})
	fake.Handle("agentSession.create", func(map[string]any) any { return map[string]any{"ok": true, "value": map[string]any{}} })
	bridge := NewBridge(&Runtime{MetaPath: fake.MetaPath}, nil, startLocal{}, t.Logf)
	params, _ := json.Marshal(map[string]any{"cwd": "/w/app", "prompt": "Fix the flaky test", "launcher": "orca-claude",
		"session_id": orcaStartHubID, "client_msg_id": "m-1"})
	res, err := bridge.start(t.Context(), params)
	if err != nil {
		t.Fatal(err)
	}
	if reply, ok := res.(startSessionReply); !ok || reply.Session.SessionID != orcaStartHubID || !reply.Session.StartedByPersona {
		t.Fatalf("started %v", res)
	}
	creates := fake.Params("agentSession.create")
	if len(creates) != 1 {
		t.Fatalf("creates %v (launches %v)", creates, fake.Params("agent.launch"))
	}
	first, _ := creates[0]["firstMessage"].(map[string]any)
	if creates[0]["agent"] != "claude" || creates[0]["worktree"] != "id:repo::/w/app" || first["clientMessageId"] != "m-1" {
		t.Fatalf("create %v", creates[0])
	}
	if bad := fake.Invalid(); len(bad) > 0 {
		t.Fatalf("Orca's schema refused %v", bad)
	}
}

// #3828: a row blocked by a subagent waiting on the user is blocked, though its main agent works on (it waits for the
// subagent) or has settled: the pane needs the user. A row working only because of its background subagents is not.
func TestOrcaChatSubagentWaitingNeedsYou(t *testing.T) {
	for _, c := range []struct{ row, main, want string }{
		{"blocked", "working", proto.StatusBlocked},
		{"waiting", "done", proto.StatusBlocked},
		{"working", "done", proto.StatusDone},
		{"blocked", "", proto.StatusBlocked},
	} {
		row := orcart.AgentRow{AgentType: "claude", State: c.row}
		if c.main != "" {
			row.MainAgent = &struct {
				State string `json:"state"`
			}{State: c.main}
		}
		if got := orcaChatStatus(row); got != c.want {
			t.Errorf("chat: row %s, main %s: %s, want %s", c.row, c.main, got, c.want)
		}
	}
}

func TestOrcaBridgeWriteErrors(t *testing.T) {
	for _, tc := range []struct {
		err          error
		code, reason string
	}{
		{orcart.ErrNotRunning, "runtime_away", "orca_away"},
		{&orcart.Error{Code: "agent_session_busy", Message: "busy"}, "refused", "orca_refused"},
		{&orcart.Error{Code: "agent_session_operation_unknown"}, "unknown", "orca_unknown"},
	} {
		re, ok := orcaWriteErr(tc.err).(*rpc.Error)
		if !ok || re.Code != tc.code || !strings.Contains(string(re.Data), `"reason":"`+tc.reason+`"`) {
			t.Errorf("%v: %#v", tc.err, orcaWriteErr(tc.err))
		}
	}
}

func TestOrcaBridgeWriteReplay(t *testing.T) {
	// Sent again after all (a node that restarted, its log of sends gone): the same operation, which Orca replays.
	bridge := NewBridge(nil, nil, nil, t.Logf)
	if a1, a2 := bridge.write(orcaisotest.ChatID, "k"), bridge.write(orcaisotest.ChatID, "k"); a1.OperationID != a2.OperationID {
		t.Errorf("operation ids %s / %s", a1.OperationID, a2.OperationID)
	}
	if bridge.write(orcaisotest.ChatID, "").OperationID == bridge.write(orcaisotest.ChatID, "").OperationID {
		t.Error("unkeyed writes share an operation id")
	}
}

func TestOrcaBridgeUnsupportedModes(t *testing.T) {
	row := &orcawire.SessionRow{}
	orcaControls(row, "pi", &orcart.Options{InteractionMode: ""}, nil)
	if row.Capabilities.PermissionModes != nil {
		t.Fatalf("pi offered %v", row.Capabilities.PermissionModes)
	}
}

func TestOrcaBridgeMissingLaunchSupport(t *testing.T) {
	if ls := orcaLaunchers([]string{"claude"}, nil, nil, 200); ls != nil {
		t.Fatalf("launchers of an Orca not running: %v", ls)
	}
	for _, code := range []string{"agent_launch_unsupported", "method_not_found"} {
		re, ok := orcaStartErr(&orcart.Error{Code: code}, "claude").(*rpc.Error)
		if !ok || !strings.Contains(string(re.Data), `"reason":"orca_start_unsupported"`) {
			t.Errorf("%s: %#v", code, orcaStartErr(&orcart.Error{Code: code}, "claude"))
		}
	}
}
