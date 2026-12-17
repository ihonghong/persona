package codexdesktop

import "github.com/nwverse/persona/server/internal/proto"

// Placement resolves how an App thread's turn status is presented in the
// session list after its rollout is read. The node owns the rollout read,
// unread map and archive lookup; this applies the deterministic display rules.
type Placement struct {
	status          string
	enableInterrupt bool
}

// ResolvePlacement returns the displayed status and whether the phone may
// interrupt a working turn. done is the rollout-derived status; the remaining
// facts describe the App's read/archive state and the session's capabilities.
func ResolvePlacement(done string, subagent, appKnown, unread, archived, hasSend bool) Placement {
	p := Placement{status: done}
	if done == proto.StatusDone && (subagent || !appKnown || !unread || archived) {
		// A subagent's finished turn is idle; a looked-at or archived App chat is idle too.
		p.status = proto.StatusIdle
	}
	p.enableInterrupt = done == proto.StatusWorking && !subagent && hasSend
	return p
}

// Status is the final displayed status.
func (p Placement) Status() string { return p.status }

// EnableInterrupt reports whether the session should expose the stop action.
func (p Placement) EnableInterrupt() bool { return p.enableInterrupt }
