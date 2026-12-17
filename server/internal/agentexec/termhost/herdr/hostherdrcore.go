// Package herdr drives the Herdr-core terminal host (host.HerdrCore): the
// runtime behind the Herdr desktop app. It is the execution-domain half of the
// node's Herdr-core cluster; the node supplies the platform process scan, the
// agy presence probe and the Windows login shell through injected hooks, so
// this package never imports internal/node.
//
// A pane is a terminal, its id the terminal's address ("t7"), which a core
// never gives to another terminal. Listing, state, plain-text reads, prompts
// and keys, process → session, events, closing; starting and renaming through
// the app's layout document (hostherdrcore_launch.go). Passive live/color
// viewing uses hostherdrcore_stream.go.
//
//persona:layer application
package herdr

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nwverse/persona/server/internal/agentexec/termhost/hostproc"
	"github.com/nwverse/persona/server/internal/dialogwire"
	"github.com/nwverse/persona/server/internal/herdrcore"
	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/nodeclient"
	"github.com/nwverse/persona/server/internal/proto"
)

// ErrTerminalFinished marks a terminal that has ended or disappeared. The node
// keeps its own send pipeline's sentinel aliased to this value so errors.Is
// stays true across the package boundary.
var ErrTerminalFinished = errors.New("terminal finished")

// CoreHost is herdr-core (hc), the runtime behind the Herdr desktop app.
// Fields stay unexported: the node builds it through NewCoreHost with injected
// adapters, and the white-box tests live in this package.
type CoreHost struct {
	c                 *herdrcore.Client
	listProcs         hostproc.Lister                  // nil uses the empty default; the node injects its scan
	presenceSession   func(pid int) *host.AgentSession // agy conversation probe; nil adds no presence
	windowsLoginShell func() (string, error)           // Windows login shell; nil means no shell injection
	observer          atomic.Pointer[atomic.Bool]      // the current event connection's capability

	mu       sync.Mutex
	failedAt time.Time // when the last terminal.list failed (failErr), for Agents right after a failed Snapshot
	failErr  error
}

// Option configures a CoreHost.
type Option func(*CoreHost)

// WithProcLister injects the platform process-table scan.
func WithProcLister(l hostproc.Lister) Option {
	return func(h *CoreHost) { h.listProcs = l }
}

// WithPresenceSession injects the agy presence conversation probe.
func WithPresenceSession(fn func(pid int) *host.AgentSession) Option {
	return func(h *CoreHost) { h.presenceSession = fn }
}

// WithWindowsLoginShell injects the Windows login-shell resolver.
func WithWindowsLoginShell(fn func() (string, error)) Option {
	return func(h *CoreHost) { h.windowsLoginShell = fn }
}

// NewCoreHost builds the Herdr-core host over a client.
func NewCoreHost(c *herdrcore.Client, opts ...Option) *CoreHost {
	h := &CoreHost{c: c}
	for _, o := range opts {
		o(h)
	}
	return h
}

// defaultProcLister is the fallback when no scan is injected: no processes are
// known, so no wrapper resolution happens. The node always injects its scan.
var defaultProcLister hostproc.Lister = func(context.Context) (map[int]hostproc.Proc, error) {
	return map[int]hostproc.Proc{}, nil
}

var (
	_ host.Host        = (*CoreHost)(nil)
	_ host.Watcher     = (*CoreHost)(nil)
	_ host.PlainScreen = (*CoreHost)(nil)
	_ host.TextTyper   = (*CoreHost)(nil)
	_ host.Organizer   = (*CoreHost)(nil)
	_ host.Launcher    = (*CoreHost)(nil)
	_ host.EnvLauncher = (*CoreHost)(nil)
)

// herdrCorePaneEnv is the variable herdr-core sets in every terminal: its address.
const herdrCorePaneEnv = nodeclient.HerdrCorePaneEnv

