package node

import (
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

// assistant.prepare with the direct profile marks the directory and writes the main conversation's complete
// supervision policy beside its instructions; a prepare without a reference takes both back.
func TestDirectPromptPrepareTracksTheProfile(t *testing.T) {
	n := newInstructionNode(t)
	prepare := func(params map[string]any) string {
		t.Helper()
		out, err := n.handle(t.Context(), "assistant.prepare", mustJSON(params))
		if err != nil {
			t.Fatal(err)
		}
		return out.(map[string]any)["cwd"].(string)
	}
	params := map[string]any{"dir": ".persona/assistant", "claude_md": "# Persona\n", "prompt_profile": "direct", "supervision_reference": "the complete policy"}
	cwd := prepare(params)
	ref := filepath.Join(cwd, prompts.SupervisionReferenceFile)
	if got, err := os.ReadFile(ref); err != nil || string(got) != "the complete policy" || !n.preparedPrompt(cwd).direct {
		t.Fatalf("direct prepare: reference %q %v, direct %v", got, err, n.preparedPrompt(cwd).direct)
	}
	n.assistantPrepared = nil // a node restart: only the manager's next prepare says the profile again
	if n.preparedPrompt(cwd).direct {
		t.Fatal("a directory not prepared since the node started counted as direct")
	}
	delete(params, "prompt_profile")
	prepare(params)
	main := modelExecution{IsMain: true, SupervisionRole: assistantwire.SupervisionRoleMain, SupervisionInstructions: "the complete policy", StyleInstructions: testToneCard}
	if n.preparedPrompt(cwd).direct || n.localSystemLayer(cwd, main) != joinInstructionRemainderAndPolicy(prompts.RenderGuidedSupervisionPointer(), testToneCard) {
		t.Fatal("guided prepare must shorten the main policy without enabling direct tools")
	}
	inbox, side, leader := main, main, main
	inbox.Origin = originInbox
	side.IsMain = false
	leader.SupervisionRole = assistantwire.SupervisionRoleLeader
	for _, other := range []modelExecution{inbox, side, leader} {
		if n.localSystemLayer(cwd, other) != other.systemLayer() {
			t.Fatal("a different role or origin received the main pointer")
		}
	}
	if err := os.WriteFile(ref, []byte("changed"), 0o600); err != nil {
		t.Fatal(err)
	}
	if n.localSystemLayer(cwd, main) != main.systemLayer() {
		t.Fatal("a changed guide replaced the manager policy")
	}
	delete(params, "supervision_reference")
	cwd = prepare(params)
	if _, err := os.Stat(ref); !os.IsNotExist(err) || n.preparedPrompt(cwd).direct || n.localSystemLayer(cwd, main) != main.systemLayer() {
		t.Fatalf("standard prepare kept the direct profile: %v %v", err, n.preparedPrompt(cwd).direct)
	}
}

// The direct main conversation gets every built-in tool; its MCP servers, allow and deny rules (the health
// directory's included) are the standard ones, and an Inbox conversation and a supervision round keep their lists.
func TestDirectPromptMainBuiltinTools(t *testing.T) {
	n, _ := testNode(t)
	cwd := t.TempDir()
	standard := n.claudeAssistantMCPAndToolsWith("main", cwd, false, "", false)
	direct := n.claudeAssistantMCPAndToolsWith("main", cwd, false, "", true)
	if argAfter(direct, "--tools") != directBuiltinTools || argAfter(standard, "--tools") == directBuiltinTools ||
		!slices.Contains(strings.Split(argAfter(standard, "--tools"), ","), "Bash") {
		t.Fatalf("--tools standard %q direct %q", argAfter(standard, "--tools"), argAfter(direct, "--tools"))
	}
	for _, flag := range []string{"--mcp-config", "--allowedTools", "--disallowedTools"} {
		if argAfter(direct, flag) != argAfter(standard, flag) {
			t.Errorf("%s differs: %q / %q", flag, argAfter(standard, flag), argAfter(direct, flag))
		}
	}
	if round := n.claudeAssistantMCPAndToolsWith("main", cwd, false, "round", true); argAfter(round, "--tools") != claudeShellBuiltins(runtime.GOOS, roundBuiltinTools) {
		t.Errorf("a supervision round got %q", argAfter(round, "--tools"))
	}
	n.state.put("inbox", sessionState{Origin: originInbox, OriginKnown: true})
	if inbox := n.claudeAssistantMCPAndToolsWith("inbox", cwd, false, "", true); argAfter(inbox, "--tools") != claudeShellBuiltins(runtime.GOOS, assistantInboxBuiltinTools) {
		t.Errorf("an Inbox conversation got %q", argAfter(inbox, "--tools"))
	}
}

// The direct main conversation's settings keep Claude Code's bundled skills; the hooks, permissions and the
// development plugins it never uses are as under the standard profile.
func TestDirectPromptKeepsBundledSkills(t *testing.T) {
	n := assistantNode(t)
	n.dir = t.TempDir()
	settings := filepath.Join(t.TempDir(), "settings.json")
	if err := os.WriteFile(settings, []byte(`{"hooks":{"PermissionRequest":[]},"permissions":{"deny":["Read(/health/**)"]}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, direct := range []bool{false, true} {
		path, err := n.assistantCompactionSettings("test-id", n.home, settings, assistantCompaction{window: 400_000, capacity: 1_000_000, pin: true, direct: direct})
		if err != nil {
			t.Fatal(err)
		}
		s, err := readLauncherSettings(path, n.home, n.home)
		if err != nil {
			t.Fatal(err)
		}
		env, _ := s["env"].(map[string]any)
		plugins, _ := s["enabledPlugins"].(map[string]any)
		if _, off := env["CLAUDE_CODE_DISABLE_BUNDLED_SKILLS"]; off == direct || s["hooks"] == nil || s["permissions"] == nil ||
			plugins["feature-dev@claude-plugins-official"] != false {
			t.Fatalf("direct=%v settings %v", direct, s)
		}
	}
}

// claudeAssistantMCPAndToolsWith is claudeAssistantMCPAndToolsFor with the direct prompt profile's built-ins when direct.
func (n *Node) claudeAssistantMCPAndToolsWith(id, cwd string, legacyMCP bool, toolSet string, direct bool) []string {
	flags, _ := n.claudeAssistantMCPFlags(id, cwd, legacyMCP, toolSet, n.assistantOrigin(id) == originInbox, n.preparedMCPMounts(cwd), direct)
	return flags
}

// direct_leader reaches the execution with the role, and its absence (an older manager) is no direct leader.
func TestDirectPromptLeaderMark(t *testing.T) {
	role := assistantwire.SupervisionRoleLeader
	if m := (modelExecution{}).withSupervisionRole(&role).withDirectLeader(true); !m.DirectLeader || m.SupervisionRole != role {
		t.Fatalf("named leader: %+v", m)
	}
	if m := (modelExecution{}).withSupervisionRole(&role); m.DirectLeader {
		t.Fatal("a leader without direct_leader counted as direct")
	}
}

// directGateCheck runs the command gate for testThread in a default-mode conversation whose process started with the
// direct launch or not (procDirect), in a directory the manager prepared as direct or standard (dirDirect).
func directGateCheck(t *testing.T, procDirect, dirDirect bool, origin, cmd string, setup ...func(*Node, string) string) (larkCheckOutcome, int) {
	t.Helper()
	n, fh, home, work := newBypassScriptPolicyTestNode(t, autoApprovePolicy, proto.ModeDefault, false)
	cwd := work
	for _, fn := range setup {
		if next := fn(n, home); next != "" {
			cwd = next
		}
	}
	n.mu.Lock()
	p := n.processes.Session(testThread)
	p.direct, p.cwd, p.origin = procDirect, cwd, origin
	n.assistantPrepared = map[string]assistantPrepareState{assistantPrepareDir(cwd): {direct: dirDirect}}
	n.mu.Unlock()
	res := autoApproveCheck(t, n, cwd, cmd)
	return res, len(fh.interactions())
}

// Under the direct launch (the main conversation, or a direction leader the manager names) a command whose only reason
// for a card is a program name an expansion supplies takes the usual permission flow instead of a card. A process
// without the direct launch (a side chat, the background supervisor, a task Agent, the standard tier) and a directory
// the manager no longer prepares as direct keep the card.
func TestDirectPromptDynamicCommandName(t *testing.T) {
	needsLarkGate(t)
	for _, cmd := range []string{
		`$REPORT_BIN --summary | head -20`,
		`"$TOOLS_DIR/run" --summary`,
		`command -v "$REPORT_BIN" && $REPORT_BIN --summary`,
	} {
		if res, cards := directGateCheck(t, true, true, "", cmd); cards != 0 || res.decision != "" {
			t.Errorf("direct launch %s: decision=%q reason=%q cards=%d, want the usual flow", cmd, res.decision, res.reason, cards)
		}
		if res, cards := directGateCheck(t, false, true, "", cmd); cards != 1 {
			t.Errorf("standard launch %s: decision=%q cards=%d, want a card", cmd, res.decision, cards)
		}
		if res, cards := directGateCheck(t, true, false, "", cmd); cards != 1 {
			t.Errorf("standard directory %s: decision=%q cards=%d, want a card", cmd, res.decision, cards)
		}
	}
}

// Under the direct launch a dynamic program name still asks when the command names lark-cli or a gate, writes through
// a gate, substitutes a command into it, sets an executable-loading variable, or comes from the Inbox, a space, a
// remote runtime or a guest: the outcome is the standard launch's, a card or a refusal.
func TestDirectPromptDynamicCommandNameStillAsks(t *testing.T) {
	needsLarkGate(t)
	inSpace := func(n *Node, home string) string {
		spaceDir := filepath.Join(home, ".persona", "health")
		if err := os.MkdirAll(spaceDir, 0o700); err != nil {
			t.Fatal(err)
		}
		return spaceDir
	}
	inRemote := func(n *Node, _ string) string {
		n.gates().markRemote(testThread)
		return ""
	}
	asGuest := func(n *Node, _ string) string {
		st, _ := n.state.get(testThread)
		st.Guest = []string{"kb_search"}
		n.state.put(testThread, st)
		return ""
	}
	for _, tc := range []struct {
		name, origin, cmd string
		setup             func(*Node, string) string
	}{
		{"names lark-cli", "", `$TOOL im +messages-send --text lark-cli`, nil},
		{"names a gate", "", `$ADMIN --summary; ol status`, nil},
		{"gate write", "", `$REPORT_BIN --summary; ol POST /conversations/c1/messages '{"text":"hi"}'`, nil},
		{"substituted program name", "", `$(printf report) --summary`, nil},
		{"backquoted program name", "", "`printf report` --summary", nil},
		{"substituted argument", "", `$REPORT_BIN --since "$(date +%F)" --summary`, nil},
		{"process substitution input", "", `$REPORT_BIN --input <(printf x) --summary`, nil},
		{"process substitution output", "", `$REPORT_BIN --out >(cat >/dev/null) --summary`, nil},
		{"eval dynamic", "", `eval "$C"`, nil},
		{"eval quoted wrapper", "", `eval 'env' '"$C"'`, nil},
		{"builtin eval", "", `builtin eval "$C"`, nil},
		{"sh -c dynamic", "", `sh -c "$C"`, nil},
		{"bash rcfile -c dynamic", "", `bash --rcfile "$RC" -c "$C"`, nil},
		{"sh -c literal dynamic name", "", `sh -c '$REPORT_BIN --summary'`, nil},
		{"sh -c wrapped dynamic", "", `sh -c 'env "$C" --summary'`, nil},
		{"busybox sh -c dynamic", "", `busybox sh -c "$C"`, nil},
		{"source dynamic with bare dynamic", "", `source "$C"; $REPORT_BIN --summary`, nil},
		{"env wrapper", "", `env "$C" --summary`, nil},
		{"env -S wrapper", "", `env -S "$C"`, nil},
		{"sudo wrapper", "", `sudo "$C" --summary`, nil},
		{"exec wrapper", "", `exec "$C" --summary`, nil},
		{"xargs wrapper", "", `xargs "$C" --summary`, nil},
		{"xargs -I wrapper", "", `xargs -I{} $C --summary`, nil},
		{"command wrapper", "", `command "$C" --summary`, nil},
		{"nohup wrapper", "", `nohup "$C" --summary`, nil},
		{"timeout wrapper", "", `timeout 5 "$C" --summary`, nil},
		{"time wrapper", "", `time "$C" --summary`, nil},
		{"ssh remote dynamic", "", `ssh host "$C"`, nil},
		{"ssh remote literal dynamic", "", `ssh host '$REPORT_BIN --summary'`, nil},
		{"LD_PRELOAD", "", `LD_PRELOAD=./hook.so $REPORT_BIN --summary`, nil},
		{"PATH", "", `PATH=./bin:$PATH $REPORT_BIN --summary`, nil},
		{"inbox", originInbox, `$REPORT_BIN --summary | head -20`, nil},
		{"space", "", `$REPORT_BIN --summary | head -20`, inSpace},
		{"remote runtime", "", `$REPORT_BIN --summary | head -20`, inRemote},
		{"guest", "", `$REPORT_BIN --summary | head -20`, asGuest},
	} {
		var setups []func(*Node, string) string
		if tc.setup != nil {
			setups = append(setups, tc.setup)
		}
		std, stdCards := directGateCheck(t, false, true, tc.origin, tc.cmd, setups...)
		res, cards := directGateCheck(t, true, true, tc.origin, tc.cmd, setups...)
		if cards != stdCards || res.decision != std.decision {
			t.Errorf("%s (%s): direct decision=%q cards=%d, standard decision=%q cards=%d", tc.name, tc.cmd, res.decision, cards, std.decision, stdCards)
		}
		if cards != 1 && res.decision != "deny" {
			t.Errorf("%s (%s): decision=%q reason=%q cards=%d, want a card or a refusal", tc.name, tc.cmd, res.decision, res.reason, cards)
		}
	}
}

// directSession requires a live direct-launch process in a directory the manager currently prepares as direct.
func TestDirectSessionChecksProcAndDirectory(t *testing.T) {
	n, _ := testNode(t)
	cwd := t.TempDir()
	if n.directSession("") || n.directSession("missing") {
		t.Fatal("empty or missing session counted as direct")
	}
	n.mu.Lock()
	n.processes.Register("std", "", &assistantProc{id: "std", cwd: cwd, direct: false})
	n.processes.Register("dir", "", &assistantProc{id: "dir", cwd: cwd, direct: true})
	n.assistantPrepared = map[string]assistantPrepareState{assistantPrepareDir(cwd): {direct: true}}
	n.mu.Unlock()
	if n.directSession("std") {
		t.Fatal("non-direct process counted as direct")
	}
	if !n.directSession("dir") {
		t.Fatal("direct process in direct directory did not count as direct")
	}
	n.mu.Lock()
	n.assistantPrepared[assistantPrepareDir(cwd)] = assistantPrepareState{direct: false}
	n.mu.Unlock()
	if n.directSession("dir") {
		t.Fatal("direct process in standard directory counted as direct")
	}
}

// directDynamicName itself: each condition that keeps the card holds on its own.
func TestDirectDynamicNameConditions(t *testing.T) {
	cfg := proto.AssistantLark{Gates: []proto.CommandGate{{Command: "ol"}}}
	base := larkVerdict{Other: true, Dynamic: true}
	if !directDynamicName(cfg, base, `$TOOL --summary`, false) {
		t.Fatal("a bare dynamic program name was not let through")
	}
	for name, tc := range map[string]struct {
		v    larkVerdict
		cmd  string
		held bool
	}{
		"held":               {base, `$TOOL --summary`, true},
		"not dynamic":        {larkVerdict{Other: true}, `$TOOL --summary`, false},
		"executable env":     {larkVerdict{Other: true, Dynamic: true, ExecutableEnv: true}, `$TOOL --summary`, false},
		"unsure":             {larkVerdict{Other: true, Dynamic: true, Unsure: true}, `$TOOL --summary`, false},
		"unparsed":           {larkVerdict{Other: true, Dynamic: true, Unparsed: true}, `$TOOL --summary`, false},
		"cli write":          {larkVerdict{Other: true, Dynamic: true, CliWrite: true}, `$TOOL --summary`, false},
		"suspect send":       {larkVerdict{Other: true, Dynamic: true, SuspectOutbound: true}, `$TOOL --summary`, false},
		"gated call":         {larkVerdict{Other: true, Dynamic: true, Calls: []larkCall{{}}}, `$TOOL --summary`, false},
		"unread gate":        {larkVerdict{Other: true, Dynamic: true, Unread: []int{0}}, `$TOOL --summary`, false},
		"mentions gate":      {larkVerdict{Other: true, Dynamic: true, NonCallMentionsGateOrCLI: true}, `$TOOL --summary`, false},
		"names lark-cli":     {base, `$TOOL lark-cli`, false},
		"names the gate":     {base, `$TOOL --summary; ol status`, false},
		"refused command":    {larkVerdict{Other: true, Dynamic: true, Deny: "no"}, `$TOOL --summary`, false},
		"substitution":       {base, `$(printf report) --summary`, false},
		"backquotes":         {base, "`printf report` --summary", false},
		"process subst in":   {base, `$TOOL <(printf x)`, false},
		"process subst out":  {base, `$TOOL >(cat >/dev/null)`, false},
		"eval":               {base, `eval "$C"`, false},
		"sh -c dynamic":      {base, `sh -c "$C"`, false},
		"sh -c nested dyn":   {base, `sh -c '$TOOL --summary'`, false},
		"source dynamic":     {base, `source "$F"; $TOOL --summary`, false},
		"env wrapper":        {base, `env "$TOOL" --summary`, false},
		"env -S":             {base, `env -S "$TOOL"`, false},
		"sudo wrapper":       {base, `sudo "$TOOL" --summary`, false},
		"exec wrapper":       {base, `exec "$TOOL" --summary`, false},
		"xargs wrapper":      {base, `xargs "$TOOL" --summary`, false},
		"time clause":        {base, `time "$TOOL" --summary`, false},
		"ssh remote dynamic": {base, `ssh host "$TOOL"`, false},
		"unparsable":         {base, `$TOOL "--summary`, false},
	} {
		if directDynamicName(cfg, tc.v, tc.cmd, tc.held) {
			t.Errorf("%s: let through", name)
		}
	}
}
