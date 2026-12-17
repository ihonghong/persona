//go:build !linux && !darwin && !windows

package codextakeover

import (
	"errors"
	"os"
	"path/filepath"
)

// WriterLockHeld fails closed when a thread writer lock file exists on a
// platform without OS lock probing.
func WriterLockHeld(home, thread string) bool {
	if home == "" || thread == "" {
		return false
	}
	lockPath := filepath.Join(home, "thread-writer-locks", thread+".lock")
	_, err := os.Stat(lockPath)
	return !errors.Is(err, os.ErrNotExist)
}
