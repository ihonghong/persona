package nodekit

import (
	"slices"
	"strings"

	"github.com/nwverse/persona/server/internal/lazyre"
	"github.com/nwverse/persona/server/internal/proto"
)

var agyDoneErrorPrefixRe = lazyre.New(`(?i)^(?:error:|failed to\b)`)

// AgyToolName strips Antigravity's optional default_api: prefix from a tool call name.
func AgyToolName(raw string) string {
	return strings.TrimPrefix(strings.TrimSpace(raw), "default_api:")
}

// AgyStepStatus normalizes Antigravity step statuses, stripping CORTEX_STEP_STATUS_.
func AgyStepStatus(raw string) string {
	return strings.TrimPrefix(strings.ToUpper(strings.TrimSpace(raw)), "CORTEX_STEP_STATUS_")
}

// AgyStepIsDone reports whether an Antigravity step status is DONE (short or prefixed).
func AgyStepIsDone(raw string) bool {
	return AgyStepStatus(raw) == "DONE"
}

// AgyTerminalStatus maps a terminal Antigravity step or task status to BackgroundTaskStatus.
func AgyTerminalStatus(raw string) (proto.BackgroundTaskStatus, bool) {
	switch AgyStepStatus(raw) {
	case "DONE", "COMPLETED", "FINISHED":
		return proto.BackgroundTaskStatusCompleted, true
	case "ERROR", "FAILED":
		return proto.BackgroundTaskStatusFailed, true
	case "CANCELED", "CANCELLED", "KILLED", "STOPPED":
		return proto.BackgroundTaskStatusKilled, true
	default:
		return "", false
	}
}

// AgyStepTerminalStatus maps a terminal Antigravity step status and error text to BackgroundTaskStatus.
// A DONE/COMPLETED/FINISHED step carrying a non-empty error is recorded as failed, matching background.js.
func AgyStepTerminalStatus(status, errText string) (proto.BackgroundTaskStatus, bool) {
	st, ok := AgyTerminalStatus(status)
	if ok && st == proto.BackgroundTaskStatusCompleted && strings.TrimSpace(errText) != "" {
		return proto.BackgroundTaskStatusFailed, true
	}
	return st, ok
}

// AgyLiveStatus reports whether an Antigravity step or task status is still active.
func AgyLiveStatus(raw string) bool {
	switch AgyStepStatus(raw) {
	case "RUNNING", "PENDING", "IN_PROGRESS", "QUEUED":
		return true
	default:
		return false
	}
}

// AgyPlannerFailed reports whether a PLANNER_RESPONSE step failed or was cancelled.
func AgyPlannerFailed(status, errText string) bool {
	if strings.TrimSpace(errText) != "" {
		return true
	}
	st, ok := AgyTerminalStatus(status)
	return ok && st != proto.BackgroundTaskStatusCompleted
}

// AgyDoneErrorOutput reports whether a DONE tool output begins with a standard error prefix.
func AgyDoneErrorOutput(out string) bool {
	return agyDoneErrorPrefixRe.MatchString(strings.TrimSpace(out))
}

// AttachBackgroundMetadata joins locally verified log paths and daemon flags by ID.
// The companion owns the inventory after a rewind. Keep its rows and leave its cached slices untouched.
func AttachBackgroundMetadata(s *proto.Session, running, ended []proto.BackgroundTask) {
	type metadata struct {
		log    string
		daemon bool
	}
	local := make(map[proto.BackgroundTaskID]metadata)
	for _, tasks := range [][]proto.BackgroundTask{running, ended} {
		for _, task := range tasks {
			if task.OutputFile != "" || task.Daemon {
				local[task.ID] = metadata{task.OutputFile, task.Daemon}
			}
		}
	}
	if len(local) == 0 {
		return
	}
	attach := func(tasks []proto.BackgroundTask) []proto.BackgroundTask {
		tasks = slices.Clone(tasks)
		for i := range tasks {
			info := local[tasks[i].ID]
			tasks[i].OutputFile = info.log
			tasks[i].Daemon = tasks[i].Daemon || info.daemon
		}
		return tasks
	}
	s.Background = attach(s.Background)
	s.SetBackgroundEnded(attach(s.BackgroundEnded()))
}