// herdrAppDoc is the Herdr app's layout document on the core: its spaces, each with tabs holding terminals. Terminals
// the app opened also carry its ids as labels (herdrSpaceLabel, herdrTabLabel) and its "<space> / <tab>" as where.
const herdrAppDoc = "herdr-app"

const (
	herdrSpaceLabel = "herdr.space"
	herdrTabLabel   = "herdr.tab"
	herdrWhereLabel = "where"
)

// dirSpace prefixes the space of a terminal the Herdr app does not place (started with hc run): its directory.
const dirSpace = "dir:"

// Agent kind literals shared with the node's work-agent naming.
const (
	agyAgent   = "agy"
	traexAgent = "traex"
)

func (h *CoreHost) Kind() string      { return host.HerdrCore }
func (h *CoreHost) PaneEnv() string   { return herdrCorePaneEnv }
func (h *CoreHost) PlainScreen() bool { return !h.CanObserve() }
func (h *CoreHost) CanTypeText() bool { return false }

func (h *CoreHost) Version(ctx context.Context) string { return h.c.Version(ctx) }

// Socket is the core client's socket address (tests and the node default-host check).
func (h *CoreHost) Socket() string { return h.c.Socket }

// hcErr marks herdr-core not running (no socket) as host.ErrNotRunning: it then has no terminals.
func hcErr(err error) error {
	if errors.Is(err, herdrcore.ErrNoSocket) {
		return host.Mark(err, host.ErrNotRunning)
	}
	return err
}

// terminals are this machine's live terminals (a core also lists the machines connected to it: their own nodes list
// those). A list that failed a moment ago fails again at once: the node asks for Agents right after a failed Snapshot,
// and a wedged core must not cost it twice.
func (h *CoreHost) terminals(ctx context.Context) ([]herdrcore.Terminal, error) {
	h.mu.Lock()
	if h.failErr != nil && time.Since(h.failedAt) < time.Second {
		err := h.failErr
		h.mu.Unlock()
		return nil, err
	}
	h.mu.Unlock()
	all, err := h.c.List(ctx)
	if err != nil {
		err = hcErr(err)
		h.mu.Lock()
		h.failedAt, h.failErr = time.Now(), err
		h.mu.Unlock()
		return nil, err
	}
	h.mu.Lock()
	h.failErr = nil
	h.mu.Unlock()
	out := all[:0]
	for _, t := range all {
		if !t.Remote() && t.State == "live" {
			out = append(out, t)
		}
	}
	agentForegrounds(ctx, out, h.listProcs)
	return out, nil
}

// get is terminal.get, with the agent in front where herdr-core names a program above it (agentForegrounds).
func (h *CoreHost) get(ctx context.Context, terminal string) (*herdrcore.Terminal, error) {
	t, err := h.c.Get(ctx, terminal)
	if err != nil {
		return nil, err
	}
	one := []herdrcore.Terminal{*t}
	agentForegrounds(ctx, one, h.listProcs)
	return &one[0], nil
}

// RawTerminal reads terminal.get without wrapper-agent resolution, for callers
// that need the core's unmodified foreground report.
func (h *CoreHost) RawTerminal(ctx context.Context, terminal string) (*herdrcore.Terminal, error) {
	return h.c.Get(ctx, terminal)
}

func (h *CoreHost) Snapshot(ctx context.Context) (*host.Layout, error) {
	return h.snapshot(ctx, false)
}

func (h *CoreHost) Spaces(ctx context.Context) ([]host.Space, error) {
	l, err := h.snapshot(ctx, true)
	if err != nil {
		return nil, err
	}
	return l.Spaces, nil
}

// SnapshotForUpdate is the audited direct-read freshness source: a full
// snapshot that also reads the app document.
func (h *CoreHost) SnapshotForUpdate(ctx context.Context) (*host.Layout, error) {
	return h.snapshot(ctx, true)
}

