package integration_test

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/compat"
	"github.com/nwverse/persona/server/internal/node"
	"github.com/nwverse/persona/server/internal/noderunner"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

func TestMain(m *testing.M) {
	if len(os.Args) > 1 && os.Args[1] == "runner" {
		if err := noderunner.Command(context.Background(), os.Args[2:], "fixture"); err != nil {
			os.Exit(1)
		}
		os.Exit(0)
	}
	if os.Getenv("PERSONA_NODE_TEST_ENV_CLEAN") == "" {
		_, legacyHome := compat.EnvNames("PERSONA_HOME")
		for _, k := range []string{
			"PERSONA_HOME", legacyHome, "PERSONA_AGENT", "PERSONA_ASSISTANT", "PERSONA_CURSOR_HOME",
			"PERSONA_SKILLS_DIR", "PERSONA_PLUGIN_SKILLS_DIR",
			"HERDR_SOCKET_PATH", "HERDR_SESSION", "CLAUDE_CONFIG_DIR", "CODEX_HOME", "ANTHROPIC_BASE_URL",
			"PERSONA_MANAGED_LAUNCHER_SETTINGS", "PERSONA_MANAGED_LAUNCHER_CONFIG",
			"XDG_CONFIG_HOME", "XDG_DATA_HOME", "XDG_CACHE_HOME", "ZDOTDIR",
		} {
			_ = os.Unsetenv(k)
		}
		_ = os.Setenv("PERSONA_NODE_TEST_ENV_CLEAN", "1")
	}
	os.Exit(m.Run())
}

type fakeHubHarness struct {
	t        *testing.T
	home     string
	cwd      string
	node     *node.Node
	peer     *rpc.Peer
	cancel   context.CancelFunc
	serveErr chan error

	mu              sync.Mutex
	supervisionRole assistantwire.SupervisionRole
	supervisionText string
	sessions        map[string]proto.Session
	sessionUpdated  chan struct{}
}

func newFakeClaudeHarness(t *testing.T, script string) *fakeHubHarness {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("POSIX shell fake claude script")
	}
	home, err := os.MkdirTemp("", "sl")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(home) })
	binDir := filepath.Join(home, ".local", "bin")
	if err := os.MkdirAll(binDir, 0o700); err != nil {
		t.Fatal(err)
	}
	claudePath := filepath.Join(binDir, "claude")
	if err := os.WriteFile(claudePath, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	cwd := filepath.Join(home, ".persona", "assistant")
	if err := os.MkdirAll(cwd, 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", home)
	t.Setenv("SHELL", "/bin/sh")
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+"/bin"+string(os.PathListSeparator)+"/usr/bin")
	t.Setenv("PERSONA_SKILLS_DIR", filepath.Join(home, "skills"))
	t.Setenv("PERSONA_PLUGIN_SKILLS_DIR", filepath.Join(home, "plugin-skills"))

	n, err := node.New("0.15.0-test")
	if err != nil {
		t.Fatalf("node.New: %v", err)
	}

	cNode, cHub := net.Pipe()
	ctx, cancel := context.WithCancel(context.Background())
	serveErr := make(chan error, 1)
	go func() {
		serveErr <- n.Serve(ctx, cNode, cNode, nil)
	}()

	h := &fakeHubHarness{
		t:               t,
		home:            home,
		cwd:             cwd,
		node:            n,
		peer:            rpc.New("hub", cHub),
		cancel:          cancel,
		serveErr:        serveErr,
		supervisionRole: assistantwire.SupervisionRoleMain,
		supervisionText: "policy-v1",
		sessions:        map[string]proto.Session{},
		sessionUpdated:  make(chan struct{}),
	}

	h.peer.OnRequest = func(_ context.Context, method string, _ json.RawMessage) (any, error) {
		switch method {
		case "assistant.model":
			h.mu.Lock()
			role, text := h.supervisionRole, h.supervisionText
			h.mu.Unlock()
			return map[string]any{
				"launcher":                 "claude",
				"origin":                   "user",
				"origin_known":             true,
				"supervision_role":         role,
				"supervision_role_known":   true,
				"supervision_instructions": text,
				"supervision_resolved":     true,
			}, nil
		case "assistant.context":
			return map[string]any{"context": ""}, nil
		case "assistant.state.get":
			return map[string]any{"states": map[string]any{}}, nil
		case "assistant.state.set", "assistant.context.ack", "mcp.tools":
			return map[string]any{"ok": true, "tools": []any{}}, nil
		default:
			return map[string]any{"ok": true}, nil
		}
	}
	h.peer.OnEvent = func(method string, params json.RawMessage) {
		if method != "sessions.changed" {
			return
		}
		var payload struct {
			Sessions []proto.Session `json:"sessions"`
		}
		if json.Unmarshal(params, &payload) != nil {
			return
		}
		h.mu.Lock()
		next := make(map[string]proto.Session, len(payload.Sessions))
		for _, s := range payload.Sessions {
			next[s.SessionID] = s
		}
		h.sessions = next
		close(h.sessionUpdated)
		h.sessionUpdated = make(chan struct{})
		h.mu.Unlock()
	}

	hubDone := make(chan struct{})
	go func() {
		defer close(hubDone)
		_ = h.peer.Serve(ctx, cHub)
	}()

	t.Cleanup(func() {
		cancel()
		_ = cHub.Close()
		_ = cNode.Close()
		select {
		case <-serveErr:
		case <-time.After(10 * time.Second):
		}
		select {
		case <-hubDone:
		case <-time.After(5 * time.Second):
		}
	})

	callCtx, callCancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer callCancel()
	if err := h.peer.Call(callCtx, "node.configure", map[string]any{
		"machine_id": "test-box",
		"manager_id": "assistant",
		"engines":    []string{},
	}, nil); err != nil {
		t.Fatalf("node.configure: %v", err)
	}
	return h
}

