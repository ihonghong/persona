package supervisequeue

import (
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

// DrainTurns separates acceptance of a queued input from the first list that
// shows its turn. Session updates and the turn-settled callback can both see
// the same idle row. The caller holds the relay lock throughout each operation.
type DrainTurns struct {
	bySession map[string]drainTurn
	settling  map[string]time.Time
}

type drainTurn struct {
	started, finished bool
	waitUntil         time.Time
}

// Settling records a real working-to-idle edge before either of its two
// callbacks runs. Plain idle snapshots used to drain a backlog have no edge.
func (d *DrainTurns) Settling(id string, now time.Time, limit time.Duration) {
	if d.settling == nil {
		d.settling = make(map[string]time.Time)
	}
	d.settling[id] = now.Add(limit)
}

// Begin tracks a send, including a fast turn that starts and ends during the RPC.
func (d *DrainTurns) Begin(id string) {
	if d.bySession == nil {
		d.bySession = make(map[string]drainTurn)
	}
	d.bySession[id] = drainTurn{}
}

// Observe sees even working updates coalesced before the next queue drain.
func (d *DrainTurns) Observe(list []proto.Session, now time.Time) {
	for id, until := range d.settling {
		if !now.Before(until) {
			delete(d.settling, id)
		}
	}
	if len(d.bySession) == 0 {
		return
	}
	for id, turn := range d.bySession {
		if !turn.waitUntil.IsZero() && !now.Before(turn.waitUntil) {
			delete(d.bySession, id)
		}
	}
	for i := range list {
		row := &list[i]
		id := row.SessionID
		turn, ok := d.bySession[id]
		if !ok {
			continue
		}
		if row.Status == proto.StatusWorking || row.Starting {
			if !turn.waitUntil.IsZero() {
				delete(d.bySession, id) // the ordinary busy gate takes over
				continue
			}
			turn.started, turn.finished = true, false
		} else if turn.started {
			turn.finished = true
		}
		d.bySession[id] = turn
	}
}

// End reports a completed fast turn. Once an input was accepted, bound the
// wait for its working edge so a dropped update cannot strand its successor.
func (d *DrainTurns) End(id string, waitForStart bool, now time.Time, limit time.Duration) bool {
	turn, tracked := d.bySession[id]
	if tracked && waitForStart && !turn.started && d.settling[id].After(now) {
		delete(d.settling, id)
		turn.waitUntil = now.Add(limit)
		d.bySession[id] = turn
	} else {
		delete(d.bySession, id)
	}
	return turn.finished
}

// Remaining returns the retry delay for an idle row that predates the new turn.
func (d *DrainTurns) Remaining(id string, now time.Time) time.Duration {
	return max(0, d.bySession[id].waitUntil.Sub(now))
}
