package schedule

import (
	"context"
	"errors"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/scheduledrun"
	"github.com/nwverse/persona/server/internal/db"
)

// DelayedWaitsKey holds only work that must outlive this manager process. The scheduler and task ledger remain the
// authorities for whether an item is still due; these records preserve its original deadline and claim.
const DelayedWaitsKey = "assistant.delayed_waits"
const DelayedWaitRecoveryDelay = time.Second

type delayedWaitKind string

const (
	DelayedScheduledRetry    delayedWaitKind = "scheduled_usage_limit_retry"
	DelayedScheduledDispatch delayedWaitKind = "scheduled_run_dispatch"
	DelayedReceiptRecheck    delayedWaitKind = "task_receipt_recheck"
	DelayedFanoutWake        delayedWaitKind = "conversation_fanout_wake"
	// DelayedOneOffRetry is the single confirmed-not-started retry of a one-off task (oneOffNotStarted), persisted
	// so a manager restart does not lose the follow-up's only second chance.
	DelayedOneOffRetry delayedWaitKind = "scheduled_oneoff_retry"
)

type DelayedWait struct {
	ID       string                `json:"id"`
	Kind     delayedWaitKind       `json:"kind"`
	At       time.Time             `json:"at"`
	Claim    string                `json:"claim,omitempty"`
	Unknown  bool                  `json:"unknown,omitempty"`
	Retry    *ScheduledLimitRetry  `json:"retry,omitempty"`
	Dispatch *ScheduledRunDispatch `json:"dispatch,omitempty"`
	Receipt  *receiptRecheck       `json:"receipt,omitempty"`
	Fanout   *fanoutWake           `json:"fanout,omitempty"`
	OneOff   *oneOffRetryWait      `json:"oneoff_retry,omitempty"`
	// Replace is local-only: persistence superseded an older binding, so its earlier map entry must not block this timer.
	Replace bool `json:"-"`
}

type DelayedWaitDoc struct {
	Revision int64         `json:"revision"`
	Waits    []DelayedWait `json:"waits"`
}

func (d *DelayedWaitDoc) RevisionNumber() int64     { return d.Revision }
func (d *DelayedWaitDoc) SetRevisionNumber(n int64) { d.Revision = n }

// fanoutWake is the durable payload of a delayedFanoutWake wait in assistant.delayed_waits (#14352).
type fanoutWake struct {
	Sender    string `json:"sender"`
	Target    string `json:"target"`
	MachineID string `json:"machine_id,omitempty"`
	// NotBefore is non-zero when this wait serves a caller conversation_send wake_by deadline rather than an
	// immediate fanout-cap queue slot. The wait's At equals NotBefore for a deadline wait; zero keeps the legacy
	// cap-slot semantics.
	NotBefore time.Time `json:"not_before,omitzero"`
}

type reconnectBatchMember struct {
	SessionID    string    `json:"session_id"`
	RowStatus    string    `json:"row_status,omitempty"`
	RowRev       int64     `json:"row_rev,omitempty"`
	RowUpdatedAt time.Time `json:"row_updated_at,omitzero"`
}

// receiptRecheck binds a delayed look to the exact task-agent association that needed it. A session later linked to
// another task, or the same task reopened for another stretch, must not inherit the old look.
type receiptRecheck struct {
	MachineID        string                 `json:"machine_id"`
	SessionID        string                 `json:"session_id"`
	TodoID           string                 `json:"todo_id"`
	LinkedAt         time.Time              `json:"linked_at"`
	ReopenedAt       *time.Time             `json:"reopened_at,omitempty"`
	ReconnectConfirm bool                   `json:"reconnect_confirm,omitempty"`
	ConnAt           time.Time              `json:"conn_at,omitzero"`
	RowStatus        string                 `json:"row_status,omitempty"`
	RowRev           int64                  `json:"row_rev,omitempty"`
	RowUpdatedAt     time.Time              `json:"row_updated_at,omitzero"`
	Batch            []reconnectBatchMember `json:"batch,omitempty"`
	RetryCount       int                    `json:"retry_count,omitempty"`
}

// AddReconnectBatchMember records one member of a reconnect confirmation batch.
func (r *receiptRecheck) AddReconnectBatchMember(sid, status string, rev int64, updatedAt time.Time) {
	if r == nil || sid == "" {
		return
	}
	r.Batch = append(r.Batch, reconnectBatchMember{
		SessionID:    sid,
		RowStatus:    status,
		RowRev:       rev,
		RowUpdatedAt: updatedAt,
	})
}

