//go:build !windows

package peerrelaytest_test

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/compat"
	"github.com/nwverse/persona/server/internal/node"
	"github.com/nwverse/persona/server/internal/nodeclient"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/transcript"
)

func TestMain(m *testing.M) {
	_, legacyHome := compat.EnvNames("PERSONA_HOME")
	strip := map[string]bool{
		"PERSONA_HOME": true, legacyHome: true, "PERSONA_AGENT": true, "PERSONA_ASSISTANT": true,
		"PERSONA_CURSOR_HOME": true, "PERSONA_SKILLS_DIR": true, "PERSONA_PLUGIN_SKILLS_DIR": true,
		"HERDR_SOCKET_PATH": true, "HERDR_SESSION": true, "HERDR_PANE_ID": true, "HERDR_TAB_ID": true,
		"HERDR_WORKSPACE_ID": true, "HERDR_AGENT": true, "HERDR_ENV": true, "HERDR_BIN_PATH": true,
		"CLAUDE_CONFIG_DIR": true, "CODEX_HOME": true, "ANTHROPIC_BASE_URL": true,
		"PERSONA_MANAGED_LAUNCHER_SETTINGS": true, "PERSONA_MANAGED_LAUNCHER_CONFIG": true,
		"XDG_CONFIG_HOME": true, "XDG_DATA_HOME": true, "XDG_CACHE_HOME": true, "ZDOTDIR": true,
	}
	var clean []string
	dirty := false
	for _, kv := range os.Environ() {
		k, _, _ := strings.Cut(kv, "=")
		if strip[k] {
			dirty = true
			continue
		}
		clean = append(clean, kv)
	}
	if dirty {
		// Re-exec with a clean environment so /proc/<pid>/environ (read by the node for the
		// test's own PID acting as an outside Claude process) never carries host herdr vars.
		if exe, err := os.Executable(); err == nil {
			_ = syscall.Exec(exe, os.Args, clean)
		}
		for k := range strip {
			_ = os.Unsetenv(k)
		}
	}
	os.Exit(m.Run())
}

type fakePeerInbox struct {
	sock       string
	keyDir     string
	transcript string
	ln         net.Listener

	mu   sync.Mutex
	msgs []string
	got  chan struct{}
}

func startFakePeerInbox(t *testing.T, home, sid string) *fakePeerInbox {
	t.Helper()
	// Keep Unix socket path short so sockaddr_un never overflows on macOS/Linux.
	sockDir, err := os.MkdirTemp("/tmp", "persona-peer-*")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(sockDir) })
	sock := filepath.Join(sockDir, "inbox.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })

	keyDir := filepath.Join(home, ".claude", "sessions")
	if err := os.MkdirAll(keyDir, 0o700); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256([]byte(filepath.Clean(sock)))
	keyPath := filepath.Join(keyDir, strconv.Itoa(os.Getpid())+"."+hex.EncodeToString(sum[:])+".key")
	keyRaw, _ := json.Marshal(map[string]string{"peerToken": "0123456789abcdef0123456789abcdef"})
	if err := os.WriteFile(keyPath, keyRaw, 0o600); err != nil {
		t.Fatal(err)
	}

	projDir := filepath.Join(home, ".claude", "projects", "-outside-proj")
	if err := os.MkdirAll(projDir, 0o700); err != nil {
		t.Fatal(err)
	}
	tp := filepath.Join(projDir, sid+".jsonl")
	initLine, _ := json.Marshal(map[string]any{
		"type":      "user",
		"uuid":      "init-1",
		"timestamp": time.Now().UTC().Format(time.RFC3339Nano),
		"cwd":       home,
		"message":   map[string]any{"role": "user", "content": "hello"},
	})
	if err := os.WriteFile(tp, append(initLine, '\n'), 0o600); err != nil {
		t.Fatal(err)
	}

	fb := &fakePeerInbox{sock: sock, keyDir: keyDir, transcript: tp, ln: ln, got: make(chan struct{}, 8)}
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			sc := bufio.NewScanner(c)
			sc.Buffer(make([]byte, 4096), 1<<20)
			for sc.Scan() {
				var frame struct {
					Type    string `json:"type"`
					Message struct {
						Content string `json:"content"`
					} `json:"message"`
				}
				if json.Unmarshal(sc.Bytes(), &frame) == nil && frame.Type == "user" {
					fb.mu.Lock()
					fb.msgs = append(fb.msgs, frame.Message.Content)
					fb.mu.Unlock()
					// Immediately record the accepted queue-operation so peerTaken confirms delivery without polling delay.
					qline, _ := json.Marshal(map[string]any{
						"type":      "queue-operation",
						"operation": "enqueue",
						"timestamp": time.Now().UTC().Format(time.RFC3339Nano),
						"content":   frame.Message.Content,
					})
					if f, err := os.OpenFile(tp, os.O_APPEND|os.O_WRONLY, 0o600); err == nil {
						_, _ = f.Write(append(qline, '\n'))
						_ = f.Close()
					}
					select {
					case fb.got <- struct{}{}:
					default:
					}
				}
			}
			_ = c.Close()
		}
	}()
	return fb
}

