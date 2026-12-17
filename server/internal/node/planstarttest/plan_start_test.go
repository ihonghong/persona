//go:build !windows

package planstarttest_test

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/compat"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/herdr"
	"github.com/nwverse/persona/server/internal/node"
	"github.com/nwverse/persona/server/internal/proto"
	repository "github.com/nwverse/persona/server/internal/repositorywire"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/taskworkspace"
	"github.com/nwverse/persona/server/internal/workspacenaming"
)

const (
	probeSockEnv = "PERSONA_PLAN_HOOK_PROBE_SOCK"
	probeSIDEnv  = "PERSONA_PLAN_HOOK_PROBE_SID"
	probeHomeEnv = "PERSONA_PLAN_HOOK_PROBE_HOME"
	probeCwdEnv  = "PERSONA_PLAN_HOOK_PROBE_CWD"
)

func TestMain(m *testing.M) {
	if sock := os.Getenv(probeSockEnv); sock != "" {
		os.Exit(runPluginPollProbe(sock, os.Getenv(probeSIDEnv), os.Getenv(probeHomeEnv), os.Getenv(probeCwdEnv)))
	}
	if len(os.Args) > 1 && os.Args[1] == "launch" {
		// Managed launcher auth probes invoke `<self> launch <name> ... auth status --json`;
		// answer immediately instead of recursively running the test binary.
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

// runPluginPollProbe acts as a Claude child process whose own OS argv carries the tested --settings flag.
// It registers its PID under ~/.claude/sessions/<pid>.json and posts /claude-plugin/v1/poll over the node's
// Unix socket so the node runs real SO_PEERCRED and /proc/<pid>/cmdline claudeArgvHasPersonaHooks checks.
func runPluginPollProbe(sock, sid, home, cwd string) int {
	sessDir := filepath.Join(home, ".claude", "sessions")
	if err := os.MkdirAll(sessDir, 0o700); err != nil {
		return 2
	}
	pid := os.Getpid()
	meta, _ := json.Marshal(map[string]any{
		"pid":        pid,
		"sessionId":  sid,
		"cwd":        cwd,
		"kind":       "interactive",
		"entrypoint": "cli",
		"startedAt":  time.Now().UnixMilli(),
	})
	metaPath := filepath.Join(sessDir, strconv.Itoa(pid)+".json")
	if err := os.WriteFile(metaPath, meta, 0o600); err != nil {
		return 3
	}
	defer os.Remove(metaPath)

	client := &http.Client{
		Transport: &http.Transport{
			DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
				var d net.Dialer
				return d.DialContext(ctx, "unix", sock)
			},
		},
		Timeout: 5 * time.Second,
	}
	body, _ := json.Marshal(map[string]any{
		"session_id":   sid,
		"capabilities": []string{"permissions"},
		"wait_ms":      50,
	})
	req, err := http.NewRequestWithContext(context.Background(), http.MethodPost, "http://persona/claude-plugin/v1/poll", bytes.NewReader(body))
	if err != nil {
		return 4
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := client.Do(req)
	if err != nil {
		return 5
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		return 6
	}
	_, _ = os.Stdout.Write(raw)
	if resp.StatusCode != http.StatusOK {
		return 7
	}
	return 0
}

type fakeHerdrServer struct {
	sock string

	mu            sync.Mutex
	cwd           string
	sessionID     string
	started       bool
	closed        bool
	typedCommands []string
	resumeArgv    []string
	resumeDone    chan struct{}
	resumeOnce    sync.Once
}

const readyClaudeScreen = `
 ▐▛███▛█   Claude Code v2.1.312
▝▜██████▀  Sonnet 5.5 · API Usage Billing
 ▝▝   ▝▝   /tmp/project

                                                                                                                                              ◐ medium · /effort
──────────────────────────────────────────────────────────────────────────────────────────────────────────────────────────────────────────────────────────────────
❯ Try "how do I log an error?"
──────────────────────────────────────────────────────────────────────────────────────────────────────────────────────────────────────────────────────────────────
  ⏵⏵ plan mode on (shift+tab to cycle) · ← for agents`

func newFakeHerdrServer(t *testing.T, cwd string) *fakeHerdrServer {
	t.Helper()
	sockDir, err := os.MkdirTemp("/tmp", "plan-herdr-*")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(sockDir) })
	sock := filepath.Join(sockDir, "h.sock")
	ln, err := herdr.Listen(sock)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })

	s := &fakeHerdrServer{
		sock:       sock,
		cwd:        cwd,
		resumeDone: make(chan struct{}),
	}
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go s.serveConn(c)
		}
	}()
	return s
}

