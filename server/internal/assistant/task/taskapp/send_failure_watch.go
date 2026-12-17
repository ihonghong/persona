package taskapp

import (
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"time"
)

// sendFailure is one agent_send attempt that did not reach its target, as observed at the hub tool boundary.
type sendFailure struct {
	at      time.Time
	from    string
	machine string
	session string
	target  string
	reason  string
}

// SendFailureWatch keeps recent undelivered agent_send attempts per calling conversation. It is an in-memory, bounded
// safety net for the park decision: a supervisor that failed to send rework must not park on a date believing the work
// started. The window is short because the hazard is a same-turn misjudgement; an older failure is stale.
type SendFailureWatch struct {
	mu       sync.Mutex
	window   time.Duration
	max      int
	failures map[string][]sendFailure
}

// NewSendFailureWatch builds a watch with the production window. A zero value is also usable.
func NewSendFailureWatch() *SendFailureWatch {
	return &SendFailureWatch{window: sendFailureWindow, max: sendFailureMax, failures: map[string][]sendFailure{}}
}

const (
	sendFailureWindow = 30 * time.Minute
	sendFailureMax    = 5
	sendFailureReason = 240
)

// Observe records a failure for calling conversation from. Empty from is ignored (the hub's own calls have no
// supervisor to warn). now is the observation time.
func (w *SendFailureWatch) Observe(from, machine, session, target, reason string, now time.Time) {
	if w == nil || strings.TrimSpace(from) == "" {
		return
	}
	window, max := w.window, w.max
	if window <= 0 {
		window = sendFailureWindow
	}
	if max <= 0 {
		max = sendFailureMax
	}
	reason = clipSendReason(reason)
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.failures == nil {
		w.failures = map[string][]sendFailure{}
	}
	list := append(w.failures[from], sendFailure{at: now.UTC(), from: from, machine: machine, session: session, target: target, reason: reason})
	list = pruneSendFailures(list, now, window)
	if len(list) > max {
		list = list[len(list)-max:]
	}
	w.failures[from] = list
}

// ObserveToolCall records an agent_send tool-boundary outcome. A non-nil error is a delivery failure worth warning
// about; a successful delivery to the same target clears that target's earlier failures so a retried send is not
// reported as still broken. Declined/pending results are neither failures nor deliveries.
func (w *SendFailureWatch) ObserveToolCall(from, name string, args json.RawMessage, result string, err error, now time.Time) {
	if w == nil || name != "agent_send" {
		return
	}
	var a struct {
		Machine   string `json:"machine"`
		SessionID string `json:"session_id"`
	}
	_ = json.Unmarshal(args, &a)
	machine, target := strings.TrimSpace(a.Machine), strings.TrimSpace(a.SessionID)
	if err != nil {
		w.Observe(from, machine, target, target, err.Error(), now)
		return
	}
	if sendDelivered(result) {
		w.clearTarget(from, machine, target)
	}
}

// sendDelivered reports whether an agent_send result actually reached the target (the hub's success receipts). A
// declined card, a pending-approval answer or a "nothing was sent" refusal is not a delivery.
func sendDelivered(result string) bool {
	switch {
	case strings.Contains(result, "declined") || strings.Contains(result, "nothing was sent") ||
		strings.Contains(result, "pending_owner_approval") || strings.Contains(result, "did not go in"):
		return false
	default:
		return strings.Contains(result, "Sent to ") || strings.Contains(result, "Resumed ") ||
			strings.Contains(result, "Reopened ") || strings.Contains(result, "Queued for ")
	}
}

func (w *SendFailureWatch) clearTarget(from, machine, session string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	list := w.failures[from]
	if len(list) == 0 {
		return
	}
	out := list[:0]
	for _, f := range list {
		if f.session == session && (machine == "" || f.machine == machine) {
			continue
		}
		out = append(out, f)
	}
	w.failures[from] = out
	if len(out) == 0 {
		delete(w.failures, from)
	}
}

// recent returns the conversation's failures still inside the window, oldest first.
func (w *SendFailureWatch) recent(from string, now time.Time) []sendFailure {
	if w == nil {
		return nil
	}
	window := w.window
	if window <= 0 {
		window = sendFailureWindow
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	list := pruneSendFailures(append([]sendFailure(nil), w.failures[from]...), now, window)
	w.failures[from] = list
	return list
}

func pruneSendFailures(list []sendFailure, now time.Time, window time.Duration) []sendFailure {
	out := list[:0]
	for _, f := range list {
		if now.Sub(f.at) <= window {
			out = append(out, f)
		}
	}
	return out
}

func clipSendReason(reason string) string {
	reason = strings.Join(strings.Fields(reason), " ")
	runes := []rune(reason)
	if len(runes) > sendFailureReason {
		return string(runes[:sendFailureReason]) + "…"
	}
	return reason
}

// ParkWarning renders the explicit park-time reminder, or "" when there is no recent failure. It never blocks the
// park: the supervisor still decides, but it cannot miss that the rework did not go out. Failure times are written in
// loc, the user's time zone: the hub's own is usually UTC.
func (w *SendFailureWatch) ParkWarning(from string, now time.Time, loc *time.Location) string {
	fails := w.recent(from, now)
	if len(fails) == 0 {
		return ""
	}
	var b strings.Builder
	b.WriteString(fmt.Sprintf("Recent agent_send failure(s) in this conversation (%d within the last %d minutes): the rework below was NOT delivered:",
		len(fails), int(sendFailureWindow/time.Minute)))
	for _, f := range fails {
		target := f.target
		if target == "" {
			target = f.session
		}
		if target == "" {
			target = "unknown Agent"
		}
		if f.machine != "" {
			target = f.machine + "/" + target
		}
		at := f.at.In(loc).Format("15:04:05")
		b.WriteString("\n- " + at + " -> " + target + ": " + f.reason)
	}
	b.WriteString("\nDo not assume the rework started: confirm the target Agent is actually working (agent_read) or resend with an explicit new task before parking on the wait.")
	return b.String()
}
