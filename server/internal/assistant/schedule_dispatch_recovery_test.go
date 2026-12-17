//go:build !assistant_shard || assistant_schedule

package assistant

import (
	"context"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/schedule"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

// crashAfterTasksSaveStore persists tasksKey to the underlying store and immediately kills the caller goroutine,
// modeling a manager restart between marking a scheduled run started in assistant.tasks and dispatching runTask.
type crashAfterTasksSaveStore struct {
	Store
	mu      sync.Mutex
	armed   bool
	crashed chan struct{}
}

func (st *crashAfterTasksSaveStore) PutSetting(ctx context.Context, key string, value any) error {
	err := st.Store.PutSetting(ctx, key, value)
	if err != nil || key != schedule.TasksKey {
		return err
	}
	st.mu.Lock()
	crash := st.armed
	if crash {
		st.armed = false
	}
	st.mu.Unlock()
	if crash {
		close(st.crashed)
		runtime.Goexit()
	}
	return nil
}

func (st *crashAfterTasksSaveStore) CompareSetting(ctx context.Context, key string, revision int64, value any) (bool, error) {
	return st.Store.(schedule.DelayedWaitCAS).CompareSetting(ctx, key, revision, value)
}

// crashBeforeTasksSaveStore aborts right before saving tasksKey, modeling a restart after persisting a pending
// dispatch in delayed_waits but before assistant.tasks committed started(now).
type crashBeforeTasksSaveStore struct {
	Store
	mu      sync.Mutex
	armed   bool
	crashed chan struct{}
}

func (st *crashBeforeTasksSaveStore) PutSetting(ctx context.Context, key string, value any) error {
	if key == schedule.TasksKey {
		st.mu.Lock()
		crash := st.armed
		if crash {
			st.armed = false
		}
		st.mu.Unlock()
		if crash {
			close(st.crashed)
			runtime.Goexit()
		}
	}
	return st.Store.PutSetting(ctx, key, value)
}

func (st *crashBeforeTasksSaveStore) CompareSetting(ctx context.Context, key string, revision int64, value any) (bool, error) {
	return st.Store.(schedule.DelayedWaitCAS).CompareSetting(ctx, key, revision, value)
}

func saveTasksForDispatchTest(t *testing.T, s *Service, tasks ...schedule.Task) {
	t.Helper()
	sc := setTasks(s, tasks...)
	sc.Mu.Lock()
	err := s.schedule().SaveLocked(sc, sc.Tasks)
	sc.Mu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
}

func testOneOffDispatchAfterRestart(t *testing.T, st Store, rearmDue bool) {
	t.Helper()
	n := readyHub()
	first := newServiceOn(t, n, st)
	now := time.Now().UTC()
	due := now.Add(-time.Minute)
	task := schedule.Task{ID: "once_crash", Title: "Check deployment", Prompt: "Check status", Repeat: schedule.RepeatOnce,
		At: due, Enabled: true}
	saveTasksForDispatchTest(t, first, task)

	crashStore := &crashAfterTasksSaveStore{Store: st, armed: true, crashed: make(chan struct{})}
	first.setStore(func() Store { return crashStore })
	go first.schedule().RunDue(context.Background(), now)
	select {
	case <-crashStore.crashed:
	case <-time.After(3 * time.Second):
		t.Fatal("first manager did not commit assistant.tasks")
	}
	if got := n.sent(); got != 0 {
		t.Fatalf("crashed manager sent %d times before restart, want 0", got)
	}
	var persisted []schedule.Task
	if _, err := st.Setting(context.Background(), schedule.TasksKey, &persisted); err != nil {
		t.Fatal(err)
	}
	if len(persisted) != 1 || persisted[0].Enabled || !persisted[0].LastRun.Equal(now) {
		t.Fatalf("persisted tasks = %+v, want disabled one-off marked started at %v", persisted, now)
	}
	second := newServiceOn(t, n, st)
	second.schedule().SetTurnPoll(20 * time.Millisecond)
	if rearmDue {
		persisted[0].Enabled = true
		if err := st.PutSetting(context.Background(), schedule.TasksKey, persisted); err != nil {
			t.Fatal(err)
		}
		n.setItems(proto.Item{ID: "reply-1", Role: "assistant", Kind: proto.KindText, Text: "Checked"})
		n.setSessions("server", proto.Session{MachineID: "server", SessionID: "s1", Status: proto.StatusDone,
			State: proto.StateIdle, Assistant: true, LastText: "Checked"})
		if !second.schedule().RestoreDelayedWaits(context.Background()) {
			t.Fatal("replacement manager could not restore the re-armed one-off")
		}
		waitFor(t, "recovery to release the re-armed one-off to runDue", func() bool {
			doc, err := second.schedule().ReadDelayedWaits(context.Background())
			return err == nil && len(doc.Waits) == 0
		})
		second.schedule().RunDue(context.Background(), time.Now())
		second.schedule().SchedState().Inflight.Wait()
		if got := n.sent(); got != 1 {
			t.Fatalf("recovery and runDue dispatched the re-armed one-off %d times, want 1", got)
		}
		return
	}

	n.setSessions("server", proto.Session{MachineID: "server", SessionID: "s1", Status: proto.StatusWorking,
		State: proto.StateWorking, Assistant: true})
	runCtx, stop := context.WithCancel(context.Background())
	t.Cleanup(stop)
	go second.Run(runCtx)
	waitFor(t, "replacement manager to dispatch the interrupted one-off", func() bool { return n.sent() == 1 })
	waitFor(t, "recovered one-off run to be recorded", func() bool {
		_, runs := scheduleState(second)
		return slices.ContainsFunc(runs, func(r schedule.ScheduleRun) bool {
			return r.RefID == task.ID && r.Status == schedule.RunOK && r.Due.Equal(due)
		})
	})
	waitFor(t, "watchScheduledRun to observe the running one-off session", func() bool {
		return n.watcherReadAfter(0, "s1") != ""
	})
	retryPrompt, _ := n.lastSend(t)["text"].(string)
	n.setItems(proto.Item{ID: "prompt-1", Role: "user", Kind: proto.KindText, Text: retryPrompt},
		proto.Item{ID: "reply-1", Role: "assistant", Kind: proto.KindText, Text: "Checked"}, turnDurationItem())
	n.setSessions("server", proto.Session{MachineID: "server", SessionID: "s1", Status: proto.StatusDone,
		State: proto.StateIdle, Assistant: true, LastText: "Checked"})
	waitFor(t, "completed watcher to clear delayed_waits", func() bool {
		doc, err := second.schedule().ReadDelayedWaits(context.Background())
		return err == nil && len(doc.Waits) == 0
	})
	stop()
	third := newServiceOn(t, n, st)
	third.schedule().RestoreDelayedWaits(context.Background())
	if got := n.sent(); got != 1 {
		t.Fatalf("third manager dispatched again: sends=%d, want 1", got)
	}
}

func TestRunDueRestartBetweenStartedAndDispatch(t *testing.T) {
	stores := []struct {
		name string
		make func(*testing.T) Store
	}{
		{name: "shared store", make: func(*testing.T) Store { return withDelayedWaitCAS(&memStore{}) }},
		{name: "postgresql", make: func(t *testing.T) Store { return taskRecoveryDatabase(t) }},
	}

	for _, backend := range stores {
		t.Run(backend.name, func(t *testing.T) {
			t.Run("one-off dispatches on replacement manager", func(t *testing.T) {
				testOneOffDispatchAfterRestart(t, backend.make(t), false)
			})
			t.Run("re-armed due one-off belongs only to runDue", func(t *testing.T) {
				testOneOffDispatchAfterRestart(t, backend.make(t), true)
			})

			t.Run("timely daily dispatches within catch-up window", func(t *testing.T) {
				st := backend.make(t)
				n := readyHub()
				n.settings = &Settings{Timezone: "UTC"}
				first := newServiceOn(t, n, st)
				due := time.Now().UTC().Add(-2 * time.Minute).Truncate(time.Minute)
				admitAt := due.Add(time.Second)
				task := schedule.Task{ID: "daily_timely", Title: "Morning brief", Prompt: "Summarize", Repeat: schedule.RepeatDaily,
					Time: due.Format("15:04"), Enabled: true, LastRun: due.Add(-24 * time.Hour)}
				saveTasksForDispatchTest(t, first, task)

				crashStore := &crashAfterTasksSaveStore{Store: st, armed: true, crashed: make(chan struct{})}
				first.setStore(func() Store { return crashStore })
				go first.schedule().RunDue(context.Background(), admitAt)
				select {
				case <-crashStore.crashed:
				case <-time.After(3 * time.Second):
					t.Fatal("first manager did not commit assistant.tasks")
				}
				if got := n.sent(); got != 0 {
					t.Fatalf("crashed manager sent %d times before restart, want 0", got)
				}

				second := newServiceOn(t, n, st)
				runCtx, stop := context.WithCancel(context.Background())
				t.Cleanup(stop)
				go second.Run(runCtx)
				waitFor(t, "replacement manager to dispatch the timely daily task", func() bool {
					return n.sent() == 1
				})
				waitFor(t, "timely daily run to be recorded", func() bool {
					_, runs := scheduleState(second)
					return slices.ContainsFunc(runs, func(r schedule.ScheduleRun) bool {
						return r.RefID == task.ID && r.Status == schedule.RunOK && r.Due.Equal(due)
					})
				})
			})

			t.Run("stale daily records visible skip after long outage", func(t *testing.T) {
				st := backend.make(t)
				n := readyHub()
				n.settings = &Settings{Timezone: "UTC"}
				first := newServiceOn(t, n, st)
				due := time.Now().UTC().Add(-2 * time.Hour).Truncate(time.Minute)
				admitAt := due.Add(time.Minute)
				task := schedule.Task{ID: "daily_stale", Title: "Morning brief", Prompt: "Summarize", Repeat: schedule.RepeatDaily,
					Time: due.Format("15:04"), Enabled: true, LastRun: due.Add(-24 * time.Hour)}
				saveTasksForDispatchTest(t, first, task)

				crashStore := &crashAfterTasksSaveStore{Store: st, armed: true, crashed: make(chan struct{})}
				first.setStore(func() Store { return crashStore })
				go first.schedule().RunDue(context.Background(), admitAt)
				select {
				case <-crashStore.crashed:
				case <-time.After(3 * time.Second):
					t.Fatal("first manager did not commit assistant.tasks")
				}
				if got := n.sent(); got != 0 {
					t.Fatalf("crashed manager sent %d times before restart, want 0", got)
				}

				second := newServiceOn(t, n, st)
				runCtx, stop := context.WithCancel(context.Background())
				t.Cleanup(stop)
				go second.Run(runCtx)
				wantReason := i18n.T(second.lang(context.Background()), "assistant-schedule.missed")
				waitFor(t, "stale interrupted daily run to record a visible skip", func() bool {
					_, runs := scheduleState(second)
					return slices.ContainsFunc(runs, func(r schedule.ScheduleRun) bool {
						return r.RefID == task.ID && r.Status == schedule.RunSkipped && r.Error == wantReason && r.Due.Equal(due)
					})
				})
				if got := n.sent(); got != 0 {
					t.Fatalf("stale interrupted daily run dispatched %d times, want 0", got)
				}
				waitFor(t, "stale skip recovery to clear delayed_waits", func() bool {
					doc, err := second.schedule().ReadDelayedWaits(context.Background())
					return err == nil && len(doc.Waits) == 0
				})
				cur, ok := taskByID(second, task.ID)
				if !ok || cur.LastStatus != schedule.RunSkipped || cur.LastError != wantReason {
					t.Fatalf("task status after stale skip = %+v, want skipped (%q)", cur, wantReason)
				}
			})

			t.Run("timely interval dispatches before next slot", func(t *testing.T) {
				st := backend.make(t)
				n := readyHub()
				first := newServiceOn(t, n, st)
				now := time.Now().UTC()
				due := now.Add(-time.Minute)
				task := schedule.Task{ID: "interval_timely", Title: "Patrol", Prompt: "Check", Repeat: schedule.RepeatInterval,
					EveryMinutes: 30, At: due, Enabled: true}
				saveTasksForDispatchTest(t, first, task)

				crashStore := &crashAfterTasksSaveStore{Store: st, armed: true, crashed: make(chan struct{})}
				first.setStore(func() Store { return crashStore })
				go first.schedule().RunDue(context.Background(), now)
				select {
				case <-crashStore.crashed:
				case <-time.After(3 * time.Second):
					t.Fatal("first manager did not commit assistant.tasks")
				}

				second := newServiceOn(t, n, st)
				runCtx, stop := context.WithCancel(context.Background())
				t.Cleanup(stop)
				go second.Run(runCtx)
				waitFor(t, "replacement manager to dispatch the timely interval run", func() bool {
					return n.sent() == 1
				})
				waitFor(t, "recovered interval run to be recorded", func() bool {
					_, runs := scheduleState(second)
					return slices.ContainsFunc(runs, func(r schedule.ScheduleRun) bool {
						return r.RefID == task.ID && r.Status == schedule.RunOK && r.Due.Equal(due)
					})
				})
			})

			t.Run("stale interval records visible skip when next slot is already due", func(t *testing.T) {
				st := backend.make(t)
				n := readyHub()
				first := newServiceOn(t, n, st)
				admitAt := time.Now().UTC().Add(-2 * time.Hour)
				due := admitAt.Add(-time.Minute)
				task := schedule.Task{ID: "interval_stale", Title: "Patrol", Prompt: "Check", Repeat: schedule.RepeatInterval,
					EveryMinutes: 30, At: due, Enabled: true}
				saveTasksForDispatchTest(t, first, task)

				crashStore := &crashAfterTasksSaveStore{Store: st, armed: true, crashed: make(chan struct{})}
				first.setStore(func() Store { return crashStore })
				go first.schedule().RunDue(context.Background(), admitAt)
				select {
				case <-crashStore.crashed:
				case <-time.After(3 * time.Second):
					t.Fatal("first manager did not commit assistant.tasks")
				}

				second := newServiceOn(t, n, st)
				runCtx, stop := context.WithCancel(context.Background())
				t.Cleanup(stop)
				go second.Run(runCtx)
				// Crashed occurrence must be visibly skipped, while scheduleLoop dispatches the current slot once.
				waitFor(t, "crashed interval occurrence to be recorded as skipped and current slot to dispatch once", func() bool {
					_, runs := scheduleState(second)
					hasSkip := slices.ContainsFunc(runs, func(r schedule.ScheduleRun) bool {
						return r.RefID == task.ID && r.Status == schedule.RunSkipped && r.Due.Equal(due)
					})
					hasCurrent := slices.ContainsFunc(runs, func(r schedule.ScheduleRun) bool {
						return r.RefID == task.ID && r.Status == schedule.RunOK && !r.Due.Equal(due)
					})
					return hasSkip && hasCurrent
				})
				if got := n.sent(); got != 1 {
					t.Fatalf("stale interval restart dispatched %d times, want 1 (only current slot)", got)
				}
			})
		})
	}
}

func TestRunDueUncommittedPendingDispatchDropsWithoutDoubleSend(t *testing.T) {
	st := withDelayedWaitCAS(&memStore{})
	n := readyHub()
	first := newServiceOn(t, n, st)
	now := time.Now().UTC()
	due := now.Add(-time.Minute)
	task := schedule.Task{ID: "uncommitted_once", Title: "Once", Prompt: "Go", Repeat: schedule.RepeatOnce, At: due, Enabled: true}
	saveTasksForDispatchTest(t, first, task)

	crashStore := &crashBeforeTasksSaveStore{Store: st, armed: true, crashed: make(chan struct{})}
	first.setStore(func() Store { return crashStore })
	go first.schedule().RunDue(context.Background(), now)
	select {
	case <-crashStore.crashed:
	case <-time.After(3 * time.Second):
		t.Fatal("first manager did not reach tasksKey save")
	}

	// delayed_waits holds the uncommitted wait, while assistant.tasks still has the task enabled with zero LastRun.
	doc, err := first.schedule().ReadDelayedWaits(context.Background())
	if err != nil || len(doc.Waits) != 1 || doc.Waits[0].Kind != schedule.DelayedScheduledDispatch {
		t.Fatalf("pending waits before restart = %+v, err=%v", doc.Waits, err)
	}

	second := newServiceOn(t, n, st)
	runCtx, stop := context.WithCancel(context.Background())
	t.Cleanup(stop)
	go second.Run(runCtx)
	waitFor(t, "replacement manager to run the uncommitted task once", func() bool {
		_, runs := scheduleState(second)
		return len(runs) == 1 && runs[0].RefID == task.ID && runs[0].Status == schedule.RunOK
	})
	if got := n.sent(); got != 1 {
		t.Fatalf("uncommitted dispatch produced %d sends, want 1", got)
	}
}

func TestRunDueClaimedDispatchRecoversDeliveryUnknownWithoutResend(t *testing.T) {
	for _, tc := range []struct {
		name string
		make func(*testing.T) Store
	}{
		{name: "shared store", make: func(*testing.T) Store { return withDelayedWaitCAS(&memStore{}) }},
		{name: "postgresql", make: func(t *testing.T) Store { return taskRecoveryDatabase(t) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			st := tc.make(t)
			n := readyHub()
			first := newServiceOn(t, n, st)
			now := time.Now().UTC()
			due := now.Add(-time.Minute)
			task := schedule.Task{ID: "claimed_crash", Title: "Daily sync", Prompt: "Sync", Repeat: schedule.RepeatDaily,
				Time: due.Format("15:04"), Enabled: true, LastRun: now}
			saveTasksForDispatchTest(t, first, task)

			w := schedule.NewScheduledDispatchWait(task, due, now, now)
			if err := first.schedule().PersistScheduledDispatches(context.Background(), []schedule.DelayedWait{w}); err != nil {
				t.Fatal(err)
			}
			if _, ok, err := first.schedule().ClaimDelayedWait(context.Background(), w.ID, "interrupted", now); err != nil || !ok {
				t.Fatalf("claimDelayedWait = %v, %v", ok, err)
			}

			// First recovery attempt fails runsKey write: wait must remain fenced (Unknown=true) and not notify twice.
			failedWrite := failOnePut(st, schedule.RunsKey)
			second := newServiceOn(t, n, failedWrite)
			if second.schedule().RestoreDelayedWaits(context.Background()) {
				t.Fatal("restoreDelayedWaits unexpectedly succeeded when runsKey write failed")
			}
			doc, err := second.schedule().ReadDelayedWaits(context.Background())
			if err != nil || len(doc.Waits) != 1 || !doc.Waits[0].Unknown {
				t.Fatalf("fenced unknown dispatch was lost after runsKey failure: %+v, err=%v", doc.Waits, err)
			}
			if got := n.sent(); got != 0 {
				t.Fatalf("claimed dispatch was resent %d times during failed recovery", got)
			}
			if got := len(n.pushed()); got != 0 {
				t.Fatalf("failed persistence pushed %d times prematurely, want 0", got)
			}

			// Next recovery succeeds: records delivery_unknown, notifies once, never resends, clears delayed_waits.
			third := newServiceOn(t, n, st)
			if !third.schedule().RestoreDelayedWaits(context.Background()) {
				t.Fatal("third.restoreDelayedWaits returned false")
			}
			if got := n.sent(); got != 0 {
				t.Fatalf("claimed dispatch was resent %d times, want 0", got)
			}
			wantBody := i18n.T(third.lang(context.Background()), "assistant-schedule.dispatch_unknown")
			_, runs := scheduleState(third)
			if len(runs) != 1 || runs[0].RefID != task.ID || runs[0].Status != schedule.RunFailed || !runs[0].DeliveryUnknown ||
				runs[0].Error != wantBody || !runs[0].Due.Equal(due) {
				t.Fatalf("recovered unknown run = %+v", runs)
			}
			cur, ok := taskByID(third, task.ID)
			if !ok || cur.LastStatus != schedule.RunFailed || cur.LastError != wantBody {
				t.Fatalf("task status after delivery_unknown = %+v", cur)
			}
			pushes := n.pushed()
			if len(pushes) != 1 || pushes[0].Body != wantBody {
				t.Fatalf("delivery_unknown pushes = %+v, want 1 with %q", pushes, wantBody)
			}
			doc, err = third.schedule().ReadDelayedWaits(context.Background())
			if err != nil || len(doc.Waits) != 0 {
				t.Fatalf("recovered unknown dispatch remained in delayed_waits: %+v, err=%v", doc.Waits, err)
			}

			// Fourth boot is idempotent: no resend, no second notification, no duplicate history entry.
			fourth := newServiceOn(t, n, st)
			fourth.schedule().RestoreDelayedWaits(context.Background())
			if n.sent() != 0 || len(n.pushed()) != 1 {
				t.Fatalf("repeated recovery resent or notified again: sends=%d pushes=%d", n.sent(), len(n.pushed()))
			}
			if _, runs := scheduleState(fourth); len(runs) != 1 {
				t.Fatalf("repeated recovery duplicated history: %+v", runs)
			}
		})
	}
}

func TestRunDueDispatchedRunRebuildsWatcherAfterRestart(t *testing.T) {
	for _, tc := range []struct {
		name string
		make func(*testing.T) Store
	}{
		{name: "shared store", make: func(*testing.T) Store { return withDelayedWaitCAS(&memStore{}) }},
		{name: "postgresql", make: func(t *testing.T) Store { return taskRecoveryDatabase(t) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			st := tc.make(t)
			n := readyHub()
			n.setSessions("server", proto.Session{
				MachineID: "server", SessionID: "s1", Status: proto.StatusWorking, State: proto.StateWorking,
				Assistant: true, Cwd: "/home/me/.persona/assistant",
			})

			ctx1, cancel1 := context.WithCancel(context.Background())
			first := newServiceOn(t, n, st)
			first.running.Store(&ctx1)
			first.schedule().SetTurnPoll(20 * time.Millisecond)
			first.runRetry = time.Hour

			now := time.Now().UTC()
			due := now.Add(-time.Minute)
			task := schedule.Task{ID: "watch_rebuild", Title: "Nightly check", Prompt: "Check logs", Repeat: schedule.RepeatInterval,
				EveryMinutes: 60, At: due, Enabled: true}
			saveTasksForDispatchTest(t, first, task)

			first.schedule().RunDue(ctx1, now)
			first.schedule().SchedState().Inflight.Wait()
			if got := n.sent(); got != 1 {
				t.Fatalf("first manager sent %d times, want 1", got)
			}
			waitFor(t, "dispatched run to enter watching state in delayed_waits", func() bool {
				doc, err := first.schedule().ReadDelayedWaits(context.Background())
				return err == nil && len(doc.Waits) == 1 && doc.Waits[0].Dispatch != nil && doc.Waits[0].Dispatch.RunID != ""
			})

			// Manager 1 shuts down while the turn is still running.
			cancel1()
			// While restarted, the turn finishes on the node with a terminal model API error.
			errText := "API Error: 400 invalid_request_error: bad request"
			n.setItems(proto.Item{ID: "err-1", Role: "assistant", Kind: proto.KindText, Text: errText})
			n.setSessions("server", proto.Session{
				MachineID: "server", SessionID: "s1", Status: proto.StatusDone, State: proto.StateIdle,
				Assistant: true, Cwd: "/home/me/.persona/assistant", LastText: errText, TurnError: errText,
			})

			// Manager 2 boots: must NOT resend the initial run and must rebuild watchScheduledRun to catch the failure.
			ctx2, cancel2 := context.WithCancel(context.Background())
			t.Cleanup(cancel2)
			second := newServiceOn(t, n, st)
			second.schedule().SetTurnPoll(20 * time.Millisecond)
			second.runRetry = time.Hour
			go second.Run(ctx2)

			waitFor(t, "rebuilt watcher to mark the recorded run failed", func() bool {
				_, runs := scheduleState(second)
				return len(runs) == 1 && runs[0].Status == schedule.RunFailed && runs[0].Error == errText && !runs[0].DeliveryUnknown
			})
			waitFor(t, "rebuilt watcher to clear delayed_waits once settled", func() bool {
				doc, err := second.schedule().ReadDelayedWaits(context.Background())
				return err == nil && len(doc.Waits) == 0
			})
			if got := n.sent(); got != 1 {
				t.Fatalf("rebuilt watcher resent the prompt: sends=%d, want 1", got)
			}
		})
	}
}

func TestRunDueClaimedDispatchAlreadyRecordedRebuildsWatcher(t *testing.T) {
	st := withDelayedWaitCAS(&memStore{})
	n := readyHub()
	first := newServiceOn(t, n, st)
	now := time.Now().UTC()
	due := now.Add(-time.Minute)
	task := schedule.Task{ID: "recorded_before_watch", Title: "Patrol", Prompt: "Check", Repeat: schedule.RepeatInterval,
		EveryMinutes: 60, At: now.Add(time.Hour), Enabled: true, LastRun: now}
	saveTasksForDispatchTest(t, first, task)

	// Simulate crash after claimDelayedWait and recordRun, before markScheduledDispatchWatching persisted RunID.
	w := schedule.NewScheduledDispatchWait(task, due, now, now)
	if err := first.schedule().PersistScheduledDispatches(context.Background(), []schedule.DelayedWait{w}); err != nil {
		t.Fatal(err)
	}
	if _, ok, err := first.schedule().ClaimDelayedWait(context.Background(), w.ID, "tok-1", now); err != nil || !ok {
		t.Fatalf("claim = %v, %v", ok, err)
	}
	runID := first.schedule().RecordRun(schedule.ScheduleRun{Kind: "routine", RefID: task.ID, Title: task.Title, Due: due, At: now,
		Status: schedule.RunOK, MachineID: "server", SessionID: "s1", Of: now})

	errText := "API Error: 400 invalid_request_error: context exceeded"
	n.setItems(proto.Item{ID: "err-1", Role: "assistant", Kind: proto.KindText, Text: errText})
	n.setSessions("server", proto.Session{
		MachineID: "server", SessionID: "s1", Status: proto.StatusDone, State: proto.StateIdle,
		Assistant: true, Cwd: "/home/me/.persona/assistant", LastText: errText, TurnError: errText,
	})

	ctx2, cancel2 := context.WithCancel(context.Background())
	t.Cleanup(cancel2)
	second := newServiceOn(t, n, st)
	second.schedule().SetTurnPoll(20 * time.Millisecond)
	second.runRetry = time.Hour
	go second.Run(ctx2)

	waitFor(t, "upgraded watcher to record the session error without delivery_unknown", func() bool {
		_, runs := scheduleState(second)
		return len(runs) == 1 && runs[0].ID == runID && runs[0].Status == schedule.RunFailed &&
			runs[0].Error == errText && !runs[0].DeliveryUnknown
	})
	waitFor(t, "upgraded watcher to clear delayed_waits", func() bool {
		doc, err := second.schedule().ReadDelayedWaits(context.Background())
		return err == nil && len(doc.Waits) == 0
	})
	if got := n.sent(); got != 0 {
		t.Fatalf("already-recorded dispatch was resent %d times, want 0", got)
	}
}

func TestRecoveredExpiredDispatchWatchRecordsUnknownOutcome(t *testing.T) {
	st := withDelayedWaitCAS(&memStore{})
	n := readyHub()
	first := newServiceOn(t, n, st)
	now := time.Now().UTC()
	startedAt := now.Add(-schedule.RoundTTL - time.Minute)
	task := schedule.Task{ID: "expired_watch", Title: "Nightly check", Prompt: "Check", Repeat: schedule.RepeatInterval,
		EveryMinutes: 60, At: now.Add(time.Hour), Enabled: true, LastRun: startedAt}
	saveTasksForDispatchTest(t, first, task)
	run := schedule.ScheduleRun{ID: "run_expired_watch", Kind: task.Kind(), RefID: task.ID, Title: task.Title,
		Due: startedAt, At: startedAt, Status: schedule.RunOK, MachineID: "server", SessionID: "s1", Of: startedAt}
	first.schedule().RecordRun(run)
	w := schedule.NewScheduledDispatchWait(task, run.Due, startedAt, startedAt)
	w.Claim = "interrupted"
	w.Dispatch.SetWatching(run, "Example computer", "", false, "", 0)
	if err := first.schedule().PersistScheduledDispatches(context.Background(), []schedule.DelayedWait{w}); err != nil {
		t.Fatal(err)
	}

	second := newServiceOn(t, n, st)
	if !second.schedule().RestoreDelayedWaits(context.Background()) {
		t.Fatal("expired watcher recovery failed")
	}
	_, runs := scheduleState(second)
	if len(runs) != 1 || runs[0].ID != run.ID || runs[0].Status != schedule.RunFailed || runs[0].Error == "" {
		t.Fatalf("expired recovered watch left the run falsely successful: %+v", runs)
	}
	pushes := n.pushed()
	if len(pushes) == 0 || pushes[len(pushes)-1].Body != runs[0].Error {
		t.Fatalf("expired recovered watch did not alert the owner: %+v", pushes)
	}
	doc, err := second.schedule().ReadDelayedWaits(context.Background())
	if err != nil || len(doc.Waits) != 0 {
		t.Fatalf("settled expired watch remains durable: %+v, err=%v", doc.Waits, err)
	}
	if got := n.sent(); got != 0 {
		t.Fatalf("expired watch replayed the task %d times", got)
	}
}

func TestRunDueSurvivesRestartAndPreservesStateDraft(t *testing.T) {
	st := withDelayedWaitCAS(&memStore{})
	n := readyHub()
	n.setSessions("server", proto.Session{
		MachineID: "server", SessionID: "s1", Status: proto.StatusWorking, State: proto.StateWorking,
		Assistant: true, Cwd: "/home/me/.persona/assistant",
	})
	first := newServiceOn(t, n, st)
	first.schedule().SetTurnPoll(20 * time.Millisecond)
	first.runRetry = time.Hour
	ctx1, cancel1 := context.WithCancel(context.Background())
	t.Cleanup(cancel1)
	first.running.Store(&ctx1)

	now := time.Now().UTC()
	due := now.Add(-time.Minute)
	task := schedule.Task{
		ID: "restart_state", Title: "Nightly summary", Prompt: "Collect updates.",
		Repeat: schedule.RepeatInterval, EveryMinutes: 60, At: due, Enabled: true,
	}
	saveTasksForDispatchTest(t, first, task)

	first.schedule().RunDue(ctx1, now)
	first.schedule().SchedState().Inflight.Wait()
	prompt := n.lastSend(t)["text"].(string)
	key := extractRunKey(t, prompt)
	pItem := proto.Item{ID: "u-run", Role: "user", Kind: proto.KindText, Text: prompt, Source: schedule.TaskMessageSource(task)}
	pendingTool := proto.Item{ID: "tu-1", Role: "assistant", Kind: proto.KindToolUse, ToolName: "Bash", ToolUseID: "t1"}
	n.setItems(pItem, pendingTool)

	waitFor(t, "dispatched run to persist state_run_key in delayed_waits", func() bool {
		doc, err := first.schedule().ReadDelayedWaits(context.Background())
		return err == nil && len(doc.Waits) == 1 && doc.Waits[0].Dispatch != nil &&
			doc.Waits[0].Dispatch.RunID != "" && doc.Waits[0].Dispatch.StateRunKey == key
	})

	// Manager 1 shuts down while tool_use is still running and cached status lags at StatusDone.
	cancel1()
	n.setSessions("server", proto.Session{
		MachineID: "server", SessionID: "s1", Status: proto.StatusDone, State: proto.StateIdle,
		Assistant: true, Cwd: "/home/me/.persona/assistant",
	})

	// Manager 2 boots: must restore the state draft and keep waiting while tool_use is pending.
	ctx2, cancel2 := context.WithCancel(context.Background())
	t.Cleanup(cancel2)
	second := newServiceOn(t, n, st)
	second.schedule().SetTurnPoll(20 * time.Millisecond)
	second.runRetry = time.Hour
	go second.Run(ctx2)

	waitFor(t, "rebuilt watcher to restore state draft", func() bool {
		second.schedule().SchedState().Mu.Lock()
		_, ok := second.schedule().SchedState().StateDrafts[key]
		second.schedule().SchedState().Mu.Unlock()
		return ok
	})

	// Hold past multiple idle polls while tool_use is still the last item; draft must stay open.
	from := n.callCount()
	waitFor(t, "rebuilt watcher to poll past multiple idle ticks while tool_use is pending", func() bool {
		return n.callCount() >= from+6
	})
	if _, err := second.runTool(context.Background(), "server", "s1", "schedule_state_set", mergedRunArgs(key, "saved-after-restart")); err != nil {
		t.Fatalf("schedule_state_set failed after manager restart: %v", err)
	}

	// Complete the turn; Manager 2 must commit the state note and clear delayed_waits.
	n.setItems(
		pItem,
		pendingTool,
		proto.Item{ID: "tr-1", Role: "user", Kind: proto.KindToolResult, ToolUseID: "t1", Text: "ok"},
		proto.Item{ID: "a-1", Role: "assistant", Kind: proto.KindText, Text: "Summary finished."},
		turnDurationItem(),
	)
	waitFor(t, "rebuilt watcher to commit staged state note", func() bool {
		got, ok := taskByID(second, task.ID)
		return ok && got.StateNote != nil && got.StateNote.Text == "saved-after-restart" && got.StateNote.Revision == 1
	})
	waitFor(t, "rebuilt watcher to clear delayed_waits", func() bool {
		doc, err := second.schedule().ReadDelayedWaits(context.Background())
		return err == nil && len(doc.Waits) == 0
	})
}

func TestRunDueRestartSkipsStateDraftWhenRevisionAdvanced(t *testing.T) {
	st := withDelayedWaitCAS(&memStore{})
	n := readyHub()
	n.setSessions("server", proto.Session{
		MachineID: "server", SessionID: "s1", Status: proto.StatusWorking, State: proto.StateWorking,
		Assistant: true, Cwd: "/home/me/.persona/assistant",
	})
	first := newServiceOn(t, n, st)
	first.schedule().SetTurnPoll(20 * time.Millisecond)
	first.runRetry = time.Hour
	ctx1, cancel1 := context.WithCancel(context.Background())
	t.Cleanup(cancel1)
	first.running.Store(&ctx1)

	now := time.Now().UTC()
	due := now.Add(-time.Minute)
	task := schedule.Task{
		ID: "restart_rev", Title: "Patrol", Prompt: "Check status.",
		Repeat: schedule.RepeatInterval, EveryMinutes: 60, At: due, Enabled: true,
	}
	saveTasksForDispatchTest(t, first, task)

	first.schedule().RunDue(ctx1, now)
	first.schedule().SchedState().Inflight.Wait()
	prompt := n.lastSend(t)["text"].(string)
	key := extractRunKey(t, prompt)
	pItem := proto.Item{ID: "u-run", Role: "user", Kind: proto.KindText, Text: prompt, Source: schedule.TaskMessageSource(task)}
	n.setItems(pItem)

	waitFor(t, "dispatched run to persist state_run_key", func() bool {
		doc, err := first.schedule().ReadDelayedWaits(context.Background())
		return err == nil && len(doc.Waits) == 1 && doc.Waits[0].Dispatch != nil && doc.Waits[0].Dispatch.StateRunKey == key
	})
	cancel1()

	// Manually advance the task's state revision while manager is down.
	sc, err := first.schedule().LockedSchedule(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	tasks := slices.Clone(sc.Tasks)
	tasks[0].StateNote = schedule.NextTaskState(tasks[0].StateNote, "manual-edit", now)
	if err := first.schedule().SaveLocked(sc, tasks); err != nil {
		sc.Mu.Unlock()
		t.Fatal(err)
	}
	sc.Mu.Unlock()

	ctx2, cancel2 := context.WithCancel(context.Background())
	t.Cleanup(cancel2)
	second := newServiceOn(t, n, st)
	second.schedule().SetTurnPoll(20 * time.Millisecond)
	second.runRetry = time.Hour
	go second.Run(ctx2)

	// Wait for recovery to launch the watcher, then confirm the stale run key is NOT reopened.
	from := n.callCount()
	waitFor(t, "rebuilt watcher to begin polling after restart", func() bool {
		return n.callCount() >= from+2
	})
	if _, err := second.runTool(context.Background(), "server", "s1", "schedule_state_set", mergedRunArgs(key, "stale-overwrite")); err == nil || !strings.Contains(err.Error(), "no longer accepting state") {
		t.Fatalf("stale run key accepted after state revision changed: %v", err)
	}
	// Finish turn so goroutine exits cleanly.
	n.setItems(pItem, proto.Item{ID: "a-done", Role: "assistant", Kind: proto.KindText, Text: "Done."}, turnDurationItem())
	n.setSessions("server", proto.Session{
		MachineID: "server", SessionID: "s1", Status: proto.StatusDone, State: proto.StateIdle,
		Assistant: true, Cwd: "/home/me/.persona/assistant",
	})
	waitFor(t, "rebuilt watcher to clear delayed_waits", func() bool {
		doc, err := second.schedule().ReadDelayedWaits(context.Background())
		return err == nil && len(doc.Waits) == 0
	})
	if got, _ := taskByID(second, task.ID); got.StateNote == nil || got.StateNote.Text != "manual-edit" || got.StateNote.Revision != 1 {
		t.Fatalf("manual state note was overwritten: %+v", got.StateNote)
	}
}