func (s *fakeHerdrServer) serveConn(c net.Conn) {
	defer c.Close()
	br := bufio.NewReader(c)
	for {
		_ = c.SetDeadline(time.Now().Add(15 * time.Second))
		line, err := br.ReadBytes('\n')
		if err != nil && len(line) == 0 {
			return
		}
		var req struct {
			ID     string         `json:"id"`
			Method string         `json:"method"`
			Params map[string]any `json:"params"`
		}
		_ = json.Unmarshal(line, &req)
		if req.Params == nil {
			req.Params = map[string]any{}
		}

		var result any = map[string]any{}
		var failCode, failMsg string

		s.mu.Lock()
		switch req.Method {
		case "ping":
			result = map[string]any{"ok": true, "server_version": "0.9.5", "server_id": "srv-planstart-test"}
		case "session.snapshot":
			if s.started && !s.closed {
				agent := map[string]any{
					"agent": "claude", "agent_status": proto.StatusIdle,
					"pane_id": "w1:p1", "tab_id": "w1:t1", "workspace_id": "w1", "cwd": s.cwd,
				}
				if s.sessionID != "" {
					agent["agent_session"] = map[string]any{"kind": "id", "value": s.sessionID}
				}
				result = map[string]any{
					"snapshot": map[string]any{
						"workspaces": []any{map[string]any{"workspace_id": "w1", "label": "Plan"}},
						"tabs":       []any{map[string]any{"tab_id": "w1:t1", "workspace_id": "w1", "label": "Plan"}},
						"panes": []any{map[string]any{
							"pane_id": "w1:p1", "tab_id": "w1:t1", "workspace_id": "w1", "cwd": s.cwd,
						}},
						"agents": []any{agent},
					},
				}
			} else {
				result = map[string]any{
					"snapshot": map[string]any{"workspaces": []any{}, "tabs": []any{}, "panes": []any{}, "agents": []any{}},
				}
			}
		case "workspace.create":
			result = map[string]any{
				"workspace": map[string]any{"workspace_id": "w1", "label": "Plan"},
				"tab":       map[string]any{"tab_id": "w1:t1"},
				"root_pane": map[string]any{"pane_id": "w1:p1"},
			}
		case "tab.create":
			result = map[string]any{
				"tab":  map[string]any{"tab_id": "w1:t1"},
				"pane": map[string]any{"pane_id": "w1:p1"},
			}
		case "pane.process_info":
			result = map[string]any{"processes": []any{map[string]any{"pid": 1001, "name": "sh", "cmdline": "/bin/sh"}}}
		case "pane.send_input":
			text, _ := req.Params["text"].(string)
			cmd := readStartScriptCommand(text)
			s.typedCommands = append(s.typedCommands, cmd)
			s.started = true
		case "pane.read":
			if s.started && !s.closed {
				result = map[string]any{"read": map[string]any{"text": readyClaudeScreen}}
			} else {
				result = map[string]any{"read": map[string]any{"text": "$ "}}
			}
		case "agent.get":
			if s.started && !s.closed {
				result = map[string]any{"agent": map[string]any{
					"agent": "claude", "agent_status": proto.StatusIdle,
					"pane_id": "w1:p1", "tab_id": "w1:t1", "workspace_id": "w1", "cwd": s.cwd,
				}}
			} else {
				failCode, failMsg = "agent_not_found", "no agent"
			}
		case "pane.report_agent_session":
			if sid, ok := req.Params["session_id"].(string); ok && sid != "" {
				s.sessionID = sid
			}
			if raw, ok := req.Params["resume_argv"].([]any); ok && len(raw) > 0 {
				argv := make([]string, 0, len(raw))
				for _, item := range raw {
					if str, ok := item.(string); ok {
						argv = append(argv, str)
					}
				}
				s.resumeArgv = argv
				s.resumeOnce.Do(func() { close(s.resumeDone) })
			}
		case "pane.close", "tab.close", "workspace.close":
			s.closed = true
		}
		s.mu.Unlock()

		resp := map[string]any{"id": req.ID}
		if failCode != "" {
			resp["error"] = map[string]any{"code": failCode, "message": failMsg}
		} else {
			resp["result"] = result
		}
		b, _ := json.Marshal(resp)
		b = append(b, '\n')
		if _, err := c.Write(b); err != nil {
			return
		}
		if err != nil {
			return
		}
	}
}

