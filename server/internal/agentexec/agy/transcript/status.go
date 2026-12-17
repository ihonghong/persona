package transcript

import "strings"

// stepStatus normalizes Antigravity step statuses, stripping CORTEX_STEP_STATUS_.
func stepStatus(raw string) string {
	return strings.TrimPrefix(strings.ToUpper(strings.TrimSpace(raw)), "CORTEX_STEP_STATUS_")
}

// stepIsDone reports whether an Antigravity step status is DONE (short or prefixed).
func stepIsDone(raw string) bool { return stepStatus(raw) == "DONE" }

// liveStatus reports whether an Antigravity step or task status is still active.
func liveStatus(raw string) bool {
	switch stepStatus(raw) {
	case "RUNNING", "PENDING", "IN_PROGRESS", "QUEUED":
		return true
	default:
		return false
	}
}
