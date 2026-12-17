//go:build windows

package codextakeover

import (
	"errors"
	"os"
	"path/filepath"

	"golang.org/x/sys/windows"
)

// WriterLockHeld performs a non-destructive LockFileEx probe on Codex's
// per-thread writer lock. It never creates, writes or deletes the lock file.
func WriterLockHeld(home, thread string) bool {
	if home == "" || thread == "" {
		return false
	}
	lockPath := filepath.Join(home, "thread-writer-locks", thread+".lock")
	f, err := os.Open(lockPath)
	if err != nil {
		return !errors.Is(err, os.ErrNotExist)
	}
	defer f.Close()
	if err := windows.LockFileEx(windows.Handle(f.Fd()), windows.LOCKFILE_FAIL_IMMEDIATELY, 0, 1, 0, &windows.Overlapped{}); err != nil {
		return true
	}
	_ = windows.UnlockFileEx(windows.Handle(f.Fd()), 0, 1, 0, &windows.Overlapped{})
	return false
}