// ReconnectBatchCount returns how many batch members r carries.
func (r *receiptRecheck) ReconnectBatchCount() int {
	if r == nil {
		return 0
	}
	return len(r.Batch)
}

// ReconnectBatchAt returns the i-th reconnect batch member's identity and row snapshot.
func (r *receiptRecheck) ReconnectBatchAt(i int) (sid, status string, rev int64, updatedAt time.Time) {
	m := r.Batch[i]
	return m.SessionID, m.RowStatus, m.RowRev, m.RowUpdatedAt
}

// FanoutWakeFor is the payload of a fanout wake from sender to target on machine.
func FanoutWakeFor(sender, target, machine string) *fanoutWake {
	return &fanoutWake{Sender: sender, Target: target, MachineID: machine}
}

// FanoutDeadlineWakeFor is the payload of a caller wake_by deadline wake at notBefore.
func FanoutDeadlineWakeFor(sender, target, machine string, notBefore time.Time) *fanoutWake {
	return &fanoutWake{Sender: sender, Target: target, MachineID: machine, NotBefore: notBefore.UTC()}
}

// NewFanoutDelayedWait builds a DelayedWait for a fanout wake at at; zero notBefore is a burst-cap slot wake,
// non-zero is a caller wake_by deadline.
func NewFanoutDelayedWait(id, sender, target, machine string, at, notBefore time.Time) DelayedWait {
	w := DelayedWait{ID: id, Kind: DelayedFanoutWake, At: at.UTC()}
	if notBefore.IsZero() {
		w.Fanout = FanoutWakeFor(sender, target, machine)
	} else {
		w.Fanout = FanoutDeadlineWakeFor(sender, target, machine, notBefore)
	}
	return w
}

// ReceiptRecheckFor is the payload of a receipt recheck of machine's session sid, bound to no to-do yet.
func ReceiptRecheckFor(machine, sid string) *receiptRecheck {
	return &receiptRecheck{MachineID: machine, SessionID: sid}
}

var errDelayedWaitStore = scheduledrun.ErrStore

type DelayedWaitCAS = scheduledrun.CASStore

// UpdateDelayedWaits serializes local writers and uses the setting revision to fence other managers. repositorystore
// exposes the database's CompareSetting; the PutSetting fallback keeps small test stores compatible.
func (s *Component) UpdateDelayedWaits(ctx context.Context, change func(*DelayedWaitDoc) (bool, error)) error {
	return scheduledrun.UpdateCAS(ctx, s.store(), &s.delayedMu, DelayedWaitsKey,
		func() *DelayedWaitDoc { return &DelayedWaitDoc{} }, change)
}

func (s *Component) ReadDelayedWaits(ctx context.Context) (DelayedWaitDoc, error) {
	var doc DelayedWaitDoc
	st := s.store()
	if st == nil {
		return doc, errDelayedWaitStore
	}
	_, err := st.Setting(ctx, DelayedWaitsKey, &doc)
	return doc, err
}

func (s *Component) PersistScheduledRetry(ctx context.Context, w DelayedWait) error {
	return s.UpdateDelayedWaits(ctx, func(doc *DelayedWaitDoc) (bool, error) {
		for _, existing := range doc.Waits {
			if existing.ID == w.ID {
				return false, nil
			}
		}
		doc.Waits = append(doc.Waits, w)
		return true, nil
	})
}

// RescheduleDelayedWait persists a backoff before its local timer is armed. The expected deadline and pending state
// fence newer claims; a missing row is recreated only while the initial persist is still unacknowledged.
func (s *Component) RescheduleDelayedWait(ctx context.Context, w DelayedWait, nextAt time.Time, allowInsert bool) (rescheduled bool, err error) {
	err = s.UpdateDelayedWaits(ctx, func(doc *DelayedWaitDoc) (bool, error) {
		rescheduled = false
		for i := range doc.Waits {
			existing := &doc.Waits[i]
			if existing.ID != w.ID {
				continue
			}
			if existing.Claim != "" || existing.Unknown || !existing.At.Equal(w.At) {
				return false, nil
			}
			existing.At = nextAt
			rescheduled = true
			return true, nil
		}
		if !allowInsert {
			return false, nil
		}
		w.At = nextAt
		doc.Waits = append(doc.Waits, w)
		rescheduled = true
		return true, nil
	})
	return rescheduled, err
}

