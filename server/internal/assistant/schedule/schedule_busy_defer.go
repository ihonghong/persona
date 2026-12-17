package schedule

import (
	"cmp"
	"context"
	"errors"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/scheduledrun"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/textfmt"
)

// errScheduledBusyDeferred marks confirmed unsent work. The target was busy before the
// send or the node explicitly refused it. The caller owns the durable release and retry.
var errScheduledBusyDeferred = errors.New("scheduled dispatch busy deferred")

// skipOwnSessionBusy preserves the existing semantics for a recurring task whose own dedicated conversation
// (RunSessionID) is still on its previous round or waiting on the user: record one RunSkipped(ErrTaskBusy) so the
// task does not stack a second run in the same conversation, and tell the waiting owner once. A manual "Run now"
// is answered busy_wait in the app and does not push.
func (c *Component) skipOwnSessionBusy(ctx context.Context, t Task, run ScheduleRun, m assistantwire.Device, manual bool) (proto.Session, error) {
	c.host.Logf("task %s: its conversation %s is still on the last run; skipped", t.ID, textfmt.Short(t.RunSessionID))
	run.MachineID, run.SessionID = t.RunMachineID, t.RunSessionID
	runID, err := c.SkipRunID(run, ErrTaskBusy)
	if !manual {
		// Attach the notice to this RunSkipped occurrence itself: the log's session/time inference excludes skipped
		// runs and would otherwise bind the notice to the previous run.
		c.TellWaitingSkipRun(ctx, t, m, runID)
	}
	return proto.Session{}, err
}

// busyHoldPoll is how soon RunDue re-checks a source conversation held for an active turn when no idle edge wakes
// the loop earlier. The SessionsUpdated idle edge makes the wake immediate.
const busyHoldPoll = 10 * time.Second

// busyWake is a one-shot signal for one busy-deferred dispatch. After the target has been seen busy, its next
// not-working list can wake the retry early.
type busyWake struct {
	ch    chan struct{}
	once  sync.Once
	armed bool // guarded by c.busyMu
}

func newBusyWake(armed bool) *busyWake { return &busyWake{ch: make(chan struct{}), armed: armed} }

func (w *busyWake) signal() { w.once.Do(func() { close(w.ch) }) }

// sessionWorking reports whether a session row currently has a turn starting or running. StateWorking covers the
// manager-derived state (including background work); StatusWorking/Starting are the node's live signals.
func sessionWorking(s proto.Session) bool {
	return s.Status == proto.StatusWorking || s.State == proto.StateWorking || s.Starting
}

func (c *Component) busyRetryDelayFor(attempt int) time.Duration {
	if c.busyRetryDelay != nil {
		return c.busyRetryDelay(attempt)
	}
	return scheduledrun.BusyRetryDelay(attempt)
}

func (c *Component) busyBudgetFor(repeat string, everyMinutes int) time.Duration {
	if c.busyBudget != nil {
		return c.busyBudget(repeat, everyMinutes)
	}
	return scheduledrun.BusyWaitBudget(repeat, everyMinutes)
}

// SessionsUpdated observes session-list idle edges when a machine's list arrives. It wakes RunDue for source tasks
// held on a working conversation. It wakes a busy-deferred retry early once its target stops working, after a
// target-busy refusal or a working list has shown the target was busy. Other retries wait for the backoff timer.
func (c *Component) SessionsUpdated(machine string, list []proto.Session) {
	c.busyMu.Lock()
	if len(c.busyWaiters) == 0 && len(c.busyHeld) == 0 {
		c.busyMu.Unlock()
		return
	}
	var working map[string]bool
	for i := range list {
		s := &list[i]
		if sessionWorking(*s) && s.SessionID != "" {
			if working == nil {
				working = make(map[string]bool, len(list))
			}
			working[s.SessionID] = true
		}
	}
	woke := false
	for key, waiters := range c.busyWaiters {
		if key[0] != machine {
			continue
		}
		isWorking := working[key[1]]
		for w := range waiters {
			if isWorking {
				w.armed = true
			} else if w.armed {
				w.signal()
				woke = true
			}
		}
	}
	for key, held := range c.busyHeld {
		if key[0] != machine || working[key[1]] {
			continue
		}
		if len(held) > 0 {
			woke = true
		}
	}
	c.busyMu.Unlock()
	if woke {
		c.WakeSchedule()
	}
}

