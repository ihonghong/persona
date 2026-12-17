package assistantwire

import (
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/wireids"
)

// NodeGoalWait is the legacy node-to-manager query for a structured task wait. New managers push
// NodeGoalSync after a task's wait state changes; the query stays for rolling-upgrade nodes.
const NodeGoalWait = "agent.goal_wait"

// NodeGoalSync is the manager-to-node reconciliation of one Agent's task wait. The node makes at most
// one transition for a new generation and does not retry a failed generation on repeated syncs.
const NodeGoalSync = "agent.goal_sync"

// ManagerFeatureGoalSync advertises that the manager pushes NodeGoalSync and answers NodeGoalWait.
const ManagerFeatureGoalSync = "goal_sync_v1"

type GoalWaitQuery struct {
	SessionID wireids.SessionID `json:"session_id"`
}

type GoalWaitReply struct {
	Waiting bool `json:"waiting"`
}

// GoalSyncParams is the desired task-wait state for one session. Generation changes only when a new
// wait begins. Clearing uses the generation of the wait that ended; an empty generation is accepted
// for a reconnect reconciliation after an upgrade.
type GoalSyncParams struct {
	SessionID  wireids.SessionID `json:"session_id"`
	Waiting    bool              `json:"waiting"`
	Generation string            `json:"generation,omitempty"`
	// Reconcile asks the node to compare its own pause ownership with Waiting after a reconnect.
	// It never resumes a goal the user paused.
	Reconcile bool `json:"reconcile,omitempty"`
	// Retry asks the node to repeat a failed wake-recovery attempt for the same generation. Pause generations are
	// never retried through this field.
	Retry bool `json:"retry,omitempty"`
	// WakeCheck asks the node to verify that a terminal Codex session can accept the wake after goal recovery.
	// App-server sessions have no terminal input barrier and omit this check.
	WakeCheck bool `json:"wake_check,omitempty"`
	// Live marks a hub wake that is about to be delivered. The node reads the goal's live status whatever it tried for
	// this generation before, and resumes a paused goal unless its ledger records the pause as the owner's own.
	Live bool `json:"live,omitempty"`
}

// GoalSyncReply reports what the node did. Failed is true after the one attempt for this generation;
// the manager records it once and does not send the same generation again except for reconciliation.
type GoalSyncReply struct {
	Action string            `json:"action,omitempty"` // pause, resume, unchanged, failed
	Error  GoalSyncError     `json:"error,omitempty"`
	Code   GoalSyncErrorCode `json:"code,omitempty"`
	// Goal is the goal's live status after the sync, as the node read it. A wake that leaves it paused met the owner's
	// own pause.
	Goal GoalSyncStatus `json:"goal,omitempty"`
}

// GoalSyncStatus is a Codex goal's live status in a sync reply (proto's Goal* values). The zero value is no status:
// the session has no goal, the node could not read it, or the node is too old to report it. A status outside the list
// is GoalSyncStatusUnknown on both ends, never one of the others.
type GoalSyncStatus string

const (
	GoalSyncStatusActive        GoalSyncStatus = proto.GoalActive
	GoalSyncStatusPaused        GoalSyncStatus = proto.GoalPaused
	GoalSyncStatusBlocked       GoalSyncStatus = proto.GoalBlocked
	GoalSyncStatusUsageLimited  GoalSyncStatus = proto.GoalUsageLimited
	GoalSyncStatusBudgetLimited GoalSyncStatus = proto.GoalBudgetLimited
	GoalSyncStatusComplete      GoalSyncStatus = proto.GoalComplete
	GoalSyncStatusUnknown       GoalSyncStatus = "unknown"
)

// ParseGoalSyncStatus is the status a node read, as the reply carries it.
func ParseGoalSyncStatus(status string) GoalSyncStatus {
	switch s := GoalSyncStatus(status); s {
	case "", GoalSyncStatusActive, GoalSyncStatusPaused, GoalSyncStatusBlocked, GoalSyncStatusUsageLimited,
		GoalSyncStatusBudgetLimited, GoalSyncStatusComplete:
		return s
	default:
		return GoalSyncStatusUnknown
	}
}

// UnmarshalText reads a status from a node that may be newer than this manager.
func (s *GoalSyncStatus) UnmarshalText(raw []byte) error {
	*s = ParseGoalSyncStatus(string(raw))
	return nil
}

// GoalSyncError is why a failed goal sync failed, as the node or the manager's call reported it; empty unless Action
// is failed.
type GoalSyncError string

// GoalSyncErrorCode is the stable, language-independent failure class of a goal sync. Empty means a
// transient failure the manager may retry on a new process generation. Terminal codes describe a
// session/goal that cannot accept a goal transition until the terminal is reopened or the session
// changes; the manager persists that suppression across restarts.
type GoalSyncErrorCode string

const (
	GoalSyncUnchanged = "unchanged"
	GoalSyncPaused    = "paused"
	GoalSyncResumed   = "resumed"
	GoalSyncFailed    = "failed"

	// GoalSyncErrorTerminalFinished: the Codex terminal/process has ended and typed input is impossible.
	GoalSyncErrorTerminalFinished GoalSyncErrorCode = "terminal_finished"
	// GoalSyncErrorThreadMissing: the Codex thread/rollout no longer exists (archived or deleted).
	GoalSyncErrorThreadMissing GoalSyncErrorCode = "thread_not_found"
	// GoalSyncErrorNoGoal: the thread has no goal row and a status-only transition cannot create one.
	GoalSyncErrorNoGoal GoalSyncErrorCode = "no_goal"
)

// TerminalGoalSyncCode reports whether code is a durable terminal class whose suppression must
// survive manager restarts.
func TerminalGoalSyncCode(code GoalSyncErrorCode) bool {
	switch code {
	case GoalSyncErrorTerminalFinished, GoalSyncErrorThreadMissing, GoalSyncErrorNoGoal:
		return true
	default:
		return false
	}
}