func (h *CoreHost) snapshot(ctx context.Context, requireDoc bool) (*host.Layout, error) {
	terms, err := h.terminals(ctx)
	if err != nil {
		return nil, err
	}
	var doc struct {
		Spaces []struct {
			ID     string `json:"id"`
			Name   string `json:"name"`
			Folder string `json:"folder"`
			Tabs   []struct {
				ID   string `json:"id"`
				Name string `json:"name"`
			} `json:"tabs"`
		} `json:"spaces"`
	}
	// Agent discovery can place terminals by labels when the app document is unavailable.
	if err := h.c.Doc(ctx, herdrAppDoc, &doc); err != nil && requireDoc {
		return nil, hcErr(err)
	}
	// What the app shows for a space / tab: its name, else the terminal's where label, else the folder / number.
	whereSpace, whereTab := map[string]string{}, map[string]string{}
	for _, t := range terms {
		if i := strings.LastIndex(t.Labels[herdrWhereLabel], " / "); i >= 0 {
			whereSpace[t.Labels[herdrSpaceLabel]] = t.Labels[herdrWhereLabel][:i]
			whereTab[t.Labels[herdrTabLabel]] = t.Labels[herdrWhereLabel][i+3:]
		}
	}
	l := &host.Layout{}
	known := map[string]bool{}
	for i, s := range doc.Spaces {
		label := firstOf(s.Name, whereSpace[s.ID], filepath.Base(s.Folder))
		l.Spaces = append(l.Spaces, host.Space{ID: s.ID, Label: label, Number: i + 1, Cwd: s.Folder})
		known[s.ID] = true
		for j, t := range s.Tabs {
			l.Slots = append(l.Slots, host.Slot{ID: t.ID, SpaceID: s.ID, Label: firstOf(t.Name, whereTab[t.ID], strconv.Itoa(j+1)),
				Number: j + 1})
		}
	}
	for _, t := range terms {
		a := h.fromTerminal(t)
		if !known[a.WorkspaceID] {
			known[a.WorkspaceID] = true
			label := whereSpace[a.WorkspaceID]
			if strings.HasPrefix(a.WorkspaceID, dirSpace) {
				label = filepath.Base(t.Cwd)
			}
			l.Spaces = append(l.Spaces, host.Space{ID: a.WorkspaceID, Label: label, Number: len(l.Spaces) + 1})
		}
		l.Panes = append(l.Panes, a)
	}
	l.Agents = withAgentParents(l.Panes)
	fillSpaceDirectories(l.Spaces, l.Panes)
	return l, nil
}

func firstOf(s ...string) string {
	for _, v := range s {
		if v != "" && v != "." && v != "/" {
			return v
		}
	}
	return ""
}

// fillSpaceDirectories uses actual pane directories only when they agree. A
// workspace may contain panes opened in unrelated folders, so no root is guessed.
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

func (h *CoreHost) Agents(ctx context.Context) ([]host.Agent, error) {
	terms, err := h.terminals(ctx)
	if err != nil {
		return nil, err
	}
	panes := make([]host.Agent, 0, len(terms))
	for _, t := range terms {
		panes = append(panes, h.fromTerminal(t))
	}
	return withAgentParents(panes), nil
}

// withAgentParents keeps the panes that run an agent, each linked to the nearest agent that started it.
func withAgentParents(panes []host.Agent) []host.Agent {
	byAddress := make(map[string]host.Agent, len(panes))
	for _, p := range panes {
		byAddress[host.ParsePane(p.PaneID).ID] = p
	}
	var out []host.Agent
	for _, p := range panes {
		if p.Agent != "" {
			out = append(out, withAgentParent(p, byAddress))
		}
	}
	return out
}

// withAgentParent points a terminal's parent at the nearest ancestor terminal that runs an agent: a sub-agent started
// through a shell or script still belongs to the agent that started the chain. A parent on another machine or with no
// agent above it links nothing.
func withAgentParent(a host.Agent, byAddress map[string]host.Agent) host.Agent {
	seen := map[string]bool{}
	for p := host.ParsePane(a.ParentPaneID).ID; p != "" && !seen[p]; p = host.ParsePane(byAddress[p].ParentPaneID).ID {
		seen[p] = true
		parent, ok := byAddress[p]
		if !ok {
			break
		}
		if parent.Agent != "" {
			a.ParentPaneID = parent.PaneID
			return a
		}
	}
	a.ParentPaneID = ""
	return a
}