// PersistReceiptRecheck keeps one earliest pending look per agent and binding. A new task/reopen generation replaces
// its older pending look and marks the local timer to replace its map entry too. A claimed look is separate: its handler
// may schedule the next look without the old completion deleting it. arm is false only for a duplicate of a running look.
func (s *Component) PersistReceiptRecheck(ctx context.Context, w DelayedWait) (selected DelayedWait, arm bool, err error) {
	err = s.UpdateDelayedWaits(ctx, func(doc *DelayedWaitDoc) (bool, error) {
		selected, arm = DelayedWait{}, false
		earliest := -1
		for i, existing := range doc.Waits {
			if existing.ID == w.ID && existing.Claim != "" {
				selected = existing
				return false, nil
			}
			if existing.Kind == DelayedReceiptRecheck && existing.Claim == "" && sameReceiptBinding(existing, w) &&
				(earliest < 0 || existing.At.Before(doc.Waits[earliest].At)) {
				earliest = i
			}
		}
		if earliest >= 0 && !doc.Waits[earliest].At.After(w.At) {
			selected = doc.Waits[earliest]
			arm = true
			return false, nil
		}
		kept := doc.Waits[:0]
		superseded := false
		for _, existing := range doc.Waits {
			if existing.Kind == DelayedReceiptRecheck && existing.Claim == "" && sameReceiptAgent(existing, w) {
				superseded = superseded || !sameReceiptBinding(existing, w)
				continue
			}
			kept = append(kept, existing)
		}
		doc.Waits = append(kept, w)
		selected, arm = w, true
		selected.Replace = superseded
		return true, nil
	})
	return selected, arm, err
}

func sameReceiptAgent(a, b DelayedWait) bool {
	return a.Receipt != nil && b.Receipt != nil && a.Receipt.MachineID == b.Receipt.MachineID &&
		a.Receipt.SessionID == b.Receipt.SessionID
}

func sameReceiptBinding(a, b DelayedWait) bool {
	return sameReceiptAgent(a, b) && a.Receipt.TodoID == b.Receipt.TodoID &&
		a.Receipt.LinkedAt.Equal(b.Receipt.LinkedAt) && sameOptionalTime(a.Receipt.ReopenedAt, b.Receipt.ReopenedAt) &&
		a.Receipt.ReconnectConfirm == b.Receipt.ReconnectConfirm && a.Receipt.ConnAt.Equal(b.Receipt.ConnAt)
}

func (s *Component) ClaimDelayedWait(ctx context.Context, id, token string, now time.Time) (claimed DelayedWait, ok bool, err error) {
	err = s.UpdateDelayedWaits(ctx, func(doc *DelayedWaitDoc) (bool, error) {
		claimed, ok = DelayedWait{}, false
		for i := range doc.Waits {
			w := &doc.Waits[i]
			if w.ID != id {
				continue
			}
			claimed = *w
			if w.Claim != "" || w.Unknown || w.At.After(now) {
				return false, nil
			}
			w.Claim = token
			claimed, ok = *w, true
			return true, nil
		}
		return false, nil
	})
	return claimed, ok, err
}

// CompleteDelayedWait cannot remove a newer claim or a claim recovery has marked unknown.
func (s *Component) CompleteDelayedWait(ctx context.Context, id, token string) error {
	return s.UpdateDelayedWaits(ctx, func(doc *DelayedWaitDoc) (bool, error) {
		for i, w := range doc.Waits {
			if w.ID == id && w.Claim == token && !w.Unknown {
				doc.Waits = append(doc.Waits[:i], doc.Waits[i+1:]...)
				return true, nil
			}
		}
		return false, nil
	})
}

// releaseDelayedWait returns a pre-dispatch claim to pending. It is never used after dispatch starts: an ambiguous
// send outcome stays claimed for conservative recovery.
func (s *Component) releaseDelayedWait(ctx context.Context, id, token string, nextAt time.Time) (released bool, err error) {
	err = s.UpdateDelayedWaits(ctx, func(doc *DelayedWaitDoc) (bool, error) {
		released = false
		for i := range doc.Waits {
			w := &doc.Waits[i]
			if w.ID == id && w.Claim == token && !w.Unknown {
				w.Claim, w.At = "", nextAt
				released = true
				return true, nil
			}
		}
		return false, nil
	})
	return released, err
}

// markScheduledRetryUnknown fences an old worker before recovery records and reports its uncertain outcome.
func (s *Component) markScheduledRetryUnknown(ctx context.Context, id, token string) (found bool, err error) {
	err = s.UpdateDelayedWaits(ctx, func(doc *DelayedWaitDoc) (bool, error) {
		found = false
		for i := range doc.Waits {
			w := &doc.Waits[i]
			if w.ID == id && w.Claim == token && w.scheduledRetry() != nil && (w.Dispatch == nil || w.Dispatch.RunID == "") {
				found = true
				if !w.Unknown {
					w.Unknown = true
					return true, nil
				}
				return false, nil
			}
		}
		return false, nil
	})
	return found, err
}

