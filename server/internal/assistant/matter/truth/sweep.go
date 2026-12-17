package truth

import (
	"context"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
)

type MatterWriter interface {
	ReconcileMatters(context.Context, []string, []string, bool, time.Time, bool) ([]db.MatterTransition, error)
}

// Sweep keeps positive facts even when another source is unavailable.
// The store joins jobs at write time and checks the full open tree.
type Sweep struct {
	waits      Projection
	now        time.Time
	scheduled  map[string]bool
	seen, live []string
}

func NewSweep(waits Projection, now time.Time) *Sweep {
	return &Sweep{waits: waits, now: now, scheduled: make(map[string]bool)}
}
func (s *Sweep) Follow(id string, at time.Time) {
	if id != "" && at.After(s.now) {
		s.scheduled[id] = true
	}
}
func (s *Sweep) Observe(id string, working bool, until time.Time, w *assistantwire.TaskWaitState) {
	if !s.waits.unreachable[id] {
		s.seen = append(s.seen, id)
	}
	bounded := w != nil && w.WaitingOn.Valid() && w.WaitingOn != assistantwire.WaitUser && w.Until.After(s.now) && w.Target.Ref != ""
	if working || until.After(s.now) || bounded || s.scheduled[id] || s.waits.ids[id] {
		s.live = append(s.live, id)
	}
}
func (s *Sweep) Apply(ctx context.Context, st MatterWriter, main string, emit func(id, kind, key, to string)) error {
	// An unreachable worker only makes its own tree inconclusive. Other
	// missing sources (including an unscoped node error) affect every tree.
	complete := s.waits.Complete() || s.waits.scanned && len(s.waits.unreachable) > 0 && len(s.waits.missing) == 1 && s.waits.missing[0] == "agents"
	changes, err := st.ReconcileMatters(ctx, s.seen, s.live, complete, s.now, main != "")
	if err != nil {
		return err
	}
	var escalation string
	for _, change := range changes {
		key := change.At.UTC().Format(time.RFC3339Nano)
		switch change.State {
		case "violation":
			emit(change.ID, Unattended, key, change.Supervisor)
		case "escalated":
			escalation = key
		}
	}
	if escalation != "" && main != "" {
		emit("", Escalated, escalation, main)
	}
	return nil
}

// ParkDueActive reports whether a parked task still has a pending or in-window parked_due wake.
// Parks that never emit parked_due (handoff parks, todo-wait parks, or exhausted resends) return
// false once past Until so unattended-matter sweeps report them as gaps.
func ParkDueActive(dueSignal bool, dueAt, until, deliveredAt time.Time, dueResends, maxResends int, resendAfter time.Duration, now time.Time) bool {
	if dueSignal {
		return true
	}
	if dueAt.IsZero() || !deliveredAt.IsZero() {
		return false
	}
	later := dueAt
	if until.After(later) {
		later = until
	}
	if dueResends >= maxResends && !now.Before(later.Add(resendAfter)) {
		return false
	}
	return now.Before(later.Add(resendAfter))
}