func readStartScriptCommand(text string) string {
	_, file, ok := strings.Cut(text, " ")
	if !ok || (!strings.HasPrefix(text, ". ") && !strings.HasPrefix(text, "source ")) {
		return text
	}
	file, _, _ = strings.Cut(file, " && true ")
	file = strings.TrimSuffix(strings.TrimPrefix(file, "'"), "'")
	b, err := os.ReadFile(file)
	if err != nil {
		return text
	}
	_, cmd, ok := strings.Cut(strings.TrimSuffix(string(b), "\n"), "\n")
	if !ok {
		return text
	}
	return cmd
}

func (s *fakeHerdrServer) firstTypedCommand() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.typedCommands) == 0 {
		return ""
	}
	return s.typedCommands[0]
}

func (s *fakeHerdrServer) waitResumeArgv(t *testing.T) []string {
	t.Helper()
	select {
	case <-s.resumeDone:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for pane.report_agent_session resume_argv")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.resumeArgv)
}

type planTestHarness struct {
	home     string
	dir      string
	hookSock string
	herdr    *fakeHerdrServer
	peer     *rpc.Peer
}

func newPlanTestHarness(t *testing.T, claudeVersion, cwd string) *planTestHarness {
	t.Helper()
	rawHome := t.TempDir()
	home, err := filepath.EvalSymlinks(rawHome)
	if err != nil {
		t.Fatal(err)
	}
	if cwd == "" {
		cwd = filepath.Join(home, "project")
		if err := os.MkdirAll(cwd, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	binDir := filepath.Join(home, ".local", "bin")
	if err := os.MkdirAll(binDir, 0o700); err != nil {
		t.Fatal(err)
	}
	fakeClaude := "#!/bin/sh\nif [ \"$1\" = \"--version\" ]; then echo '" + claudeVersion + " (Claude Code)'; exit 0; fi\nexit 0\n"
	if err := os.WriteFile(filepath.Join(binDir, "claude"), []byte(fakeClaude), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(home, ".claude", "projects"), 0o700); err != nil {
		t.Fatal(err)
	}

	fh := newFakeHerdrServer(t, cwd)
	sockDir, err := os.MkdirTemp("/tmp", "plan-node-*")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(sockDir) })

	t.Setenv("HOME", home)
	t.Setenv("SHELL", "/bin/sh")
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+"/bin"+string(os.PathListSeparator)+"/usr/bin")
	t.Setenv("CLAUDE_CONFIG_DIR", "")
	t.Setenv("HERDR_CONFIG_PATH", "")
	t.Setenv("XDG_CONFIG_HOME", "")
	t.Setenv("HERDR_SOCKET_PATH", fh.sock)
	t.Setenv("PERSONA_SKILLS_DIR", filepath.Join(home, "skills"))
	t.Setenv("PERSONA_PLUGIN_SKILLS_DIR", filepath.Join(home, "plugin-skills"))

	n, err := node.New("0.15.0-test")
	if err != nil {
		t.Fatalf("node.New: %v", err)
	}

	cNode, cHub := net.Pipe()
	ctx, cancel := context.WithCancel(context.Background())
	cfg := node.LocalConfig{
		DataDir:     filepath.Join(home, ".persona"),
		AttachPath:  filepath.Join(sockDir, "attach.sock"),
		HookPath:    filepath.Join(sockDir, "hook.sock"),
		RuntimePath: filepath.Join(sockDir, "runtime.sock"),
	}
	serveErr := make(chan error, 1)
	go func() {
		serveErr <- node.ServeStandalone(ctx, n, cfg, cNode, cNode)
	}()

	peer := rpc.New("hub", cHub)
	peer.OnRequest = func(_ context.Context, _ string, _ json.RawMessage) (any, error) {
		return map[string]any{"ok": true}, nil
	}
	hubDone := make(chan struct{})
	go func() {
		defer close(hubDone)
		_ = peer.Serve(ctx, cHub)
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
	if err := peer.Call(callCtx, "node.configure", map[string]any{
		"machine_id": "test-box",
		"manager_id": "assistant",
		"engines":    []string{proto.EngineHerdr},
	}, nil); err != nil {
		t.Fatalf("node.configure: %v", err)
	}

	return &planTestHarness{
		home:     home,
		dir:      cfg.DataDir,
		hookSock: cfg.HookPath,
		herdr:    fh,
		peer:     peer,
	}
}

func (h *planTestHarness) call(t *testing.T, method string, params any) map[string]any {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	var out map[string]any
	if err := h.peer.Call(ctx, method, params, &out); err != nil {
		t.Fatalf("%s: %v", method, err)
	}
	return out
}

func extractSettingsArg(cmd string) string {
	idx := strings.Index(cmd, " --settings ")
	if idx < 0 {
		return ""
	}
	rest := cmd[idx+len(" --settings "):]
	if strings.HasPrefix(rest, "'") {
		if end := strings.Index(rest[1:], "'"); end >= 0 {
			return rest[1 : 1+end]
		}
	}
	if strings.HasPrefix(rest, `"`) {
		if end := strings.Index(rest[1:], `"`); end >= 0 {
			return rest[1 : 1+end]
		}
	}
	field, _, _ := strings.Cut(rest, " ")
	return field
}

func TestPlanModeManagedLauncherDoesNotInlineGatewayKeyOrPolluteProject(t *testing.T) {
	const secretKey = "sk-test-managed-plan-secret-token"
	h := newPlanTestHarness(t, "2.1.332", "")
	cwd := h.herdr.cwd

	h.call(t, "launchers.managed", map[string]any{
		"launchers": []proto.ManagedLauncher{{
			Name:    "gw-plan",
			Agent:   "claude",
			BaseURL: "https://gateway.example.test",
			APIKey:  secretKey,
			Auth:    "token",
			Model:   "gateway-model",
		}},
	})

	h.call(t, "session.start", map[string]any{
		"session_id":      "11111111-1111-4111-8111-111111111111",
		"cwd":             cwd,
		"launcher":        "gw-plan",
		"permission_mode": "plan",
		"plan_then":       "acceptEdits",
	})

	cmd := h.herdr.firstTypedCommand()
	if cmd == "" {
		t.Fatal("no start command captured")
	}
	if strings.Contains(cmd, secretKey) {
		t.Fatalf("plan-mode start command leaked gateway key in argv: %s", cmd)
	}
	if strings.Contains(cmd, "plansDirectory") {
		t.Fatalf("plan-mode start command unexpectedly injected plansDirectory: %s", cmd)
	}
	settingsArg := extractSettingsArg(cmd)
	if settingsArg == "" || strings.HasPrefix(strings.TrimSpace(settingsArg), "{") {
		t.Fatalf("plan-mode start command must pass a settings file path, not inline JSON: got %q in %s", settingsArg, cmd)
	}
	wantDir := filepath.Join(h.dir, "launcher-settings")
	if filepath.Dir(settingsArg) != wantDir {
		t.Fatalf("settings path = %q, want under %q", settingsArg, wantDir)
	}

	resumeLine := strings.Join(h.herdr.waitResumeArgv(t), " ")
	if strings.Contains(resumeLine, secretKey) {
		t.Fatalf("plan-mode resume_argv leaked gateway key: %s", resumeLine)
	}
	if strings.Contains(resumeLine, "plansDirectory") {
		t.Fatalf("plan-mode resume_argv unexpectedly injected plansDirectory: %s", resumeLine)
	}

	if _, err := os.Stat(filepath.Join(cwd, ".persona")); !os.IsNotExist(err) {
		t.Fatalf("plan-mode start polluted user project with .persona (stat err=%v)", err)
	}
}

func TestPlanModeNonPluginClaudePreservesPersonaHooksSettingsPath(t *testing.T) {
	const sid = "22222222-2222-4222-8222-222222222222"
	h := newPlanTestHarness(t, "2.0.50", "")
	cwd := h.herdr.cwd

	h.call(t, "session.start", map[string]any{
		"session_id":      sid,
		"cwd":             cwd,
		"launcher":        "claude",
		"permission_mode": "plan",
	})

	cmd := h.herdr.firstTypedCommand()
	wantSettings := filepath.Join(h.dir, "claude-settings.json")
	gotSettings := extractSettingsArg(cmd)
	if gotSettings != wantSettings {
		t.Fatalf("non-plugin plan start --settings = %q, want %q (cmd: %s)", gotSettings, wantSettings, cmd)
	}
	if strings.Contains(cmd, "plansDirectory") {
		t.Fatalf("non-plugin plan start unexpectedly injected plansDirectory: %s", cmd)
	}

	resumeLine := strings.Join(h.herdr.waitResumeArgv(t), " ")
	if !strings.Contains(resumeLine, wantSettings) || strings.Contains(resumeLine, "plansDirectory") {
		t.Fatalf("non-plugin plan resume_argv did not preserve %q: %s", wantSettings, resumeLine)
	}

	// Verify real OS /proc/<pid>/cmdline hook recognition via /claude-plugin/v1/poll:
	// a Claude process carrying the start command's --settings <claude-settings.json> must NOT be granted
	// plugin permission bridging (permissions=false), whereas inline JSON without the path would be.
	pollWithSettings := func(probeSID, settingsVal string) bool {
		t.Helper()
		projDir := filepath.Join(h.home, ".claude", "projects", "-plan-probe")
		if err := os.MkdirAll(projDir, 0o700); err != nil {
			t.Fatal(err)
		}
		line, _ := json.Marshal(map[string]any{
			"type":      "user",
			"uuid":      "u1",
			"timestamp": time.Now().UTC().Format(time.RFC3339Nano),
			"cwd":       cwd,
			"message":   map[string]any{"role": "user", "content": "hi"},
		})
		if err := os.WriteFile(filepath.Join(projDir, probeSID+".jsonl"), append(line, '\n'), 0o600); err != nil {
			t.Fatal(err)
		}
		c := exec.Command(os.Args[0], "--settings", settingsVal)
		c.Env = append(os.Environ(),
			probeSockEnv+"="+h.hookSock,
			probeSIDEnv+"="+probeSID,
			probeHomeEnv+"="+h.home,
			probeCwdEnv+"="+cwd,
		)
		raw, err := c.CombinedOutput()
		if err != nil {
			t.Fatalf("probe poll failed (%v): %s", err, raw)
		}
		var out map[string]any
		if err := json.Unmarshal(raw, &out); err != nil {
			t.Fatalf("decode poll response %q: %v", raw, err)
		}
		perms, _ := out["permissions"].(bool)
		return perms
	}

	if perms := pollWithSettings("33333333-3333-4333-8333-333333333333", gotSettings); perms {
		t.Fatalf("claudeArgvHasPersonaHooks did not recognize start's --settings %q (plugin got permissions=true)", gotSettings)
	}
	if perms := pollWithSettings("44444444-4444-4444-8444-444444444444", `{"plansDirectory":".persona/plans"}`); !perms {
		t.Fatal("negative control failed: inline JSON --settings without Persona hook path should not match claudeArgvHasPersonaHooks")
	}

	if _, err := os.Stat(filepath.Join(cwd, ".persona")); !os.IsNotExist(err) {
		t.Fatalf("non-plugin plan start polluted user project with .persona (stat err=%v)", err)
	}
}

func TestPlanModeBackendWorkspaceCleanupRemovesStoppedWorkspace(t *testing.T) {
	const sid = "55555555-5555-4555-8555-555555555555"
	h := newPlanTestHarness(t, "2.1.332", "")

	source := workspacenaming.Source{
		Manager:      "example",
		TodoID:       "todo_plan_cleanup",
		MachineID:    "test-box",
		Title:        "Plan mode cleanup check",
		PlannedAt:    time.Date(2026, 11, 14, 0, 0, 0, 0, time.UTC),
		Timezone:     "UTC",
		Rules:        workspacenaming.Defaults(),
		Layout:       repository.LayoutContainer,
		Repositories: repository.PreparationSnapshot{SchemaVersion: 1, Manager: "example", TodoID: "todo_plan_cleanup", Repositories: []repository.PreparationRepository{}},
	}
	preview := workspacenaming.Resolve(source, workspacenaming.NodeContext{Home: h.home, PersonaHome: h.dir})
	if preview.Plan == nil {
		t.Fatalf("workspace preview failed: %+v", preview)
	}
	root := preview.Plan.RootPath
	h.herdr.mu.Lock()
	h.herdr.cwd = root
	h.herdr.sessionID = sid
	h.herdr.mu.Unlock()

	req := taskworkspace.Request{
		WorkspaceID: "ws_plan_cleanup",
		OperationID: "op_plan_cleanup",
		UseID:       "launch_plan_cleanup",
		Plan:        *preview.Plan,
	}

	callWorkspace := func(verb string) taskworkspace.Record {
		t.Helper()
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		var rec taskworkspace.Record
		if err := h.peer.Call(ctx, "task.workspace."+verb, req, &rec); err != nil {
			t.Fatalf("task.workspace.%s: %v", verb, err)
		}
		return rec
	}

	if ready := callWorkspace("prepare"); ready.State != "ready" || ready.Error != nil {
		t.Fatalf("prepare = %+v", ready)
	}
	if acq := callWorkspace("acquire"); acq.Error != nil {
		t.Fatalf("acquire = %+v", acq)
	}

	got := h.call(t, devicewire.MethodStartBackendSession, map[string]any{
		"backend_workspace": req,
		"cwd":               root,
		"session_id":        sid,
		"permission_mode":   "plan",
		"plan_then":         "acceptEdits",
		"enforce_readonly":  false,
	})
	if got["error"] != nil {
		t.Fatalf("backend plan start returned error: %v", got)
	}
	if _, err := os.Stat(filepath.Join(root, ".persona")); !os.IsNotExist(err) {
		t.Fatalf("backend plan start left .persona in workspace root (stat err=%v)", err)
	}

	h.herdr.waitResumeArgv(t)
	h.call(t, "sessions.list", map[string]any{})
	retireOut := h.call(t, "session.retire", map[string]any{
		"session_id":     sid,
		"close_terminal": true,
		"stop_cause":     proto.StopTaskCompleted,
	})
	if retireOut["closed"] != true {
		t.Fatalf("session.retire = %v, want closed=true", retireOut)
	}
	if rel := callWorkspace("release"); rel.Error != nil || rel.Launch != nil {
		t.Fatalf("release = %+v", rel)
	}
	cleaned := callWorkspace("cleanup")
	if cleaned.State != "removed" || cleaned.Error != nil {
		t.Fatalf("stopped plan-mode workspace was not removed: state=%q err=%+v", cleaned.State, cleaned.Error)
	}
	if _, err := os.Stat(root); !os.IsNotExist(err) {
		t.Fatalf("workspace root %q still exists after cleanup (stat err=%v)", root, err)
	}
}