func writeOutsideClaudeSessionFile(t *testing.T, home, sid, sock string) string {
	t.Helper()
	dir := filepath.Join(home, ".claude", "sessions")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, strconv.Itoa(os.Getpid())+".json")
	rec := map[string]any{
		"pid":        os.Getpid(),
		"sessionId":  sid,
		"cwd":        home,
		"kind":       "interactive",
		"entrypoint": "cli",
		"status":     "idle",
		"startedAt":  time.Now().Add(-time.Minute).UnixMilli(),
	}
	if sock != "" {
		rec["messagingSocketPath"] = sock
		rec["peerProtocol"] = 1
	}
	raw, _ := json.Marshal(rec)
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

type nodeHarness struct {
	home       string
	manager    *rpc.Peer
	stateReady chan struct{}

	mu       sync.Mutex
	mcpCalls []mcpCallRecord
}

type mcpCallRecord struct {
	Name      string          `json:"name"`
	SessionID string          `json:"session_id"`
	Assistant bool            `json:"assistant"`
	Args      json.RawMessage `json:"args"`
}

func startAttachedNode(t *testing.T) *nodeHarness {
	t.Helper()
	// Keep HOME/PERSONA_HOME short so Unix socket paths stay well under sockaddr_un's 108-byte cap.
	home, err := os.MkdirTemp("/tmp", "pr-*")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(home) })
	personaHome := filepath.Join(home, "p")
	t.Setenv("HOME", home)
	t.Setenv("PERSONA_HOME", personaHome)
	t.Setenv("TMUX", "")
	t.Setenv("TMUX_PANE", "")
	t.Setenv("HERDR_PANE_ID", "")
	t.Setenv("CODEX_THREAD_ID", "")

	ctx, cancel := context.WithCancel(t.Context())
	cfg := node.DefaultLocalConfig()
	transport, err := node.OpenResidentTransport(ctx, cfg)
	if err != nil {
		cancel()
		t.Fatal(err)
	}
	runtimes := node.NewRuntimeHost("test", cfg.DataDir, cfg.RuntimePath)
	extra := make(chan net.Conn, 1)
	attachDone := make(chan error, 1)
	go func() {
		attachDone <- node.AttachWithTransport(ctx, func() (*node.Node, error) {
			return node.New("test")
		}, extra, runtimes, transport)
	}()

	cNode, cMgr := net.Pipe()
	h := &nodeHarness{home: home, stateReady: make(chan struct{})}
	h.manager = rpc.New("manager", cMgr)
	var readyOnce sync.Once
	h.manager.OnRequest = func(_ context.Context, method string, params json.RawMessage) (any, error) {
		switch method {
		case "state.load":
			readyOnce.Do(func() { close(h.stateReady) })
			return map[string]any{"sessions": map[string]any{}}, nil
		case "mcp.call":
			var rec mcpCallRecord
			_ = json.Unmarshal(params, &rec)
			h.mu.Lock()
			h.mcpCalls = append(h.mcpCalls, rec)
			h.mu.Unlock()
			return proto.TextResult("Report recorded for supervisor", false), nil
		default:
			return map[string]any{}, nil
		}
	}
	mgrDone := make(chan struct{})
	go func() {
		defer close(mgrDone)
		_ = h.manager.Serve(ctx, cMgr)
	}()

	extra <- cNode
	t.Cleanup(func() {
		cancel()
		_ = cMgr.Close()
		_ = cNode.Close()
		transport.Close()
		<-mgrDone
		<-attachDone
	})

	// AttachWithTransport peeks the manager's first line before starting Serve.
	infoCtx, infoCancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer infoCancel()
	var info map[string]any
	if err := h.manager.Call(infoCtx, "node.info", map[string]any{}, &info); err != nil {
		t.Fatalf("node.info: %v", err)
	}
	select {
	case <-h.stateReady:
	case <-time.After(10 * time.Second):
		t.Fatal("timed out waiting for node state.load")
	}
	return h
}