func (s *Component) finishUnknownScheduledRetry(ctx context.Context, id, token string) error {
	return s.UpdateDelayedWaits(ctx, func(doc *DelayedWaitDoc) (bool, error) {
		for i, w := range doc.Waits {
			if w.ID == id && w.Claim == token && w.Unknown && w.scheduledRetry() != nil {
				doc.Waits = append(doc.Waits[:i], doc.Waits[i+1:]...)
				return true, nil
			}
		}
		return false, nil
	})
}

func (s *Component) PersistScheduledDispatches(ctx context.Context, waits []DelayedWait) error {
	if len(waits) == 0 {
		return nil
	}
	return s.UpdateDelayedWaits(ctx, func(doc *DelayedWaitDoc) (bool, error) {
		changed := false
		for _, w := range waits {
			exists := false
			for _, existing := range doc.Waits {
				if existing.ID == w.ID {
					exists = true
					break
				}
			}
			if !exists {
				doc.Waits = append(doc.Waits, w)
				changed = true
			}
		}
		return changed, nil
	})
}

// cancelUnclaimedScheduledDispatches removes only freshly inserted, unclaimed pending dispatches when saving
// assistant.tasks fails before the runDue admission commits.
func (s *Component) cancelUnclaimedScheduledDispatches(ctx context.Context, waits []DelayedWait) error {
	if len(waits) == 0 {
		return nil
	}
	ids := make(map[string]bool, len(waits))
	for _, w := range waits {
		ids[w.ID] = true
	}
	return s.UpdateDelayedWaits(ctx, func(doc *DelayedWaitDoc) (bool, error) {
		kept := doc.Waits[:0]
		changed := false
		for _, w := range doc.Waits {
			if w.Kind == DelayedScheduledDispatch && ids[w.ID] && w.Claim == "" && !w.Unknown {
				changed = true
				continue
			}
			kept = append(kept, w)
		}
		if !changed {
			return false, nil
		}
		doc.Waits = kept
		return true, nil
	})
}

// markScheduledDispatchUnknown fences an old worker before recovery records and reports an uncertain dispatch.
func (s *Component) markScheduledDispatchUnknown(ctx context.Context, id, token string) (found bool, err error) {
	err = s.UpdateDelayedWaits(ctx, func(doc *DelayedWaitDoc) (bool, error) {
		found = false
		for i := range doc.Waits {
			w := &doc.Waits[i]
			if w.Kind == DelayedScheduledDispatch && w.ID == id && w.Claim == token && (w.Dispatch == nil || w.Dispatch.RunID == "") {
				found = true
				if !w.Unknown {
					w.Unknown = true
					return true, nil
				}
				return false, nil
			}
		}
		return false, nil
	})
	return found, err
}

func (s *Component) finishUnknownScheduledDispatch(ctx context.Context, id, token string) error {
	return s.UpdateDelayedWaits(ctx, func(doc *DelayedWaitDoc) (bool, error) {
		for i, w := range doc.Waits {
			if w.Kind == DelayedScheduledDispatch && w.ID == id && w.Claim == token && w.Unknown {
				doc.Waits = append(doc.Waits[:i], doc.Waits[i+1:]...)
				return true, nil
			}
		}
		return false, nil
	})
}

// MarkScheduledRetryDispatching persists the retry occurrence before runTask can send it. If the process stops after
// recordRun but before the watching transition, recovery can find this exact retry in assistant.runs without resending.
func (s *Component) MarkScheduledRetryDispatching(ctx context.Context, id, token string, d *ScheduledRunDispatch) (marked bool, err error) {
	err = s.UpdateDelayedWaits(ctx, func(doc *DelayedWaitDoc) (bool, error) {
		marked = false
		for i := range doc.Waits {
			w := &doc.Waits[i]
			if w.ID == id && w.Claim == token && !w.Unknown && w.scheduledRetry() != nil &&
				(w.Dispatch == nil || w.Dispatch.RunID == "") {
				w.Dispatch = d
				marked = true
				return true, nil
			}
		}
		return false, nil
	})
	return marked, err
}

