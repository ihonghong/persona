// Package codexgoaltest has the two things outside a manager process that its Codex goal sync works with: the Agent's
// node (Node) and the stored wake record (WakeStore). Both outlive a restart, so a test starts a second manager over
// the same ones.
//
//persona:layer testkit
package codexgoaltest

import (
	"context"
	"encoding/json"
	"slices"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/codexwake"
)

// Node answers agent.goal_sync for one session and records every call. Set the fields between calls.
type Node struct {
	// Goal, when set, is the status of the goal the node holds: each sync acts on it and reports it. Without it the
	// node reports every pause and resume as done.
	Goal assistantwire.GoalSyncStatus
	// Unchanged makes every resume find nothing to do, with LiveGoal as the status read.
	Unchanged bool
	LiveGoal  assistantwire.GoalSyncStatus
	// Fail fails every call, FailNext the first that many; TerminalCode and TerminalError are the node's own failure.
	Fail          bool
	FailNext      int
	TerminalCode  assistantwire.GoalSyncErrorCode
	TerminalError assistantwire.GoalSyncError

	mu    sync.Mutex
	calls []assistantwire.GoalSyncParams
}

// Answer is the node's reply to method with raw parameters; anything but a goal sync gets an empty one.
func (n *Node) Answer(method string, raw json.RawMessage) (json.RawMessage, error) {
	if method != assistantwire.NodeGoalSync {
		return json.RawMessage(`{}`), nil
	}
	var p assistantwire.GoalSyncParams
	if err := json.Unmarshal(raw, &p); err != nil {
		return nil, err
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	n.calls = append(n.calls, p)
	if n.TerminalCode != "" {
		return json.Marshal(assistantwire.GoalSyncReply{Action: assistantwire.GoalSyncFailed, Code: n.TerminalCode, Error: n.TerminalError})
	}
	if n.Fail || n.FailNext >= len(n.calls) {
		return nil, context.DeadlineExceeded
	}
	return json.Marshal(n.apply(p))
}

func (n *Node) apply(p assistantwire.GoalSyncParams) assistantwire.GoalSyncReply {
	action, from, to := assistantwire.GoalSyncResumed, assistantwire.GoalSyncStatusPaused, assistantwire.GoalSyncStatusActive
	if p.Waiting {
		action, from, to = assistantwire.GoalSyncPaused, to, from
	}
	switch {
	case n.Goal == "" && (p.Waiting || !n.Unchanged):
		return assistantwire.GoalSyncReply{Action: action, Goal: n.LiveGoal}
	case n.Goal == "":
		return assistantwire.GoalSyncReply{Action: assistantwire.GoalSyncUnchanged, Goal: n.LiveGoal}
	case n.Goal != from:
		return assistantwire.GoalSyncReply{Action: assistantwire.GoalSyncUnchanged, Goal: n.Goal}
	}
	n.Goal = to
	return assistantwire.GoalSyncReply{Action: action, Goal: to}
}

// Calls are the goal syncs received so far.
func (n *Node) Calls() []assistantwire.GoalSyncParams {
	n.mu.Lock()
	defer n.mu.Unlock()
	return slices.Clone(n.calls)
}

// Pauses are the Calls that asked for a pause.
func (n *Node) Pauses() []assistantwire.GoalSyncParams {
	return slices.DeleteFunc(n.Calls(), func(p assistantwire.GoalSyncParams) bool { return !p.Waiting })
}

// WakeStore keeps one session's codex_wake_recovery row and wake fence, as Postgres does.
type WakeStore struct {
	mu      sync.Mutex
	Row     codexwake.State
	Fence   string
	expires time.Time
}

// GetCodexWakeRecovery reads the row; it exists once it has a generation.
func (s *WakeStore) GetCodexWakeRecovery(context.Context, string, string) (codexwake.State, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.Row, s.Row.Generation != "", nil
}

// PutCodexWakeRecovery replaces the row.
func (s *WakeStore) PutCodexWakeRecovery(_ context.Context, row codexwake.State) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.Row = row
	return nil
}

// DueCodexWakeRecoveries finds none: no test here scans for them.
func (s *WakeStore) DueCodexWakeRecoveries(context.Context, time.Time, int) ([]codexwake.State, error) {
	return nil, nil
}

// GetCodexWakeFence reads the fence.
func (s *WakeStore) GetCodexWakeFence(context.Context, string, string) (string, time.Time, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.Fence, s.expires, nil
}

// SetCodexWakeFence replaces the fence.
func (s *WakeStore) SetCodexWakeFence(_ context.Context, _, _, generation string, expires time.Time) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.Fence, s.expires = generation, expires
	return nil
}