func (h *nodeHarness) takeMCPCalls() []mcpCallRecord {
	h.mu.Lock()
	defer h.mu.Unlock()
	out := append([]mcpCallRecord(nil), h.mcpCalls...)
	h.mcpCalls = nil
	return out
}

func TestOutsideClaudePeerRelayCarriesVerifiedReplyAddress(t *testing.T) {
	h := startAttachedNode(t)
	const sid = "11111111-1111-4111-8111-111111111111"
	inbox := startFakePeerInbox(t, h.home, sid)
	writeOutsideClaudeSessionFile(t, h.home, sid, inbox.sock)

	// 1. Relayed message with verified relay_from_machine + relay_from_session carries callback address.
	const srcText = "Please inspect the failing build."
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	var out map[string]any
	if err := h.manager.Call(ctx, "session.send", map[string]any{
		"session_id":         sid,
		"text":               srcText,
		"prompt_language":    "English",
		"relay_from":         "Release Lead",
		"relay_from_machine": "hub-server",
		"relay_from_session": "conv-lead-42",
		"relay_from_runtime": "Antigravity",
	}, &out); err != nil {
		t.Fatalf("session.send with relay reply address failed: %v", err)
	}
	inbox.mu.Lock()
	if len(inbox.msgs) != 1 {
		inbox.mu.Unlock()
		t.Fatalf("inbox received %d messages, want 1", len(inbox.msgs))
	}
	content := inbox.msgs[0]
	inbox.mu.Unlock()

	_, body, ok := transcript.CrossSession(content)
	if !ok {
		t.Fatalf("expected cross-session-message envelope, got: %q", content)
	}
	for _, want := range []string{
		"SendMessage",
		"tool a2a_send",
		"tool report_to_supervisor",
		`"machine_id":"hub-server"`,
		`"session_id":"conv-lead-42"`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("relay envelope missing %q:\n%s", want, body)
		}
	}
	sender, stripped, ok := prompts.PeerRelayBody(strings.TrimSpace(body))
	if !ok || sender != "Release Lead" || stripped != srcText {
		t.Fatalf("PeerRelayBody = (%q, %q, %v), want (%q, %q, true)", sender, stripped, ok, "Release Lead", srcText)
	}

	// 2. Relayed message without relay_from_machine stays backward-compatible (no reply command).
	const srcLegacy = "Legacy sender without machine"
	if err := h.manager.Call(ctx, "session.send", map[string]any{
		"session_id":         sid,
		"text":               srcLegacy,
		"prompt_language":    "English",
		"relay_from":         "Old Lead",
		"relay_from_session": "conv-old",
	}, &out); err != nil {
		t.Fatalf("session.send without relay_from_machine failed: %v", err)
	}
	inbox.mu.Lock()
	if len(inbox.msgs) != 2 {
		inbox.mu.Unlock()
		t.Fatalf("inbox received %d messages, want 2", len(inbox.msgs))
	}
	legacyContent := inbox.msgs[1]
	inbox.mu.Unlock()
	_, legacyBody, ok := transcript.CrossSession(legacyContent)
	if !ok {
		t.Fatalf("expected envelope, got: %q", legacyContent)
	}
	if strings.Contains(legacyBody, "a2a_send") || strings.Contains(legacyBody, "report_to_supervisor") {
		t.Fatalf("missing relay_from_machine must not emit reply command:\n%s", legacyBody)
	}
	sender, stripped, ok = prompts.PeerRelayBody(strings.TrimSpace(legacyBody))
	if !ok || sender != "Old Lead" || stripped != srcLegacy {
		t.Fatalf("legacy PeerRelayBody = (%q, %q, %v)", sender, stripped, ok)
	}
}

