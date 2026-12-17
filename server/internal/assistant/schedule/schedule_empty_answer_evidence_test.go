package schedule

import (
	"context"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

// An explicit current-run TurnErrorNoOutput is real empty-answer evidence and keeps #28179's backoff behavior. Weak
// watcher exits use the sibling slow-first-output test, which proves the same fields stay zero there.
func TestCurrentRunTurnErrorNoOutputCountsEmptyAnswer(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		runCtx, cancel := context.WithCancel(context.Background())
		defer func() { cancel(); synctest.Wait() }()
		now := time.Now().UTC()
		task := emptyTestTask(now)
		c, host := newEmptyAnswerHarness(t, runCtx, task)
		run := ScheduleRun{ID: "run-no-output", Kind: "routine", RefID: task.ID, Title: task.Title, Due: now, At: now, Of: now,
			Status: RunOK, MachineID: "mac", SessionID: "chat-1", Retried: true} // isolate this occurrence from another replay
		c.sched.Mu.Lock()
		c.sched.Runs = append(c.sched.Runs, run)
		c.sched.Tasks[0].LastRun = now
		c.sched.Mu.Unlock()
		host.base.SetSessions("mac", proto.Session{MachineID: "mac", SessionID: "chat-1", Assistant: true,
			Status: proto.StatusWorking, State: proto.StateWorking, UpdatedAt: now})

		watched := make(chan struct{})
		go func() {
			defer close(watched)
			c.WatchScheduledRun(run, task, assistantwire.Device{ID: "mac", Name: "mac", Online: true})
		}()
		synctest.Wait()
		<-time.After(2 * time.Second)
		host.base.SetSessions("mac", proto.Session{MachineID: "mac", SessionID: "chat-1", Assistant: true,
			Status: proto.StatusDone, State: proto.StateIdle, TurnError: "no output", TurnErrorKind: proto.TurnErrorNoOutput, UpdatedAt: now})
		select {
		case <-watched:
		case <-time.After(5 * time.Second):
			t.Fatal("watcher did not settle the explicit no-output error")
		}

		got := c.testTask()
		if got.EmptyAnswerFails != 1 || got.EmptyAnswerUntil.IsZero() || got.EmptyAnswerInput == "" {
			t.Fatalf("explicit current-run no output did not arm one empty-answer backoff: %+v", got)
		}
		if got.DeterministicFails != 0 || !got.FailureBackoffUntil.IsZero() {
			t.Fatalf("empty answer armed the separate deterministic backoff: %d/%v", got.DeterministicFails, got.FailureBackoffUntil)
		}
		c.sched.Mu.Lock()
		recorded := c.sched.Runs[len(c.sched.Runs)-1]
		c.sched.Mu.Unlock()
		if recorded.Status != RunFailed {
			t.Fatalf("current-run empty answer did not settle as a failure: %+v", recorded)
		}
		if sends, _ := host.sendRecords(); len(sends) != 0 {
			t.Fatalf("isolated current run caused %d replacement sends", len(sends))
		}
	})
}
