package convworkapply

import (
	"time"

	"github.com/nwverse/persona/server/internal/assistant/convwork"
	"github.com/nwverse/persona/server/internal/assistant/convwork/convworkadapt"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

// recentWindow is how long a finished todo, workflow or subagent stays in done_recent.
const recentWindow = 24 * time.Hour

// TodoYield is one todo fact: id, origin, completion/start evidence, phase and wait, cancellation and supervision.
type TodoYield func(id, origin string, doneAt *time.Time, startError string, waitState *assistantwire.TaskWaitState,
	doneBy string, cancelledAt *time.Time, phase assistantwire.TaskPhase, supervision string)

// TodoSource calls yield once for each todo while the caller holds its lock.
type TodoSource func(TodoYield)

// todoFact is the part of a manager todo the summary reads.
type todoFact struct {
	doneAt      *time.Time
	startError  string
	waitState   *assistantwire.TaskWaitState
	doneBy      string
	cancelledAt *time.Time
	phase       assistantwire.TaskPhase
	supervision string
}

// Decorate fills the rows at the manager's current time.
func Decorate(sessions []proto.Session, todos TodoSource, dedup map[string]proto.SessionChildren) {
	DecorateAt(sessions, time.Now(), todos, dedup)
}

// DecorateAt is Decorate with an explicit clock for tests and deterministic callers. dedup holds child counts that
// are already represented by an origin todo for the same parent, so a dispatched agent is not counted twice.
func DecorateAt(sessions []proto.Session, now time.Time, todos TodoSource, dedup map[string]proto.SessionChildren) {
	byOrigin := originTotals(now, todos)
	for i := range sessions {
		s := &sessions[i]
		totals := byOrigin[s.SessionID]
		for _, agent := range s.Subagents {
			if b, ok := subagentBucket(agent, now); ok {
				totals = totals.Add(b)
			}
		}
		for _, flow := range s.Workflows {
			if b, ok := workflowBucket(flow, now); ok {
				totals = totals.Add(b)
			}
		}
		for task := range s.BlockingBackground() {
			if b, ok := backgroundBucket(task, s); ok {
				totals = totals.Add(b)
			}
		}
		var children proto.SessionChildren
		if s.Hierarchy != nil && s.Hierarchy.Children != nil {
			children = *s.Hierarchy.Children
		}
		children.Working = max(0, children.Working-dedup[s.SessionID].Working)
		children.NeedsYou = max(0, children.NeedsYou-dedup[s.SessionID].NeedsYou)
		totals = addChildren(totals, children)
		wire := &convworkadapt.Work{}
		totals.Accept(wire)
		counts := wire.Counts()
		if s.Work == nil && counts.Running == 0 && counts.NeedsYou == 0 && counts.Failed == 0 && counts.DoneRecent == 0 {
			continue
		}
		next := proto.WorkState{}
		if s.Work != nil {
			next = *s.Work
		}
		next.Running, next.NeedsYou, next.Failed, next.DoneRecent = counts.Running, counts.NeedsYou, counts.Failed, counts.DoneRecent
		s.Work = &next
	}
}

// TodoWork summarizes each origin conversation's todos for snapshot change detection. Origins with no counted units
// are omitted; the caller compares maps to decide which conversation hosts to refresh.
func TodoWork(now time.Time, todos TodoSource) map[string]proto.WorkState {
	out := map[string]proto.WorkState{}
	for origin, totals := range originTotals(now, todos) {
		wire := &convworkadapt.Work{}
		totals.Accept(wire)
		out[origin] = wire.Counts()
	}
	return out
}

// Aggregate while visiting the source once. Only totals escape the callback,
// so no per-task snapshot or reference to the manager's mutable state is needed.
func originTotals(now time.Time, todos TodoSource) map[string]convwork.Totals {
	if todos == nil {
		return nil
	}
	byOrigin := map[string]convwork.Totals{}
	todos(func(_ string, origin string, doneAt *time.Time, startError string, waitState *assistantwire.TaskWaitState,
		doneBy string, cancelledAt *time.Time, phase assistantwire.TaskPhase, supervision string) {
		if origin == "" {
			return
		}
		t := todoFact{doneAt: doneAt, startError: startError, waitState: waitState, doneBy: doneBy, cancelledAt: cancelledAt, phase: phase, supervision: supervision}
		if b, ok := todoBucket(t, now); ok {
			byOrigin[origin] = byOrigin[origin].Add(b)
		}
	})
	return byOrigin
}

// noBucket reports a unit the summary leaves out.
func noBucket() (convwork.Bucket, bool) {
	var b convwork.Bucket
	return b, false
}

// todoBucket classifies one todo, or returns false for work that contributes no count (cancelled, parked externally
// or older than the recent window).
func todoBucket(t todoFact, now time.Time) (convwork.Bucket, bool) {
	if t.cancelledAt != nil || t.doneBy == "cancelled" || t.supervision == "cancelled" {
		return noBucket()
	}
	if t.doneAt != nil {
		if !recent(*t.doneAt, now) {
			return noBucket()
		}
		if t.startError != "" {
			return convwork.BucketFailed(), true
		}
		return convwork.BucketDoneRecent(), true
	}
	if t.startError != "" {
		return convwork.BucketFailed(), true
	}
	switch t.supervision {
	case "needs_user", "user_check":
		return convwork.BucketNeedsYou(), true
	case "parked":
		return noBucket()
	}
	// A retained wait state still describes the task only while its phase is waiting.
	if t.phase == assistantwire.TaskPhaseWaiting && t.waitState != nil {
		if t.waitState.WaitingOn == assistantwire.WaitUser {
			return convwork.BucketNeedsYou(), true
		}
		return noBucket() // external, dependency or date wait
	}
	return convwork.BucketRunning(), true
}

// subagentBucket counts a running agent or one that finished inside the recent window. The node already drops stale
// and long-finished agents from the list.
func subagentBucket(a proto.Subagent, now time.Time) (convwork.Bucket, bool) {
	if a.Running {
		return convwork.BucketRunning(), true
	}
	at := a.UpdatedAt
	if at.IsZero() {
		at = a.StartedAt
	}
	if !recent(at, now) {
		return noBucket()
	}
	return convwork.BucketDoneRecent(), true
}

// workflowBucket counts a running workflow and a failed or completed run inside the recent window.
func workflowBucket(w proto.Workflow, now time.Time) (convwork.Bucket, bool) {
	if w.Running || w.Status == proto.WorkflowRunning {
		return convwork.BucketRunning(), true
	}
	at := w.EndedAt
	if at.IsZero() {
		at = w.UpdatedAt
	}
	if at.IsZero() {
		at = w.StartedAt
	}
	if !recent(at, now) {
		return noBucket()
	}
	switch w.Status {
	case proto.WorkflowFailed, proto.WorkflowKilled:
		return convwork.BucketFailed(), true
	case proto.WorkflowCompleted:
		return convwork.BucketDoneRecent(), true
	default:
		return noBucket()
	}
}

// backgroundBucket covers live fallback agent/workflow entries and background shells/monitors. A typed list suppresses
// only a fallback for a currently running unit; finished history must not hide a newly started live task.
func backgroundBucket(t proto.BackgroundTask, s *proto.Session) (convwork.Bucket, bool) {
	switch t.Kind {
	case proto.BackgroundTaskKindAgent:
		if runningSubagent(s.Subagents) {
			return noBucket()
		}
	case proto.BackgroundTaskKindWorkflow:
		if runningWorkflow(s.Workflows) {
			return noBucket()
		}
	}
	return convwork.BucketRunning(), true
}

func runningSubagent(agents []proto.Subagent) bool {
	for _, a := range agents {
		if a.Running {
			return true
		}
	}
	return false
}

func runningWorkflow(flows []proto.Workflow) bool {
	for _, w := range flows {
		if w.Running || w.Status == proto.WorkflowRunning {
			return true
		}
	}
	return false
}

// addChildren adds the manager's folded child rollup after todo-linked duplicates were removed.
func addChildren(totals convwork.Totals, c proto.SessionChildren) convwork.Totals {
	for range c.Working {
		totals = totals.Add(convwork.BucketRunning())
	}
	for range c.NeedsYou {
		totals = totals.Add(convwork.BucketNeedsYou())
	}
	return totals
}

// recent reports whether at is inside the trailing window. A zero timestamp is not evidence of recent completion; a
// timestamp slightly in the future (clock skew) is accepted until the window has passed.
func recent(at, now time.Time) bool {
	if at.IsZero() {
		return false
	}
	return now.Sub(at) <= recentWindow
}