// runDueBusyHold keeps a due source-conversation task unconsumed while its target session is starting or running a
// turn. It returns true when RunDue must skip the task this turn: Enabled is not consumed, At is not advanced and no
// ScheduleRun or dispatch wait is written, so each task has at most one pending occurrence. One-off holds are bounded
// by BusyWaitBudget so a stuck conversation reaches the durable defer/terminal-alert path; recurring source tasks
// hold until idle and settle through the existing cadence / dailyCatchUp semantics.
func (c *Component) runDueBusyHold(ctx context.Context, t *Task, now time.Time, held map[string]time.Time) bool {
	if !t.ContinuesSource() || t.SessionID == "" {
		return false
	}
	sess, ok := c.host.Session(ctx, t.MachineID, t.SessionID)
	if !ok || !sessionWorking(sess) {
		c.clearBusyHold(t.ID)
		return false
	}
	key := [2]string{t.MachineID, t.SessionID}
	if t.Repeat == RepeatOnce {
		c.busyMu.Lock()
		since, known := c.busyHoldSince[t.ID]
		if !known {
			since = now
			if c.busyHoldSince == nil {
				c.busyHoldSince = map[string]time.Time{}
			}
			c.busyHoldSince[t.ID] = now
		}
		over := now.Sub(since) >= c.busyBudgetFor(t.Repeat, t.EveryMinutes)
		c.busyMu.Unlock()
		if over {
			c.clearBusyHold(t.ID)
			return false
		}
	}
	held[t.ID] = now.Add(busyHoldPoll)
	c.addBusyHold(key, t.ID)
	return true
}

func (c *Component) addBusyHold(key [2]string, taskID string) {
	c.busyMu.Lock()
	defer c.busyMu.Unlock()
	if c.busyHeld == nil {
		c.busyHeld = map[[2]string]map[string]struct{}{}
	}
	set := c.busyHeld[key]
	if set == nil {
		set = map[string]struct{}{}
		c.busyHeld[key] = set
	}
	set[taskID] = struct{}{}
}

// clearBusyHold forgets a task's RunDue hold start and its registration on every target key.
func (c *Component) clearBusyHold(taskID string) {
	c.busyMu.Lock()
	defer c.busyMu.Unlock()
	delete(c.busyHoldSince, taskID)
	for key, set := range c.busyHeld {
		delete(set, taskID)
		if len(set) == 0 {
			delete(c.busyHeld, key)
		}
	}
}

// pruneBusyHolds drops busy-hold registrations and start times for tasks that were not busy-held during RunDue.
func (c *Component) pruneBusyHolds(active map[string]struct{}) {
	c.busyMu.Lock()
	defer c.busyMu.Unlock()
	for id := range c.busyHoldSince {
		if _, ok := active[id]; !ok {
			delete(c.busyHoldSince, id)
		}
	}
	for key, set := range c.busyHeld {
		for id := range set {
			if _, ok := active[id]; !ok {
				delete(set, id)
			}
		}
		if len(set) == 0 {
			delete(c.busyHeld, key)
		}
	}
}

func (c *Component) registerBusyWaiter(key [2]string, armed bool) *busyWake {
	w := newBusyWake(armed)
	c.busyMu.Lock()
	defer c.busyMu.Unlock()
	if c.busyWaiters == nil {
		c.busyWaiters = map[[2]string]map[*busyWake]struct{}{}
	}
	set := c.busyWaiters[key]
	if set == nil {
		set = map[*busyWake]struct{}{}
		c.busyWaiters[key] = set
	}
	set[w] = struct{}{}
	return w
}

func (c *Component) unregisterBusyWaiter(key [2]string, w *busyWake) {
	c.busyMu.Lock()
	defer c.busyMu.Unlock()
	if set := c.busyWaiters[key]; set != nil {
		delete(set, w)
		if len(set) == 0 {
			delete(c.busyWaiters, key)
		}
	}
}

// markBusy records a busy target and its confirmed unsent occurrence.
func (tr *scheduledDispatchTracker) markBusy(err error, machine, session string) {
	tr.busyDeferred = true
	tr.busyErr = err
	tr.busyMachine = machine
	tr.busySession = session
}

// scheduledDispatchOnceID returns the stable node idempotency key for a scheduled send. A claimed dispatch carries
// the occurrence's persisted due/startedAt, which stays identical across busy backoff retries and manager restart
// recovery (the restored run's wall-clock `now` is not the occurrence identity). Direct RunTask calls without a
// tracker derive the key from the call's due/now.
func scheduledDispatchOnceID(dispatch *scheduledDispatchTracker, t Task, due, now time.Time) string {
	if dispatch != nil && dispatch.onceID != "" {
		return dispatch.onceID
	}
	return scheduledrun.DispatchOnceID(t.ID, due, now)
}

