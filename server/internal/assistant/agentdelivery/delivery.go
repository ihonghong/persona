package agentdelivery

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

// Request adapts a recoverable delivery to the existing session.send_once
// transport. An empty id is an ordinary, non-idempotent manager message.
func Request(plainMethod, onceMethod, id, sessionID, text string) (string, map[string]any) {
	params := map[string]any{"session_id": sessionID, "text": text}
	if id == "" {
		return plainMethod, params
	}
	params["client_msg_id"] = id
	return onceMethod, params
}

// WakeID keeps every retry of one persisted wake on the same message. Attempt
// counts are incremented only in memory until acknowledgement, so managers
// restoring the same due row derive the same identity. PostgreSQL timestamps
// retain microseconds; truncation keeps that identity across the round trip.
func WakeID(e db.SessionWork, kind string) string {
	attempt := e.Wakes
	if kind != "woke" {
		attempt = e.Retries
	}
	turn := e.TurnAt.Truncate(time.Microsecond).UnixNano()
	if kind == "continued" {
		// Keep the transient retry identity readable by an earlier manager after a
		// rolling upgrade, including its already-persisted hub send receipts.
		return fmt.Sprintf("model-retry:%s:%d:%d", e.SessionID, turn, attempt)
	}
	identity := fmt.Sprintf("%s\x00%s\x00%s\x00%d\x00%d", e.MachineID, e.SessionID, kind, turn, attempt)
	sum := sha256.Sum256([]byte(identity))
	return fmt.Sprintf("work-wake:%s:%x", kind, sum[:12])
}

// DeliverWake sends e's due wake and settles its durable row. current reads the
// latest manager state for the pre-send check, update atomically reads and
// conditionally commits a retry or acknowledgement under the caller's lock or
// store compare-and-set, and send uses the hub's once-only guard. The due row
// is retained until send acknowledges it; a cancelled, deferred, missing,
// already-acknowledged, or newer turn is never overwritten by this attempt,
// including when its send fails while that change is in flight.
func DeliverWake(ctx context.Context, e db.SessionWork, kind string, now time.Time, rateLimited bool, launcher string,
	current func() (db.SessionWork, bool), update func(func(db.SessionWork, bool) (db.SessionWork, bool)), send func(context.Context, string) error) (int, bool, error) {
	latest, ok := current()
	if !sameActiveTurn(latest, ok, e.TurnAt) {
		return 0, false, nil
	}
	attempt := max(e.Retries, e.Wakes)
	if err := send(ctx, WakeID(e, kind)); err != nil {
		update(func(latest db.SessionWork, ok bool) (db.SessionWork, bool) {
			if !sameActiveTurn(latest, ok, e.TurnAt) {
				return db.SessionWork{}, false
			}
			next := e
			at := now.Add(2 * time.Minute).UTC()
			next.WakeAt, next.Work.WakeAt = &at, at
			if kind == "woke" {
				next.Wakes--
			} else {
				next.Retries--
			}
			return next, true
		})
		return attempt, false, err
	}
	update(func(latest db.SessionWork, ok bool) (db.SessionWork, bool) {
		if !sameActiveTurn(latest, ok, e.TurnAt) {
			return db.SessionWork{}, false
		}
		next := e
		if kind == "continued" && rateLimited {
			next.RateLimitRetries++
			next.RateLimitLauncher = launcher
		}
		next.WakeAt, next.Work.WakeAt = nil, time.Time{}
		if next.Work.On == proto.WaitTransient {
			next.Work.Attempts, next.Work.Max = 0, 0
		}
		return next, true
	})
	return attempt, true, nil
}

func sameActiveTurn(latest db.SessionWork, ok bool, turnAt time.Time) bool {
	return ok && latest.TurnAt.Equal(turnAt) && latest.WakeAt != nil && latest.Work.RetiredAt.IsZero() && !latest.Work.Deferred
}

// RetiredRetry retires a transient retry when a later stopped row no longer carries its model failure. The node has
// already required closing evidence before dropping an old error-only preview; an offline or running row is not recovery.
// With no newer words the work stays unsure rather than becoming an invented textual conclusion.
func RetiredRetry(c proto.Session, e db.SessionWork, failure string, rateLimited bool) (db.SessionWork, bool) {
	retry := e.Work.On == proto.WaitTransient || e.Work.On == proto.WaitUser && e.Retries > 0
	if !retry || c.Status != proto.StatusDone || !c.UpdatedAt.After(e.TurnAt) || failure != "" || rateLimited {
		return e, false
	}
	e.TurnAt = c.UpdatedAt
	e.Work = proto.WorkState{TurnAt: c.UpdatedAt, At: time.Now().UTC(), By: "rule"}
	e.WakeAt, e.InteractionID = nil, ""
	e.Retries, e.Wakes = 0, 0
	e.RateLimitRetries, e.RateLimitLauncher = 0, ""
	return e, true
}

// ClearWake resets pending wake scheduling and transient attempt counters on e.
func ClearWake(e *db.SessionWork) {
	e.WakeAt, e.Work.WakeAt = nil, time.Time{}
	if e.Work.On == proto.WaitTransient {
		e.Work.Attempts, e.Work.Max = 0, 0
	}
}

