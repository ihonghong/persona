//go:build !windows

package codexhooks

// parentPID is the POSIX stub: the hook runs directly under the shell Codex
// started, so there is no cmd.exe layer to unwind and the historical value is
// zero.
func parentPID(int) int { return 0 }
