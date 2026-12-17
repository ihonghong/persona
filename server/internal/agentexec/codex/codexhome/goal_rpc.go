package codexhome

import (
	"context"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

// GoalRPCPorts are the app-server goal wire operations the RPC sync needs.
// The node owns the codexRemote call, JSON shapes and status normalization.
type GoalRPCPorts struct {
	// currentStatus reads thread/goal/get and returns the normalized status.
	currentStatus func(ctx context.Context, thread string) (string, error)
	// transition applies the shared goalpause decision table.
	transition func(status string, waiting, resumable bool) (action string, ok bool)
	// setStatus sends thread/goal/set with the given status-only value.
	setStatus func(ctx context.Context, thread, status string) error
	// confirmActive re-reads the goal after a resume and rejects a non-active one.
	confirmActive func(ctx context.Context, thread string) error
}

// NewGoalRPCPorts builds the RPC sync ports.
func NewGoalRPCPorts(
	currentStatus func(ctx context.Context, thread string) (string, error),
	transition func(status string, waiting, resumable bool) (action string, ok bool),
	setStatus func(ctx context.Context, thread, status string) error,
	confirmActive func(ctx context.Context, thread string) error,
) GoalRPCPorts {
	return GoalRPCPorts{
		currentStatus: currentStatus, transition: transition, setStatus: setStatus, confirmActive: confirmActive,
	}
}

// SyncGoalRPC runs the app-server goal transition: read, decide, set and, for a
// resume, confirm the active state. It returns the wire action and the live
// status afterwards. Status-only mutation keeps the objective and budget.
func SyncGoalRPC(ctx context.Context, thread string, waiting, resumable bool, p GoalRPCPorts) (action, status string, err error) {
	status, err = p.currentStatus(ctx, thread)
	if err != nil {
		return "", "", err
	}
	action, ok := p.transition(status, waiting, resumable)
	if !ok {
		return assistantwire.GoalSyncUnchanged, status, nil
	}
	want := proto.GoalPaused
	if action == "resume" {
		want = proto.GoalActive
	}
	if err := p.setStatus(ctx, thread, want); err != nil {
		return "", status, err
	}
	if action == "resume" {
		if err := p.confirmActive(ctx, thread); err != nil {
			return "", status, err
		}
		return assistantwire.GoalSyncResumed, proto.GoalActive, nil
	}
	return assistantwire.GoalSyncPaused, proto.GoalPaused, nil
}
