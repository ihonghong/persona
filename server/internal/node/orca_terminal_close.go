package node

import (
	"context"
	"errors"
	"path/filepath"
	"time"

	"github.com/nwverse/persona/server/internal/agentexec/termhost"
	"github.com/nwverse/persona/server/internal/agentexec/termhost/hostproc"
	"github.com/nwverse/persona/server/internal/agentexec/termhost/orca"
	"github.com/nwverse/persona/server/internal/agentexec/termhost/orcahost"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/proto"
)

const (
	orcaHandleToken      = orcahost.HandleToken
	orcaIncarnationToken = orcahost.IncarnationToken
)

// orcaTerminalOwner ties the session to the original terminal.create receipt
// and birth of the local PTY's root process. The shell environment alone
// cannot identify the terminal because other processes can inherit it.
type orcaTerminalOwner struct {
	Pane        string `json:"pane"`
	Workspace   string `json:"workspace"`
	Handle      string `json:"handle"`
	Incarnation string `json:"incarnation"`
	RootPID     int    `json:"root_pid"`
	RootStart   string `json:"root_start"`
	TaskID      string `json:"task_id,omitempty"` // Set only when this task created the terminal.
	TaskToken   string `json:"task_token,omitempty"`
}

type orcaStartTerminal struct {
	id string // empty until a runtime that assigns its own session id is bound
	orcaTerminalOwner
}

// markOrcaTerminal runs only after newTab created a terminal. An adopted pane
// and a retry in a kept pane never mint a new ownership record or task receipt.
func (h *orcaHost) markOrcaTerminal(ctx context.Context, pane host.PaneRef, id string) {
	t, _ := h.Created(pane.ID)
	if t.Handle == "" || t.IncarnationID == "" || t.WorktreeID == "" || !t.AcceptedCreateEnv || t.ProcessID <= 0 {
		return
	}
	start := procStartMark(t.ProcessID)
	if start == "" {
		return
	}
	h.BindCreation(pane.ID, t, func() {
		h.mu.Lock()
		defer h.mu.Unlock()
		owner := orcaTerminalOwner{Pane: pane.String(), Workspace: t.WorktreeID, Handle: t.Handle,
			Incarnation: t.IncarnationID, RootPID: t.ProcessID, RootStart: start}
		if ts := taskSpaceIn(ctx, h); ts != nil {
			owner.TaskID = ts.task
		}
		if task, _ := ctx.Value(taskTerminalStartKey{}).(*taskTerminalStart); task != nil {
			owner.TaskToken = task.token
			task.pane = pane.String()
		}
		if h.agentTabs == nil {
			h.agentTabs = map[string]orcaStartTerminal{}
		}
		h.agentTabs[pane.ID] = orcaStartTerminal{id: id, orcaTerminalOwner: owner}
	})
}