// markScheduledDispatchWatching records the delivered run identity on a claimed dispatch or retry wait so a restart
// rebuilds its watcher instead of treating the claim as delivery_unknown or sending again.
func (s *Component) markScheduledDispatchWatching(ctx context.Context, id, token string, run ScheduleRun, machineName, promptRunID string, quietOK bool, stateRunKey string, stateRevision uint64, baseline scheduledrun.Baseline) error {
	return s.UpdateDelayedWaits(ctx, func(doc *DelayedWaitDoc) (bool, error) {
		for i := range doc.Waits {
			w := &doc.Waits[i]
			if w.ID == id && w.Claim == token && !w.Unknown && w.Dispatch != nil && (w.Kind == DelayedScheduledDispatch || w.scheduledRetry() != nil) {
				w.Dispatch.SetWatching(run, machineName, promptRunID, quietOK, stateRunKey, stateRevision)
				w.Dispatch.BaselineTurnErrorHash = baseline.PreviousTurnErrorHash()
				return true, nil
			}
		}
		return false, nil
	})
}

// upgradeClaimedScheduledDispatchToWatching transitions a claimed dispatch whose run was already recorded as active
// before a crash into watching state so recovery rebuilds its watcher.
func (s *Component) upgradeClaimedScheduledDispatchToWatching(ctx context.Context, id, token string, run ScheduleRun, machineName string) (updated DelayedWait, ok bool, err error) {
	err = s.UpdateDelayedWaits(ctx, func(doc *DelayedWaitDoc) (bool, error) {
		updated, ok = DelayedWait{}, false
		for i := range doc.Waits {
			w := &doc.Waits[i]
			if w.ID == id && w.Claim == token && !w.Unknown && w.Dispatch != nil && (w.Kind == DelayedScheduledDispatch || w.scheduledRetry() != nil) {
				w.Dispatch.SetWatching(run, machineName, w.Dispatch.PromptRunID, w.Dispatch.QuietOK, w.Dispatch.StateRunKey, w.Dispatch.StateRevision)
				updated, ok = *w, true
				return true, nil
			}
		}
		return false, nil
	})
	return updated, ok, err
}

func (s *Component) completeScheduledDispatchWatch(ctx context.Context, id, token, runID string) error {
	return s.UpdateDelayedWaits(ctx, func(doc *DelayedWaitDoc) (bool, error) {
		for i, w := range doc.Waits {
			if w.ID != id || w.Unknown || w.Kind != DelayedScheduledDispatch && w.scheduledRetry() == nil {
				continue
			}
			matched := (w.Dispatch != nil && runID != "" && w.Dispatch.RunID == runID) || (token != "" && w.Claim == token)
			if matched {
				doc.Waits = append(doc.Waits[:i], doc.Waits[i+1:]...)
				return true, nil
			}
		}
		return false, nil
	})
}

func (s *Component) requeueClaimedReceiptRechecks(ctx context.Context) error {
	return s.UpdateDelayedWaits(ctx, func(doc *DelayedWaitDoc) (bool, error) {
		changed := false
		for i := range doc.Waits {
			if (doc.Waits[i].Kind == DelayedReceiptRecheck || doc.Waits[i].Kind == DelayedFanoutWake) && doc.Waits[i].Claim != "" {
				doc.Waits[i].Claim = ""
				changed = true
			}
		}
		return changed, nil
	})
}

// PersistFanoutWake keeps one unclaimed deferred wake per (sender, target), scheduling a new one at the back of
// sender's wake queue so broadcasts stay spread out over time (#14352).
func (s *Component) PersistFanoutWake(ctx context.Context, sender, target, machine string, now time.Time) (selected DelayedWait, err error) {
	return s.PersistDeferredWake(ctx, sender, target, machine, time.Time{}, now)
}