func (h *CoreHost) Agent(ctx context.Context, pane host.PaneRef) (*host.Agent, error) {
	t, err := h.get(ctx, pane.ID)
	if err != nil {
		return nil, hcErr(err)
	}
	a := h.fromTerminal(*t)
	return &a, nil
}

// Read uses a passive attach for ANSI, or terminal.read (lines 0) for plain text with soft wraps joined. Asking for history
// makes herdr-core scroll a full-screen program with wheel events to stitch it, holding the user's keys meanwhile, so
// "recent" reads the screen too. Lines cuts it to its last rows.
func (h *CoreHost) Read(ctx context.Context, pane host.PaneRef, o host.ReadOpts) (string, error) {
	if o.ANSI {
		if !h.CanObserve() {
			return "", fmt.Errorf("%w: herdr-core observer size notifications unavailable", host.ErrUnsupported)
		}
		text, err := h.c.ReadANSI(ctx, pane.ID)
		if err != nil {
			return "", hcErr(err)
		}
		if o.Lines > 0 {
			rows := strings.Split(text, "\r\n")
			if len(rows) > o.Lines {
				text = strings.Join(rows[len(rows)-o.Lines:], "\r\n")
			}
		}
		return text, nil
	}
	text, err := h.c.Read(ctx, pane.ID, 0)
	if err != nil {
		return "", hcErr(err)
	}
	if o.Lines > 0 {
		if rows := strings.Split(strings.TrimRight(text, "\n"), "\n"); len(rows) > o.Lines {
			text = strings.Join(rows[len(rows)-o.Lines:], "\n") + "\n"
		}
	}
	return text, nil
}

// SendText: herdr-core cannot type text without submitting it (terminal.send always presses enter; raw input exists
// only on an active attach, which changes viewer size/focus; observer input is ignored).
func (h *CoreHost) SendText(context.Context, host.PaneRef, string) error {
	return fmt.Errorf("%w: herdr-core cannot type text without submitting it", host.ErrUnsupported)
}

// SendKeys passes Persona's key names through: herdr-core takes the same spelling ("enter", "esc", "shift+tab",
// "ctrl+u", "up", "backspace"…).
func (h *CoreHost) SendKeys(ctx context.Context, pane host.PaneRef, keys ...string) error {
	return inputErr(coreSendKeys(ctx, h.c, pane.ID, keys...))
}

// Prompt is terminal.send: a paste and a submit. The terminal is looked at first: once the agent has exited, its last
// state stays on the terminal and the shell under it would run the text as a command, so that is refused with nothing
// typed.
func (h *CoreHost) Prompt(ctx context.Context, pane host.PaneRef, text string) error {
	t, err := h.get(ctx, pane.ID)
	if err != nil {
		return inputErr(err)
	}
	if h.fromTerminal(*t).Agent == "" {
		err := host.Mark(fmt.Errorf("herdr-core: no agent runs in %s any more", pane.ID), host.ErrNotDelivered)
		if t.State != "live" || (t.Foreground != nil && isShell(t.Foreground)) {
			return host.Mark(err, ErrTerminalFinished)
		}
		return err
	}
	return inputErr(h.c.Send(ctx, pane.ID, text))
}

// inputErr marks the herdr-core refusals that typed nothing (host.ErrNotDelivered): a program reporting a dialog
// (blocked, also host.ErrDialogOpen), a finished or missing terminal (also ErrTerminalFinished), or a transient refusal.
func inputErr(err error) error {
	switch {
	case err == nil:
		return nil
	case herdrcore.IsKind(err, "blocked"):
		return host.Mark(host.Mark(err, host.ErrNotDelivered), host.ErrDialogOpen)
	case herdrcore.IsKind(err, "finished"), herdrcore.IsKind(err, "not_found"):
		return host.Mark(host.Mark(hcErr(err), host.ErrNotDelivered), ErrTerminalFinished)
	case herdrcore.IsKind(err, "status_mismatch"), herdrcore.IsKind(err, "unavailable"), errors.Is(err, herdrcore.ErrNoSocket):
		return host.Mark(hcErr(err), host.ErrNotDelivered)
	}
	return err
}

