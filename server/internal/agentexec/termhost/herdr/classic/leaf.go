package classic

import (
	"context"
	"fmt"
	"path/filepath"
	"runtime"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	termherdr "github.com/nwverse/persona/server/internal/agentexec/termhost/herdr"
	"github.com/nwverse/persona/server/internal/herdr"
	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/localpath"
	"github.com/nwverse/persona/server/internal/nodeclient"
	"github.com/nwverse/persona/server/internal/osproc"
	"github.com/nwverse/persona/server/internal/rpc"
)

// errTerminalFinished marks a terminal that has ended or disappeared. The node
// aliases its own sentinel to the parent termhost/herdr value so errors.Is stays
// true across the package boundary.
var errTerminalFinished = termherdr.ErrTerminalFinished

// Agent kinds the classic driver recognises. Literal values mirror the node
// constants; they stay local so this package does not import internal/node.
const (
	piAgent     = "pi"
	cursorAgent = "cursor"
	agyAgent    = "agy"
	traexAgent  = "traex"
)

// HerdrAgentEnv tells herdr which agent a pane runs.
const HerdrAgentEnv = "HERDR_AGENT"

// herdrPaneEnv / session / socket env names come from nodeclient so wire/env
// literals never drift.
const (
	herdrPaneEnv    = nodeclient.HerdrPaneEnv
	herdrSessionEnv = nodeclient.HerdrSessionEnv
	herdrSocketEnv  = nodeclient.HerdrSocketEnv
)

// assignShells are the shells whose `VAR=val cmd` runs cmd with VAR set and
// leaves the shell without it.
var assignShells = map[string]bool{
	"sh": true, "bash": true, "zsh": true, "dash": true,
	"ksh": true, "mksh": true, "fish": true,
}

// TakesAssign reports whether every shell name (or path, "-zsh" login form) is
// one of assignShells and at least one was given.
func TakesAssign(shells ...string) bool {
	for _, s := range shells {
		if !assignShells[strings.TrimPrefix(filepath.Base(s), "-")] {
			return false
		}
	}
	return len(shells) > 0
}

// HerdrAgentName is what herdr calls an agent of kind, "" for one it has no
// integration for and on Windows, where herdr does not read HERDR_AGENT.
func HerdrAgentName(kind string) string {
	if runtime.GOOS == "windows" {
		return ""
	}
	switch kind {
	case "claude", "codex", piAgent, cursorAgent, agyAgent:
		return kind
	}
	return ""
}

// ClassicHerdrHost marks the classic Herdr driver. Node keeps a thin wrapper
// around Host that preserves its historical lowercase field surface; the
// wrapper promotes this marker, so agent naming recognises it across packages.
type ClassicHerdrHost interface {
	IsClassicHerdrHost()
}

// IsClassicHerdrHost marks Host as the classic Herdr driver.
func (h *Host) IsClassicHerdrHost() {}

// HerdrAgentFor is the HERDR_AGENT value for an agent of kind started in
// launch's panes: HerdrAgentName on the classic host, "" on other hosts.
func HerdrAgentFor(launch host.Launcher, kind string) string {
	if _, ok := launch.(ClassicHerdrHost); !ok {
		return ""
	}
	return HerdrAgentName(kind)
}

// TypedHerdrAgent is HerdrAgentFor for a command typed into a pane whose shell
// is shells.
func TypedHerdrAgent(launch host.Launcher, kind string, shells ...string) string {
	if powerShellPane(shells...) {
		return HerdrAgentFor(launch, kind)
	}
	if !TakesAssign(shells...) {
		return ""
	}
	return HerdrAgentFor(launch, kind)
}

// WithHerdrAgent is the command line cmd with HERDR_AGENT=agent in front.
func WithHerdrAgent(agent, cmd string) string {
	if agent == "" {
		return cmd
	}
	if runtime.GOOS == "windows" {
		return localEnvironment(HerdrAgentEnv, agent, cmd)
	}
	return HerdrAgentEnv + "=" + agent + " " + cmd
}

// shellProgram reports whether a foreground program's name or path identifies
// a shell, delegating to the shared host classifier.
func shellProgram(name string) bool { return host.ShellProgram(name) }

// ShellPromptHelper reports whether a shell's child is a long-lived helper its
// prompt theme starts (powerlevel10k's gitstatusd).
func ShellPromptHelper(cmd string) bool {
	return strings.HasPrefix(filepath.Base(cmd), "gitstatusd")
}

// realPath resolves an existing path through the shared local-path resolver,
// using the standard symlink evaluation (the nil pass the node's realPath uses).
func realPath(p string) string {
	return localpath.ResolveExisting(p, filepath.EvalSymlinks)
}

// --- bracketed paste -------------------------------------------------------

const (
	pasteStart  = "\x1b[200~"
	pasteEnd    = "\x1b[201~"
	inertEscape = "<ESC>"
)

// orcaSubmitGap is the base of orcaPasteGap.
var orcaSubmitGap = 150 * time.Millisecond

// orcaPasteGap is how long the agent gets to take a paste before the enter
// that submits it: a base, a little more per line, capped at one second.
func orcaPasteGap(text string) time.Duration {
	return min(orcaSubmitGap+time.Duration(strings.Count(text, "\n"))*10*time.Millisecond, time.Second)
}

