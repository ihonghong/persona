//go:build darwin

package portscan

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
)

// SysctlProcs is the macOS process table read in-process: what `ps -Ao pid=,ppid=,tty=,comm=` prints,
// from one kern.proc.all sysctl instead of a ps run. With agents at work the port scan lists processes
// every few seconds; ps costs about 0.19 s of CPU each time on a Mac with ~1,700 processes, the sysctl
// about 2 ms.
//
// The name is ps's comm: the base name of argv[0] (kern.procargs2), not the kernel's p_comm, which is
// the executable's file name cut to 16 bytes. Reading the arguments is what made ps slow, so a
// process's name is read once and kept while it runs. readArgv supplies the authoritative argv reader
// (the node injects its shared, platform-specific implementation); nil names every process by p_comm.
func SysctlProcs(readArgv ArgvReader) (map[int]Proc, error) {
	kps, err := unix.SysctlKinfoProcSlice("kern.proc.all")
	if err != nil {
		return nil, err
	}
	var read func(int) ([]string, error)
	if readArgv != nil {
		read = readArgv
	}
	return procNames.table(kps, time.Now().UnixMicro(), read, ReadTTYNames), nil
}

// ProcNameSettle is how long after its start a process's name is read again on each listing.
const ProcNameSettle = 30 * time.Second

// DarwinZombie is the kernel's state of a process that exited and was not reaped yet (sys/proc.h SZOMB).
const DarwinZombie = 5

// procNames is every listed process's name as last read, and the terminals' names; ListProcs runs from
// several goroutines (the port scan, herdr-core's foreground check, Antigravity, Orca's terminal close).
var procNames = &procNameCache{byPID: map[int]procEntry{}}

type procNameCache struct {
	mu    sync.Mutex
	byPID map[int]procEntry
	ttys  map[int32]string // device → its name under /dev; "" for a device looked for and not found there
}

// procEntry is a process's ps name and what it was read for.
type procEntry struct {
	start   int64 // the process's start, in microseconds since the epoch
	comm    string
	name    string
	settled bool // read when the process was ProcNameSettle old or older: kept from then on
}

// table turns the kernel's entries into the process table, reading the names that are not kept
// (readArgv) and the terminals' names when a device is new (readTTYs, at most once per call). now is in
// microseconds since the epoch.
func (c *procNameCache) table(kps []unix.KinfoProc, now int64, readArgv func(int) ([]string, error),
	readTTYs func() map[int32]string) map[int]Proc {
	c.mu.Lock()
	defer c.mu.Unlock()
	procs := make(map[int]Proc, len(kps))
	reread := false
	for i := range kps {
		kp := &kps[i]
		pid := int(kp.Proc.P_pid)
		if pid <= 0 { // the kernel itself, which ps does not list
			continue
		}
		start := kp.Proc.P_starttime.Sec*1e6 + int64(kp.Proc.P_starttime.Usec)
		comm := CString(kp.Proc.P_comm[:])
		n, ok := c.byPID[pid]
		if !ok || !n.settled || n.start != start || n.comm != comm {
			n = procEntry{start: start, comm: comm, name: comm, settled: now-start >= ProcNameSettle.Microseconds()}
			if readArgv != nil {
				if args, err := readArgv(pid); err == nil && len(args) > 0 && args[0] != "" {
					n.name = filepath.Base(args[0])
				}
			}
			c.byPID[pid] = n
		}
		tty := ""
		if dev := kp.Eproc.Tdev; dev != -1 { // NODEV: no controlling terminal (ps's "??")
			name, known := c.ttys[dev]
			if !known && !reread {
				c.ttys, reread = readTTYs(), true
				name, known = c.ttys[dev]
			}
			if !known {
				c.ttys[dev] = "" // not under /dev: looked for again only when another device is new
			}
			tty = name
		}
		name := n.name
		if kp.Proc.P_stat == DarwinZombie { // exited, not yet reaped: ps names it so, and it is no agent any more
			name = "<defunct>"
		}
		procs[pid] = Proc{ppid: int(kp.Eproc.Ppid), tty: tty, cmd: name}
	}
	for pid := range c.byPID {
		if _, ok := procs[pid]; !ok {
			delete(c.byPID, pid)
		}
	}
	return procs
}

// ReadTTYNames maps each terminal device under /dev to its name ("ttys003", "console"), as ps names them.
func ReadTTYNames() map[int32]string {
	out := map[int32]string{}
	entries, _ := os.ReadDir("/dev")
	for _, e := range entries {
		name := e.Name()
		if !strings.HasPrefix(name, "tty") && name != "console" {
			continue
		}
		if fi, err := os.Stat("/dev/" + name); err == nil {
			if st, ok := fi.Sys().(*syscall.Stat_t); ok {
				out[st.Rdev] = name
			}
		}
	}
	return out
}

// CString is a NUL-terminated C string held in a fixed array.
func CString(b []byte) string {
	if i := bytes.IndexByte(b, 0); i >= 0 {
		b = b[:i]
	}
	return string(b)
}