// Close ends the terminal with terminal.kill, which is what closing a pane in the Herdr app does: the app then drops
// the pane (its tab when it was the only one) on its own. A kill is final even for a keep terminal (the app's shells
// are kept; keep restarts a shell only after a loss). The finished record is left for the app, as it leaves it: no
// terminal.rm. A terminal that already finished or is gone counts as closed.
func (h *CoreHost) Close(ctx context.Context, pane host.PaneRef, _, _ string) error {
	t, err := h.c.Kill(ctx, pane.ID)
	if herdrcore.IsKind(err, "not_found") {
		return nil
	}
	if err != nil {
		return hcErr(err)
	}
	if t.State == "live" {
		return fmt.Errorf("herdr-core: %s still runs after terminal.kill", pane.ID)
	}
	return nil
}

// PaneProcesses returns the foreground PID resolved by agentForegrounds, then the terminal's initial PID.
func (h *CoreHost) PaneProcesses(ctx context.Context, pane host.PaneRef) ([]int, error) {
	t, err := h.get(ctx, pane.ID)
	if err != nil {
		return nil, hcErr(err)
	}
	var pids []int
	if t.Foreground != nil && t.Foreground.Pid > 0 {
		pids = append(pids, t.Foreground.Pid)
	}
	if t.Pid > 0 && !slices.Contains(pids, t.Pid) {
		pids = append(pids, t.Pid)
	}
	return pids, nil
}

// Watch is one events.subscribe for every terminal (the core has no per-terminal subscriptions to keep up to date,
// so panes are not needed). Size and keep changes do not change a session. A status into or out of blocked is
// urgent.
func (h *CoreHost) Watch(ctx context.Context, _ []host.PaneRef, changed func(urgent bool)) error {
	support := new(atomic.Bool)
	h.observer.Store(support)
	defer h.observer.CompareAndSwap(support, nil)
	var w waits
	return h.c.SubscribeWithObserverSupport(ctx, func(canObserve bool) {
		support.Store(canObserve)
		changed(false)
	}, func(ev herdrcore.Event) {
		if ev.Type == "size" || ev.Type == "keep" || strings.Contains(ev.Terminal, "/") {
			return
		}
		blocked := ev.Data.Status != nil && ev.Data.Status.State == "blocked"
		changed(ev.Type == "status" && w.changed(ev.Terminal, blocked))
	})
}

// waits remembers, per pane, whether the host last said its agent was blocked, to tell a card's status change (into
// or out of blocked) from the others. A pane it has not heard of yet counts as changed. One Watch call's, not shared.
type waits map[string]bool

func (w *waits) changed(pane string, blocked bool) bool {
	if *w == nil {
		*w = waits{}
	}
	was, known := (*w)[pane]
	(*w)[pane] = blocked
	return !known || was != blocked
}

// hcAgents names the agents herdr-core's status reports (status.app, the program's own word) the way the node does.
var hcAgents = map[string]string{
	"claude-code": "claude",
	"claude":      "claude",
	"codex":       "codex",
	"antigravity": agyAgent,
	"traex":       traexAgent,
	"traecli":     traexAgent,
	"trae-cli":    traexAgent,
	"trae_cli":    traexAgent,
}

// hcStatus maps OSC 7501 states to the node's; error has no counterpart (the program said something failed, not what
// it does now). Keep blocked here: liveStatus cross-checks AGY hooks, summary and screen before healing it.
var hcStatus = map[dialogwire.OSC7501State]string{
	dialogwire.OSC7501Idle: proto.StatusIdle, dialogwire.OSC7501Working: proto.StatusWorking,
	dialogwire.OSC7501Blocked: proto.StatusBlocked, dialogwire.OSC7501Done: proto.StatusDone,
}

