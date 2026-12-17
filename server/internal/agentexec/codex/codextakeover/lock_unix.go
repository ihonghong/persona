//go:build linux || darwin

package codextakeover

import (
	"errors"
	"os"
	"path/filepath"
	"syscall"
)

// WriterLockHeld performs a non-destructive flock probe on Codex's per-thread
// writer lock. It never creates, writes or deletes the lock file.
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
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_SH|syscall.LOCK_NB); err != nil {
		return true
	}
	_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
	return false
}