func (h *fakeHubHarness) call(method string, params, out any) error {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	return h.peer.Call(ctx, method, params, out)
}

func (h *fakeHubHarness) waitForSession(t *testing.T, desc, sid string, timeout time.Duration, pred func(proto.Session) bool) proto.Session {
	t.Helper()
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	for {
		h.mu.Lock()
		s, ok := h.sessions[sid]
		ch := h.sessionUpdated
		h.mu.Unlock()
		if ok && pred(s) {
			return s
		}
		select {
		case <-ch:
		case <-timer.C:
			t.Fatalf("timed out waiting for %s (last row present=%v status=%q bg=%d subagents=%d)", desc, ok, s.Status, len(s.Background), len(s.Subagents))
		}
	}
}

func waitUntil(t *testing.T, desc string, timeout time.Duration, cond func() bool) {
	t.Helper()
	if cond() {
		return
	}
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	tick := time.NewTicker(25 * time.Millisecond)
	defer tick.Stop()
	for {
		select {
		case <-tick.C:
			if cond() {
				return
			}
		case <-timer.C:
			if cond() {
				return
			}
			t.Fatalf("timed out waiting for %s", desc)
		}
	}
}

// TestHeadlessSubagentsSurviveTurnEndAndDeliverArtifacts reproduces #29494 end to end:
// a headless `claude -p` turn launches background subagents (emitting task_started
// without background_tasks_changed, plus unfinished subagent meta files on disk) and
// ends its turn normally while an impossible-usage entry triggers checkTurnUsage(p, false)
// at turn end. While the background subagents are running, checkTurnUsage(false),
// supervise_round, role-change send, and restore_model must all leave the live process
// intact so the background workers finish writing their output artifacts; once they
// complete, the process becomes idle.
func TestHeadlessSubagentsSurviveTurnEndAndDeliverArtifacts(t *testing.T) {
	script := `#!/bin/sh
set -eu
SID=""
while [ "$#" -gt 0 ]; do
  case "$1" in
    --version) echo "2.1.332 (Claude Code)"; exit 0 ;;
    --session-id|--resume) SID="$2"; shift 2 ;;
    *) shift ;;
  esac
done

PROJ="$HOME/.claude/projects/test-proj"
mkdir -p "$PROJ/$SID/subagents"
TRANSCRIPT="$PROJ/$SID.jsonl"
OUT="$PWD/out"
mkdir -p "$OUT"
GATE="$PWD/.finish-subagents"
PIDFILE="$PWD/.claude.pid"
echo "$$" > "$PIDFILE"

cat > "$TRANSCRIPT" <<'EOF'
{"type":"user","uuid":"u1","parentUuid":null,"version":"2.1.332","message":{"role":"user","content":"dispatch subagents"}}
{"type":"assistant","uuid":"a1","parentUuid":"u1","version":"2.1.332","message":{"id":"msg_1","role":"assistant","model":"claude-sonnet-4-6","stop_reason":"end_turn","content":[{"type":"text","text":"dispatched"}],"usage":{"input_tokens":1706464,"cache_creation_input_tokens":0,"cache_read_input_tokens":0,"output_tokens":20}}}
{"type":"assistant","uuid":"r1","parentUuid":"a1","version":"2.1.332","isApiErrorMessage":true,"message":{"role":"assistant","model":"<synthetic>","content":[{"type":"text","text":"Prompt is too long"}],"usage":{"input_tokens":0,"output_tokens":0}}}
{"type":"system","subtype":"model_refusal_fallback","originalModel":"claude-opus-4-6","fallbackModel":"claude-sonnet-4-6","raw":"fallback-1"}
EOF

printf '{"type":"system","subtype":"init","session_id":"%s","claude_code_version":"2.1.332","tools":["Agent","Bash"]}\n' "$SID"

while IFS= read -r line; do
  case "$line" in
    *'"type":"control_request"'*)
      REQ=$(printf '%s' "$line" | sed -n 's/.*"request_id":"\([^"]*\)".*/\1/p')
      printf '{"type":"control_response","response":{"subtype":"success","request_id":"%s"}}\n' "$REQ"
      ;;
    *'"type":"user"'*)
      if [ ! -f "$PWD/.spawned" ]; then
        touch "$PWD/.spawned"
        cat > "$PROJ/$SID/subagents/agent-sub1.meta.json" <<'EOF'
{"agentType":"general-purpose","description":"worker 1","toolUseId":"tu_1","requestShape":"background"}
EOF
        cat > "$PROJ/$SID/subagents/agent-sub2.meta.json" <<'EOF'
{"agentType":"general-purpose","description":"worker 2","toolUseId":"tu_2","requestShape":"background"}
EOF
        # Emit task_started for both background local_agent subagents WITHOUT background_tasks_changed.
        printf '{"type":"system","subtype":"task_started","task_id":"sub1","task_type":"local_agent","description":"worker 1","is_backgrounded":true}\n'
        printf '{"type":"system","subtype":"task_started","task_id":"sub2","task_type":"local_agent","description":"worker 2","is_backgrounded":true}\n'

        # Spawn a background child process that waits for the test gate and writes both artifacts.
        (
          while [ ! -f "$GATE" ]; do sleep 0.05; done
          printf '{"worker":1,"status":"ok"}\n' > "$OUT/worker-1.json"
          printf '{"worker":2,"status":"ok"}\n' > "$OUT/worker-2.json"
          cat > "$PROJ/$SID/subagents/agent-sub1.meta.json" <<'EOF'
{"agentType":"general-purpose","description":"worker 1","toolUseId":"tu_1","requestShape":"background","finished":true}
EOF
          cat > "$PROJ/$SID/subagents/agent-sub2.meta.json" <<'EOF'
{"agentType":"general-purpose","description":"worker 2","toolUseId":"tu_2","requestShape":"background","finished":true}
EOF
          printf '{"type":"system","subtype":"task_notification","task_id":"sub1","status":"completed"}\n'
          printf '{"type":"system","subtype":"task_notification","task_id":"sub2","status":"completed"}\n'
        ) &

        # End the parent turn normally while impossible usage in the transcript exercises checkTurnUsage(p, tooLong=false).
        printf '{"type":"result","subtype":"success","is_error":false,"result":"dispatched","session_id":"%s"}\n' "$SID"
        touch "$PWD/.turn-ended"
      else
        printf '{"type":"result","subtype":"success","is_error":false,"result":"ok","session_id":"%s"}\n' "$SID"
      fi
      ;;
  esac
done
`

	h := newFakeClaudeHarness(t, script)

	var sendRes struct {
		SessionID string `json:"session_id"`
	}
	if err := h.call("assistant.send", map[string]any{
		"cwd":                      h.cwd,
		"launcher":                 "claude",
		"text":                     "dispatch 2 background workers",
		"supervision_role":         string(assistantwire.SupervisionRoleMain),
		"supervision_instructions": "policy-v1",
	}, &sendRes); err != nil {
		t.Fatalf("initial assistant.send: %v", err)
	}
	sid := sendRes.SessionID
	if sid == "" {
		t.Fatal("expected non-empty session_id")
	}

	// Wait until the parent turn has ended, readAssistant pushed sessions.changed,
	// and checkTurnUsage repaired the impossible usage in place.
	h.waitForSession(t, "parent turn done", sid, 10*time.Second, func(s proto.Session) bool {
		return s.Status == proto.StatusDone
	})
	transcriptPath := filepath.Join(h.home, ".claude", "projects", "test-proj", sid+".jsonl")
	waitUntil(t, "checkTurnUsage repaired impossible usage", 10*time.Second, func() bool {
		b, err := os.ReadFile(transcriptPath)
		return err == nil && !strings.Contains(string(b), "1706464")
	})

	pidBeforeBytes, err := os.ReadFile(filepath.Join(h.cwd, ".claude.pid"))
	if err != nil {
		t.Fatalf("read pid file: %v", err)
	}
	pidBefore := strings.TrimSpace(string(pidBeforeBytes))

	// 1. supervise_round while background subagents run MUST keep the process ("busy"), never stopSettled.
	var roundRes struct {
		Context string `json:"context"`
		Why     string `json:"why"`
	}
	if err := h.call("assistant.send", map[string]any{
		"session_id":      sid,
		"cwd":             h.cwd,
		"launcher":        "claude",
		"text":            "supervision check",
		"supervise_round": true,
	}, &roundRes); err != nil {
		t.Fatalf("supervise_round send: %v", err)
	}
	if roundRes.Context != "kept" || roundRes.Why != "busy" {
		t.Fatalf("supervise_round = %+v, want kept/busy while background subagents run", roundRes)
	}
	h.waitForSession(t, "supervision check turn done", sid, 10*time.Second, func(s proto.Session) bool {
		return s.Status == proto.StatusDone
	})

	// 2. Role change while background subagents run MUST be refused with conversation_busy, never restart.
	h.mu.Lock()
	h.supervisionRole = assistantwire.SupervisionRoleSide
	h.supervisionText = "side-policy"
	h.mu.Unlock()
	err = h.call("assistant.send", map[string]any{
		"session_id":               sid,
		"cwd":                      h.cwd,
		"launcher":                 "claude",
		"text":                     "role switch while subagents run",
		"supervision_role":         string(assistantwire.SupervisionRoleSide),
		"supervision_instructions": "side-policy",
	}, nil)
	var rpcErr *rpc.Error
	if !errors.As(err, &rpcErr) || rpcErr.Code != assistantwire.CodeConversationBusy {
		t.Fatalf("role-change send err = %v, want %s refusal", err, assistantwire.CodeConversationBusy)
	}

	// 3. session.restore_model while background subagents run MUST be refused with restore_busy.
	err = h.call("session.restore_model", map[string]any{"session_id": sid}, nil)
	var restoreErr *rpc.Error
	if !errors.As(err, &restoreErr) || restoreErr.Code != "restore_busy" {
		t.Fatalf("session.restore_model err = %v, want restore_busy refusal", err)
	}

	// 4. Verify the exact same claude process is still alive (was never killed/restarted).
	pidDuringBytes, err := os.ReadFile(filepath.Join(h.cwd, ".claude.pid"))
	if err != nil || strings.TrimSpace(string(pidDuringBytes)) != pidBefore {
		t.Fatalf("claude process was restarted while subagents ran: before=%s during=%s err=%v", pidBefore, strings.TrimSpace(string(pidDuringBytes)), err)
	}

	// 5. Release the background subagents and verify both output artifacts land intact on disk.
	if err := os.WriteFile(filepath.Join(h.cwd, ".finish-subagents"), []byte("go\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"worker-1.json", "worker-2.json"} {
		outPath := filepath.Join(h.cwd, "out", name)
		waitUntil(t, "artifact "+name, 10*time.Second, func() bool {
			b, err := os.ReadFile(outPath)
			return err == nil && strings.Contains(string(b), `"status":"ok"`)
		})
	}

	// 6. Once subagents finish and emit task_notification, the process is no longer busy and
	// role-change send can safely recycle it.
	h.waitForSession(t, "subagents cleared", sid, 10*time.Second, func(s proto.Session) bool {
		return s.Status == proto.StatusDone && len(s.Background) == 0
	})
	waitUntil(t, "role-change send succeeds after subagents finish", 10*time.Second, func() bool {
		err := h.call("assistant.send", map[string]any{
			"session_id":               sid,
			"cwd":                      h.cwd,
			"launcher":                 "claude",
			"text":                     "after subagents completed",
			"supervision_role":         string(assistantwire.SupervisionRoleSide),
			"supervision_instructions": "side-policy",
		}, nil)
		return err == nil
	})
}

// TestShellOnlySnapshotDoesNotDropSubagentsOnTurnEnd verifies that a shell-only
// empty background_tasks_changed snapshot emitted after task_started does not
// clear active background subagent protection at turn end.
func TestShellOnlySnapshotDoesNotDropSubagentsOnTurnEnd(t *testing.T) {
	script := `#!/bin/sh
set -eu
SID=""
while [ "$#" -gt 0 ]; do
  case "$1" in
    --version) echo "2.1.332 (Claude Code)"; exit 0 ;;
    --session-id|--resume) SID="$2"; shift 2 ;;
    *) shift ;;
  esac
done
PROJ="$HOME/.claude/projects/test-proj"
mkdir -p "$PROJ"
cat > "$PROJ/$SID.jsonl" <<'EOF'
{"type":"user","uuid":"u1","parentUuid":null,"version":"2.1.332","message":{"role":"user","content":"start"}}
{"type":"assistant","uuid":"a1","parentUuid":"u1","version":"2.1.332","message":{"id":"msg_1","role":"assistant","model":"claude-sonnet-4-6","stop_reason":"end_turn","content":[{"type":"text","text":"started"}],"usage":{"input_tokens":50,"output_tokens":10}}}
EOF
GATE="$PWD/.finish-sub"
printf '{"type":"system","subtype":"init","session_id":"%s","claude_code_version":"2.1.332","tools":["Agent"]}\n' "$SID"
while IFS= read -r line; do
  case "$line" in
    *'"type":"control_request"'*)
      REQ=$(printf '%s' "$line" | sed -n 's/.*"request_id":"\([^"]*\)".*/\1/p')
      printf '{"type":"control_response","response":{"subtype":"success","request_id":"%s"}}\n' "$REQ"
      ;;
    *'"type":"user"'*)
      if [ ! -f "$PWD/.spawned" ]; then
        touch "$PWD/.spawned"
        printf '{"type":"system","subtype":"task_started","task_id":"ag-only","task_type":"local_agent","description":"review worker","is_backgrounded":true}\n'
        printf '{"type":"system","subtype":"background_tasks_changed","tasks":[]}\n'
        (
          while [ ! -f "$GATE" ]; do sleep 0.05; done
          printf '{"type":"system","subtype":"task_notification","task_id":"ag-only","status":"completed"}\n'
        ) &
        printf '{"type":"result","subtype":"success","is_error":false,"result":"dispatched","session_id":"%s"}\n' "$SID"
      else
        printf '{"type":"result","subtype":"success","is_error":false,"result":"ok","session_id":"%s"}\n' "$SID"
        touch "$PWD/.turn2-ended"
      fi
      ;;
  esac
done
`
	h := newFakeClaudeHarness(t, script)
	var sendRes struct {
		SessionID string `json:"session_id"`
	}
	if err := h.call("assistant.send", map[string]any{
		"cwd":      h.cwd,
		"launcher": "claude",
		"text":     "launch review worker",
	}, &sendRes); err != nil {
		t.Fatalf("assistant.send: %v", err)
	}
	sid := sendRes.SessionID
	h.waitForSession(t, "turn 1 done with stream subagent", sid, 10*time.Second, func(s proto.Session) bool {
		return s.Status == proto.StatusDone && len(s.Background) == 1
	})

	var roundRes struct {
		Context string `json:"context"`
		Why     string `json:"why"`
	}
	if err := h.call("assistant.send", map[string]any{
		"session_id":      sid,
		"cwd":             h.cwd,
		"launcher":        "claude",
		"text":            "round during review worker",
		"supervise_round": true,
	}, &roundRes); err != nil {
		t.Fatalf("supervise_round: %v", err)
	}
	if roundRes.Context != "kept" || roundRes.Why != "busy" {
		t.Fatalf("supervise_round = %+v, want kept/busy despite shell-only empty snapshot", roundRes)
	}
	waitUntil(t, "turn 2 ended", 10*time.Second, func() bool {
		_, err := os.Stat(filepath.Join(h.cwd, ".turn2-ended"))
		return err == nil
	})
	h.waitForSession(t, "turn 2 done", sid, 10*time.Second, func(s proto.Session) bool {
		return s.Status == proto.StatusDone
	})

	if err := os.WriteFile(filepath.Join(h.cwd, ".finish-sub"), []byte("done\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	h.waitForSession(t, "review worker cleared", sid, 10*time.Second, func(s proto.Session) bool {
		return s.Status == proto.StatusDone && len(s.Background) == 0
	})

	// stopSettled internally waits out assistantSettle once the process is idle.
	var afterRes struct {
		Context string `json:"context"`
		Why     string `json:"why"`
	}
	if err := h.call("assistant.send", map[string]any{
		"session_id":      sid,
		"cwd":             h.cwd,
		"launcher":        "claude",
		"text":            "round after review worker completed",
		"supervise_round": true,
	}, &afterRes); err != nil {
		t.Fatalf("supervise_round after completion: %v", err)
	}
	if afterRes.Context != "fresh" {
		t.Fatalf("supervise_round after completion = %+v, want fresh", afterRes)
	}
}

// TestOnDiskRunningSubagentProtectsProcessWithoutStreamEvents verifies the on-disk
// safety net: even if Claude emits neither background_tasks_changed nor task_started,
// an unfinished recent agent-*.meta.json on disk prevents supervise_round from
// killing the process until the subagent finishes.
func TestOnDiskRunningSubagentProtectsProcessWithoutStreamEvents(t *testing.T) {
	script := `#!/bin/sh
set -eu
SID=""
while [ "$#" -gt 0 ]; do
  case "$1" in
    --version) echo "2.1.332 (Claude Code)"; exit 0 ;;
    --session-id|--resume) SID="$2"; shift 2 ;;
    *) shift ;;
  esac
done
PROJ="$HOME/.claude/projects/test-proj"
mkdir -p "$PROJ/$SID/subagents"
cat > "$PROJ/$SID.jsonl" <<'EOF'
{"type":"user","uuid":"u1","parentUuid":null,"version":"2.1.332","message":{"role":"user","content":"start"}}
{"type":"assistant","uuid":"a1","parentUuid":"u1","version":"2.1.332","message":{"id":"msg_1","role":"assistant","model":"claude-sonnet-4-6","stop_reason":"end_turn","content":[{"type":"text","text":"started"}],"usage":{"input_tokens":50,"output_tokens":10}}}
EOF
printf '{"type":"system","subtype":"init","session_id":"%s","claude_code_version":"2.1.332","tools":["Agent"]}\n' "$SID"
while IFS= read -r line; do
  case "$line" in
    *'"type":"control_request"'*)
      REQ=$(printf '%s' "$line" | sed -n 's/.*"request_id":"\([^"]*\)".*/\1/p')
      printf '{"type":"control_response","response":{"subtype":"success","request_id":"%s"}}\n' "$REQ"
      ;;
    *'"type":"user"'*)
      if [ ! -f "$PWD/.spawned" ]; then
        touch "$PWD/.spawned"
        cat > "$PROJ/$SID/subagents/agent-disk1.meta.json" <<'EOF'
{"agentType":"general-purpose","description":"disk only worker","toolUseId":"tu_disk","requestShape":"background"}
EOF
        printf '{"type":"result","subtype":"success","is_error":false,"result":"done","session_id":"%s"}\n' "$SID"
      else
        printf '{"type":"result","subtype":"success","is_error":false,"result":"done","session_id":"%s"}\n' "$SID"
        touch "$PWD/.turn2-ended"
      fi
      ;;
  esac
done
`
	h := newFakeClaudeHarness(t, script)
	var sendRes struct {
		SessionID string `json:"session_id"`
	}
	if err := h.call("assistant.send", map[string]any{
		"cwd":      h.cwd,
		"launcher": "claude",
		"text":     "start disk-only subagent",
	}, &sendRes); err != nil {
		t.Fatalf("assistant.send: %v", err)
	}
	sid := sendRes.SessionID
	h.waitForSession(t, "turn 1 done", sid, 10*time.Second, func(s proto.Session) bool {
		return s.Status == proto.StatusDone
	})

	// supervise_round MUST see the unfinished on-disk subagent and keep the live process.
	var roundRes struct {
		Context string `json:"context"`
		Why     string `json:"why"`
	}
	if err := h.call("assistant.send", map[string]any{
		"session_id":      sid,
		"cwd":             h.cwd,
		"launcher":        "claude",
		"text":            "check round",
		"supervise_round": true,
	}, &roundRes); err != nil {
		t.Fatalf("supervise_round: %v", err)
	}
	if roundRes.Context != "kept" || roundRes.Why != "busy" {
		t.Fatalf("supervise_round = %+v, want kept/busy while on-disk subagent is unfinished", roundRes)
	}
	waitUntil(t, "turn 2 ended", 10*time.Second, func() bool {
		_, err := os.Stat(filepath.Join(h.cwd, ".turn2-ended"))
		return err == nil
	})
	h.waitForSession(t, "turn 2 done", sid, 10*time.Second, func(s proto.Session) bool {
		return s.Status == proto.StatusDone
	})

	// Mark the on-disk subagent finished; stopSettled now waits out assistantSettle and starts fresh.
	metaPath := filepath.Join(h.home, ".claude", "projects", "test-proj", sid, "subagents", "agent-disk1.meta.json")
	if err := os.WriteFile(metaPath, []byte(`{"agentType":"general-purpose","description":"disk only worker","toolUseId":"tu_disk","requestShape":"background","finished":true}`), 0o600); err != nil {
		t.Fatal(err)
	}

	var afterRes struct {
		Context string `json:"context"`
		Why     string `json:"why"`
	}
	if err := h.call("assistant.send", map[string]any{
		"session_id":      sid,
		"cwd":             h.cwd,
		"launcher":        "claude",
		"text":            "round after finish",
		"supervise_round": true,
	}, &afterRes); err != nil {
		t.Fatalf("supervise_round after finish: %v", err)
	}
	if afterRes.Context != "fresh" {
		t.Fatalf("supervise_round after subagent finished = %+v, want fresh", afterRes)
	}
}

// TestTooLongRepairStillRetriesWithBackgroundTasks verifies that when a turn is
// rejected with "Prompt is too long" due to an impossible usage entry, checkTurnUsage
// still recycles the process and resends the refused message even if background tasks
// were reported, so the user's message is never left stuck.
func TestTooLongRepairStillRetriesWithBackgroundTasks(t *testing.T) {
	script := `#!/bin/sh
set -eu
SID=""
while [ "$#" -gt 0 ]; do
  case "$1" in
    --version) echo "2.1.332 (Claude Code)"; exit 0 ;;
    --session-id|--resume) SID="$2"; shift 2 ;;
    *) shift ;;
  esac
done

PROJ="${CLAUDE_CONFIG_DIR:-$HOME/.claude}/projects/test-proj"
mkdir -p "$PROJ"
TRANSCRIPT="$PROJ/$SID.jsonl"
printf '%s\n' "$$" >> "$PWD/.pids"

if [ ! -f "$TRANSCRIPT" ]; then
  cat > "$TRANSCRIPT" <<'EOF'
{"type":"user","uuid":"u1","parentUuid":null,"version":"2.1.332","message":{"role":"user","content":"hello"}}
{"type":"assistant","uuid":"a1","parentUuid":"u1","version":"2.1.332","message":{"id":"msg_1","role":"assistant","model":"claude-sonnet-4-6","stop_reason":"end_turn","content":[{"type":"text","text":"reply"}],"usage":{"input_tokens":1706464,"cache_creation_input_tokens":0,"cache_read_input_tokens":0,"output_tokens":20}}}
{"type":"assistant","uuid":"r1","parentUuid":"a1","version":"2.1.332","isApiErrorMessage":true,"message":{"role":"assistant","model":"<synthetic>","content":[{"type":"text","text":"Prompt is too long"}],"usage":{"input_tokens":0,"output_tokens":0}}}
EOF
fi

printf '{"type":"system","subtype":"init","session_id":"%s","claude_code_version":"2.1.332","tools":["Bash"]}\n' "$SID"

while IFS= read -r line; do
  case "$line" in
    *'"type":"control_request"'*)
      REQ=$(printf '%s' "$line" | sed -n 's/.*"request_id":"\([^"]*\)".*/\1/p')
      printf '{"type":"control_response","response":{"subtype":"success","request_id":"%s"}}\n' "$REQ"
      ;;
    *'"type":"user"'*)
      if [ ! -f "$PWD/.first-refused" ]; then
        touch "$PWD/.first-refused"
        printf '{"type":"system","subtype":"task_started","task_id":"bg1","task_type":"local_bash","description":"dev server","is_backgrounded":true}\n'
        printf '{"type":"result","subtype":"error_during_execution","is_error":true,"result":"Prompt is too long","session_id":"%s"}\n' "$SID"
      else
        touch "$PWD/.retried"
        printf '{"type":"result","subtype":"success","is_error":false,"result":"recovered","session_id":"%s"}\n' "$SID"
      fi
      ;;
  esac
done
`
	h := newFakeClaudeHarness(t, script)
	var sendRes struct {
		SessionID string `json:"session_id"`
	}
	if err := h.call("assistant.send", map[string]any{
		"cwd":      h.cwd,
		"launcher": "claude",
		"text":     "please answer",
	}, &sendRes); err != nil {
		t.Fatalf("assistant.send: %v", err)
	}

	waitUntil(t, "tooLong repair recycled process and retried refused message", 15*time.Second, func() bool {
		_, err := os.Stat(filepath.Join(h.cwd, ".retried"))
		return err == nil
	})
	pidBytes, err := os.ReadFile(filepath.Join(h.cwd, ".pids"))
	if err != nil {
		t.Fatalf("read .pids: %v", err)
	}
	pids := strings.Fields(strings.TrimSpace(string(pidBytes)))
	if len(pids) < 2 || pids[0] == pids[1] {
		t.Fatalf("expected process recycle on tooLong repair with background task, got pids=%v", pids)
	}
}