// WorkRetiredForTurn reports whether w retired the turn at turnAt.
func WorkRetiredForTurn(w proto.WorkState, turnAt time.Time) bool {
	return !w.RetiredAt.IsZero() && (w.RetiredTurnAt.IsZero() || turnAt.Before(w.RetiredTurnAt.Add(2*time.Second)))
}

// SameTurn reports whether session update time updatedAt is still on the turn that ended at turnAt
// (a stopped transcript does not change).
func SameTurn(updatedAt, turnAt time.Time) bool {
	d := updatedAt.Sub(turnAt)
	return d > -2*time.Second && d < 2*time.Second
}

// ResolveActiveWake applies fn to cur and rejects updates targeting a retired or deferred turn.
func ResolveActiveWake(cur db.SessionWork, has bool, apply func(db.SessionWork, bool) (db.SessionWork, bool)) (db.SessionWork, bool) {
	next, ok := apply(cur, has)
	if !ok || (has && (WorkRetiredForTurn(cur.Work, next.TurnAt) || (cur.Work.Deferred && cur.TurnAt.Equal(next.TurnAt)))) {
		return db.SessionWork{}, false
	}
	return next, true
}

// PersistWakeIfDue writes next through store's conditional PutSessionWorkIfWakeDue
// when supported, serializing with lock, retrying transient database errors under
// runCtx, logging write errors or non-applied CAS divergence, and falling back to
// fallback for minimal in-memory stores.
func PersistWakeIfDue(runCtx context.Context, st any, next db.SessionWork,
	lock func(context.Context) (func(), error), logf func(string, ...any), fallback func(db.SessionWork)) {
	cas, ok := st.(interface {
		PutSessionWorkIfWakeDue(context.Context, db.SessionWork) (bool, error)
	})
	if !ok {
		fallback(next)
		return
	}
	ctx, cancel := context.WithTimeout(runCtx, db.BackgroundWriteTimeout)
	defer cancel()
	if lock != nil {
		unlock, err := lock(ctx)
		if err != nil {
			if logf != nil {
				logf("work: save %s/%s: %v", next.MachineID, next.SessionID, err)
			}
			return
		}
		defer unlock()
	}
	var applied bool
	if err := db.RetryBackgroundWrite(ctx, func(attempt context.Context) error {
		var err error
		applied, err = cas.PutSessionWorkIfWakeDue(attempt, next)
		return err
	}); err != nil {
		if logf != nil {
			logf("work: save %s/%s: %v", next.MachineID, next.SessionID, err)
		}
		return
	}
	if !applied && logf != nil {
		logf("work: wake CAS %s/%s not applied (turn %s already settled or replaced in store)",
			next.MachineID, next.SessionID, next.TurnAt.UTC().Format(time.RFC3339Nano))
	}
}

// ReanswerKey identifies one changed answer independently of delivery language.
func ReanswerKey(id, canonicalText string) string {
	sum := sha256.Sum256([]byte(canonicalText))
	return id + "_" + hex.EncodeToString(sum[:6])
}

// ReanswerMessageID is the hub once-only identity of a changed answer.
func ReanswerMessageID(key string) string { return "reanswer:" + key }

// Reservations serializes identical reanswer delivery within one manager. The
// zero value is ready for use. A successful reservation remains marked; a real
// failure releases it, while process recovery relies on ReanswerMessageID.
type Reservations struct {
	mu   sync.Mutex
	keys map[string]struct{}
}

// Do reserves key before deliver. It reports whether this call attempted
// delivery; an identical overlapping or completed call is a no-op. Failure and
// panic release the reservation, so neither leaves a permanent stuck key.
func (r *Reservations) Do(key string, deliver func() error) (bool, error) {
	r.mu.Lock()
	if _, exists := r.keys[key]; exists {
		r.mu.Unlock()
		return false, nil
	}
	if r.keys == nil {
		r.keys = map[string]struct{}{}
	}
	r.keys[key] = struct{}{}
	r.mu.Unlock()
	completed := false
	defer func() {
		if !completed {
			r.mu.Lock()
			delete(r.keys, key)
			r.mu.Unlock()
		}
	}()
	if err := deliver(); err != nil {
		return true, err
	}
	completed = true
	return true, nil
}

// AnswerDelivered is what a hub is told of a recorded answer whose receipt says delivery (#25289), as
// assistantwire.TodoAnswerDelivery's Delivered and Handed, the way the answer to the write itself says it: "yes" once
// its Agent has it (sent); "none" and handed when no Agent could take it and the to-do's supervisor has it (none, a 200
// that says delivered "none"); "none" alone when the Agent's computer refused it before anything was typed (blocked,
// a refusal that says delivered "none"). False while it is still pending, or for a delivery it does not know.
func AnswerDelivered(delivery string) (delivered string, handed, ok bool) {
	switch delivery {
	case "sent":
		return "yes", false, true
	case "none":
		return "none", true, true
	case "blocked":
		return "none", false, true
	}
	return "", false, false
}