// inertControls makes text safe to paste: ESC becomes inertEscape and every
// other control character but newline/CR/tab becomes <U+XXXX>; invalid UTF-8
// becomes U+FFFD via range.
func inertControls(text string) string {
	if utf8.ValidString(text) && !strings.ContainsFunc(text, pasteControl) {
		return text
	}
	var b strings.Builder
	for _, r := range text {
		switch {
		case r == '\x1b':
			b.WriteString(inertEscape)
		case pasteControl(r):
			fmt.Fprintf(&b, "<U+%04X>", r)
		default:
			b.WriteRune(r)
		}
	}
	return b.String()
}

func pasteControl(r rune) bool {
	return unicode.Is(unicode.Cc, r) && r != '\n' && r != '\r' && r != '\t'
}

// --- Windows shell command construction -------------------------------------

// windowsPowerShellPane is the singleton sentinel for a PowerShell pane.
const windowsPowerShellPane = "windows-powershell"

// powerShellPane reports the singleton sentinel made by the Windows shell
// decision; a shell name alone never selects the handoff.
func powerShellPane(shells ...string) bool {
	return len(shells) == 1 && shells[0] == windowsPowerShellPane
}

// powerShellQuote makes s one single-quoted PowerShell string.
func powerShellQuote(s string) string {
	return "'" + strings.NewReplacer(
		"'", "''",
		"‘", "‘‘",
		"’", "’’",
	).Replace(s) + "'"
}

// localEnvironment builds the command that sets a process-local environment
// variable before running command: PowerShell on Windows, sh-style otherwise.
func localEnvironment(name, value, command string) string {
	if runtime.GOOS == "windows" {
		return "[Environment]::SetEnvironmentVariable(" + powerShellQuote(name) + ", " + powerShellQuote(value) + ", 'Process'); " + command
	}
	return name + "=" + osproc.ShellQuote(value) + " " + command
}

// --- home space -------------------------------------------------------------

// homeSpaceLabel is the home space's herdr label.
const homeSpaceLabel = "Persona ~/"

// ordinarySpaceLabel maps a caller-given label to one that is never exactly the
// home space label.
func ordinarySpaceLabel(label string) string {
	if label != homeSpaceLabel {
		return label
	}
	return strings.TrimSuffix(label, "/")
}

// homeSpaceCandidate reports whether s can be the home space of on: the classic
// Host's own server, labelled exactly homeSpaceLabel and not a named session.
func homeSpaceCandidate(on any, s host.Space) bool {
	if _, ok := on.(*Host); !ok || s.Label != homeSpaceLabel {
		return false
	}
	session, _ := herdr.SplitID(s.ID)
	return session == ""
}

// homeSpaceAmong returns the lowest-id home candidate among spaces, "" when none.
func homeSpaceAmong(on any, spaces []host.Space) string {
	home := ""
	for _, s := range spaces {
		if homeSpaceCandidate(on, s) && (home == "" || s.ID < home) {
			home = s.ID
		}
	}
	return home
}

// homeSpaceRenameRefused is the home_space_rename refusal in ctx's language. It
// carries no delivery data (unlike a send refusal), so it builds rpc.Error
// directly and stays free of untyped maps.
func homeSpaceRenameRefused(ctx context.Context) error {
	return &rpc.Error{Code: homeSpaceRename, Message: i18n.T(i18n.From(ctx), "rpc-errors."+homeSpaceRename)}
}

const homeSpaceRename = "home_space_rename"

// --- layout helpers ---------------------------------------------------------

// SpaceDirectory attributes a workspace to a directory, optionally marked as a
// fallback derived from a foreground cwd.
type SpaceDirectory struct {
	Workspace string
	Cwd       string
	Fallback  bool
}

// fillSpaceDirectories fills empty workspace Cwds from pane cwds when the panes
// agree on a directory.
func fillSpaceDirectories(spaces []host.Space, panes []host.Agent) {
	dirs := map[string]string{}
	conflict := map[string]bool{}
	for _, p := range panes {
		if p.Cwd == "" {
			continue
		}
		if old := dirs[p.WorkspaceID]; old != "" && old != p.Cwd {
			conflict[p.WorkspaceID] = true
		}
		dirs[p.WorkspaceID] = p.Cwd
	}
	for i := range spaces {
		if spaces[i].Cwd == "" && !conflict[spaces[i].ID] {
			spaces[i].Cwd = dirs[spaces[i].ID]
		}
	}
}

// withoutPane clones agents minus pane.
func withoutPane(agents []host.Agent, pane string) []host.Agent {
	out := make([]host.Agent, 0, len(agents))
	for _, a := range agents {
		if a.PaneID != pane {
			out = append(out, a)
		}
	}
	return out
}

// --- watch de-duplication ---------------------------------------------------

// waits tracks the last blocked state per pane for one event stream so a
// repeated status does not re-emit a change.
type waits map[string]bool

func (w *waits) changed(pane string, blocked bool) bool {
	if *w == nil {
		*w = map[string]bool{}
	}
	prev, ok := (*w)[pane]
	if ok && prev == blocked {
		return false
	}
	(*w)[pane] = blocked
	return true
}

// restingShell is the optional capability PaneShellAtRest implements.
type restingShell interface {
	PaneShellAtRest(ctx context.Context, pane host.PaneRef) (bool, error)
}
