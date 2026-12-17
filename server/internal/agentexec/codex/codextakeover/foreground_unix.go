//go:build linux || darwin

package codextakeover

import (
	"context"
	"os"
	"os/exec"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/agentexec/termhost"
)

// SameTmuxForeground confirms writerPID is running in the foreground of the
// tmux pane rooted at panePID without crossing into a nested pty (such as
// herdr or another tmux inside the pane). paneTTY is the pane's tty as tmux
// reports it (e.g. "/dev/ttys005" or "ttys005").
func SameTmuxForeground(writerPID, panePID int, paneTTY string) bool {
	if writerPID <= 1 || panePID <= 1 {
		return false
	}
	if runtime.GOOS == "linux" {
		stat, err := os.ReadFile("/proc/" + strconv.Itoa(writerPID) + "/stat")
		if err != nil {
			return false
		}
		if writerPID == panePID {
			i := strings.LastIndexByte(string(stat), ')')
			if i < 0 {
				return false
			}
			f := strings.Fields(string(stat)[i+1:])
			return len(f) > 0 && f[0] != "T" && f[0] != "t"
		}
		if !procInFront(string(stat)) {
			return false
		}
		_, writerTTY, ok := statPPIDTTY(writerPID)
		if !ok || writerTTY == "0" {
			return false
		}
		for cur, hops := writerPID, 0; hops < 64; hops++ {
			ppid, tty, ok := statPPIDTTY(cur)
			if !ok || tty != writerTTY {
				return false
			}
			if cur == panePID {
				return true
			}
			if ppid <= 1 || ppid == cur {
				return false
			}
			cur = ppid
		}
		return false
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	b, err := exec.CommandContext(ctx, "ps", "-A", "-o", "pid=,ppid=,stat=,tty=").Output()
	cancel()
	if err != nil {
		return false
	}
	type darwinProc struct {
		ppid int
		stat string
		tty  string
	}
	tree := map[int]darwinProc{}
	for line := range strings.SplitSeq(string(b), "\n") {
		f := strings.Fields(line)
		if len(f) < 4 {
			continue
		}
		pid, err1 := strconv.Atoi(f[0])
		ppid, err2 := strconv.Atoi(f[1])
		if err1 == nil && err2 == nil {
			tree[pid] = darwinProc{ppid: ppid, stat: f[2], tty: f[3]}
		}
	}
	w, ok := tree[writerPID]
	if !ok || strings.HasPrefix(w.stat, "T") {
		return false
	}
	if writerPID == panePID {
		return true
	}
	if !strings.Contains(w.stat, "+") || w.tty == "" || w.tty == "??" {
		return false
	}
	if paneTTY != "" {
		short := strings.TrimPrefix(paneTTY, "/dev/")
		if w.tty != short && "/dev/"+w.tty != paneTTY {
			return false
		}
	}
	for cur, hops := writerPID, 0; hops < 64; hops++ {
		node, ok := tree[cur]
		if !ok || node.tty != w.tty {
			return false
		}
		if cur == panePID {
			return true
		}
		if node.ppid <= 1 || node.ppid == cur {
			return false
		}
		cur = node.ppid
	}
	return false
}

// statPPIDTTY reads /proc/<pid>/stat's ppid and tty_nr.
func statPPIDTTY(pid int) (ppid int, tty string, ok bool) {
	b, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat")
	if err != nil {
		return 0, "", false
	}
	s := string(b)
	i := strings.LastIndexByte(s, ')')
	if i < 0 {
		return 0, "", false
	}
	f := strings.Fields(s[i+1:]) // state ppid pgrp session tty_nr …
	if len(f) < 5 {
		return 0, "", false
	}
	ppid, err = strconv.Atoi(f[1])
	return ppid, f[4], err == nil
}

// procInFront reads a /proc/<pid>/stat remainder: not stopped, and its process
// group is the terminal's foreground group.
func procInFront(stat string) bool { return termhost.OrcaProcInFront(stat) }
