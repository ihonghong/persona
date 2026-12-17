//go:build windows

package codextakeover

import (
	"errors"

	"golang.org/x/sys/windows"
)

// ClaimBusy reports whether a rename of a Codex claim/start file failed because
// another program has it open right now (an antivirus scanner, a search
// indexer): worth trying again, unlike a file that is gone.
func ClaimBusy(err error) bool {
	return errors.Is(err, windows.ERROR_SHARING_VIOLATION) || errors.Is(err, windows.ERROR_ACCESS_DENIED) ||
		errors.Is(err, windows.ERROR_LOCK_VIOLATION)
}
