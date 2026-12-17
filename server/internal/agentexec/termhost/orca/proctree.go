package orca

import (
	"context"

	"github.com/nwverse/persona/server/internal/agentexec/termhost"
	"github.com/nwverse/persona/server/internal/agentexec/termhost/hostproc"
	"github.com/nwverse/persona/server/internal/host"
)

// TerminalOwner ties the session to the original terminal.create receipt and birth of the local PTY's root process.
// The shell environment alone cannot identify the terminal because other processes can inherit it. It is a value
// object built through NewTerminalOwner.
type TerminalOwner struct {
	pane        string
	workspace   string
	handle      string
	incarnation string
	rootPID     int
	rootStart   string
	taskID      string // Set only when this task created the terminal.
	taskToken   string
}

// NewTerminalOwner builds a terminal ownership record.
func NewTerminalOwner(pane, workspace, handle, incarnation string, rootPID int, rootStart, taskID, taskToken string) TerminalOwner {
	return TerminalOwner{pane: pane, workspace: workspace, handle: handle, incarnation: incarnation,
		rootPID: rootPID, rootStart: rootStart, taskID: taskID, taskToken: taskToken}
}

// Pane is the terminal pane key.
func (o TerminalOwner) Pane() string { return o.pane }

// Workspace is the Orca worktree id.
func (o TerminalOwner) Workspace() string { return o.workspace }

// Handle is the terminal create handle.
func (o TerminalOwner) Handle() string { return o.handle }

// Incarnation is the terminal incarnation id.
func (o TerminalOwner) Incarnation() string { return o.incarnation }

// RootPID is the local PTY root process id.
func (o TerminalOwner) RootPID() int { return o.rootPID }

// RootStart is the root process birth mark.
func (o TerminalOwner) RootStart() string { return o.rootStart }

// TaskID is the task that created the terminal ("" otherwise).
func (o TerminalOwner) TaskID() string { return o.taskID }

// TaskToken is the task receipt token.
func (o TerminalOwner) TaskToken() string { return o.taskToken }

// Shell is the shell process that started in the original terminal. The process birth mark detects a recycled pid
// between the two inspections.
type Shell struct {
	pid   int
	start string
	cwd   string
}

// NewShell builds a shell observation.
func NewShell(pid int, start, cwd string) Shell { return Shell{pid: pid, start: start, cwd: cwd} }

// PID is the shell pid.
func (s Shell) PID() int { return s.pid }

// Start is the shell birth mark.
func (s Shell) Start() string { return s.start }

// Cwd is the shell working directory.
func (s Shell) Cwd() string { return s.cwd }

// CloseInspector verifies the shell/process tree behind an Orca terminal close. It reads the process table through
// the injected Lister and the birth marks through StartMark; the terminal foreground/cwd and shell-match helpers live
// in termhost.
type CloseInspector struct {
	list      hostproc.Lister
	startMark func(pid int) string
}

// NewCloseInspector builds the inspector with its process-table reader and birth-mark function.
func NewCloseInspector(list hostproc.Lister, startMark func(pid int) string) CloseInspector {
	return CloseInspector{list: list, startMark: startMark}
}

// Inspect reproduces node.inspectOrcaCloseShell.
func (c CloseInspector) Inspect(ctx context.Context, owner TerminalOwner, agentPID int) (Shell, bool) {
	mark := c.startMark
	if mark == nil {
		mark = func(int) string { return "" }
	}
	if owner.rootPID <= 0 || owner.rootStart == "" || mark(owner.rootPID) != owner.rootStart {
		return Shell{}, false
	}
	procs, err := c.list.List(ctx)
	if err != nil {
		return Shell{}, false
	}
	shell := RootShell(procs, owner.rootPID)
	if shell == 0 || !CloseProcessTree(procs, shell, agentPID) || !termhost.OrcaShellMatchesTerminal(shell, host.ParsePane(owner.pane).ID) {
		return Shell{}, false
	}
	foreground := shell
	if agentPID != 0 {
		foreground = agentPID
	}
	if !termhost.OrcaCloseForeground(foreground) {
		return Shell{}, false
	}
	current := Shell{pid: shell, start: mark(shell)}
	if agentPID == 0 {
		current.cwd = termhost.OrcaCloseCwd(ctx, shell)
	}
	return current, current.start != "" && mark(shell) == current.start && mark(owner.rootPID) == owner.rootStart
}

// RootShell is Orca's root shell: the root process itself when it is a shell, else the single direct child of a login
// process sharing its tty. Orca starts a login process on macOS; Linux can start the shell as the root process itself.
func RootShell(procs map[int]hostproc.Proc, root int) int {
	p := procs[root]
	if p.TTY() == "" {
		return 0
	}
	if host.ShellProgram(p.Cmd()) {
		return root
	}
	if p.Cmd() != "login" {
		return 0
	}
	var shell int
	for pid, child := range procs {
		if child.PPID() == root && child.TTY() == p.TTY() {
			if shell != 0 || !host.ShellProgram(child.Cmd()) {
				return 0
			}
			shell = pid
		}
	}
	return shell
}

// CloseProcessTree reports whether every descendant of shell stays within the allowed tree (the shell, its login
// parent and the agent chain up to shell).
func CloseProcessTree(procs map[int]hostproc.Proc, shell, agent int) bool {
	allowed := map[int]bool{shell: true}
	if parent := procs[shell].PPID(); procs[parent].Cmd() == "login" && procs[parent].TTY() == procs[shell].TTY() {
		allowed[parent] = true
	}
	if agent != 0 {
		tty := procs[shell].TTY()
		for pid := agent; pid != shell; pid = procs[pid].PPID() {
			if pid <= 0 || procs[pid].TTY() != tty || allowed[pid] {
				return false
			}
			allowed[pid] = true
		}
	}
	for pid := range Owned([]int{shell}, procs) {
		if !allowed[pid] {
			return false
		}
	}
	return true
}

// procChildren maps a pid to its direct children, sorted.
func procChildren(procs map[int]hostproc.Proc) map[int][]int {
	children := map[int][]int{}
	for pid, p := range procs {
		if p.PPID() > 0 && p.PPID() != pid {
			children[p.PPID()] = append(children[p.PPID()], pid)
		}
	}
	return children
}

// Owned returns every descendant pid of roots plus, when no tty index is supplied, every other process sharing a
// root's controlling terminal. This mirrors node.owned, which the close-tree check uses to reject an unrelated
// process on the same terminal.
func Owned(roots []int, procs map[int]hostproc.Proc) map[int]bool {
	children := procChildren(procs)
	out := map[int]bool{}
	ttys := map[string]bool{}
	var walk func(int)
	walk = func(pid int) {
		if out[pid] {
			return
		}
		out[pid] = true
		for _, c := range children[pid] {
			walk(c)
		}
	}
	for _, r := range roots {
		if _, ok := procs[r]; !ok {
			continue
		}
		if t := procs[r].TTY(); t != "" {
			ttys[t] = true
		}
		walk(r)
	}
	for pid, p := range procs {
		if p.TTY() != "" && ttys[p.TTY()] {
			walk(pid)
		}
	}
	return out
}

// CloseEnvMatches reports whether an environment string carries Orca's close-envelope match.
func CloseEnvMatches(env, pane string) bool { return termhost.OrcaCloseEnvMatches(env, pane) }
