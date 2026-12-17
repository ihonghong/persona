package portscan

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"runtime"
	"strconv"
	"strings"
	"time"
)

// ArgvReader returns a process's authoritative argv (used by the macOS sysctl name cache).
type ArgvReader func(pid int) ([]string, error)

// ListProcs returns the process table for the current operating system: /proc on Linux, the
// kern.proc sysctl (with a ps fallback) on macOS, a Toolhelp snapshot on Windows, and ps elsewhere.
// readArgv supplies the macOS authoritative argv reader; nil names processes by kernel comm.
func ListProcs(ctx context.Context, readArgv ArgvReader) (map[int]Proc, error) {
	switch runtime.GOOS {
	case "linux":
		return ProcfsProcs("/proc")
	case "windows":
		return WinProcs()
	case "darwin":
		if procs, err := SysctlProcs(readArgv); err == nil {
			return procs, nil
		}
		return PsProcs(ctx)
	default:
		return PsProcs(ctx)
	}
}

// PsProcs lists processes with ps: "pid ppid tty comm" (macOS when its sysctl fails, other Unix systems).
func PsProcs(ctx context.Context) (map[int]Proc, error) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, "ps", "-Ao", "pid=,ppid=,tty=,comm=").Output()
	if err != nil {
		return nil, fmt.Errorf("ps: %w", err)
	}
	return ParsePs(string(out)), nil
}

// LsofListeners returns the TCP listeners of pids (macOS), from `lsof -Fpcn`:
// "p<pid>", "c<command>", "n<addr>:<port>".
func LsofListeners(ctx context.Context, pids []int) ([]Listener, error) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	list := make([]string, len(pids))
	for i, p := range pids {
		list[i] = strconv.Itoa(p)
	}
	out, err := exec.CommandContext(ctx, "lsof", "-a", "-p", strings.Join(list, ","), "-nP", "-iTCP", "-sTCP:LISTEN", "-Fpcn").Output()
	// lsof exits 1 when one of the pids has nothing to list: none listens, or one is gone or a zombie (ps saw it, a
	// short-lived command has exited since) while it still prints what the others have. Its complaints go to
	// stderr, so stdout is the listing either way.
	var ee *exec.ExitError
	if err != nil && (ctx.Err() != nil || !errors.As(err, &ee) || ee.ExitCode() != 1) {
		return nil, fmt.Errorf("lsof: %w", err)
	}
	return ParseLsof(string(out)), nil
}

// DefaultOSListeners returns the listeners of pids using the platform's cheap native path: /proc on
// Linux, lsof elsewhere.
func DefaultOSListeners(ctx context.Context, pids []int) ([]Listener, error) {
	if runtime.GOOS == "linux" {
		return ProcfsListeners("/proc", pids), nil
	}
	return LsofListeners(ctx, pids)
}
