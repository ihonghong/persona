// Package taskapp: side-conversation gone confirmation and false-handover restore (#33509).
//
// A single stale or incomplete session inventory must never prove a live side conversation
// gone. A soft missing-list verdict needs independent samples across supervision passes: each
// pass contributes one fresh, runtime-complete list that omits the id plus the node's
// authoritative sessions.exists probe (which answers only from an inventory younger than its
// freshness bound; a stale or failed probe is unknown and fails closed), and the streak must
// reach AbsenceConfirmTicks consecutive confirming passes. Two back-to-back reads inside one
// pass are not independent for a local fleet, whose sessions.list serves the decorated cached
// inventory, so the streak lives across watches instead. A scan-gap/degraded row whose
// Assistant identity is unconfirmed is unknown, never gone. The restore decision for a false
// handover is pure here; the root package owns the guarded ledger move.
package taskapp

import (
	"sync"

	"github.com/nwverse/persona/server/internal/proto"
)

// UnconfirmedSideRow reports whether a listed row for a supervised side id must not be trusted
// as proof it stopped being an assistant conversation. A Codex home scan-gap row is rebuilt
// without Assistant and may keep a live pane id; the manager cannot recognise it by directory,
// so treating it as gone is the #33509 false handover. Explicit deletion stays authoritative.
func UnconfirmedSideRow(c proto.Session) bool {
	if c.IsDeleted() {
		return false
	}
	return !c.Assistant
}

// SideConversationListedStatus is ListedSideStatus with the #33509 scan-gap guard.
func SideConversationListedStatus(c proto.Session) string {
	if UnconfirmedSideRow(c) {
		return ""
	}
	return ListedSideStatus(c)
}

// SideRow returns the listed row for id, if present.
func SideRow(list []proto.Session, id string) (proto.Session, bool) {
	for _, c := range list {
		if c.SessionID == id {
			return c, true
		}
	}
	return proto.Session{}, false
}

// AbsenceConfirmTicks is how many consecutive independent supervision passes must confirm a
// soft absence before work moves. superviseTick is 30 s, so the samples span separate inventory
// refreshes rather than two reads of one cached list inside a single pass (#33509 ma-review).
const AbsenceConfirmTicks = 2

// AbsencePassConfirms reports whether one supervision pass's sample independently supports
// absence: the list is runtime-complete enough to prove absence, the id is not in it, and the
// authoritative sessions.exists probe confirmed missing. A stale/partial list, a failed/unknown
// probe, or a listed id fails closed.
func AbsencePassConfirms(ready, listed, probeMissing bool) bool {
	return ready && !listed && probeMissing
}

// AdvanceAbsenceStreak folds one pass's confirmation into the prior consecutive-pass count. A
// confirming pass grows the streak; any non-confirming pass resets it to zero, so one transient
// gap cannot accumulate across unrelated episodes. It returns the new count and whether the
// required consecutive total is reached.
func AdvanceAbsenceStreak(streak int, confirms bool) (int, bool) {
	if !confirms {
		return 0, false
	}
	streak++
	return streak, streak >= AbsenceConfirmTicks
}

// AbsenceStreaks is the per-side consecutive confirming-pass count. It is memory-only: a restart
// restarts the count, which only delays a soft handover by one watch and never moves work on an
// unconfirmed sample. Its own mutex keeps the watch and test callers safe; the root book embeds
// one value and never counts this state toward its line ratchet.
type AbsenceStreaks struct {
	mu     sync.Mutex
	counts map[string]int
}

// Advance records one pass's sample for id and reports whether the consecutive total is reached.
func (a *AbsenceStreaks) Advance(id string, confirms bool) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.counts == nil {
		a.counts = map[string]int{}
	}
	n, reached := AdvanceAbsenceStreak(a.counts[id], confirms)
	a.counts[id] = n
	return reached
}

// Reset clears id's streak when it is observed or a pass cannot judge its absence.
func (a *AbsenceStreaks) Reset(id string) {
	a.mu.Lock()
	delete(a.counts, id)
	a.mu.Unlock()
}

// Gate folds one read verdict into the streak and returns the status the watch may act on: a
// soft "gone"/missing verdict becomes "" until the consecutive total is reached; every other
// verdict clears the streak and passes through unchanged. Once the total is reached the streak
// clears too, so a later absence episode starts from zero and the map stays bounded.
func (a *AbsenceStreaks) Gate(id, status string, softMissing bool) string {
	if status == "gone" && softMissing {
		reached := a.Advance(id, true)
		if reached {
			a.Reset(id) // episode closed: a later gap starts from zero and the map stays bounded
			return status
		}
		return ""
	}
	a.Reset(id)
	return status
}

// AwayFromList reports whether an id present in a listed inventory is out of turn: it is an
// assistant row that is neither working nor starting. A scan-gap/degraded row is unknown, so it
// is never "away" and must not trigger the review-timeout handover (#33509).
func AwayFromList(list []proto.Session, id string) (found, away bool) {
	for _, c := range list {
		if c.SessionID != id {
			continue
		}
		if UnconfirmedSideRow(c) {
			return true, false
		}
		return true, !(c.Assistant && (c.Status == proto.StatusWorking || c.Starting))
	}
	return false, false
}

// Restore verdict codes for returning a falsely handed-over task to its original ordinary side.
// Untyped constants keep the application-layer domain ratchet unchanged.
const (
	// RestoreAllowed: main caller, open task, eligible live ordinary origin, still held by main.
	RestoreAllowed = iota
	RestoreNotMainCaller
	RestoreNoTarget
	RestoreClosed
	RestoreNotOrdinarySide
	RestoreReassigned
)

// PlanRestore decides whether one task may be returned to its original ordinary side after a
// false gone handover. ordinaryOrigin is the root's full eligibility result (role plus reporter,
// archive, inbox, aside, guest, policy and live-row checks). targetIsOrigin pins the return to
// the task's original conversation: a main caller may not use this path to move a task to an
// arbitrary non-direction side. The manager supplies established facts; the decision stays
// independent of the database and locks.
func PlanRestore(callerMain, hasTarget, open, ordinaryOrigin, stillMain, targetIsOrigin bool) int {
	switch {
	case !callerMain:
		return RestoreNotMainCaller
	case !hasTarget:
		return RestoreNoTarget
	case !open:
		return RestoreClosed
	case !ordinaryOrigin || !targetIsOrigin:
		return RestoreNotOrdinarySide
	case !stillMain:
		return RestoreReassigned
	default:
		return RestoreAllowed
	}
}