// PersistDeferredWake is the unified durable wake binding for conversation_send: notBefore zero is the fanout-cap
// queue slot (scheduled through NextFanoutSlot at the back of the sender's window); a non-zero notBefore is a
// caller wake_by deadline scheduled exactly then. One unclaimed wait per (sender, target) is kept: a new earlier
// deadline shortens the existing wait (and clears NotBefore when a cap slot wins), marking the returned wait
// Replace so the caller re-arms its local timer. A later deadline never extends an earlier binding.
func (s *Component) PersistDeferredWake(ctx context.Context, sender, target, machine string, notBefore, now time.Time) (selected DelayedWait, err error) {
	now = now.UTC()
	deadline := notBefore.UTC()
	err = s.UpdateDelayedWaits(ctx, func(doc *DelayedWaitDoc) (bool, error) {
		selected = DelayedWait{}
		var existing *DelayedWait
		for i := range doc.Waits {
			w := &doc.Waits[i]
			if w.Kind == DelayedFanoutWake && w.Claim == "" && !w.Unknown &&
				w.Fanout != nil && w.Fanout.Sender == sender && w.Fanout.Target == target {
				existing = w
				break
			}
		}
		if existing != nil {
			changed := false
			switch {
			case deadline.IsZero():
				// Cap slot: shorten the binding to the back-of-queue slot when earlier (also converts a deadline binding).
				slot := s.host.NextFanoutSlot(s.host.FanoutSenderWindow(sender, now), doc.Waits, sender, existing.ID, existing.At, now).UTC()
				if existing.At.After(slot) {
					existing.At, existing.Fanout.NotBefore, existing.Replace = slot, time.Time{}, true
					changed = true
				}
			case existing.At.After(deadline):
				// A new earlier caller deadline shortens the shared binding and re-arms its timer.
				existing.At, existing.Fanout.NotBefore, existing.Replace = deadline, deadline, true
				changed = true
			}
			selected = *existing
			return changed, nil // no shortening: read-only reuse, do not bump the document revision
		}
		at := deadline
		fanout := &fanoutWake{Sender: sender, Target: target, MachineID: machine, NotBefore: deadline}
		if deadline.IsZero() {
			at = s.host.NextFanoutSlot(s.host.FanoutSenderWindow(sender, now), doc.Waits, sender, "", time.Time{}, now).UTC()
			fanout.NotBefore = time.Time{}
		}
		selected = DelayedWait{
			ID:     "fanout_" + randomHex(12),
			Kind:   DelayedFanoutWake,
			At:     at,
			Fanout: fanout,
		}
		doc.Waits = append(doc.Waits, selected)
		return true, nil
	})
	return selected, err
}

// PersistFanoutWakeExisting persists a fallback deferred wake whose initial save failed transiently, deduplicating
// against any unclaimed wait already persisted for the same (sender, target).
func (s *Component) PersistFanoutWakeExisting(ctx context.Context, w DelayedWait) (selected DelayedWait, err error) {
	if w.Fanout == nil {
		return w, nil
	}
	err = s.UpdateDelayedWaits(ctx, func(doc *DelayedWaitDoc) (bool, error) {
		selected = DelayedWait{}
		for _, existing := range doc.Waits {
			if existing.ID == w.ID || (existing.Kind == DelayedFanoutWake && existing.Claim == "" && !existing.Unknown &&
				existing.Fanout != nil && existing.Fanout.Sender == w.Fanout.Sender && existing.Fanout.Target == w.Fanout.Target) {
				selected = existing
				return false, nil
			}
		}
		doc.Waits = append(doc.Waits, w)
		selected = w
		return true, nil
	})
	return selected, err
}

// ReleaseFanoutWakeWait returns a claimed deferred wake to pending at minAt or the next back-of-queue slot for sender.
func (s *Component) ReleaseFanoutWakeWait(ctx context.Context, w DelayedWait, token string, minAt time.Time, useQueue bool) (nextAt time.Time, released bool, err error) {
	err = s.UpdateDelayedWaits(ctx, func(doc *DelayedWaitDoc) (bool, error) {
		nextAt, released = time.Time{}, false
		for i := range doc.Waits {
			cur := &doc.Waits[i]
			if cur.ID == w.ID && cur.Claim == token && !cur.Unknown {
				targetAt := minAt.UTC()
				if useQueue && cur.Fanout != nil {
					now := time.Now().UTC()
					slot := s.host.NextFanoutSlot(s.host.FanoutSenderWindow(cur.Fanout.Sender, now), doc.Waits, cur.Fanout.Sender, cur.ID, cur.At, now)
					if slot.After(targetAt) {
						targetAt = slot
					}
				}
				// A caller deadline binding is never re-armed before its NotBefore, even when a retry hint is earlier.
				if cur.Fanout != nil && cur.Fanout.NotBefore.After(targetAt) {
					targetAt = cur.Fanout.NotBefore
				}
				// Re-arming past the old deadline (e.g. promoting the earliest message and re-arming at a later
				// remaining WakeAt) must advance NotBefore too; otherwise NextSlot would treat the stale near
				// NotBefore as a due cap queue entry and push unrelated burst slots hours later.
				if cur.Fanout != nil && !cur.Fanout.NotBefore.IsZero() && targetAt.After(cur.Fanout.NotBefore) {
					cur.Fanout.NotBefore = targetAt
				}
				cur.Claim, cur.At = "", targetAt
				nextAt, released = targetAt, true
				return true, nil
			}
		}
		return false, nil
	})
	return nextAt, released, err
}