// deferBusyScheduledDispatch settles a claimed DelayedScheduledDispatch known to be unsent.
// Inside the budget it releases the CAS claim back to pending with the bounded backoff and
// the updated BusySince/BusyAttempts, then starts a retry that can wake early after the target goes idle. At budget
// exhaustion it records a terminal outcome (one-off RunFailed with DeliveryUnknown=false plus the failure alert;
// recurring RunSkipped(ErrTaskBusy) plus TellWaitingSkip) and removes the wait.
func (c *Component) deferBusyScheduledDispatch(ctx context.Context, cur Task, w DelayedWait, token string, cause error, machine, session string) {
	d := w.Dispatch
	if d == nil {
		return
	}
	now := c.scheduleNow().UTC()
	busySince := cmp.Or(d.BusySince, now)
	attempts := d.BusyAttempts + 1
	if now.Sub(busySince) >= c.busyBudgetFor(cur.Repeat, cur.EveryMinutes) {
		c.settleBusyBudgetExhausted(ctx, cur, w, token, cause, now)
		return
	}
	nextAt := now.Add(c.busyRetryDelayFor(d.BusyAttempts))
	updated, ok, err := c.releaseBusyDispatchForRetry(ctx, w.ID, token, nextAt, busySince, attempts)
	if err != nil {
		c.host.Logf("release busy scheduled dispatch %s: %v", w.ID, err)
		if !c.host.IsStopping() && c.host.RunCtx().Err() == nil {
			retryWait := w
			retryDispatch := *d
			retryDispatch.BusySince = busySince
			retryWait.Dispatch = &retryDispatch
			time.AfterFunc(c.RecoveryDelay(), func() {
				if c.host.IsStopping() || c.host.RunCtx().Err() != nil {
					return
				}
				c.sched.startInflight()
				defer c.sched.endInflight()
				c.deferBusyScheduledDispatch(db.Background(c.host.RunCtx()), cur, retryWait, token, cause, machine, session)
			})
		}
		return
	}
	if !ok {
		return // the claim was fenced or recovered by another incarnation
	}
	key := [2]string{machine, session}
	// A locally observed busy turn also arms the next idle edge.
	wake := c.registerBusyWaiter(key, errors.Is(cause, ErrTaskBusy) || scheduledrun.TargetConversationBusy(cause))
	c.sched.startInflight()
	go func() {
		defer c.sched.endInflight()
		c.runBusyDeferredRetry(c.host.RunCtx(), updated, key, wake)
	}()
}

// releaseBusyDispatchForRetry returns the claimed dispatch to the unclaimed pending state with its next probe time
// and the accumulated busy bookkeeping in one CAS document update.
func (c *Component) releaseBusyDispatchForRetry(ctx context.Context, id, token string, nextAt, busySince time.Time, attempts int) (DelayedWait, bool, error) {
	var updated DelayedWait
	released := false
	err := c.UpdateDelayedWaits(ctx, func(doc *DelayedWaitDoc) (bool, error) {
		updated, released = DelayedWait{}, false
		for i := range doc.Waits {
			w := &doc.Waits[i]
			if w.ID != id || w.Claim != token || w.Unknown {
				continue
			}
			w.Claim = ""
			w.At = nextAt.UTC()
			if w.Dispatch != nil {
				w.Dispatch.BusySince = busySince.UTC()
				w.Dispatch.BusyAttempts = attempts
			}
			updated = *w
			released = true
			return true, nil
		}
		return false, nil
	})
	return updated, released, err
}

// runBusyDeferredRetry waits for the backoff deadline or the target's idle edge, claims the released wait,
// revalidates live schedule state via scheduledDispatchDecision, and runs, skips, or drops the occurrence.
// A manager restart instead recovers the persisted unclaimed wait through RestoreDelayedWaits.
func (c *Component) runBusyDeferredRetry(ctx context.Context, w DelayedWait, key [2]string, wake *busyWake) {
	defer c.unregisterBusyWaiter(key, wake)
	if !c.waitForRetry(ctx, w.Dispatch.TaskID, w, true, wake.ch) {
		return
	}
	c.claimScheduledDispatch(ctx, w, true, true)
}

// settleBusyBudgetExhausted writes the terminal outcome for an occurrence that stayed busy beyond its budget and
// removes its delayed dispatch. The one-off path alerts explicitly (never silently disappears); the recurring path
// keeps the existing busy-skip semantics and tells the waiting owner once.
func (c *Component) settleBusyBudgetExhausted(ctx context.Context, cur Task, w DelayedWait, token string, cause error, now time.Time) {
	d := w.Dispatch
	if cur.Repeat == RepeatOnce {
		run := ScheduleRun{
			ID:              "run_" + w.ID,
			Kind:            cur.Kind(),
			RefID:           cur.ID,
			Title:           cur.Label(),
			Due:             d.Due,
			At:              now,
			Status:          RunFailed,
			Error:           cause.Error(),
			DeliveryUnknown: false, // the busy refusal proved nothing was delivered
			Of:              d.StartedAt,
			MachineID:       cur.MachineID,
			SessionID:       cur.SessionID,
		}
		id, _ := c.recordRunResult(run)
		run.ID = id
		if cur.PageID != "" {
			c.pages.StatusChanged(cur.PageID)
		} else {
			c.OneOffFailed(ctx, cur, run)
		}
	} else {
		run := ScheduleRun{
			ID:         "run_" + w.ID,
			Kind:       cur.Kind(),
			RefID:      cur.ID,
			Title:      cur.Label(),
			SpaceAtRun: new(cur.Space),
			Due:        d.Due,
			At:         now,
			Status:     RunSkipped,
			Of:         d.StartedAt,
			MachineID:  cur.MachineID,
			SessionID:  cur.SessionID,
		}
		runID, _ := c.SkipRunID(run, ErrTaskBusy)
		if m, ok := c.host.Device(ctx, cur.MachineID); ok {
			c.TellWaitingSkipRun(ctx, cur, m, runID)
		}
	}
	if err := c.CompleteDelayedWait(context.Background(), w.ID, token); err != nil {
		c.host.Logf("finish exhausted busy dispatch %s: %v", w.ID, err)
	}
}
