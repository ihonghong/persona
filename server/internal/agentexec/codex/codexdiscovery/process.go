package codexdiscovery

import (
	"context"
	"maps"
	"os"
	"os/exec"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/agentexec/termhost"
	"github.com/nwverse/persona/server/internal/herdr"
	"github.com/nwverse/persona/server/internal/lazyre"
	"github.com/nwverse/persona/server/internal/nodeclient"
)

// Process is a Codex process identified from its argv and environment. The node
// package maps it onto its connection-scoped codexProcess type.
type Process = process

type process struct {
	PID            int
	Home, Endpoint string
	Pane           string
	// HerdrSession is the herdr session Pane is in ("" the default server).
	HerdrSession string
	// Desktop is true for the Codex desktop App GUI process or its bundled stdio
	// app-server, not for CLI or unrelated app-server processes.
	Desktop    bool
	TmuxPane   string // TMUX_PANE (e.g. "%11")
	TmuxSocket string // tmux server socket extracted from TMUX ("" for the default server)
	HerdrCore  string // HC_TERMINAL_ID
	TernPane   string // TERN_PANE
	OrcaHandle string // ORCA_TERMINAL_HANDLE
	OrcaPane   string // ORCA_PANE_KEY / ORCA_AGENT_PANE
}

// HasTakeoverTerminal reports whether the process carries a terminal pane the node
// can take over.
func (p process) HasTakeoverTerminal() bool {
	return p.Pane != "" || p.TmuxPane != "" || p.HerdrCore != "" || p.TernPane != "" || p.OrcaHandle != "" || p.OrcaPane != ""
}

const (
	tmuxPaneEnv           = "TMUX_PANE"
	orcaTerminalHandleEnv = "ORCA_TERMINAL_HANDLE"
	maxPSPathSegments     = 8
)

var (
	codexHomePS          = lazyre.New(`(?:^|\s)CODEX_HOME=(.*?)(?:\s+[A-Za-z_][A-Za-z_0-9]*=|$)`)
	codexHerdrPaneRe     = envVarRe(nodeclient.HerdrPaneEnv)
	codexHerdrSessionRe  = envVarRe(nodeclient.HerdrSessionEnv)
	codexHerdrSocketRe   = envVarRe(nodeclient.HerdrSocketEnv)
	codexTmuxPaneRe      = envVarRe(tmuxPaneEnv)
	codexTmuxRe          = envVarRe("TMUX")
	codexHerdrCorePaneRe = envVarRe(nodeclient.HerdrCorePaneEnv)
	codexTernPaneRe      = envVarRe(nodeclient.TernPaneEnv)
	codexOrcaHandleRe    = envVarRe(orcaTerminalHandleEnv)
	codexOrcaPaneRe      = envVarRe(nodeclient.OrcaPaneEnv)
	codexOrcaLegacyRe    = envVarRe(nodeclient.OrcaLegacyPaneEnv)
)

// envVarRe builds the node package's environment-variable matcher.
func envVarRe(name string) *regexp.Regexp {
	return regexp.MustCompile(`(?:^|[\x00\s])` + name + `=([^\x00\s]+)`)
}