// hcProgramStatus keeps the protocol's closed values and maps newer ones to unknown.
func hcProgramStatus(s *herdrcore.Status) *dialogwire.OSC7501Status {
	if s == nil {
		return nil
	}
	state := dialogwire.OSC7501State(s.State)
	if hcStatus[state] == "" && state != dialogwire.OSC7501Error {
		state = dialogwire.OSC7501Unknown
	}
	kind := dialogwire.OSC7501Kind(s.Kind)
	switch kind {
	case dialogwire.OSC7501Permission, dialogwire.OSC7501Question, dialogwire.OSC7501Auth:
	default:
		kind = dialogwire.OSC7501KindUnknown
	}
	return &dialogwire.OSC7501Status{App: s.App, State: state, Kind: kind, Message: s.Msg}
}

// fromTerminal is a terminal as an agent pane without a presence probe. Tests and the node wrapper use it; the host
// uses h.fromTerminal so the injected agy presence hook runs.
func fromTerminal(t herdrcore.Terminal) host.Agent {
	return terminalAgent(t, nil)
}

// FromTerminal is the exported entry the node shim calls with its agy presence probe.
func FromTerminal(t herdrcore.Terminal, presence func(pid int) *host.AgentSession) host.Agent {
	return terminalAgent(t, presence)
}

func (h *CoreHost) fromTerminal(t herdrcore.Terminal) host.Agent {
	return terminalAgent(t, h.presenceSession)
}

// terminalAgent is a terminal as an agent pane. Its agent is what its status names (claude, codex, agy, or traex), else
// what runs in it (an agent that has not reported yet) — none when a shell, classic herdr or nothing is in the
// foreground; its space and slot are the Herdr app's when the app opened it, else its directory.
func terminalAgent(t herdrcore.Terminal, presence func(pid int) *host.AgentSession) host.Agent {
	a := host.Agent{
		Name: t.Name, Cwd: t.Cwd, PaneID: host.PaneRef{Kind: host.HerdrCore, ID: t.Address}.String(),
		WorkspaceID: t.Labels[herdrSpaceLabel], TabID: t.Labels[herdrTabLabel],
		Title: stripSpinner(t.Title), RawTitle: t.Title,
	}
	if t.Parent != "" {
		a.ParentPaneID = host.PaneRef{Kind: host.HerdrCore, ID: t.Parent}.String()
	}
	if a.WorkspaceID == "" {
		a.WorkspaceID, a.TabID = dirSpace+t.Cwd, ""
	}
	if t.State == "finished" || t.Foreground == nil {
		return a // nothing runs (finished): a status left behind is not an agent
	}
	a.ForegroundCwd = t.Foreground.Cwd
	a.ForegroundPID = t.Foreground.Pid
	if len(t.Foreground.Argv) > 0 {
		a.ForegroundArgv = slices.Clone(t.Foreground.Argv)
	}
	if nestedHerdr(t.Foreground) || isShell(t.Foreground) {
		// Classic herdr's client: whatever runs inside belongs to herdr. A shell: the agent that reported the status
		// has exited (herdr-core keeps a program's last status until the terminal's own program ends).
		return a
	}
	fgAgent := ""
	if len(t.Foreground.Argv) > 0 {
		fgAgent = host.AgentProgram(t.Foreground.Argv[0])
	}
	if fgAgent == "" && t.Foreground.Name != "" {
		fgAgent = host.AgentProgram(t.Foreground.Name)
	}
	a.OSC7501 = hcProgramStatus(t.Status)
	if t.Status != nil && t.Status.App != "" {
		app := strings.ToLower(t.Status.App)
		k, ok := hcAgents[app]
		if !ok && fgAgent == traexAgent && app == "trae" {
			k, ok = traexAgent, true
		}
		if !ok {
			return a // a program the node does not drive: left to the panes a compatible CLI may claim
		}
		// TRAE CLI is Codex-compatible and may report OSC 7501 under app "codex".
		// When the terminal's foreground program is TRAE CLI, keep it as traex with its native status.
		if k == "codex" && fgAgent == traexAgent {
			k = traexAgent
		}
		state := a.OSC7501.State
		status := hcStatus[state]
		a.OSC7501.Authoritative = t.Foreground.Pid > 0 && k == fgAgent && (k == "claude" || k == "codex") &&
			status != "" && (state == dialogwire.OSC7501Blocked || t.Status.Kind == "")
		if fgAgent != "" && fgAgent != k {
			// A report can survive the program that emitted it while the pane's foreground changes.
			a.Agent, a.AgentStatus = fgAgent, proto.StatusUnknown
			return withAgyPresence(a, t.Foreground, presence)
		}
		a.Agent = k
		a.AgentStatus = status
		if a.AgentStatus == "" {
			a.AgentStatus = proto.StatusUnknown
		}
		return withAgyPresence(a, t.Foreground, presence)
	}
	if fgAgent != "" {
		a.Agent, a.AgentStatus = fgAgent, proto.StatusUnknown
	}
	return withAgyPresence(a, t.Foreground, presence)
}

