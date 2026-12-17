package fleetstate

import "github.com/nwverse/persona/server/internal/proto"

// WorkState is the unified state once the work state is known: a turn that is
// done, or blocked on something the manager waits out for it, no longer counts as
// "Unread" (docs/assistant/agent-work.md "Model"). A wait nobody will end (the
// wakes off, or dropped because the user went near it) stays "Unread".
func WorkState(state string, w *proto.WorkState) string {
	if state != proto.StateUnread || w == nil {
		return state
	}
	if w.Phase == proto.WorkDone || ManagerWaits(w) {
		return proto.StateIdle
	}
	return state
}

// ManagerWaits reports whether w is a wait that ends without the user — the
// manager wakes it (wake_at), or it wakes itself (a background task, a /loop: on
// external with nothing named to wait for).
func ManagerWaits(w *proto.WorkState) bool {
	if w.Phase != proto.WorkBlocked || w.On == proto.WaitUser {
		return false
	}
	return !w.WakeAt.IsZero() || w.On == proto.WaitExternal && w.Wait == "" && w.Agent == nil
}