// DesktopAppBundle reports whether exe is inside a Codex desktop App installation.
func DesktopAppBundle(exe string) bool {
	lower := strings.ToLower(strings.ReplaceAll(exe, `\`, "/"))
	return strings.Contains(lower, "/codex.app/") ||
		strings.Contains(lower, "/codex (aperitif).app/") ||
		strings.Contains(lower, "/chatgpt.app/contents/resources/codex") ||
		strings.Contains(lower, "openai.codex") ||
		strings.HasSuffix(lower, "/codex-desktop") ||
		lower == "codex-desktop"
}

// DesktopAppGUI reports whether exe is the Codex desktop App GUI process itself.
func DesktopAppGUI(exe string) bool {
	lower := strings.ToLower(strings.ReplaceAll(exe, `\`, "/"))
	if strings.Contains(lower, "/codex.app/contents/macos/") ||
		strings.Contains(lower, "/codex (aperitif).app/contents/macos/") ||
		strings.HasSuffix(lower, "/codex-desktop") ||
		lower == "codex-desktop" ||
		(strings.Contains(lower, "openai.codex") && (strings.HasSuffix(lower, "/codex.exe") || strings.HasSuffix(lower, "/chatgpt.exe"))) {
		return true
	}
	if strings.Contains(lower, "/chatgpt.app/") && strings.Contains(lower, "/contents/macos/") {
		base := CrossBaseName(lower)
		return base == "codex (aperitif)" || strings.HasPrefix(base, "codex (aperitif) ")
	}
	return false
}

// CrossBaseName returns the last path segment for both Unix and Windows paths.
func CrossBaseName(path string) string {
	path = strings.TrimRight(strings.ReplaceAll(path, `\`, "/"), "/")
	if i := strings.LastIndexByte(path, '/'); i >= 0 {
		return path[i+1:]
	}
	return path
}

// IsBinary reports whether arg is the Codex executable (codex.exe on Windows).
func IsBinary(arg string) bool {
	if ProgName(arg) == "codex" { // ProgName: codex.exe on Windows
		return true
	}
	return strings.EqualFold(CrossBaseName(arg), "codex.exe")
}

// IsJSRuntime reports whether arg is a Node/Bun runtime that may run a Codex shim.
func IsJSRuntime(arg string) bool {
	base := strings.TrimSuffix(strings.ToLower(CrossBaseName(arg)), ".exe")
	return base == "node" || base == "nodejs" || base == "bun"
}

// IsScript reports whether arg is a Codex JS script entrypoint.
func IsScript(arg string) bool {
	switch strings.ToLower(CrossBaseName(arg)) {
	case "codex", "codex.js", "codex.mjs", "codex.cjs":
		return true
	}
	return false
}

// JSRuntimeFlagTakesValue reports whether a Node/Bun flag consumes the next argv.
func JSRuntimeFlagTakesValue(flag string) bool {
	switch flag {
	case "-r", "--require", "--import", "--loader", "--experimental-loader",
		"-C", "--conditions", "--env-file", "--env-file-if-exists",
		"--title", "--max-old-space-size", "--eval", "--print":
		return true
	}
	return false
}

// JSRuntimeScriptIndex locates the script path argument of a node/bun command,
// returning -1 for inline eval/check modes.
func JSRuntimeScriptIndex(args []string) int {
	for i := 1; i < len(args); i++ {
		a := args[i]
		if a == "--" {
			if i+1 < len(args) {
				return i + 1
			}
			return -1
		}
		if strings.HasPrefix(a, "-") {
			if a == "-e" || a == "--eval" || a == "-p" || a == "--print" || a == "-c" || a == "--check" ||
				strings.HasPrefix(a, "--eval=") || strings.HasPrefix(a, "--print=") {
				return -1
			}
			if !strings.Contains(a, "=") && JSRuntimeFlagTakesValue(a) {
				i++
			}
			continue
		}
		return i
	}
	return -1
}

// Command identifies a Codex process from argv and returns its executable/script
// path, trailing Codex arguments, and whether it is the Desktop GUI binary.
func Command(args []string) (execPath string, rest []string, gui bool, ok bool) {
	if len(args) == 0 {
		return "", nil, false, false
	}
	if DesktopAppGUI(args[0]) {
		return args[0], args[1:], true, true
	}
	if IsBinary(args[0]) {
		return args[0], args[1:], false, true
	}
	if IsJSRuntime(args[0]) {
		if idx := JSRuntimeScriptIndex(args); idx > 0 && IsScript(args[idx]) {
			return args[idx], args[idx+1:], false, true
		}
	}
	return "", nil, false, false
}

// GlobalFlagTakesValue reports whether a Codex global flag consumes the next argv.
func GlobalFlagTakesValue(flag string) bool {
	switch flag {
	case "-c", "--config", "-p", "--profile", "-m", "--model", "-C", "--cd",
		"-a", "--ask-for-approval", "-s", "--sandbox", "-i", "--image",
		"--add-dir", "--enable", "--disable", "--local-provider", "--oss-provider",
		"--remote", "--remote-auth-token-env":
		return true
	}
	return false
}

// AppServerIndex returns the index of the "app-server" subcommand in rest, skipping
// Codex global flags and stopping at "--" or any other subcommand.
func AppServerIndex(rest []string) int {
	for i := 0; i < len(rest); i++ {
		a := rest[i]
		if a == "--" {
			return -1
		}
		if a == "app-server" {
			return i
		}
		if strings.HasPrefix(a, "-") {
			if !strings.Contains(a, "=") && GlobalFlagTakesValue(a) {
				i++
			}
			continue
		}
		return -1
	}
	return -1
}

// AppServerArgs parses flags and the first positional subcommand after app-server.
func AppServerArgs(after []string) (listen, subcmd string) {
	for i := 0; i < len(after); i++ {
		a := after[i]
		if a == "--" {
			break
		}
		if a == "--listen" && i+1 < len(after) {
			listen = after[i+1]
			i++
			continue
		}
		if strings.HasPrefix(a, "--listen=") {
			listen = strings.TrimPrefix(a, "--listen=")
			continue
		}
		if strings.HasPrefix(a, "-") {
			if !strings.Contains(a, "=") && (a == "--session-source" || GlobalFlagTakesValue(a)) {
				i++
			}
			continue
		}
		if subcmd == "" {
			subcmd = a
		}
	}
	return listen, subcmd
}

// ParseArgs classifies one process from its pid, argv and environment listing.
func ParseArgs(pid int, args []string, env string) (Process, bool) {
	execPath, rest, gui, ok := Command(args)
	if !ok {
		return Process{}, false
	}
	// Run app-server detection even when gui is true: Windows packages bundle codex.exe under OpenAI.Codex, which
	// matches DesktopAppGUI and can also be launched with `app-server [--listen ...]`.
	at := AppServerIndex(rest)
	p := Process{PID: pid}
	herdrEnv := map[string]string{}
	if strings.ContainsRune(env, '\x00') {
		for _, v := range strings.Split(env, "\x00") {
			switch {
			case strings.HasPrefix(v, nodeclient.HerdrPaneEnv+"="):
				p.Pane = strings.TrimPrefix(v, nodeclient.HerdrPaneEnv+"=")
			case strings.HasPrefix(v, "CODEX_HOME="):
				p.Home = strings.TrimPrefix(v, "CODEX_HOME=")
			case strings.HasPrefix(v, tmuxPaneEnv+"="):
				p.TmuxPane = strings.TrimPrefix(v, tmuxPaneEnv+"=")
			case strings.HasPrefix(v, "TMUX="):
				p.TmuxSocket = termhost.TmuxSocket(strings.TrimPrefix(v, "TMUX="))
			case strings.HasPrefix(v, nodeclient.HerdrCorePaneEnv+"="):
				p.HerdrCore = strings.TrimPrefix(v, nodeclient.HerdrCorePaneEnv+"=")
			case strings.HasPrefix(v, nodeclient.TernPaneEnv+"="):
				p.TernPane = strings.TrimPrefix(v, nodeclient.TernPaneEnv+"=")
			case strings.HasPrefix(v, orcaTerminalHandleEnv+"="):
				p.OrcaHandle = strings.TrimPrefix(v, orcaTerminalHandleEnv+"=")
			case strings.HasPrefix(v, nodeclient.OrcaPaneEnv+"="):
				p.OrcaPane = strings.TrimPrefix(v, nodeclient.OrcaPaneEnv+"=")
			case strings.HasPrefix(v, nodeclient.OrcaLegacyPaneEnv+"="):
				if p.OrcaPane == "" {
					p.OrcaPane = strings.TrimPrefix(v, nodeclient.OrcaLegacyPaneEnv+"=")
				}
			default:
				for _, name := range []string{nodeclient.HerdrSessionEnv, nodeclient.HerdrSocketEnv} {
					if value, ok := strings.CutPrefix(v, name+"="); ok {
						herdrEnv[name] = value
					}
				}
			}
		}
	} else if env != "" {
		if m := codexHomePS.FindStringSubmatch(env); m != nil {
			p.Home = m[1]
		}
		if m := codexHerdrPaneRe.FindStringSubmatch(env); m != nil {
			p.Pane = m[1]
		}
		if m := codexHerdrSessionRe.FindStringSubmatch(env); m != nil {
			herdrEnv[nodeclient.HerdrSessionEnv] = m[1]
		}
		if m := codexHerdrSocketRe.FindStringSubmatch(env); m != nil {
			herdrEnv[nodeclient.HerdrSocketEnv] = m[1]
		}
		if m := codexTmuxPaneRe.FindStringSubmatch(env); m != nil {
			p.TmuxPane = m[1]
		}
		if m := codexTmuxRe.FindStringSubmatch(env); m != nil {
			p.TmuxSocket = termhost.TmuxSocket(m[1])
		}
		if m := codexHerdrCorePaneRe.FindStringSubmatch(env); m != nil {
			p.HerdrCore = m[1]
		}
		if m := codexTernPaneRe.FindStringSubmatch(env); m != nil {
			p.TernPane = m[1]
		}
		if m := codexOrcaHandleRe.FindStringSubmatch(env); m != nil {
			p.OrcaHandle = m[1]
		}
		if m := codexOrcaPaneRe.FindStringSubmatch(env); m != nil {
			p.OrcaPane = m[1]
		} else if m := codexOrcaLegacyRe.FindStringSubmatch(env); m != nil {
			p.OrcaPane = m[1]
		}
	}
	if p.Pane != "" {
		p.HerdrSession = herdr.EnvSession(func(name string) string { return herdrEnv[name] })
	}
	if at >= 0 {
		listen, subcmd := AppServerArgs(rest[at+1:])
		if subcmd == "proxy" || subcmd == "daemon" {
			// `codex app-server proxy` and `codex app-server daemon` are background/forwarding helpers,
			// not a local Desktop GUI or private stdio app-server.
			p.Endpoint = listen
			p.Desktop = false
			return p, true
		}
		if listen != "" {
			p.Endpoint = listen
		} else {
			p.Endpoint = "stdio://"
		}
	} else if len(rest) > 0 && (rest[0] == "proxy" || rest[0] == "daemon") {
		p.Desktop = false
		return p, true
	}
	// The Codex desktop App itself or its bundled private stdio app-server (not a shared --listen daemon,
	// app-server proxy/daemon subcommand, or an unrelated CLI/assistant app-server).
	p.Desktop = gui || (at >= 0 && p.Endpoint == "stdio://" && DesktopAppBundle(execPath))
	return p, true
}

// IsRegularFile reports whether path is an existing regular file.
func IsRegularFile(path string) bool {
	st, err := os.Stat(path)
	return err == nil && st.Mode().IsRegular()
}

// ReassembleAbsPathAt rejoins a space-containing absolute path that ps display
// output split across fields[start..], only when the first segment does not itself
// exist as a regular file and a joined prefix does.
func ReassembleAbsPathAt(args []string, start int, isFile func(string) bool) []string {
	if start < 0 || start+1 >= len(args) || !strings.HasPrefix(args[start], "/") || isFile(args[start]) {
		return args
	}
	joined := args[start]
	limit := min(len(args), start+1+maxPSPathSegments)
	for k := start + 1; k < limit; k++ {
		if strings.HasPrefix(args[k], "-") || strings.Contains(args[k], "=") {
			break
		}
		joined += " " + args[k]
		if isFile(joined) {
			out := make([]string, 0, len(args)-(k-start))
			out = append(out, args[:start]...)
			out = append(out, joined)
			out = append(out, args[k+1:]...)
			return out
		}
	}
	return args
}

// ReassemblePSCommand repairs a ps-split command line, including a JS runtime's script.
func ReassemblePSCommand(args []string, isFile func(string) bool) []string {
	args = ReassembleAbsPathAt(args, 0, isFile)
	if len(args) > 1 && IsJSRuntime(args[0]) {
		if idx := JSRuntimeScriptIndex(args); idx > 0 {
			args = ReassembleAbsPathAt(args, idx, isFile)
		}
	}
	return args
}

// ScanPS lists Codex processes from `ps -E -ww`, which prints every process of the
// user with its environment (the fallback when the in-process table is unavailable).
func ScanPS() ([]Process, bool) {
	var out []Process
	ok := true
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	b, err := exec.CommandContext(ctx, "ps", "-E", "-ww", "-o", "pid=,command=", "-U", strconv.Itoa(os.Getuid())).Output()
	if err != nil {
		return nil, false
	}
	for _, line := range strings.Split(string(b), "\n") {
		fields := strings.Fields(line)
		if len(fields) < 2 {
			continue
		}
		pid, err := strconv.Atoi(fields[0])
		if err != nil {
			continue
		}
		if p, ok := ParseArgs(pid, ReassemblePSCommand(fields[1:], IsRegularFile), line); ok {
			out = append(out, p)
		}
	}
	return out, ok
}

// ScanParsed walks an already-read argv map (the node /proc walk) with empty
// environments; callers then read each candidate's environment and call ParseArgs.
// It is provided for parity with the node orchestration and sorted output.
func ScanFromArgv(procs map[int][]string, readEnv func(pid int) (string, error)) ([]Process, bool) {
	var out []Process
	ok := true
	for _, pid := range slices.Sorted(maps.Keys(procs)) {
		args := procs[pid]
		if _, match := ParseArgs(pid, args, ""); !match {
			continue
		}
		env, err := readEnv(pid)
		if err != nil {
			if !os.IsNotExist(err) {
				ok = false
			}
			continue
		}
		if p, match := ParseArgs(pid, args, env); match {
			out = append(out, p)
		}
	}
	return out, ok
}
