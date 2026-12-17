//go:build !windows

package codextakeover

// ClaimBusy reports whether a rename of a Codex claim/start file failed because
// another program has it open. Only Windows refuses a rename for that.
func ClaimBusy(error) bool { return false }
