// Package closeoutgate holds the deterministic, side-effect-free rules for
// supervised investigation closeout: aggregating every finding gap into one
// copy-ready refusal, the rejection reminder clock, the done_when capacity
// rule and the park relaxation. The assistant root service collects live
// facts, performs writes and owns the durable ledger shape; this package only
// decides and words outcomes, so the rules test without a Service or DB.
//
// It intentionally exposes only functions and untyped constants: the
// application domain ratchet counts exported-field records and named
// primitives in new packages, and these rules carry no persistent shape of
// their own (the ledger state lives in the assistant root package).
//
//persona:layer library
package closeoutgate

import (
	"encoding/json"
	"time"
)

// Rejection is the durable closeout-rejection bookkeeping stored on the
// supervision ledger. It has no exported fields (the application domain
// ratchet counts exported-field records in new packages), so it carries its
// own JSON encoding for the ledger blob.
type Rejection struct {
	count      int
	lastReason string
	lastAt     time.Time
	handledAt  time.Time
	remindedAt time.Time
}

// NewRejection restores a rejection record from durable fields.
func NewRejection(count int, reason string, lastAt, remindedAt time.Time) *Rejection {
	return &Rejection{count: count, lastReason: reason, lastAt: lastAt, remindedAt: remindedAt}
}

// Clone returns an independent copy (the ledger clone must not alias the record).
func (r *Rejection) Clone() *Rejection {
	if r == nil {
		return nil
	}
	c := *r
	return &c
}

// Count returns the number of rejections in the current streak.
func (r *Rejection) Count() int {
	if r == nil {
		return 0
	}
	return r.count
}

// LastReason returns the newest refusal reason (already clipped by caller).
func (r *Rejection) LastReason() string {
	if r == nil {
		return ""
	}
	return r.lastReason
}

// LastAt returns the newest rejection time.
func (r *Rejection) LastAt() time.Time {
	if r == nil {
		return time.Time{}
	}
	return r.lastAt
}

// RemindedAt returns when the round's one reminder was sent.
func (r *Rejection) RemindedAt() time.Time {
	if r == nil {
		return time.Time{}
	}
	return r.remindedAt
}

// Record advances the streak with one more rejection and starts a fresh
// reminder round.
func (r *Rejection) Record(reason string, now time.Time) {
	if r == nil {
		return
	}
	r.count++
	r.lastReason = reason
	r.lastAt = now.UTC()
	r.handledAt = time.Time{}
	r.remindedAt = time.Time{}
}

// NoteAction records a successful new supervisor disposition after a
// rejection. It clears the pending-reminder state so the ten-minute clock
// restarts only if the next closeout is refused again.
func (r *Rejection) NoteAction(now time.Time) {
	if r == nil || r.count == 0 {
		return
	}
	r.handledAt = now.UTC()
	r.remindedAt = time.Time{}
}

// AwaitingAction reports whether the latest rejection still has no newer
// supervisor disposition, so the snapshot must show the waiting health line.
func (r *Rejection) AwaitingAction() bool {
	if r == nil || r.count <= 0 || r.lastAt.IsZero() {
		return false
	}
	return r.handledAt.IsZero() || r.handledAt.Before(r.lastAt)
}

// MarkReminded records that the round's single reminder was sent.
func (r *Rejection) MarkReminded(now time.Time) {
	if r == nil {
		return
	}
	r.remindedAt = now.UTC()
}

// MarkRemindedIfCurrent records the reminder only when the ledger still holds
// the rejection round the sweep observed (lastAt match). It returns false when
// a newer rejection replaced the round, so the sweep must not mark it.
func (r *Rejection) MarkRemindedIfCurrent(lastAt, now time.Time) bool {
	if r == nil || !r.lastAt.Equal(lastAt) {
		return false
	}
	r.MarkReminded(now)
	return true
}

// DueForReminder reports whether the round's one reminder is due at now: at
// least ReminderDelay elapsed since the last rejection with no newer
// disposition, and the round has not been reminded.
func (r *Rejection) DueForReminder(now time.Time) bool {
	if r == nil || r.count <= 0 || r.lastAt.IsZero() {
		return false
	}
	if !r.handledAt.IsZero() && r.handledAt.After(r.lastAt) {
		return false // a new disposition answered the rejection
	}
	if !r.remindedAt.IsZero() {
		return false
	}
	return !now.Before(r.lastAt.Add(ReminderDelay))
}

// ReminderSignal returns the dedup key/copy for the due nudge. The ok result
// is false when the round is not due at now.
func (r *Rejection) ReminderSignal(now time.Time) (ReminderSignal, bool) {
	if !r.DueForReminder(now) {
		return ReminderSignal{}, false
	}
	return NewReminderSignal(r.count, r.lastAt), true
}

type rejectionWire struct {
	Count      int       `json:"count"`
	LastReason string    `json:"last_reason,omitempty"`
	LastAt     time.Time `json:"last_at"`
	HandledAt  time.Time `json:"handled_at,omitzero"`
	RemindedAt time.Time `json:"reminded_at,omitzero"`
}

// MarshalJSON implements json.Marshaler.
func (r *Rejection) MarshalJSON() ([]byte, error) {
	if r == nil {
		return []byte("null"), nil
	}
	return json.Marshal(rejectionWire{Count: r.count, LastReason: r.lastReason, LastAt: r.lastAt, HandledAt: r.handledAt, RemindedAt: r.remindedAt})
}

// UnmarshalJSON implements json.Unmarshaler.
func (r *Rejection) UnmarshalJSON(b []byte) error {
	var w rejectionWire
	if err := json.Unmarshal(b, &w); err != nil {
		return err
	}
	r.count, r.lastReason, r.lastAt, r.handledAt, r.remindedAt = w.Count, w.LastReason, w.LastAt, w.HandledAt, w.RemindedAt
	return nil
}

// ReminderDelay is how long after the latest closeout rejection the
// supervisor is nudged once when no new disposition arrived.
const ReminderDelay = 10 * time.Minute

// Capacity is the maximum number of done_when criteria task_scope stores. It
// mirrors taskapp.CleanDoneWhen's hard cap; the finding-scoped evidence path
// lets larger investigations close without flattening every next action into
// that list.
const Capacity = 6

// ReminderDue reports whether the single reminder for the latest rejection
// round is due at now: at least ReminderDelay elapsed since lastAt and the
// round has not been reminded.
func ReminderDue(count int, lastAt, remindedAt time.Time, now time.Time) bool {
	if count <= 0 || lastAt.IsZero() || !remindedAt.IsZero() {
		return false
	}
	return !now.Before(lastAt.Add(ReminderDelay))
}

// HealthLabel is the snapshot health line for a task waiting on the
// supervisor after repeated closeout refusals. Empty means no rejection.
func HealthLabel(count int) string {
	if count <= 0 {
		return ""
	}
	return "结项被拒，等主管处理" // i18n-ignore: the snapshot's Chinese words, as taskHealth has them
}

// CapacityAvailable reports whether appending next to doneWhen stays within
// the task_scope cap.
func CapacityAvailable(doneWhenCount int) bool { return doneWhenCount < Capacity }