// CancelFanoutWakeWait removes unclaimed deferred wakes for (sender, target) once stillNeeded reports that no unread
// DeferredWake message from sender remains for target. Evaluated under delayedMu so a concurrent new send is never lost.
func (s *Component) CancelFanoutWakeWait(ctx context.Context, sender, target string, stillNeeded func() bool) (removed []string, err error) {
	err = s.UpdateDelayedWaits(ctx, func(doc *DelayedWaitDoc) (bool, error) {
		removed = nil
		if stillNeeded != nil && stillNeeded() {
			return false, nil
		}
		kept := doc.Waits[:0]
		for _, w := range doc.Waits {
			if w.Kind == DelayedFanoutWake && w.Claim == "" && !w.Unknown &&
				w.Fanout != nil && w.Fanout.Sender == sender && w.Fanout.Target == target {
				removed = append(removed, w.ID)
				continue
			}
			kept = append(kept, w)
		}
		if len(removed) == 0 {
			return false, nil
		}
		doc.Waits = kept
		return true, nil
	})
	return removed, err
}

// ReleaseReceiptRecheck retains uncertainty, but drops the old look when its handler already scheduled a successor.
func (s *Component) ReleaseReceiptRecheck(ctx context.Context, w DelayedWait, token string, nextAt time.Time) (bool, error) {
	released := false
	err := s.UpdateDelayedWaits(ctx, func(doc *DelayedWaitDoc) (bool, error) {
		released = false
		index := -1
		for i, other := range doc.Waits {
			if other.ID != w.ID && other.Kind == DelayedReceiptRecheck && sameReceiptAgent(other, w) {
				return false, nil
			}
			if other.ID == w.ID && other.Claim == token && !other.Unknown {
				index = i
			}
		}
		if index < 0 {
			return false, nil
		}
		doc.Waits[index].Claim = ""
		doc.Waits[index].At = nextAt
		if doc.Waits[index].Receipt != nil {
			doc.Waits[index].Receipt.RetryCount++
		}
		released = true
		return true, nil
	})
	return released, err
}

func (c *Component) waitForRetry(ctx context.Context, taskID string, wait DelayedWait, persisted bool, early <-chan struct{}) bool {
	err := c.sched.waitRetry(ctx, taskID, time.Until(wait.At), early)
	if errors.Is(err, errOccurrenceCancelled) && persisted {
		token := randomHex(16)
		_, claimed, claimErr := c.claimScheduledWait(ctx, wait.ID, token, wait.At)
		if claimErr == nil && claimed {
			claimErr = c.CompleteDelayedWait(ctx, wait.ID, token)
		}
		if claimErr != nil {
			c.logf("cancel scheduled wait %s: %v", wait.ID, claimErr)
		}
	}
	return err == nil
}

func (c *Component) currentWriter() bool {
	c.sched.Mu.Lock()
	defer c.sched.Mu.Unlock()
	epoch := writerEpoch(c.store())
	if !c.sched.Loaded && c.sched.writerEpoch == 0 {
		c.sched.writerEpoch = epoch
	}
	return c.sched.writerEpoch == epoch
}

func (c *Component) claimScheduledWait(ctx context.Context, id, token string, now time.Time) (DelayedWait, bool, error) {
	if !c.currentWriter() {
		return DelayedWait{}, false, db.ErrWriterLeaseLost
	}
	return c.ClaimDelayedWait(ctx, id, token, now)
}

func (c *Component) retainBlockedWait(ctx context.Context, wait DelayedWait, cause error) bool {
	if cause == nil || errors.Is(cause, errOccurrenceCancelled) {
		return false
	}
	if errors.Is(cause, errDispatchSuperseded) || errors.Is(cause, db.ErrWriterLeaseLost) {
		return true
	}
	if wait.Claim != "" {
		if errors.Is(cause, context.Canceled) {
			if _, err := c.releaseDelayedWait(context.Background(), wait.ID, wait.Claim, wait.At); err != nil {
				c.logf("retain stopped scheduled wait %s: %v", wait.ID, err)
			}
		} else {
			c.rearmScheduledWait(ctx, wait, true, cause)
		}
	}
	return true
}

func (c *Component) rearmScheduledWait(ctx context.Context, wait DelayedWait, persisted bool, cause error) {
	if ctx.Err() != nil || c.host.IsStopping() || errors.Is(cause, db.ErrWriterLeaseLost) {
		return
	}
	c.logf("scheduled wait %s: %v", wait.ID, cause)
	next := c.delayedWaitRetryAt()
	if persisted || c.store() != nil {
		updated, err := wait.backoff(ctx, c, next, persisted)
		if err != nil {
			time.AfterFunc(c.RecoveryDelay(), func() { c.rearmScheduledWait(ctx, wait, persisted, err) })
			return
		}
		if !updated {
			return
		}
		persisted = true
	}
	wait.Claim, wait.At = "", next
	if wait.Kind == DelayedScheduledDispatch {
		go c.runScheduledDispatch(ctx, wait, true)
	} else {
		go c.RunScheduledLimitRetry(ctx, wait, persisted)
	}
}

