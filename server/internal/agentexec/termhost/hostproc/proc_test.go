package hostproc_test

import (
	"testing"

	"github.com/nwverse/persona/server/internal/agentexec/termhost/hostproc"
)

func procs(rows map[int]procRow) map[int]hostproc.Proc {
	out := make(map[int]hostproc.Proc, len(rows))
	for pid, r := range rows {
		out[pid] = hostproc.NewProc(r.ppid, r.tty, r.cmd)
	}
	return out
}

type procRow struct {
	ppid int
	tty  string
	cmd  string
}

func TestAgentBelow(t *testing.T) {
	ps := procs(map[int]procRow{
		10: {cmd: "powershell.exe"},
		20: {ppid: 10, cmd: "bash.exe"}, 21: {ppid: 20, cmd: "bash.exe"}, 22: {ppid: 21, cmd: "bash.exe"},
		30: {ppid: 22, cmd: "claude.exe"}, 31: {ppid: 30, cmd: "claude.exe"}, 32: {ppid: 30, cmd: "bash.exe"},
		40: {ppid: 10, cmd: "node.exe"},
	})
	children := hostproc.Children(ps)
	if got := hostproc.AgentBelow(ps, children, 20); got != 30 {
		t.Errorf("AgentBelow(20) = %d, want 30 (the nearest claude)", got)
	}
	if got := hostproc.AgentBelow(ps, children, 40); got != 0 {
		t.Errorf("AgentBelow(40) = %d, want none", got)
	}
	cycle := procs(map[int]procRow{1: {ppid: 2, cmd: "bash.exe"}, 2: {ppid: 1, cmd: "bash.exe"}})
	if got := hostproc.AgentBelow(cycle, hostproc.Children(cycle), 1); got != 0 {
		t.Errorf("AgentBelow in a cycle = %d", got)
	}
}

func TestAgentBelowSkipsNestedHerdr(t *testing.T) {
	ps := procs(map[int]procRow{
		100: {cmd: "bash"},
		600: {ppid: 100, cmd: "bash"},
		601: {ppid: 600, cmd: "herdr"},
		602: {ppid: 601, cmd: "claude"},
		700: {ppid: 100, cmd: "herdr"},
		701: {ppid: 700, cmd: "claude"},
	})
	if got := hostproc.AgentBelow(ps, hostproc.Children(ps), 600); got != 0 {
		t.Errorf("AgentBelow through nested herdr = %d, want 0", got)
	}
	// The root itself is not re-checked by AgentBelow: the caller's
	// nestedHerdr(fg) guard excludes a reported herdr foreground before BFS.
	if got := hostproc.AgentBelow(ps, hostproc.Children(ps), 700); got != 701 {
		t.Errorf("AgentBelow from a herdr root = %d, want its claude child 701 (root guard is the caller's)", got)
	}
}

func TestShellRunsCommand(t *testing.T) {
	for _, tc := range []struct {
		argv []string
		want bool
	}{
		{[]string{"bash", "/usr/local/bin/claude-wrapper"}, true},
		{[]string{"/bin/sh", "-c", "claude"}, true},
		{[]string{"bash", "-lc", "claude"}, true},
		{[]string{"bash", "-o", "pipefail", "/usr/local/bin/wrapper"}, true},
		{[]string{"bash", "--", "/usr/local/bin/wrapper"}, true},
		{[]string{"-zsh"}, false},
		{[]string{"bash"}, false},
		{[]string{"/bin/bash", "-i"}, false},
		{[]string{"/bin/bash", "--init-file", "/tmp/rc.bash", "-i"}, false},
		{[]string{"/bin/bash", "--rcfile", "/tmp/rc", "-l"}, false},
		{[]string{"/bin/bash", "-o", "vi", "-i"}, false},
		{[]string{"bash", "-s", "arg1"}, false},
		{[]string{"bash", "--"}, false},
	} {
		if got := hostproc.ShellRunsCommand(tc.argv); got != tc.want {
			t.Errorf("ShellRunsCommand(%q) = %v, want %v", tc.argv, got, tc.want)
		}
	}
}
