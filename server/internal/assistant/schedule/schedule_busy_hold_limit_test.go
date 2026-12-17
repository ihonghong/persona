package schedule

import (
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/scheduledrun"
	"github.com/nwverse/persona/server/internal/proto"
)

// The host accepts any send, including one that would steer the current owner turn.
// The end of the in-memory hold may admit a durable wait, never a send into that turn.
func TestOneOffBusyHoldLimitKeepsTheOriginalOccurrence(t *testing.T) {
	now := time.Now().UTC()
	at := now.Add(-30 * time.Minute)
	task := Task{ID: "fu-hold-limit", Title: "Follow up", Prompt: "Check the result", Repeat: RepeatOnce, Enabled: true, At: at, MachineID: "mac", SessionID: "chat-1", CreatedBy: "assistant"}
	working := proto.Session{MachineID: "mac", SessionID: "chat-1", Status: proto.StatusWorking, State: proto.StateWorking}
	c, h, b := newBusyScheduleHarness(t, task.ID, working)
	c.busyRetryDelay = func(int) time.Duration { return 10 * time.Minute }
	c.sched.Tasks = []Task{task}
	c.RunDue(t.Context(), at)
	if h.sendCount() != 0 {
		t.Fatal("sent during the initial hold")
	}
	c.RunDue(t.Context(), now)
	key := [2]string{task.MachineID, task.SessionID}
	waitForBusyCondition(t, 5*time.Second, "pending dispatch and idle watcher", func() bool {
		if h.sendCount() > 0 {
			t.Fatal("the hold limit sent a scheduled input into the owner's active turn")
		}
		w, ok := busyDispatchDoc(t, c, task.ID)
		if !ok || w.Claim != "" || w.Dispatch.BusyAttempts != 1 || w.Dispatch.BusySince.IsZero() {
			return false
		}
		if !w.Dispatch.Due.Equal(at) || !w.Dispatch.StartedAt.Equal(now) {
			t.Fatal("occurrence identity changed")
		}
		c.busyMu.Lock()
		defer c.busyMu.Unlock()
		for w := range c.busyWaiters[key] {
			return w.armed
		}
		return false
	})
	if len(busyTaskRuns(c, task.ID)) != 0 || h.pushCount() != 0 || h.startConvCalls.Load() != 0 {
		t.Fatal("a pending wait was treated as a run")
	}
	idle := proto.Session{MachineID: "mac", SessionID: "chat-1", Status: proto.StatusIdle, State: proto.StateIdle}
	b.SetSessions("mac", idle)
	for range 3 {
		c.SessionsUpdated("mac", []proto.Session{idle})
	}
	waitForBusyCondition(t, 5*time.Second, "send after idle", func() bool { return h.sendCount() == 1 })
	calls := h.sendCalls()
	if calls[0].params["session_id"] != task.SessionID || calls[0].params["once_id"] != scheduledrun.DispatchOnceID(task.ID, at, now) {
		t.Fatal("sent to the wrong conversation or occurrence")
	}
	waitForBusyCondition(t, 5*time.Second, "same occurrence now watching its delivered run", func() bool {
		w, ok := busyDispatchDoc(t, c, task.ID)
		runs := busyTaskRuns(c, task.ID)
		return ok && w.Dispatch.RunID != "" && len(runs) == 1 && w.Dispatch.RunID == runs[0].ID && runs[0].Conversation == "source"
	})
	if h.sendCount() != 1 || h.pushCount() != 0 {
		t.Fatal("repeated idle edge replayed the follow-up")
	}
}

// Recovery must check the live target even after a prior busy refusal or a restart.
func TestClaimedFollowupStillBusyAfterRestart(t *testing.T) {
	now := time.Now().UTC()
	task := Task{ID: "fu-restore-busy", Title: "Follow up", Prompt: "Check", Repeat: RepeatOnce, Enabled: false, LastRun: now.Add(-35 * time.Minute), At: now.Add(-time.Hour), MachineID: "mac", SessionID: "chat-1", CreatedBy: "assistant"}
	for _, s := range []proto.Session{{Status: proto.StatusWorking}, {State: proto.StateWorking}, {Status: proto.StatusIdle, Starting: true}} {
		t.Run(s.Status+"-"+s.State, func(t *testing.T) {
			s.MachineID, s.SessionID = task.MachineID, task.SessionID
			c, h, _ := newBusyScheduleHarness(t, task.ID, s)
			c.sched.Tasks = []Task{task}
			w := DelayedWait{ID: scheduledrun.DispatchWaitID(task.ID, task.At, task.LastRun), Kind: DelayedScheduledDispatch, At: now.Add(-time.Second),
				Dispatch: &ScheduledRunDispatch{TaskID: task.ID, Kind: task.Kind(), Repeat: RepeatOnce, Title: task.Title, Due: task.At, StartedAt: task.LastRun,
					MachineID: task.MachineID, SessionID: task.SessionID, BusySince: now.Add(-31 * time.Minute), BusyAttempts: 3}}
			if err := c.UpdateDelayedWaits(t.Context(), func(doc *DelayedWaitDoc) (bool, error) { doc.Waits = append(doc.Waits, w); return true, nil }); err != nil {
				t.Fatal(err)
			}
			c.claimScheduledDispatch(t.Context(), w, true, false)
			c.claimScheduledDispatch(t.Context(), w, true, false)
			runs := busyTaskRuns(c, task.ID)
			if h.sendCount() != 0 || h.startConvCalls.Load() != 0 {
				t.Fatal("recovery entered a still-busy conversation")
			}
			if len(runs) != 1 || runs[0].Status != RunFailed || runs[0].DeliveryUnknown || h.pushCount() != 1 {
				t.Fatalf("expected one definite failure and one alert, got %d runs and %d alerts", len(runs), h.pushCount())
			}
			if _, ok := busyDispatchDoc(t, c, task.ID); ok {
				t.Fatal("exhausted wait retained")
			}
		})
	}
}