// withAgyPresence names an agy terminal's conversation: herdr-core does not report it, the presence lock its agy holds
// open does (agypresence.go, #13603). The probe is injected by the node; a nil probe leaves the session unset.
func withAgyPresence(a host.Agent, fg *herdrcore.Foreground, presence func(pid int) *host.AgentSession) host.Agent {
	if a.Agent == agyAgent && fg != nil && presence != nil {
		a.AgentSession = presence(fg.Pid)
	}
	return a
}

// shells are the programs a terminal returns to when its agent exits.
var shells = map[string]bool{"sh": true, "bash": true, "zsh": true, "fish": true, "dash": true, "ksh": true, "tcsh": true,
	"csh": true, "nu": true, "pwsh": true, "elvish": true, "xonsh": true}

// isShell: the foreground program is a shell (a login shell's name starts with "-").
func isShell(fg *herdrcore.Foreground) bool {
	return hcShell(fg.Name) || len(fg.Argv) > 0 && hcShell(fg.Argv[0])
}

// hcShell: a program herdr-core runs as a terminal's shell. Besides host.ShellProgram's, Windows PowerShell under any of
// its Windows names (`powershell.exe`, a full path to it), which herdr-core opens by default on Windows; the start
// then takes the PowerShell handoff (windowsPaneShellDecision).
func hcShell(name string) bool { return host.ShellProgram(name) || windowsPowerShellProgram(name) }

// windowsShellName normalizes a Windows shell program without depending on the test machine's path semantics.
func windowsShellName(shell string) string {
	shell = strings.ReplaceAll(shell, `\`, "/")
	shell = shell[strings.LastIndex(shell, "/")+1:]
	return strings.TrimSuffix(strings.TrimPrefix(strings.ToLower(shell), "-"), ".exe")
}

// windowsPowerShellProgram reports whether a reported shell program is Windows PowerShell or PowerShell 7.
func windowsPowerShellProgram(shell string) bool {
	shell = windowsShellName(shell)
	return shell == "powershell" || shell == "pwsh"
}

// nestedHerdr: the terminal's foreground program is classic herdr's client. The claude in one of herdr's panes may
// report its OSC 7501 state through it, so this terminal would look like claude's own; it is not an agent here.
func nestedHerdr(fg *herdrcore.Foreground) bool {
	if fg.Name == "herdr" {
		return true
	}
	return len(fg.Argv) > 0 && filepath.Base(fg.Argv[0]) == "herdr"
}

// stripSpinner drops the glyph a busy TUI puts before its title ("✳ fix the build", "⠸ fix the build").
func stripSpinner(title string) string { return host.StripSpinner(title) }
