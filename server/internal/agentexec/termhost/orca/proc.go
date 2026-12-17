package orca

import (
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/nodeclient"
)

// Proc is an agent process in front in one of Orca's terminals. It is the execution-domain projection of the node's
// internal orcaProc value; the node keeps its own value type with unexported fields for its white-box tests and
// converts at the seam. It is a value object built through NewProc.
type Proc struct {
	pid   int
	agent string // claude | codex | traex | omp | agy
	cwd   string
	start time.Time // when it started (to the second; zero when unknown)
	birth string    // macOS process identity for a later directory lookup
}

// NewProc builds an agent-process value.
func NewProc(pid int, agent, cwd string, start time.Time, birth string) Proc {
	return Proc{pid: pid, agent: agent, cwd: cwd, start: start, birth: birth}
}

// Pid is the process id.
func (p Proc) Pid() int { return p.pid }

// Agent is the agent identifier.
func (p Proc) Agent() string { return p.agent }

// Cwd is the process working directory.
func (p Proc) Cwd() string { return p.cwd }

// Start is when the process started.
func (p Proc) Start() time.Time { return p.start }

// Birth is the macOS process identity.
func (p Proc) Birth() string { return p.birth }

// WithBirth returns a copy with the birth mark set.
func (p Proc) WithBirth(birth string) Proc { p.birth = birth; return p }

// Agent identifiers the Orca scans recognize. They are the stable protocol words also used by the agent runtimes.
const (
	agentTraex = "traex"
	agentOmp   = "omp"
	agentAgy   = "agy"
)

var (
	paneRe       = paneEnvRe(nodeclient.OrcaPaneEnv)
	legacyPaneRe = paneEnvRe(nodeclient.OrcaLegacyPaneEnv)
	// A process with a pane of a host nested in Orca's terminal (herdr, herdr-core) belongs to that host: it inherited
	// the Orca terminal's ORCA_PANE_KEY, but Orca's terminal shows the nested host, not it. Other nested ptys (tmux,
	// zellij, screen, script…) are told by their owner instead (ptyOwner), not by a variable: Orca's own Claude agent
	// teams set TMUX in a real pane.
	nestedPaneRes = []*regexp.Regexp{paneEnvRe(nodeclient.HerdrPaneEnv), paneEnvRe(nodeclient.HerdrCorePaneEnv)}
)

// paneEnvRe builds the matcher for a NAME=value environment variable at a NUL/space boundary.
func paneEnvRe(name string) *regexp.Regexp {
	return regexp.MustCompile(`(?:^|[\x00\s])` + regexp.QuoteMeta(name) + `=([^\x00\s]+)`)
}

// PaneOf is the Orca pane key in a process's environment listing ("" when none, or when the process runs in a host
// nested inside Orca's terminal): ORCA_PANE_KEY, else ORCA_AGENT_PANE. Nothing else is taken from it (it also holds
// Orca's hook token).
func PaneOf(env string) string {
	for _, re := range nestedPaneRes {
		if re.MatchString(env) {
			return ""
		}
	}
	if m := paneRe.FindStringSubmatch(env); m != nil {
		return m[1]
	}
	if m := legacyPaneRe.FindStringSubmatch(env); m != nil {
		return m[1]
	}
	return ""
}

// progName is a command line's program as the scans compare it: its base name. The Windows table reader has its own
// ".exe"/".cmd"/".bat"-stripping name and stays in the node package; the Orca ps/proc scans run on Linux and macOS.
func progName(argv0 string) string { return filepath.Base(argv0) }

// isClaudeCmd reports whether argv is the Claude Code program (its native binary or its node/bun script).
func isClaudeCmd(argv []string) bool {
	if len(argv) == 0 {
		return false
	}
	switch progName(argv[0]) {
	case "claude":
		return true
	case "node", "bun":
		return len(argv) > 1 && strings.Contains(argv[1], "claude")
	}
	return false
}

// AgentOfCmd identifies the agent from its command line.
func AgentOfCmd(argv []string) string {
	if isClaudeCmd(argv) {
		return "claude"
	}
	if len(argv) == 0 {
		return ""
	}
	switch progName(argv[0]) {
	case "codex":
		return "codex"
	case agentTraex, "traecli":
		return agentTraex
	case agentOmp:
		return agentOmp
	case "node", "bun":
		if len(argv) > 1 && (progName(argv[1]) == "codex" || strings.Contains(filepath.ToSlash(argv[1]), "/codex/")) {
			return "codex"
		}
	}
	return ""
}

// AgentOfCmdWithAgy is AgentOfCmd for Orca's scans on Linux and macOS, which also take the Antigravity CLI: without it
// an agy in an Orca terminal was no agent pane, so its conversation had no pane to go to and every message to it was
// refused (#16531). Tern and Rex keep AgentOfCmd as it is.
func AgentOfCmdWithAgy(argv []string) string {
	if k := AgentOfCmd(argv); k != "" {
		return k
	}
	if len(argv) > 0 && progName(argv[0]) == agentAgy {
		return agentAgy
	}
	return ""
}

// SortProcs orders each pane's processes: Claude first, then the lowest pid (a wrapper before the program it starts).
func SortProcs(m map[string][]Proc) {
	for _, ps := range m {
		slices.SortFunc(ps, func(a, b Proc) int {
			if (a.agent == "claude") != (b.agent == "claude") {
				if a.agent == "claude" {
					return -1
				}
				return 1
			}
			return a.pid - b.pid
		})
	}
}
