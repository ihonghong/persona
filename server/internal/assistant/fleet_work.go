package assistant

import (
	"context"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/fleetstate"
	"github.com/nwverse/persona/server/internal/assistant/fleetview"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

// Where each agent stands in its work as the session lists show it (docs/assistant/agent-work.md "Model"): what the Agents
// business reported for its latest turn while it is still stopped on it, what it shows while it works or asks.

// decorateWork puts on sess (decorated but for its work) where it stands in its work, and the state that follows.
// asking is the machine's pending interactions by session (an agent's own before the manager's card); a done turn
// nobody has seen that ended after finishedSince is Just finished (#9751).
func (s *Service) decorateWork(mid string, sess *proto.Session, asking map[string]proto.Interaction, finishedSince time.Time) {
	r := &s.fleet.rep
	r.mu.RLock()
	on := r.workOn
	reported, ok := r.work[[2]string{mid, sess.SessionID}]
	r.mu.RUnlock()
	if !on && !(ok && transientReported(reported) && sess.Status != proto.StatusWorking && sameTurn(*sess, reported.TurnAt)) {
		return // the triage off: only mechanical retry states are reported
	}
	var e *proto.WorkState
	if ok {
		e = &reported
	}
	sess.Work = workOf(s.lang(context.Background()), *sess, e, asking)
	unread := sess.State == proto.StateUnread
	sess.State = workState(sess.State, sess.Work)
	if unread && justFinished(*sess, finishedSince) {
		sess.Work.JustFinished = true // workOf's copy: the report keeps none
	}
}

// justFinished: the triage found sess's turn done while nobody had seen it (workState took it out of Unread), and the
// turn ended after since. The apps list it as Just finished till the window passes (docs/protocol/agent-states.md
// "Just finished", #9751). One a /loop wakes again is Waiting instead.
func justFinished(sess proto.Session, since time.Time) bool {
	w := sess.Work
	return sess.State == proto.StateIdle && w != nil && w.Phase == proto.WorkDone && sess.Loop == nil && endedAt(sess).After(since)
}

// endedAt is when the turn sess's work is about ended: the triage's own record of it, else the session's update time
// (when the turn finished, agentState).
func endedAt(sess proto.Session) time.Time {
	if sess.Work != nil && !sess.Work.TurnAt.IsZero() {
		return sess.Work.TurnAt
	}
	return sess.UpdatedAt
}

// finishedDue is when the first of list's Just finished rows runs out of its window, zero when none is.
func finishedDue(list []proto.Session, window time.Duration) time.Time {
	var due time.Time
	for _, sess := range list {
		if sess.Work == nil || !sess.Work.JustFinished {
			continue
		}
		if at := endedAt(sess).Add(window); due.IsZero() || at.Before(due) {
			due = at
		}
	}
	return due
}

// noteFinishedDue keeps when machine's list, as decorated to be told, has its first Just finished row run out (zero:
// none has one).
func (s *Service) noteFinishedDue(machine string, due time.Time) {
	f := &s.fleet
	f.shownMu.Lock()
	defer f.shownMu.Unlock()
	if due.IsZero() {
		delete(f.finishedDue, machine)
		return
	}
	if f.finishedDue == nil {
		f.finishedDue = map[string]time.Time{}
	}
	f.finishedDue[machine] = due
}

// republishFinished tells the hub again each machine's list whose first Just finished row ran out of its window by
// now: nothing else tells a list again when only time passes, and the apps would keep listing the row as Just
// finished (#9751). The list told notes the machine's next one; a machine gone notes none.
func (s *Service) republishFinished(now time.Time) {
	f := &s.fleet
	f.shownMu.Lock()
	var due []string
	for m, at := range f.finishedDue {
		if !now.Before(at) {
			due = append(due, m)
			delete(f.finishedDue, m)
		}
	}
	f.shownMu.Unlock()
	for _, m := range due {
		s.publishSessions(m)
	}
}

// workOf is sess's work state for the lists: reported is what the Agents business reported for its latest turn (nil:
// nothing), asking the pending interactions of its machine, by session.
func workOf(l i18n.Lang, sess proto.Session, reported *proto.WorkState, asking map[string]proto.Interaction) *proto.WorkState {
	if sess.Assistant || sess.Status == proto.StatusOffline {
		return nil
	}
	if sess.Status == proto.StatusWorking {
		return &proto.WorkState{Phase: proto.WorkWorking}
	}
	ix, asks := asking[sess.SessionID]
	if asks && ix.ToolName != assistantwire.WorkCardTool { // the agent asks itself: that is what it waits for
		return &proto.WorkState{Phase: proto.WorkBlocked, On: proto.WaitUser, Line: fleetview.InteractionWorkLine(l, ix)}
	}
	if sess.Status == proto.StatusBlocked && !asks {
		return &proto.WorkState{Phase: proto.WorkBlocked, On: proto.WaitUser, Line: i18n.T(l, "hub-agents_link.screen")}
	}
	// Unreadable history retains identity, not evidence of a stopped turn.
	// Replaying cached work here would manufacture a task follow-up.
	if sess.Status == proto.StatusUnknown && sess.Capabilities != nil && !sess.Capabilities.Read {
		return nil
	}
	if reported == nil || !workShown(reported) || !sameTurn(sess, reported.TurnAt) {
		return nil
	}
	w := *reported
	if w.InteractionID != "" && (!asks || ix.ID != string(w.InteractionID)) {
		w.InteractionID = "" // answered, withdrawn, or not shown yet
	}
	// Normalize old records too: the guard on opening a card did not run for
	// read-only sessions, so their unsupported waits could reach storage.
	clearUnsupportedUserWait(&w, l)
	if !workShown(&w) {
		return nil
	}
	if !w.WakeAt.IsZero() && time.Since(w.WakeAt) > wakeGrace {
		w.WakeAt = time.Time{} // long overdue: nobody is waking it, it is no wait that ends by itself
	}
	if !w.ResetsAt.IsZero() && w.On == proto.WaitExternal && w.WakeAt.IsZero() && !sess.TurnErrorResumes && w.Wait == "" {
		// A usage-limit wait nothing ends (no continue set: auto_continue off, or dropped; a CLI that does not go on by
		// itself): it names what it waits for, so the lists keep it for the user, not as a wait that ends by itself.
		w.Wait = w.Line
	}
	if sess.Status == proto.StatusInterrupted && selfWakes(&w) {
		// Its process is gone (a node restart is behind it, node/interrupted.go): a wait only that process ends (its
		// background tasks, a /loop, its CLI going on after a limit) never ends, and the task would read "waiting"
		// forever instead of stopped (#5124).
		return nil
	}
	return &w
}

// selfWakes: w is a wait the agent ends by itself, with nothing the manager sends: managerWaits without a wake.
func selfWakes(w *proto.WorkState) bool {
	return managerWaits(w) && w.WakeAt.IsZero()
}

// transientReported is a pending continuation or a transient failure with a retry budget to report.
func transientReported(w proto.WorkState) bool {
	return w.Phase == proto.WorkBlocked && w.On == proto.WaitTransient && !w.Deferred && w.RetiredAt.IsZero() && (!w.WakeAt.IsZero() || w.Max > 0)
}

// wakeGrace is how late a reported wake may be and still count: the Agents business sends what is due within its
// tick, and tries again a minute later when the machine was away.
var wakeGrace = 5 * time.Minute

// decorateAwaits is the root reader adapter for the fleetstate projection of the
// same name (#5096); the ask-text memo stays root-owned.
func decorateAwaits(sess *proto.Session, asks askReader) {
	fleetstate.DecorateAwaits(sess, fleetstate.AskTextFunc(asks.of))
}
