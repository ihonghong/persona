package models

import "strings"

// SwitchingRetryLauncher reports whether a retry names a launcher different
// from the one whose start failed. A blank target is a bare retry, which changes
// nothing; a named target against a blank failed launcher is still a switch.
func SwitchingRetryLauncher(failedLauncher, nextLauncher string) bool {
	next := strings.TrimSpace(nextLauncher)
	if next == "" {
		return false
	}
	return strings.TrimSpace(failedLauncher) != next
}

// RetrySwitchBinding returns the engine-specific choices a failed start left on
// the task for a retry. On a real launcher switch they are all dropped: the
// effort and speed of the failed model, its pinned runtime/channel and the host
// it ran on only describe the old launcher, and carrying them onto the
// replacement makes the start refuse as incompatible (an Antigravity xhigh
// level, the agy companion host, a codex speed on Claude Code and so on). A
// same-launcher or bare retry keeps every choice; the caller still drops effort
// when the resolved agent does not take effort at all.
func RetrySwitchBinding(effort, speed, runtime, channel, host, failedLauncher, nextLauncher string) (string, string, string, string, string) {
	if SwitchingRetryLauncher(failedLauncher, nextLauncher) {
		return "", "", "", "", ""
	}
	return effort, speed, runtime, channel, host
}
