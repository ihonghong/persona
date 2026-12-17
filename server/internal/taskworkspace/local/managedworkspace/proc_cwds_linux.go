//go:build linux

package managedworkspace

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
)

type procScanFS struct {
	readDir  func(string) ([]os.DirEntry, error)
	readlink func(string) (string, error)
	readFile func(string) ([]byte, error)
	cwdUID   func(string) (uint32, error)
}

func defaultProcScanFS() procScanFS {
	return procScanFS{
		readDir:  os.ReadDir,
		readlink: os.Readlink,
		readFile: os.ReadFile,
		cwdUID: func(path string) (uint32, error) {
			st, err := os.Lstat(path)
			if err != nil {
				return 0, err
			}
			sys, ok := st.Sys().(*syscall.Stat_t)
			if !ok {
				return 0, errors.New("unexpected stat info for " + path)
			}
			return sys.Uid, nil
		},
	}
}

// ProcCwds checks visible processes on Linux, including readable processes of
// the signed-in user. Non-dumpable and privileged same-user processes (whose
// /proc/<pid>/cwd inode is owned by root/overflow UID rather than the non-root
// caller, such as systemd --user, (sd-pam), ssh-agent, sshd-session, and sudo)
// are skipped so they do not permanently block reclaim; EACCES on a dumpable
// same-user process still fails closed with PID and process name context.
func ProcCwds() ([]string, error) {
	return scanProcCwds("/proc", os.Getpid(), os.Geteuid(), defaultProcScanFS())
}

func scanProcCwds(procRoot string, selfPID, euid int, fs procScanFS) ([]string, error) {
	entries, err := fs.readDir(procRoot)
	if err != nil {
		return nil, err
	}
	self := strconv.Itoa(selfPID)
	uid := strconv.Itoa(euid)
	var cwds []string
	var incomplete error
	for _, e := range entries {
		pidName := e.Name()
		if _, err := strconv.Atoi(pidName); err != nil || pidName == self {
			continue
		}
		pidDir := filepath.Join(procRoot, pidName)
		cwdPath := filepath.Join(pidDir, "cwd")
		cwd, err := fs.readlink(cwdPath)
		if err == nil {
			cwds = append(cwds, cwd)
			continue
		}
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if !errors.Is(err, os.ErrPermission) {
			incomplete = procIncompleteError(pidName, "", err)
			continue
		}
		status, readErr := fs.readFile(filepath.Join(pidDir, "status"))
		if errors.Is(readErr, os.ErrNotExist) {
			continue
		}
		if readErr != nil {
			incomplete = procIncompleteError(pidName, "", readErr)
			continue
		}
		name, fields, found, elevatedCaps := parseProcStatus(status)
		if !found || len(fields) < 2 {
			incomplete = procIncompleteError(pidName, name, err)
			continue
		}
		if fields[0] != uid && fields[1] != uid {
			continue
		}
		cwdOwner, statErr := fs.cwdUID(cwdPath)
		if errors.Is(statErr, os.ErrNotExist) {
			continue
		}
		if statErr != nil {
			incomplete = procIncompleteError(pidName, name, statErr)
			continue
		}
		// Linux task_dump_owner() assigns /proc/<pid>/cwd to root (or the user
		// namespace's overflow UID) when mm->dumpable != SUID_DUMP_USER or the
		// task changed credentials; same-UID processes with elevated capabilities
		// (e.g. systemd --user with CapEff/CapPrm != 0) keep euid ownership on cwd
		// while the kernel still denies ptrace_may_access with EACCES.
		if euid > 0 && (cwdOwner != uint32(euid) || elevatedCaps) {
			continue
		}
		incomplete = procIncompleteError(pidName, name, err)
	}
	return cwds, incomplete
}

func parseProcStatus(status []byte) (name string, uidFields []string, uidFound, elevatedCaps bool) {
	sc := bufio.NewScanner(bytes.NewReader(status))
	for sc.Scan() {
		line := sc.Text()
		if rest, ok := strings.CutPrefix(line, "Name:"); ok {
			name = strings.TrimSpace(rest)
		} else if rest, ok := strings.CutPrefix(line, "Uid:"); ok {
			uidFields = strings.Fields(rest)
			uidFound = true
		} else if rest, ok := strings.CutPrefix(line, "CapEff:"); ok {
			if capHexNonZero(rest) {
				elevatedCaps = true
			}
		} else if rest, ok := strings.CutPrefix(line, "CapPrm:"); ok {
			if capHexNonZero(rest) {
				elevatedCaps = true
			}
		}
	}
	return name, uidFields, uidFound, elevatedCaps
}

func capHexNonZero(s string) bool {
	s = strings.TrimSpace(s)
	if s == "" {
		return false
	}
	return strings.Trim(s, "0") != ""
}

func procIncompleteError(pid, name string, err error) error {
	if name != "" {
		return fmt.Errorf("pid %s (%s): %w", pid, name, err)
	}
	return fmt.Errorf("pid %s: %w", pid, err)
}
