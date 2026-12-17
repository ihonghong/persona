//go:build !windows

package cursor

import (
	"os"
	"path/filepath"
	"syscall"
)

type cursorACPSessionLock struct {
	f *os.File
}

func acquireCursorACPSessionLock(sessionDir string) (*cursorACPSessionLock, error) {
	if sessionDir == "" {
		return nil, nil
	}
	if err := os.MkdirAll(sessionDir, 0o755); err != nil {
		return nil, err
	}
	lockPath := filepath.Join(sessionDir, cursorACPLockName)
	f, err := os.OpenFile(lockPath, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		_ = f.Close()
		return nil, err
	}
	return &cursorACPSessionLock{f: f}, nil
}

func (l *cursorACPSessionLock) Release() {
	if l == nil || l.f == nil {
		return
	}
	_ = syscall.Flock(int(l.f.Fd()), syscall.LOCK_UN)
	_ = l.f.Close()
	l.f = nil
}

func defaultCursorACPExternalOpen(storeDB string, ownChildPID int) (int, bool) {
	if storeDB == "" {
		return 0, false
	}
	found := findOpenPaths([]string{storeDB}, ownChildPID)
	pid, ok := found[filepath.Clean(storeDB)]
	return pid, ok
}

func defaultCursorACPExternalOpenBatch(storeDBs []string) map[string]int {
	return findOpenPaths(storeDBs, 0)
}