// RestoreDelayedWaits re-arms exact deadlines. Receipt claims are replayable through the durable turn ledger;
// scheduled claims are not, so their recovery reports an unknown outcome instead of sending again.
func (s *Component) RestoreDelayedWaits(ctx context.Context) bool {
	s.delayedRecoveryMu.Lock()
	defer s.delayedRecoveryMu.Unlock()
	if !s.host.StoreInstalled() {
		s.delayedRestoredDone.Store(true)
		return true
	}
	if s.store() == nil || !s.currentWriter() {
		return false
	}
	if !s.delayedReceiptsRecovered {
		if err := s.requeueClaimedReceiptRechecks(ctx); err != nil {
			s.logf("restore receipt rechecks: %v", err)
			return false
		}
		s.delayedReceiptsRecovered = true
	}
	doc, err := s.ReadDelayedWaits(ctx)
	if err != nil {
		s.logf("restore delayed waits: %v", err)
		return false
	}
	if s.delayedRestored == nil {
		s.delayedRestored = map[string]bool{}
	}
	restored := true
	for _, w := range doc.Waits {
		w := w
		if s.delayedRestored[w.ID] {
			continue
		}
		switch w.Kind {
		case DelayedScheduledRetry, DelayedOneOffRetry:
			if w.scheduledRetry() == nil {
				continue
			}
			if w.Dispatch != nil && w.Dispatch.RunID != "" {
				if !s.recoverScheduledDispatchWatch(ctx, w) {
					restored = false
					continue
				}
				s.delayedRestored[w.ID] = true
				continue
			}
			if w.Claim != "" {
				if !s.recoverClaimedScheduledRetry(ctx, w) {
					restored = false
					continue
				}
				s.delayedRestored[w.ID] = true
				continue
			}
			s.delayedRestored[w.ID] = true
			go s.RunScheduledLimitRetry(ctx, w, true)
		case DelayedScheduledDispatch:
			if w.Dispatch == nil {
				continue
			}
			if w.Dispatch.RunID != "" {
				if !s.recoverScheduledDispatchWatch(ctx, w) {
					restored = false
					continue
				}
				s.delayedRestored[w.ID] = true
				continue
			}
			if w.Claim != "" {
				if !s.recoverClaimedScheduledDispatch(ctx, w) {
					restored = false
					continue
				}
				s.delayedRestored[w.ID] = true
				continue
			}
			if !s.restoreUnclaimedScheduledDispatch(ctx, w) {
				restored = false
				continue
			}
			s.delayedRestored[w.ID] = true
		case DelayedReceiptRecheck:
			if w.Receipt != nil && w.Claim == "" {
				s.delayedRestored[w.ID] = true
				s.host.ArmReceiptRecheck(w, true)
			}
		case DelayedFanoutWake:
			if w.Fanout != nil && w.Claim == "" {
				s.host.EnsureFanoutLoaded(ctx)
				s.delayedRestored[w.ID] = true
				s.host.ArmFanoutWake(w, true)
			}
		}
	}
	if restored {
		s.delayedRestored = nil
		s.delayedRestoredDone.Store(true)
	}
	return restored
}

// DelayedWaitsRecoveryLoop does not strand every persisted wait when the database is briefly unavailable at startup.
func (s *Component) DelayedWaitsRecoveryLoop(ctx context.Context) {
	for {
		if s.RestoreDelayedWaits(ctx) {
			select {
			case s.sched.wakeup() <- struct{}{}:
			default:
			}
			return
		}
		timer := time.NewTimer(DelayedWaitRecoveryDelay)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-timer.C:
		}
	}
}

func DelayedWaitRetryAt() time.Time { return time.Now().Add(5 * time.Second) }

// delayedWaitRetryAt is DelayedWaitRetryAt, or RetryWait from now when a test set the schedule's own.
func (c *Component) delayedWaitRetryAt() time.Time {
	if d := c.sched.RetryWait; d > 0 {
		return time.Now().Add(d)
	}
	return DelayedWaitRetryAt()
}

// RecoveryDelay is DelayedWaitRecoveryDelay, or RecoveryWait when a test set the schedule's own.
func (c *Component) RecoveryDelay() time.Duration {
	if d := c.sched.RecoveryWait; d > 0 {
		return d
	}
	return DelayedWaitRecoveryDelay
}
