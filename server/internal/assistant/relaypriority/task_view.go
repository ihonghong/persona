package relaypriority

import (
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

func supersededBy(e, later assistantwire.A2AEvent) bool {
	return e.Kind != "message" && A2ATerminal(later.State) ||
		e.Kind == "status" && (later.Kind == "message" && e.State == "input_required" ||
			(later.State == "input_required" || later.Kind == "message") && (e.State == "auth_required" || e.State == "working"))
}

// LastRequest returns the most recent message, regardless of later notices.
func LastRequest(events []assistantwire.A2AEvent) *assistantwire.A2AEvent {
	for i := len(events) - 1; i >= 0; i-- {
		if events[i].Kind == "message" {
			return &events[i]
		}
	}
	return nil
}

// SetWaiting includes the waiting reason of the last request still in the queue.
func SetWaiting(out *assistantwire.A2ATaskView, now time.Time) {
	e := LastRequest(out.Events)
	if A2ATerminal(out.State) || e == nil || e.Delivery != A2AQueued {
		return
	}
	out.WaitingSince, out.WaitingReason = e.At, WaitingReason(e.DeliveryReason)
	if out.State == A2AQueued {
		out.WaitingReason = "Waiting behind an earlier task in the receiving session's FIFO."
		if e.DeliveryReason != "" {
			out.WaitingReason += " " + e.DeliveryReason
		}
	}
	out.WaitingSeconds = max(0, int64(now.Sub(e.At).Seconds()))
}

// WithEvent assigns the next sequence number and retires stale notices.
func WithEvent(events []assistantwire.A2AEvent, e assistantwire.A2AEvent, at time.Time) []assistantwire.A2AEvent {
	e.Seq, e.At = len(events)+1, at
	// A question replaces the waiting/resumed notices from the same exchange.
	// Otherwise a busy sender can answer it while those notices block the answer in the FIFO.
	if A2ATerminal(e.State) || e.State == "input_required" || e.Kind == "message" {
		for i := range events {
			old := &events[i]
			if old.Delivery == A2AQueued && supersededBy(*old, e) {
				old.Delivery = "discarded"
			}
		}
	}
	return append(events, e)
}

// EarlierPending keeps an acknowledgment behind earlier pending events.
func EarlierPending(events []assistantwire.A2AEvent, i int) bool {
	for j := 0; j < i && j < len(events); j++ {
		if d := events[j].Delivery; d == A2AQueued || d == A2ASending {
			return true
		}
	}
	return false
}

// EventIndex addresses an event by its sequence number, even in a sparse history.
func EventIndex(events []assistantwire.A2AEvent, seq int) int {
	if seq <= 0 {
		return -1
	}
	if idx := seq - 1; idx < len(events) && events[idx].Seq == seq {
		return idx
	}
	for i := range events {
		if events[i].Seq == seq {
			return i
		}
	}
	return -1
}

// Superseded reports whether a later event made a queued report obsolete.
func Superseded(events []assistantwire.A2AEvent, idx int) bool {
	e := events[idx]
	for _, later := range events[idx+1:] {
		if supersededBy(e, later) {
			return true
		}
	}
	return false
}