func TestOutsideClaudeCLIReportToSupervisorVerifiedByPID(t *testing.T) {
	h := startAttachedNode(t)
	const sid = "22222222-2222-4222-8222-222222222222"
	pidFile := writeOutsideClaudeSessionFile(t, h.home, sid, "")

	dialTool := func(req map[string]any) proto.ToolResult {
		t.Helper()
		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		defer cancel()
		raw, err := nodeclient.Dial(ctx, req)
		if err != nil {
			t.Fatalf("nodeclient.Dial(%v): %v", req["name"], err)
		}
		var res proto.ToolResult
		if err := json.Unmarshal(raw, &res); err != nil {
			t.Fatalf("unmarshal ToolResult %q: %v", raw, err)
		}
		return res
	}

	// 1. Verified live outside Claude calling cli.call report_to_supervisor succeeds with assistant=false.
	res := dialTool(map[string]any{
		"kind": "cli.call",
		"name": "report_to_supervisor",
		"args": json.RawMessage(`{"kind":"done","text":"Verified outside report"}`),
	})
	if res.IsError {
		t.Fatalf("outside Claude cli.call report_to_supervisor failed: %+v", res)
	}
	calls := h.takeMCPCalls()
	if len(calls) != 1 || calls[0].Name != "report_to_supervisor" || calls[0].SessionID != sid || calls[0].Assistant {
		t.Fatalf("unexpected mcp.call records: %+v", calls)
	}

	// 2. Unrelated non-Persona tmux pane still falls back to kernel-verified outside Claude PID.
	res = dialTool(map[string]any{
		"kind": "cli.call",
		"name": "report_to_supervisor",
		"pane": "%999",
		"args": json.RawMessage(`{"kind":"progress","text":"Running inside user tmux"}`),
	})
	if res.IsError {
		t.Fatalf("outside Claude in user tmux failed: %+v", res)
	}
	calls = h.takeMCPCalls()
	if len(calls) != 1 || calls[0].SessionID != sid || calls[0].Assistant {
		t.Fatalf("unexpected mcp.call from user tmux: %+v", calls)
	}

	// 3. report.submit from verified outside Claude also routes through submitWorkerReport -> forwardBoundReport.
	res = dialTool(map[string]any{
		"kind":  nodeclient.ReportSubmit,
		"name":  "report_to_supervisor",
		"pane":  "%999",
		"op_id": "33333333-3333-4333-8333-333333333333",
		"args":  json.RawMessage(`{"kind":"done","text":"Read-only shell report"}`),
	})
	if res.IsError {
		t.Fatalf("outside Claude report.submit failed: %+v", res)
	}
	calls = h.takeMCPCalls()
	if len(calls) != 1 || calls[0].Name != "report_to_supervisor" || calls[0].SessionID != sid || calls[0].Assistant {
		t.Fatalf("unexpected mcp.call from report.submit: %+v", calls)
	}

	// 4. Forged session_id on cli.call report_to_supervisor must be refused.
	res = dialTool(map[string]any{
		"kind":       "cli.call",
		"name":       "report_to_supervisor",
		"session_id": "forged-worker-session",
		"args":       json.RawMessage(`{"kind":"done","text":"spoof"}`),
	})
	if !res.IsError {
		t.Fatalf("forged session_id was accepted: %+v", res)
	}
	if calls = h.takeMCPCalls(); len(calls) != 0 {
		t.Fatalf("forged session_id reached manager: %+v", calls)
	}

	// 5. Other agent callerTools (task_spawn, todo_decisions) stay closed for outside Claude.
	for _, toolName := range []string{"task_spawn", "todo_decisions"} {
		res = dialTool(map[string]any{
			"kind": "cli.call",
			"name": toolName,
			"args": json.RawMessage(`{}`),
		})
		if !res.IsError {
			t.Fatalf("outside Claude unexpectedly allowed %s: %+v", toolName, res)
		}
	}
	if calls = h.takeMCPCalls(); len(calls) != 0 {
		t.Fatalf("non-report callerTools reached manager: %+v", calls)
	}

	// 6. Without a live Claude session file for this PID, report_to_supervisor is refused.
	if err := os.Remove(pidFile); err != nil {
		t.Fatal(err)
	}
	res = dialTool(map[string]any{
		"kind": "cli.call",
		"name": "report_to_supervisor",
		"args": json.RawMessage(`{"kind":"done","text":"not a claude"}`),
	})
	if !res.IsError {
		t.Fatalf("non-Claude process unexpectedly allowed report_to_supervisor: %+v", res)
	}
	if calls = h.takeMCPCalls(); len(calls) != 0 {
		t.Fatalf("non-Claude process reached manager: %+v", calls)
	}
}
