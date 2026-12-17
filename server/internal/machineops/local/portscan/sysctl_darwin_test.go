//go:build darwin

package portscan

import (
	"errors"
	"testing"

	"golang.org/x/sys/unix"
)

// kinfoOne is one kern.proc entry as the kernel fills it, for what SysctlProcs reads.
func kinfoOne(pid, ppid int, start int64, comm string, tty int32) unix.KinfoProc {
	var kp unix.KinfoProc
	kp.Proc.P_pid = int32(pid)
	kp.Proc.P_starttime = unix.Timeval{Sec: start / 1e6, Usec: int32(start % 1e6)}
	copy(kp.Proc.P_comm[:], comm)
	kp.Eproc.Ppid = int32(ppid)
	kp.Eproc.Tdev = tty
	return kp
}

// argvReader answers kern.procargs2 from a table and counts the reads per pid.
type argvReader struct {
	argv  map[int][]string
	reads map[int]int
}

func (r *argvReader) read(pid int) ([]string, error) {
	r.reads[pid]++
	if a, ok := r.argv[pid]; ok {
		return a, nil
	}
	return nil, errors.New("not readable")
}

const sec = int64(1e6) // a second in the cache's microseconds

// The name is argv[0]'s base name, as ps's comm, not the kernel's p_comm; a process whose arguments
// cannot be read is named by p_comm; the kernel (pid 0) is not listed.
func TestProcNamesTable(t *testing.T) {
	c := &procNameCache{byPID: map[int]procEntry{}}
	r := &argvReader{argv: map[int][]string{
		900: {"-zsh"},
		950: {"/Users/me/.local/bin/claude", "--resume"},
		960: {"npm exec vite --port 5173"},
	}, reads: map[int]int{}}
	now := 1000 * sec
	kps := []unix.KinfoProc{
		kinfoOne(0, 0, 0, "kernel_task", -1),
		kinfoOne(1, 0, 0, "launchd", -1),
		kinfoOne(900, 1, 100*sec, "zsh", 3),
		kinfoOne(950, 900, 100*sec, "2.1.330", 3),
		kinfoOne(960, 950, 100*sec, "node", 3),
	}
	procs := c.table(kps, now, r.read, func() map[int32]string { return map[int32]string{3: "ttys003"} })
	want := map[int]Proc{
		1:   {ppid: 0, tty: "", cmd: "launchd"},
		900: {ppid: 1, tty: "ttys003", cmd: "-zsh"},
		950: {ppid: 900, tty: "ttys003", cmd: "claude"},
		960: {ppid: 950, tty: "ttys003", cmd: "npm exec vite --port 5173"},
	}
	if len(procs) != len(want) {
		t.Fatalf("listed %d processes, want %d: %+v", len(procs), len(want), procs)
	}
	for pid, w := range want {
		if procs[pid] != w {
			t.Errorf("pid %d = %+v, want %+v", pid, procs[pid], w)
		}
	}
}

// A settled process's name is read once; a young one's on every listing; an exec or a reused pid
// reads it again; an exited process is forgotten.
func TestProcNamesKeptPerProcess(t *testing.T) {
	c := &procNameCache{byPID: map[int]procEntry{}}
	r := &argvReader{argv: map[int][]string{10: {"/bin/zsh"}, 20: {"node"}}, reads: map[int]int{}}
	ttys := func() map[int32]string { return map[int32]string{} }
	now := 1000 * sec
	old, young := now-60*sec, now-5*sec
	list := func(kps ...unix.KinfoProc) map[int]Proc { return c.table(kps, now, r.read, ttys) }

	list(kinfoOne(10, 1, old, "zsh", -1), kinfoOne(20, 1, young, "node", -1))
	list(kinfoOne(10, 1, old, "zsh", -1), kinfoOne(20, 1, young, "node", -1))
	if r.reads[10] != 1 || r.reads[20] != 2 {
		t.Fatalf("reads: settled %d (want 1), young %d (want 2)", r.reads[10], r.reads[20])
	}

	r.argv[20] = []string{"npm exec vite"}
	if got := list(kinfoOne(10, 1, old, "zsh", -1), kinfoOne(20, 1, young, "node", -1))[20].Cmd(); got != "npm exec vite" {
		t.Fatalf("renamed young process = %q", got)
	}

	r.argv[10] = []string{"/Users/me/.local/bin/claude"}
	if got := list(kinfoOne(10, 1, old, "2.1.330", -1))[10].Cmd(); got != "claude" {
		t.Fatalf("after exec = %q", got)
	}
	if _, kept := c.byPID[20]; kept {
		t.Fatal("an exited process is still kept")
	}

	r.argv[10] = []string{"/bin/sleep"}
	if got := list(kinfoOne(10, 1, now-40*sec, "2.1.330", -1))[10].Cmd(); got != "sleep" {
		t.Fatalf("reused pid = %q", got)
	}

	delete(r.argv, 10)
	if got := list(kinfoOne(10, 1, now-50*sec, "launchd", -1))[10].Cmd(); got != "launchd" {
		t.Fatalf("unreadable arguments = %q", got)
	}

	r.argv[30] = []string{"claude"}
	live := kinfoOne(30, 1, old, "2.1.330", -1)
	list(live)
	zombie := live
	zombie.Proc.P_stat = DarwinZombie
	if got := list(zombie)[30].Cmd(); got != "<defunct>" {
		t.Fatalf("zombie = %q", got)
	}
}

// Terminals are named from /dev; an unknown device rereads /dev at most once per listing.
func TestProcNamesTerminals(t *testing.T) {
	c := &procNameCache{byPID: map[int]procEntry{}}
	r := &argvReader{argv: map[int][]string{}, reads: map[int]int{}}
	dev := map[int32]string{3: "ttys003"}
	scans := 0
	readTTYs := func() map[int32]string {
		scans++
		out := map[int32]string{}
		for k, v := range dev {
			out[k] = v
		}
		return out
	}
	now := 1000 * sec
	list := func(kps ...unix.KinfoProc) map[int]Proc { return c.table(kps, now, r.read, readTTYs) }

	got := list(kinfoOne(10, 1, 0, "a", 3), kinfoOne(11, 1, 0, "b", 99), kinfoOne(12, 1, 0, "c", 98), kinfoOne(13, 1, 0, "d", -1))
	if got[10].TTY() != "ttys003" || got[11].TTY() != "" || got[12].TTY() != "" || got[13].TTY() != "" || scans != 1 {
		t.Fatalf("ttys %+v after %d /dev scans", got, scans)
	}
	list(kinfoOne(11, 1, 0, "b", 99))
	if scans != 1 {
		t.Fatalf("a device already looked for rescanned /dev (%d scans)", scans)
	}
	dev[7] = "ttys007"
	if got := list(kinfoOne(14, 1, 0, "e", 7)); got[14].TTY() != "ttys007" || scans != 2 {
		t.Fatalf("new terminal %+v after %d scans", got[14], scans)
	}
}