func (h *orcaHost) claimTerminalOwner(pane, id string) *orcaTerminalOwner {
	if !validID(id) {
		return nil
	}
	ref := host.ParsePane(pane)
	if ref.Kind != host.Orca {
		return nil
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	start, ok := h.agentTabs[ref.ID]
	if !ok || start.id != "" && start.id != id {
		return nil
	}
	start.id = id
	h.agentTabs[ref.ID] = start
	return &start.orcaTerminalOwner
}

// orcaFinishedOwnerLocked checks the saved receipt against the snapshot. Use
// fallback only for upstream's live marks that have no saved receipt. n.mu held.
func (n *Node) orcaFinishedOwnerLocked(p host.Agent, id, fallback string) string {
	if !validID(id) {
		return fallback
	}
	st, _ := n.state.get(id)
	o := st.OrcaTerminal
	if o == nil {
		return fallback
	}
	if st.Pane != p.PaneID || o.Pane != p.PaneID || o.Workspace != p.WorkspaceID ||
		o.Handle == "" || o.Incarnation == "" || o.Handle != p.Tokens[orcaHandleToken] || o.Incarnation != p.Tokens[orcaIncarnationToken] {
		return ""
	}
	return id
}

func orcaTerminalRefusal() error { return terminalChangedRefusal() }

// closeRejectedBackendTab can release a launch receipt only after the new
// terminal is confirmed closed. Orca's ordinary close ignores the kill receipt.
func (n *Node) closeRejectedBackendTab(ctx context.Context, launch host.Launcher, created *host.Created, ws string) bool {
	h, ok := launch.(*orcaHost)
	if !ok {
		return n.closeNewTab(ctx, launch, created, ws)
	}
	if adoptedPane(ctx) != nil {
		return false
	}
	made, _ := h.Created(created.Pane.ID)
	pane := created.Pane.String()
	owner := orcaTerminalOwner{Pane: pane, Workspace: made.WorktreeID, Handle: made.Handle, Incarnation: made.IncarnationID}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	t, err := h.orcaCloseTarget(ctx, pane, &owner, false)
	return err == nil && t.Handle != "" && n.hosts.Get(host.Orca) == h && h.CloseVerified(ctx, t) == nil
}

// terminalChangedRefusal refuses a close of a stopped Agent whose terminal changed or is in use (Orca's or herdr's,
// close_after_exit.go): agent_busy, which the hub words by its reason (apierr's reasonKeys, #17057); the words here stay
// English, as they were for a hub that does not.
func terminalChangedRefusal() error { return orca.TerminalChangedRefusal() }

func (h *orcaHost) orcaCloseTarget(ctx context.Context, pane string, owner *orcaTerminalOwner, task bool) (orcahost.CloseTerminal, error) {
	var expected orcahost.CloseTerminal
	if owner != nil && owner.Pane == pane {
		expected = orcahost.CloseTerminal{Handle: owner.Handle, IncarnationID: owner.Incarnation, WorktreeID: owner.Workspace}
	}
	return h.CloseTarget(ctx, pane, expected, task, orcaTerminalRefusal)
}

// stoppedOrcaShell checks local rebinding after the engine and process reads.
// The caller holds the session's recovery lock when closing.
func (n *Node) stoppedOrcaShell(id, pane string, owner *orcaTerminalOwner) bool {
	st, ok := n.state.get(id)
	if !ok || st.Pane != pane || st.OrcaTerminal == nil || *st.OrcaTerminal != *owner ||
		st.PendingSwitch != nil || n.restarting(id) || n.isAssistantSession(id) {
		return false
	}
	if r := n.starts.get(id); r != nil && r.ended.IsZero() {
		return false
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	for sid, a := range n.agents {
		if sid == id || a.PaneID == pane {
			return false
		}
	}
	_, kept := n.keptStarts[pane]
	return (n.panes[pane] == "" || n.panes[pane] == id) && !kept && n.codexWaiting[pane] == nil &&
		!n.driving[id] && n.terms[id] == nil && n.terms[panePrefix+pane] == nil
}

func (n *Node) orcaStoppedTarget(ctx context.Context, h *orcaHost, id, pane string, st sessionState) (orcahost.CloseTerminal, orcaShell, error) {
	if st.OrcaTerminal == nil || !n.stoppedOrcaShell(id, pane, st.OrcaTerminal) {
		return orcahost.CloseTerminal{}, orcaShell{}, orcaTerminalRefusal()
	}
	t, err := h.orcaCloseTarget(ctx, pane, st.OrcaTerminal, false)
	if err != nil || t.Handle == "" {
		return t, orcaShell{}, err
	}
	// Read the exact incarnation: unlike terminal display, a close must
	// never retry inspection through a replacement pane handle.
	pid, idle := h.IdleShellPID(ctx, t)
	if !idle {
		return orcahost.CloseTerminal{}, orcaShell{}, orcaTerminalRefusal()
	}
	shell, ok := h.inspectCloseShell(ctx, *st.OrcaTerminal, 0)
	if !ok || pid <= 0 || pid != shell.pid || st.Cwd != "" && (shell.cwd == "" || filepath.Clean(shell.cwd) != filepath.Clean(st.Cwd)) ||
		!n.stoppedOrcaShell(id, pane, st.OrcaTerminal) {
		return orcahost.CloseTerminal{}, orcaShell{}, orcaTerminalRefusal()
	}
	return t, shell, nil
}

// closeStoppedOrca rechecks the original shell and placement after authorization.
// Use terminal.close (one pane), so a newly split sibling cannot be closed too.
func (n *Node) closeStoppedOrca(ctx context.Context, h *orcaHost, id, pane string, st sessionState, before func() error) (bool, error) {
	t, shell, err := n.orcaStoppedTarget(ctx, h, id, pane, st)
	if err != nil || t.Handle == "" {
		return false, err
	}
	if before != nil {
		if err := before(); err != nil {
			return false, err
		}
	}
	after, current, err := n.orcaStoppedTarget(ctx, h, id, pane, st)
	if err != nil || after.Handle == "" {
		return false, err
	}
	if shell != current || n.hosts.Get(host.Orca) != h {
		return false, orcaTerminalRefusal()
	}
	err = h.CloseVerified(ctx, after)
	return err == nil, orcaErr(err)
}

type orcaTaskProcess struct {
	terminal orcahost.CloseTerminal
	owner    orcaTerminalOwner
	agent    host.Agent
	pid      int
	start    string
}

func (n *Node) orcaTaskAgent(ctx context.Context, h *orcaHost, target devicewire.TaskTerminal, closing bool) orcaTaskProcess {
	st, ok := n.state.get(target.SessionID)
	o := st.OrcaTerminal
	if !ok || o == nil || st.Pane != target.PaneID || o.TaskToken != target.Token {
		return orcaTaskProcess{}
	}
	t, err := h.orcaCloseTarget(ctx, target.PaneID, o, closing)
	if err != nil || t.Handle == "" || t.TabID != target.TabID || t.WorktreeID != target.WorkspaceID {
		return orcaTaskProcess{}
	}
	procs, err := h.scan()
	ps := procs[t.PaneKey()]
	if err != nil || len(ps) != 1 || ps[0].pid <= 0 {
		return orcaTaskProcess{}
	}
	p := ps[0]
	a, live := n.agent(target.SessionID)
	if !live || a.PaneID != target.PaneID || a.Agent != p.agent || a.Attention != "" ||
		(a.Agent != "claude" && a.Agent != "codex") || a.Agent == "claude" && n.sessionOfPID(target.PaneID, p.pid) != target.SessionID {
		return orcaTaskProcess{}
	}
	return orcaTaskProcess{terminal: t, owner: *o, agent: a, pid: p.pid, start: procStartMark(p.pid)}
}

func (n *Node) closeOrcaTaskTerminal(ctx context.Context, h *orcaHost, target devicewire.TaskTerminal, authorize func() bool) string {
	const skipped = devicewire.TaskTerminalSkipped
	first := n.orcaTaskAgent(ctx, h, target, true)
	if first.pid != target.PID || first.start != target.Process || !n.taskTerminalAtRest(ctx, target, first.agent) {
		return skipped
	}
	original, ok := h.inspectOrcaTaskProcess(ctx, first)
	if !ok || !authorize() {
		return skipped
	}
	// Recheck work, live bindings and the direct layout after authorization.
	if err := n.refreshHosts(ctx, h); err != nil || !n.taskTerminalAtRest(ctx, target, first.agent) {
		return skipped
	}
	last := n.orcaTaskAgent(ctx, h, target, true)
	if last.pid != target.PID || last.start != target.Process || last.owner != first.owner {
		return skipped
	}
	current, ok := h.inspectOrcaTaskProcess(ctx, last)
	if !ok || current != original || procStartMark(last.pid) != last.start ||
		n.hosts.Get(host.Orca) != h || !n.taskTerminalLocallyIdle(target, last.agent) {
		return skipped
	}
	if err := h.CloseVerified(ctx, last.terminal); err != nil {
		if orcahost.RuntimeReplied(err) {
			return skipped
		}
		return devicewire.TaskTerminalPending
	}
	n.state.stopped(target.SessionID, proto.StopTaskCompleted)
	n.notifySessions()
	return devicewire.TaskTerminalClosed
}

// A live task cannot have an idle shell in front. Require Orca to identify
// the expected foreground Agent, then verify its process tree independently.
func (h *orcaHost) inspectOrcaTaskProcess(ctx context.Context, task orcaTaskProcess) (orcaShell, bool) {
	pid, foreground := h.ForegroundShellPID(ctx, task.terminal)
	if foreground == "" || orcaAgentOfCmd([]string{foreground}) != task.agent.Agent {
		return orcaShell{}, false
	}
	shell, ok := h.inspectCloseShell(ctx, task.owner, task.pid)
	return shell, ok && pid > 0 && pid == shell.pid
}

// orcaShell is the shell process that started in the original terminal. The
// process birth mark detects a recycled pid between the two inspections.
type orcaShell struct {
	pid   int
	start string
	cwd   string
}

func inspectOrcaCloseShell(ctx context.Context, owner orcaTerminalOwner, agentPID int) (orcaShell, bool) {
	shell, ok := orcaCloseInspector().Inspect(ctx, orca.NewTerminalOwner(
		owner.Pane, owner.Workspace, owner.Handle, owner.Incarnation,
		owner.RootPID, owner.RootStart, owner.TaskID, owner.TaskToken), agentPID)
	return orcaShell{pid: shell.PID(), start: shell.Start(), cwd: shell.Cwd()}, ok
}

// orcaCloseInspector builds the execution-domain shell inspector with the node process table and birth marks.
func orcaCloseInspector() orca.CloseInspector {
	return orca.NewCloseInspector(hostproc.ListFunc(func(ctx context.Context) (map[int]hostproc.Proc, error) {
		procs, err := listProcs(ctx)
		if err != nil {
			return nil, err
		}
		return hostProcs(procs), nil
	}), procStartMark)
}

// Orca starts a login process on macOS. Its shell is the only direct child
// sharing its tty. Linux can start the shell as the root process itself.
func orcaRootShell(procs map[int]proc, root int) int {
	return orca.RootShell(hostProcs(procs), root)
}

func orcaCloseProcessTree(procs map[int]proc, shell, agent int) bool {
	return orca.CloseProcessTree(hostProcs(procs), shell, agent)
}

// hostProcs projects the node process table onto the execution-domain hostproc value.
func hostProcs(procs map[int]proc) map[int]hostproc.Proc {
	out := make(map[int]hostproc.Proc, len(procs))
	for pid, p := range procs {
		out[pid] = hostproc.NewProc(p.ppid, p.tty, p.cmd)
	}
	return out
}

func orcaCloseEnvMatches(env, pane string) bool {
	return termhost.OrcaCloseEnvMatches(env, pane)
}

// closeOrcaTaskSpace retires the task's stopped terminals individually. The
// worktree itself can belong to the user or contain several tasks' terminals.
func (n *Node) closeOrcaTaskSpace(ctx context.Context, task, workspace string) (orca.TaskSpaceCloseResult, error) {
	if task == "" || workspace == "" {
		return orca.TaskSpaceCloseResult{}, errors.New("task_id and workspace_id are required")
	}
	h, ok := n.hosts.Get(host.Orca).(*orcaHost)
	if !ok {
		return orca.TaskSpaceCloseResult{}, errors.New("Orca is unavailable")
	}
	n.state.mu.Lock()
	members := map[string]bool{}
	targets := map[string]sessionState{}
	for id, st := range n.state.Sessions {
		if st.WorkspaceHost != host.Orca || st.TaskID != task || st.WorkspaceID != workspace {
			continue
		}
		members[st.Pane] = true
		if o := st.OrcaTerminal; o != nil && o.TaskID == task && o.Workspace == workspace && o.Pane == st.Pane {
			targets[id] = st
		}
	}
	n.state.mu.Unlock()
	if len(members) == 0 {
		return orca.TaskSpaceCloseResult{}, refusal(notTaskSpace, "the node has no record of this task in the Orca workspace", nil)
	}
	// The manager's list and the last display scan can lag a resume.
	if _, err := h.Processes(0); err != nil {
		return orca.TaskSpaceCloseResult{}, err
	}
	if err := n.refreshHosts(ctx, h); err != nil {
		return orca.TaskSpaceCloseResult{}, err
	}
	n.mu.Lock()
	for _, a := range n.agents {
		if a.PaneID != "" && members[a.PaneID] {
			n.mu.Unlock()
			return orca.TaskSpaceCloseResult{}, refusal(taskSpaceBusyCode, "an Agent in this Orca task is still running", nil)
		}
	}
	n.mu.Unlock()
	var closed bool
	var pending error
	for id, st := range targets {
		ok, err := n.closeStoppedOrcaTaskTab(ctx, h, id, st)
		closed = closed || ok
		pending = errors.Join(pending, err)
	}
	if closed {
		n.notifySessions()
	}
	return orca.TaskSpaceCloseResult{Closed: closed}, pending
}

func (n *Node) closeStoppedOrcaTaskTab(ctx context.Context, h *orcaHost, id string, st sessionState) (bool, error) {
	unlock, ok := n.execution().Recovery().TryTake(id)
	if !ok {
		return false, orcaTerminalRefusal()
	}
	defer unlock()
	unlockTyping, ok := n.execution().Writes().TryTake(id)
	if !ok {
		return false, orcaTerminalRefusal()
	}
	defer unlockTyping()
	check := func() error {
		current, ok := n.state.get(id)
		if !ok || current.TaskID != st.TaskID || current.WorkspaceHost != host.Orca || current.WorkspaceID != st.WorkspaceID {
			return orcaTerminalRefusal()
		}
		return nil
	}
	return n.closeStoppedOrca(ctx, h, id, st.Pane, st, check)
}
