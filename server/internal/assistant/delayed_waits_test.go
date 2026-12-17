//go:build !assistant_shard || assistant_schedule

package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/schedule"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

func newDelayedRetryFixture(t *testing.T, st Store) (*Service, *fakeHub, schedule.DelayedWait) {
	t.Helper()
	n := newFakeHub().withMachine()
	s := newServiceOn(t, n, st)
	noDirectionsTimers(s)
	now := time.Now()
	task := schedule.Task{ID: "p", Title: "Example", Prompt: "go", Repeat: schedule.RepeatInterval, EveryMinutes: 30,
		At: now.Add(-time.Minute), Enabled: true, MachineID: "server", CreatedBy: "assistant"}
	sc := setTasks(s, task)
	sc.Mu.Lock()
	err := s.schedule().SaveLocked(sc, sc.Tasks)
	sc.Mu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	failedAt := now.Add(-time.Hour)
	run := schedule.ScheduleRun{RefID: "p", At: failedAt, MachineID: "server", SessionID: "s1", Status: schedule.RunFailed, Error: "usage limit"}
	run.ID = s.schedule().RecordRun(run)
	waitFor(t, "the backfill's read of the to-dos", s.spaceBackfillScanIdle)
	w := schedule.DelayedWait{ID: "limit_" + run.ID, Kind: schedule.DelayedScheduledRetry, At: now.Add(-time.Second),
		Retry: &schedule.ScheduledLimitRetry{Run: run, RunOf: failedAt, MachineName: "Example computer", LimitTurn: failedAt}}
	if err := s.schedule().PersistScheduledRetry(context.Background(), w); err != nil {
		t.Fatal(err)
	}
	n.setSessions("server", proto.Session{MachineID: "server", SessionID: "s1", Assistant: true, Cwd: "/assistant",
		Status: proto.StatusDone, State: proto.StateIdle, UpdatedAt: failedAt})
	return s, n, w
}

func TestRestoredScheduledRetryKeepsDeadline(t *testing.T) {
	st := withDelayedWaitCAS(&memStore{})
	first, n, w := newDelayedRetryFixture(t, st)
	w.At = time.Now().Add(500 * time.Millisecond)
	if err := first.schedule().UpdateDelayedWaits(context.Background(), func(doc *schedule.DelayedWaitDoc) (bool, error) {
		doc.Waits[0].At = w.At
		return true, nil
	}); err != nil {
		t.Fatal(err)
	}
	second := newServiceOn(t, n, st)
	second.schedule().SetTurnPoll(10 * time.Millisecond)
	sent := make(chan map[string]any, 2)
	n.mu.Lock()
	n.onAssistantSend = func(_ *fakeHub, p map[string]any) { sent <- p }
	n.mu.Unlock()
	second.schedule().RestoreDelayedWaits(context.Background())
	doc, err := second.schedule().ReadDelayedWaits(context.Background())
	if err != nil || len(doc.Waits) != 1 || !doc.Waits[0].At.Equal(w.At) {
		t.Fatalf("restored deadline = %+v, %v; want %v", doc.Waits, err, w.At)
	}
	select {
	case p := <-sent:
		t.Fatalf("retry ran before its original deadline: %+v", p)
	case <-time.After(75 * time.Millisecond):
	}
	var retryText string
	select {
	case p := <-sent:
		retryText, _ = p["text"].(string)
	case <-time.After(2 * time.Second):
		t.Fatal("retry did not run at its original deadline")
	}
	waitFor(t, "the dispatched retry to retain its durable watcher", func() bool {
		doc, err := second.schedule().ReadDelayedWaits(context.Background())
		return err == nil && len(doc.Waits) == 1 && doc.Waits[0].Dispatch != nil && doc.Waits[0].Dispatch.RunID != ""
	})
	n.setItems(proto.Item{ID: "restored-retry-prompt", Role: "user", Kind: proto.KindText, Text: retryText},
		proto.Item{ID: "restored-retry-reply", Role: "assistant", Kind: proto.KindText, Text: "Done"}, turnDurationItem())
	n.setSessions("server", proto.Session{MachineID: "server", SessionID: "s1", Assistant: true, Cwd: "/assistant",
		Status: proto.StatusDone, State: proto.StateIdle, LastText: "Done", UpdatedAt: time.Now()})
	waitFor(t, "the completed retry to leave the backlog", func() bool {
		doc, err := second.schedule().ReadDelayedWaits(context.Background())
		return err == nil && len(doc.Waits) == 0
	})
	third := newServiceOn(t, n, st)
	third.schedule().RestoreDelayedWaits(context.Background())
	if got := n.sent(); got != 1 {
		t.Fatalf("repeated restore produced %d sends, want 1", got)
	}
}

type ambiguousSaveStore struct {
	Store
	fail bool
}

func (st *ambiguousSaveStore) CompareSetting(ctx context.Context, key string, revision int64, value any) (bool, error) {
	ok, err := st.Store.(schedule.DelayedWaitCAS).CompareSetting(ctx, key, revision, value)
	if err == nil && ok && st.fail {
		st.fail = false
		return false, errors.New("save acknowledgment lost")
	}
	return ok, err
}

func TestScheduledRetryDoesNotDispatchUnclaimedAfterAmbiguousSave(t *testing.T) {
	st := withDelayedWaitCAS(&memStore{})
	first, n, w := newDelayedRetryFixture(t, st)
	if err := st.PutSetting(context.Background(), schedule.DelayedWaitsKey, schedule.DelayedWaitDoc{}); err != nil {
		t.Fatal(err)
	}
	ambiguous := &ambiguousSaveStore{Store: st, fail: true}
	first.setStore(func() Store { return ambiguous })
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	first.schedule().RunScheduledLimitRetry(ctx, w, false)
	if got := n.sent(); got != 0 {
		t.Fatalf("an unclaimed retry dispatched %d times after an ambiguous save", got)
	}
	second := newServiceOn(t, n, st)
	second.schedule().RestoreDelayedWaits(context.Background())
	if got := n.sent(); got != 0 {
		t.Fatalf("restored retry ran before its persisted backoff: %d sends", got)
	}
	if err := second.schedule().UpdateDelayedWaits(context.Background(), func(doc *schedule.DelayedWaitDoc) (bool, error) {
		doc.Waits[0].At = time.Now().Add(-time.Second)
		return true, nil
	}); err != nil {
		t.Fatal(err)
	}
	third := newServiceOn(t, n, st)
	third.schedule().RestoreDelayedWaits(context.Background())
	waitFor(t, "the persistently saved retry to dispatch once", func() bool { return n.sent() == 1 })
}

func TestClaimedScheduledRetryRecoversUnknownWithoutResend(t *testing.T) {
	st := withDelayedWaitCAS(&memStore{})
	first, n, w := newDelayedRetryFixture(t, st)
	_, ok, err := first.schedule().ClaimDelayedWait(context.Background(), w.ID, "interrupted", time.Now())
	if err != nil || !ok {
		t.Fatalf("claim = %v, %v", ok, err)
	}
	before := len(n.pushed())
	second := newServiceOn(t, n, st)
	second.schedule().RestoreDelayedWaits(context.Background())
	if got := n.sent(); got != 0 {
		t.Fatalf("claimed retry was sent again %d times", got)
	}
	body := i18n.T(second.lang(context.Background()), "assistant-schedule.retry_unknown")
	pushes := n.pushed()
	if len(pushes) != before+1 || pushes[len(pushes)-1].Body != body {
		t.Fatalf("unknown-outcome pushes = %+v", pushes)
	}
	sc := second.schedule().LoadSchedule(context.Background())
	sc.Mu.Lock()
	found := false
	for _, run := range sc.Runs {
		if run.ID == w.Retry.Run.ID && run.Error == body {
			found = true
		}
	}
	sc.Mu.Unlock()
	if !found {
		t.Fatal("unknown outcome was not recorded in schedule history")
	}
	doc, err := second.schedule().ReadDelayedWaits(context.Background())
	if err != nil || len(doc.Waits) != 0 {
		t.Fatalf("recovered claim remains in backlog: %+v, %v", doc.Waits, err)
	}
	third := newServiceOn(t, n, st)
	third.schedule().RestoreDelayedWaits(context.Background())
	if n.sent() != 0 || len(n.pushed()) != len(pushes) {
		t.Fatal("repeated recovery resent or reported the same claim again")
	}
}

func TestDispatchedScheduledRetrySurvivesRestartUntilWatchCompletes(t *testing.T) {
	st := withDelayedWaitCAS(&memStore{})
	first, n, w := newDelayedRetryFixture(t, st)
	first.schedule().SetTurnPoll(10 * time.Millisecond)
	first.runRetry = time.Hour
	ctx1, cancel1 := context.WithCancel(context.Background())
	t.Cleanup(cancel1)
	first.running.Store(&ctx1)
	n.onAssistantSend = func(f *fakeHub, _ map[string]any) {
		f.items = []proto.Item{{ID: "retry-prompt", Role: "user", Kind: proto.KindText, Text: "go"}}
		f.sessions["server"] = []proto.Session{{MachineID: "server", SessionID: "s1", Assistant: true, Cwd: "/assistant",
			Status: proto.StatusWorking, State: proto.StateWorking, UpdatedAt: time.Now()}}
	}
	first.schedule().RunScheduledLimitRetry(ctx1, w, true)
	if got := n.sent(); got != 1 {
		t.Fatalf("retry dispatched %d times, want 1", got)
	}
	doc, err := first.schedule().ReadDelayedWaits(context.Background())
	if err != nil || len(doc.Waits) != 1 || doc.Waits[0].Dispatch == nil || doc.Waits[0].Dispatch.RunID == "" {
		t.Fatalf("dispatched retry lost its durable watcher: waits=%+v err=%v", doc.Waits, err)
	}
	retryRunID := doc.Waits[0].Dispatch.RunID

	// Abandon the first manager while the retry turn is still working. The replacement may only rebuild its watcher.
	cancel1()
	const errText = "API Error: 400 invalid_request_error: retry failed"
	n.setItems(proto.Item{ID: "retry-error", Role: "assistant", Kind: proto.KindText, Text: errText})
	n.setSessions("server", proto.Session{MachineID: "server", SessionID: "s1", Assistant: true, Cwd: "/assistant",
		Status: proto.StatusDone, State: proto.StateIdle, LastText: errText, TurnError: errText, UpdatedAt: time.Now()})
	second := newServiceOn(t, n, st)
	second.schedule().SetTurnPoll(10 * time.Millisecond)
	second.runRetry = time.Hour
	if !second.schedule().RestoreDelayedWaits(context.Background()) {
		t.Fatal("replacement manager could not restore the retry watcher")
	}
	waitFor(t, "the restored retry watcher to record the terminal error", func() bool {
		sc := second.schedule().LoadSchedule(context.Background())
		sc.Mu.Lock()
		defer sc.Mu.Unlock()
		return slices.ContainsFunc(sc.Runs, func(r schedule.ScheduleRun) bool {
			return r.ID == retryRunID && r.Retried && r.Status == schedule.RunFailed && r.Error == errText
		})
	})
	waitFor(t, "the settled retry watcher to clear its durable wait", func() bool {
		doc, err := second.schedule().ReadDelayedWaits(context.Background())
		return err == nil && len(doc.Waits) == 0
	})
	if got := n.sent(); got != 1 {
		t.Fatalf("restart replayed the retry's side effects: sends=%d, want 1", got)
	}
	third := newServiceOn(t, n, st)
	third.schedule().RestoreDelayedWaits(context.Background())
	if got := n.sent(); got != 1 {
		t.Fatalf("repeated recovery dispatched again: sends=%d, want 1", got)
	}
}

func TestRecordedScheduledRetryBeforeWatchSurvivesRestart(t *testing.T) {
	st := withDelayedWaitCAS(&memStore{})
	first, n, w := newDelayedRetryFixture(t, st)
	claimed, ok, err := first.schedule().ClaimDelayedWait(context.Background(), w.ID, "interrupted", time.Now())
	if err != nil || !ok {
		t.Fatalf("claim = %v, %v", ok, err)
	}
	startedAt := time.Now().UTC()
	d := &schedule.ScheduledRunDispatch{TaskID: "p", Kind: "routine", Repeat: schedule.RepeatInterval, Title: "Example",
		Due: startedAt.Add(-time.Minute), StartedAt: startedAt}
	if marked, err := first.schedule().MarkScheduledRetryDispatching(context.Background(), claimed.ID, claimed.Claim, d); err != nil || !marked {
		t.Fatalf("markScheduledRetryDispatching = %v, %v", marked, err)
	}
	// Crash after assistant.runs recorded the delivered retry but before delayed_waits learned its RunID.
	run := schedule.ScheduleRun{ID: "retry_recorded_before_watch", Kind: d.Kind, RefID: d.TaskID, Title: d.Title,
		Due: d.Due, At: startedAt, Status: schedule.RunOK, Retried: true, MachineID: "server", SessionID: "s1", Of: startedAt}
	first.schedule().RecordRun(run)
	const errText = "API Error: 400 invalid_request_error: recorded retry failed"
	n.setItems(proto.Item{ID: "recorded-retry-error", Role: "assistant", Kind: proto.KindText, Text: errText})
	n.setSessions("server", proto.Session{MachineID: "server", SessionID: "s1", Assistant: true, Cwd: "/assistant",
		Status: proto.StatusDone, State: proto.StateIdle, LastText: errText, TurnError: errText, UpdatedAt: startedAt})

	second := newServiceOn(t, n, st)
	second.schedule().SetTurnPoll(10 * time.Millisecond)
	second.runRetry = time.Hour
	if !second.schedule().RestoreDelayedWaits(context.Background()) {
		t.Fatal("replacement manager could not recover the recorded retry")
	}
	waitFor(t, "the upgraded retry watch to record the terminal error", func() bool {
		sc := second.schedule().LoadSchedule(context.Background())
		sc.Mu.Lock()
		defer sc.Mu.Unlock()
		return slices.ContainsFunc(sc.Runs, func(r schedule.ScheduleRun) bool {
			return r.ID == run.ID && r.Status == schedule.RunFailed && r.Error == errText
		})
	})
	waitFor(t, "the upgraded retry watch to clear its durable wait", func() bool {
		doc, err := second.schedule().ReadDelayedWaits(context.Background())
		return err == nil && len(doc.Waits) == 0
	})
	if got := n.sent(); got != 0 {
		t.Fatalf("recorded retry was sent again %d times", got)
	}
}

func TestDelayedWaitClaimIsAtomic(t *testing.T) {
	for _, tc := range []struct {
		name string
		st   func(*testing.T) Store
	}{
		{name: "shared store", st: func(*testing.T) Store { return withDelayedWaitCAS(&memStore{}) }},
		{name: "postgresql", st: func(t *testing.T) Store { return taskRecoveryDatabase(t) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			st := tc.st(t)
			first := newServiceOn(t, newFakeHub(), st)
			second := newServiceOn(t, newFakeHub(), st)
			w := schedule.DelayedWait{ID: "limit_once", Kind: schedule.DelayedScheduledRetry, At: time.Now().Add(-time.Second),
				Retry: &schedule.ScheduledLimitRetry{}}
			if err := first.schedule().PersistScheduledRetry(context.Background(), w); err != nil {
				t.Fatal(err)
			}
			start := make(chan struct{})
			type result struct {
				ok  bool
				err error
			}
			results := make(chan result, 2)
			for _, tc := range []struct {
				s     *Service
				token string
			}{{first, "first"}, {second, "second"}} {
				go func() {
					<-start
					_, ok, err := tc.s.schedule().ClaimDelayedWait(context.Background(), w.ID, tc.token, time.Now())
					results <- result{ok: ok, err: err}
				}()
			}
			close(start)
			claims := 0
			for range 2 {
				r := <-results
				if r.err != nil {
					t.Fatal(r.err)
				}
				if r.ok {
					claims++
				}
			}
			if claims != 1 {
				t.Fatalf("%d managers claimed one retry, want exactly one", claims)
			}
		})
	}
}

func TestRestoredScheduledRetryCancellation(t *testing.T) {
	for _, tc := range []struct {
		name   string
		cancel func(*Service, *fakeHub, schedule.DelayedWait)
	}{
		{name: "deleted", cancel: func(s *Service, _ *fakeHub, _ schedule.DelayedWait) { setTasks(s) }},
		{name: "disabled", cancel: func(s *Service, _ *fakeHub, _ schedule.DelayedWait) {
			setTasks(s, schedule.Task{ID: "p", Repeat: schedule.RepeatInterval, EveryMinutes: 30, Enabled: false})
		}},
		{name: "moved one-shot", cancel: func(s *Service, _ *fakeHub, _ schedule.DelayedWait) {
			setTasks(s, schedule.Task{ID: "p", Repeat: schedule.RepeatOnce, At: time.Now().Add(time.Hour), Enabled: true})
		}},
		{name: "later run", cancel: func(s *Service, _ *fakeHub, w schedule.DelayedWait) {
			s.schedule().RecordRun(schedule.ScheduleRun{RefID: "p", At: w.Retry.Run.At.Add(time.Minute), MachineID: "server", SessionID: "s1", Status: schedule.RunOK})
		}},
		{name: "advanced conversation", cancel: func(_ *Service, n *fakeHub, _ schedule.DelayedWait) {
			n.setSessions("server", proto.Session{MachineID: "server", SessionID: "s1", Status: proto.StatusDone,
				State: proto.StateIdle, UpdatedAt: time.Now()})
		}},
		{name: "working conversation", cancel: func(_ *Service, n *fakeHub, _ schedule.DelayedWait) {
			n.setSessions("server", proto.Session{MachineID: "server", SessionID: "s1", Status: proto.StatusWorking,
				State: proto.StateWorking, UpdatedAt: time.Now()})
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, n, w := newDelayedRetryFixture(t, withDelayedWaitCAS(&memStore{}))
			tc.cancel(s, n, w)
			s.schedule().RunScheduledLimitRetry(context.Background(), w, true)
			if got := n.sent(); got != 0 {
				t.Fatalf("cancelled retry sent %d times", got)
			}
			doc, err := s.schedule().ReadDelayedWaits(context.Background())
			if err != nil || len(doc.Waits) != 0 {
				t.Fatalf("cancelled wait remains: %+v, %v", doc.Waits, err)
			}
		})
	}
}

type compareGateStore struct {
	Store
	calls  int
	before func(int) error
}

func (st *compareGateStore) CompareSetting(ctx context.Context, key string, revision int64, value any) (bool, error) {
	st.calls++
	if st.before != nil {
		if err := st.before(st.calls); err != nil {
			return false, err
		}
	}
	return st.Store.(schedule.DelayedWaitCAS).CompareSetting(ctx, key, revision, value)
}

func TestScheduledRetryRechecksCancellationAfterClaim(t *testing.T) {
	st := withDelayedWaitCAS(&memStore{})
	s, n, w := newDelayedRetryFixture(t, st)
	started := make(chan struct{})
	release := make(chan struct{})
	gate := &compareGateStore{Store: st}
	gate.before = func(call int) error {
		if call == 1 {
			close(started)
			<-release
		}
		return nil
	}
	s.setStore(func() Store { return gate })
	done := make(chan struct{})
	go func() {
		defer close(done)
		s.schedule().RunScheduledLimitRetry(context.Background(), w, true)
	}()
	<-started
	setTasks(s, schedule.Task{ID: "p", Repeat: schedule.RepeatInterval, EveryMinutes: 30, Enabled: false})
	close(release)
	<-done
	if got := n.sent(); got != 0 {
		t.Fatalf("task disabled during the claim was dispatched %d times", got)
	}
}

func TestScheduledRetryStopBeforeClaimKeepsPending(t *testing.T) {
	s, n, w := newDelayedRetryFixture(t, withDelayedWaitCAS(&memStore{}))
	s.stopping.Store(true)
	s.schedule().RunScheduledLimitRetry(context.Background(), w, true)
	doc, err := s.schedule().ReadDelayedWaits(context.Background())
	if err != nil || len(doc.Waits) != 1 || doc.Waits[0].Claim != "" || n.sent() != 0 {
		t.Fatalf("stopping before claim consumed the retry: waits=%+v err=%v sends=%d", doc.Waits, err, n.sent())
	}
}

func TestScheduledRetryStopAfterClaimReleasesWithoutSending(t *testing.T) {
	for _, mode := range []string{"stopping", "context canceled", "release failed"} {
		t.Run(mode, func(t *testing.T) {
			st := withDelayedWaitCAS(&memStore{})
			s, n, w := newDelayedRetryFixture(t, st)
			claimed, ok, err := s.schedule().ClaimDelayedWait(context.Background(), w.ID, "interrupted", time.Now())
			if err != nil || !ok {
				t.Fatalf("claim = %v, %v", ok, err)
			}
			cur, _ := taskByID(s, "p")
			ctx := context.Background()
			switch mode {
			case "stopping":
				s.stopping.Store(true)
			case "context canceled":
				var cancel context.CancelFunc
				ctx, cancel = context.WithCancel(ctx)
				cancel()
			case "release failed":
				gate := &compareGateStore{Store: st, before: func(int) error { return errors.New("release failed") }}
				s.setStore(func() Store { return gate })
				s.stopping.Store(true)
			}
			s.schedule().DispatchScheduledLimitRetry(ctx, cur, claimed)
			doc, err := s.schedule().ReadDelayedWaits(context.Background())
			wantClaim := mode == "release failed"
			gotClaim := len(doc.Waits) == 1 && doc.Waits[0].Claim == claimed.Claim
			if err != nil || len(doc.Waits) != 1 || gotClaim != wantClaim ||
				!doc.Waits[0].At.Equal(claimed.At) || n.sent() != 0 {
				t.Fatalf("stopped retry wait = %+v err=%v sends=%d; retained claim %v, want %v", doc.Waits, err, n.sent(),
					gotClaim, wantClaim)
			}
			if mode == "release failed" {
				second := newServiceOn(t, n, st)
				second.schedule().RestoreDelayedWaits(context.Background())
				doc, err = second.schedule().ReadDelayedWaits(context.Background())
				if err != nil || len(doc.Waits) != 0 || n.sent() != 0 {
					t.Fatalf("release failure did not retain conservative recovery: waits=%+v err=%v sends=%d", doc.Waits, err, n.sent())
				}
			} else {
				n.onAssistantSend = func(f *fakeHub, p map[string]any) {
					retryText, _ := p["text"].(string)
					f.items = []proto.Item{{ID: "stop-retry-prompt", Role: "user", Kind: proto.KindText, Text: retryText},
						{ID: "stop-retry-reply", Role: "assistant", Kind: proto.KindText, Text: "Done"}, turnDurationItem()}
					f.sessions["server"] = []proto.Session{{MachineID: "server", SessionID: "s1", Assistant: true,
						Status: proto.StatusDone, State: proto.StateIdle, LastText: "Done", UpdatedAt: time.Now()}}
				}
				second := newServiceOn(t, n, st)
				second.schedule().SetTurnPoll(10 * time.Millisecond)
				second.schedule().RestoreDelayedWaits(context.Background())
				waitFor(t, "the successor to execute the released retry once", func() bool {
					doc, err := second.schedule().ReadDelayedWaits(context.Background())
					return err == nil && len(doc.Waits) == 0
				})
				if n.sent() != 1 {
					t.Fatalf("successor dispatched %d retries, want 1", n.sent())
				}
			}
		})
	}
}

func TestScheduledRetryRearmsWhenSessionReadFails(t *testing.T) {
	first, n, w := newDelayedRetryFixture(t, withDelayedWaitCAS(&memStore{}))
	n.answerNode(DeviceSessionGet, func(string, json.RawMessage) (any, error) { return nil, errors.New("offline") })
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	first.schedule().RunScheduledLimitRetry(ctx, w, true)
	if got := n.sent(); got != 0 {
		t.Fatalf("session-read failure allowed %d stale dispatches", got)
	}
	doc, err := first.schedule().ReadDelayedWaits(context.Background())
	if err != nil || len(doc.Waits) != 1 {
		t.Fatalf("session-read failure did not retain the wait: %+v, %v", doc.Waits, err)
	}
}

func TestReceiptRecheckNewGenerationSupersedesPending(t *testing.T) {
	now := time.Now()
	first, f, st, _ := newReceiptWaitFixture(t, now.Add(-2*time.Second))
	id := onlyTodo(first).ID
	first.todos.mu.Lock()
	reopened := now
	first.todos.todos[id].ReopenedAt = &reopened
	first.todos.mu.Unlock()
	newer := first.newReceiptRecheck(context.Background(), "box", "s1", now.Add(-time.Second))
	selected, arm, err := first.schedule().PersistReceiptRecheck(context.Background(), newer)
	if err != nil || !arm {
		t.Fatalf("persist reopened recheck = %v, %v", arm, err)
	}
	doc, err := first.schedule().ReadDelayedWaits(context.Background())
	if err != nil || len(doc.Waits) != 1 || doc.Waits[0].ID != selected.ID {
		t.Fatalf("reopened recheck did not supersede its old generation: %+v, %v", doc.Waits, err)
	}
	second := newServiceOn(t, f, st)
	copyReceiptFixtureTasks(first, second)
	second.schedule().RestoreDelayedWaits(context.Background())
	waitFor(t, "the reopened task's receipt", func() bool {
		return strings.Count(feedKinds(second, "conv1"), "receipt") == 1
	})
}

func TestReceiptRecheckNewGenerationReplacesLocalTimer(t *testing.T) {
	oldAt := time.Now().Add(150 * time.Millisecond)
	first, _, _, _ := newReceiptWaitFixture(t, oldAt)
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	first.running.Store(&ctx)
	first.taskTurnEndedAfter(ctx, "box", "s1", oldAt)
	id := onlyTodo(first).ID
	first.todos.mu.Lock()
	reopened := time.Now()
	first.todos.todos[id].ReopenedAt = &reopened
	first.todos.mu.Unlock()
	first.taskTurnEndedAfter(ctx, "box", "s1", oldAt.Add(150*time.Millisecond))
	waitFor(t, "the new generation's local recheck timer", func() bool {
		return strings.Count(feedKinds(first, "conv1"), "receipt") == 1
	})
}

// failOnePut is st whose first write of key fails.
func failOnePut(st Store, key string) *storeOver {
	failed := false
	return &storeOver{Store: st, putSetting: func(ctx context.Context, k string, value any) error {
		if k == key && !failed {
			failed = true
			return errors.New("run history write failed")
		}
		return st.PutSetting(ctx, k, value)
	}}
}

func TestUnknownRetryOutcomeRetriesFailedRunSave(t *testing.T) {
	st := withDelayedWaitCAS(&memStore{})
	first, n, w := newDelayedRetryFixture(t, st)
	if _, ok, err := first.schedule().ClaimDelayedWait(context.Background(), w.ID, "interrupted", time.Now()); err != nil || !ok {
		t.Fatalf("claim = %v, %v", ok, err)
	}
	failedWrite := failOnePut(st, schedule.RunsKey)
	second := newServiceOn(t, n, failedWrite)
	second.schedule().RestoreDelayedWaits(context.Background())
	doc, err := second.schedule().ReadDelayedWaits(context.Background())
	if err != nil || len(doc.Waits) != 1 || !doc.Waits[0].Unknown {
		t.Fatalf("unknown wait was dropped after its history write failed: %+v, %v", doc.Waits, err)
	}
	before := len(n.pushed())
	third := newServiceOn(t, n, st)
	third.schedule().RestoreDelayedWaits(context.Background())
	waitFor(t, "the unknown outcome to be recorded and cleared", func() bool {
		doc, err := third.schedule().ReadDelayedWaits(context.Background())
		return err == nil && len(doc.Waits) == 0
	})
	if n.sent() != 0 || len(n.pushed()) != before+1 {
		t.Fatalf("recovery resent or failed to report the unknown outcome: sends=%d pushes=%d", n.sent(), len(n.pushed()))
	}
}

func TestUnknownRetryOutcomeSurvivesHistoryTruncation(t *testing.T) {
	st := withDelayedWaitCAS(&memStore{})
	first, n, w := newDelayedRetryFixture(t, st)
	if _, ok, err := first.schedule().ClaimDelayedWait(context.Background(), w.ID, "interrupted", time.Now()); err != nil || !ok {
		t.Fatalf("claim = %v, %v", ok, err)
	}
	sc := first.schedule().LoadSchedule(context.Background())
	sc.Mu.Lock()
	sc.Runs = nil
	err := st.PutSetting(context.Background(), schedule.RunsKey, sc.Runs)
	sc.Mu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	second := newServiceOn(t, n, st)
	second.schedule().RestoreDelayedWaits(context.Background())
	doc, err := second.schedule().ReadDelayedWaits(context.Background())
	if err != nil || len(doc.Waits) != 0 {
		t.Fatalf("unknown outcome was not recovered after history truncation: %+v, %v", doc.Waits, err)
	}
	sc = second.schedule().LoadSchedule(context.Background())
	sc.Mu.Lock()
	defer sc.Mu.Unlock()
	if len(sc.Runs) != 1 || sc.Runs[0].ID != w.Retry.Run.ID || n.sent() != 0 {
		t.Fatalf("unknown history = %+v, sends=%d", sc.Runs, n.sent())
	}
}

type releaseSessionsHub struct {
	Hub     Hub
	once    sync.Once
	read    chan struct{}
	release chan struct{}
	limited proto.Session
}

func (h *releaseSessionsHub) deviceCall(ctx context.Context, p DeviceCall) (json.RawMessage, error) {
	if p.Method == DeviceSessionsList {
		h.once.Do(func() {
			close(h.read)
			<-h.release
		})
		return json.Marshal(map[string]any{"sessions": []proto.Session{h.limited}})
	}
	return h.Hub.DeviceCall(ctx, p)
}

func TestPartialRestoreDoesNotRequeueLiveReceiptClaim(t *testing.T) {
	st := withDelayedWaitCAS(planUpdateStore{&planMemStore{memStore: &memStore{}, plans: map[string]db.TaskPlanRow{}}})
	firstReceipt, f, st, receiptWait := newReceiptWaitFixtureOn(t, st, time.Now().Add(-time.Second))
	scheduled, _, retryWait := newDelayedRetryFixture(t, st)
	if _, ok, err := scheduled.schedule().ClaimDelayedWait(context.Background(), retryWait.ID, "scheduled-crash", time.Now()); err != nil || !ok {
		t.Fatalf("scheduled claim = %v, %v", ok, err)
	}
	firstClaim := make(chan string, 1)
	unknownFailed := false
	receiptClaims := 0
	valueGate := &compareValueGate{Store: st}
	valueGate.before = func(doc schedule.DelayedWaitDoc) error {
		for _, w := range doc.Waits {
			if w.Kind == schedule.DelayedScheduledRetry && w.Unknown && !unknownFailed {
				unknownFailed = true
				return errors.New("scheduled recovery CAS failed")
			}
			if w.Kind == schedule.DelayedReceiptRecheck && w.Claim != "" {
				receiptClaims++
				if receiptClaims == 1 {
					firstClaim <- w.Claim
				}
			}
		}
		return nil
	}
	second := newServiceOn(t, f, valueGate)
	copyReceiptFixtureTasks(firstReceipt, second)
	limited := limitTurn("s1", time.Now().Add(time.Hour), true)
	limited.MachineID, limited.Agent, limited.UpdatedAt = "box", "claude", time.Now()
	hub := &releaseSessionsHub{Hub: f, read: make(chan struct{}), release: make(chan struct{}), limited: limited}
	second.hub = &hubOver{Hub: f, deviceCall: hub.deviceCall}
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	second.running.Store(&ctx)
	var resumeOnce sync.Once
	resume := func() { resumeOnce.Do(func() { close(hub.release) }) }
	t.Cleanup(resume)
	if second.schedule().RestoreDelayedWaits(ctx) {
		t.Fatal("the injected scheduled recovery failure unexpectedly succeeded")
	}
	liveToken := <-firstClaim
	select {
	case <-hub.read:
	case <-time.After(2 * time.Second):
		t.Fatal("the live receipt handler did not reach settlement")
	}
	second.schedule().RestoreDelayedWaits(ctx)
	doc, err := second.schedule().ReadDelayedWaits(context.Background())
	if err != nil || len(doc.Waits) == 0 {
		t.Fatalf("live receipt wait disappeared: %+v, %v", doc.Waits, err)
	}
	var current schedule.DelayedWait
	for _, w := range doc.Waits {
		if w.ID == receiptWait.ID {
			current = w
		}
	}
	if current.Claim != liveToken {
		t.Fatalf("partial restore replaced the live receipt claim %q with %q", liveToken, current.Claim)
	}
	resume()
	waitFor(t, "the settled receipt's successor", func() bool {
		doc, err := second.schedule().ReadDelayedWaits(context.Background())
		if err != nil {
			return false
		}
		for _, w := range doc.Waits {
			if w.ID == receiptWait.ID {
				return false
			}
		}
		return true
	})
}

func newReceiptWaitFixtureOn(t *testing.T, st Store, at time.Time) (*Service, *fakeHub, Store, schedule.DelayedWait) {
	t.Helper()
	first, f := newTaskServiceOn(t, st)
	startedTask(t, first, f)
	first.taskWorking(context.Background(), "box", "s1", startRow{})
	f.judge = `{"verdict":"done","reason":"Delivery verified"}`
	f.setItems(proto.Item{ID: "answer-1", Kind: proto.KindText, Role: "assistant", Text: "Delivery verified", TS: time.Now()})
	f.setSessions("box", proto.Session{MachineID: "box", SessionID: "s1", Agent: "codex", Status: proto.StatusDone,
		State: proto.StateIdle, LastText: "Delivery verified", UpdatedAt: time.Now(), Rev: 1})
	w := first.newReceiptRecheck(context.Background(), "box", "s1", at)
	selected, arm, err := first.schedule().PersistReceiptRecheck(context.Background(), w)
	if err != nil || !arm {
		t.Fatalf("persist receipt recheck = %v, %v", arm, err)
	}
	return first, f, st, selected
}

type compareValueGate struct {
	Store
	before func(schedule.DelayedWaitDoc) error
}

func (st *compareValueGate) CompareSetting(ctx context.Context, key string, revision int64, value any) (bool, error) {
	if st.before != nil {
		if err := st.before(*value.(*schedule.DelayedWaitDoc)); err != nil {
			return false, err
		}
	}
	return st.Store.(schedule.DelayedWaitCAS).CompareSetting(ctx, key, revision, value)
}

func TestDelayedWaitsRecoveryLoopRetriesStoreFailure(t *testing.T) {
	st := withDelayedWaitCAS(&memStore{})
	_, n, _ := newDelayedRetryFixture(t, st)
	failed, fail := make(chan struct{}), true
	second := newServiceOn(t, n, &storeOver{Store: st, setting: func(ctx context.Context, key string, out any) (bool, error) {
		if key == schedule.DelayedWaitsKey && fail {
			fail = false
			close(failed)
			return false, errors.New("database unavailable")
		}
		return st.Setting(ctx, key, out)
	}})
	setTasks(second, schedule.Task{ID: "p", Prompt: "go", Repeat: schedule.RepeatInterval, EveryMinutes: 30,
		At: time.Now().Add(time.Hour), Enabled: true, MachineID: "server"})
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	go second.Run(ctx)
	<-failed
	waitFor(t, "the restored retry after the store recovers", func() bool { return n.sent() == 1 })
}

func TestReceiptRecheckRetriesReleaseFailure(t *testing.T) {
	first, f, st, w := newReceiptWaitFixture(t, time.Now().Add(-time.Second))
	gate := &compareGateStore{Store: st}
	gate.before = func(call int) error {
		if call == 2 {
			return errors.New("release failed")
		}
		return nil
	}
	attempts, backoff, maximum := agentReachAttempts, agentReachBackoff, agentReachMax
	agentReachAttempts, agentReachBackoff, agentReachMax = 1, time.Millisecond, 50*time.Millisecond
	t.Cleanup(func() { agentReachAttempts, agentReachBackoff, agentReachMax = attempts, backoff, maximum })
	second := newServiceOn(t, f, gate)
	second.schedule().SchedState().RecoveryWait = 10 * time.Millisecond // the failed release's retry: 1 s (pinned in the component) shortened
	copyReceiptFixtureTasks(first, second)
	f.mu.Lock()
	f.sessionsFail["box"] = 100
	f.mu.Unlock()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	second.running.Store(&ctx)
	second.runReceiptRecheck(ctx, w, true)
	waitFor(t, "the claimed recheck to become pending after the release recovers", func() bool {
		doc, err := second.schedule().ReadDelayedWaits(context.Background())
		return err == nil && len(doc.Waits) == 1 && doc.Waits[0].Claim == ""
	})
}

func TestScheduledRetryRearmPersistsBackoffDeadline(t *testing.T) {
	st := withDelayedWaitCAS(&memStore{})
	first, n, w := newDelayedRetryFixture(t, st)
	n.answerNode(DeviceSessionGet, func(string, json.RawMessage) (any, error) { return nil, errors.New("offline") })
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	first.schedule().RunScheduledLimitRetry(ctx, w, true)
	doc, err := first.schedule().ReadDelayedWaits(context.Background())
	if err != nil || len(doc.Waits) != 1 || !doc.Waits[0].At.After(w.At) {
		t.Fatalf("rearm did not persist its backoff deadline: %+v, %v", doc.Waits, err)
	}
	n.mu.Lock()
	delete(n.nodes, DeviceSessionGet)
	n.mu.Unlock()
	second := newServiceOn(t, n, st)
	second.schedule().RestoreDelayedWaits(context.Background())
	select {
	case <-time.After(75 * time.Millisecond):
	}
	if got := n.sent(); got != 0 {
		t.Fatalf("restored retry ran before its backoff: %d sends", got)
	}
	if err := second.schedule().UpdateDelayedWaits(context.Background(), func(doc *schedule.DelayedWaitDoc) (bool, error) {
		doc.Waits[0].At = time.Now().Add(-time.Second)
		return true, nil
	}); err != nil {
		t.Fatal(err)
	}
	third := newServiceOn(t, n, st)
	third.schedule().RestoreDelayedWaits(context.Background())
	waitFor(t, "the retry after its backoff expires", func() bool { return n.sent() == 1 })
}

func TestScheduledRetryCancellationIsSerializedWithClaim(t *testing.T) {
	st := withDelayedWaitCAS(&memStore{})
	first, n, w := newDelayedRetryFixture(t, st)
	setTasks(first, schedule.Task{ID: "p", Repeat: schedule.RepeatInterval, EveryMinutes: 30, Enabled: false})
	gate := &compareGateStore{Store: st}
	gate.before = func(int) error {
		setTasks(first, schedule.Task{ID: "p", Title: "Example", Prompt: "go", Repeat: schedule.RepeatInterval, EveryMinutes: 30,
			At: time.Now().Add(time.Hour), Enabled: true, MachineID: "server"})
		return nil
	}
	first.setStore(func() Store { return gate })
	first.schedule().RunScheduledLimitRetry(context.Background(), w, true)
	second := newServiceOn(t, n, st)
	second.schedule().RunScheduledLimitRetry(context.Background(), w, true)
	if got := n.sent(); got != 1 {
		t.Fatalf("an unclaimed cancellation deleted the wait another manager needed: %d sends", got)
	}
}

func TestReceiptRecheckClaimErrorReplacesOlderTimer(t *testing.T) {
	first, f, st, w := newReceiptWaitFixture(t, time.Now().Add(-time.Second))
	gate := &compareGateStore{Store: st}
	gate.before = func(call int) error {
		if call == 1 {
			return errors.New("claim store unavailable")
		}
		return nil
	}
	second := newServiceOn(t, f, gate)
	copyReceiptFixtureTasks(first, second)
	ref := SessionRef{MachineID: "box", SessionID: "s1"}
	second.tasks.mu.Lock()
	second.tasks.limitLooks = map[SessionRef]time.Time{ref: time.Now().Add(-time.Hour)}
	second.tasks.mu.Unlock()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	second.running.Store(&ctx)
	second.runReceiptRecheck(ctx, w, true)
	doc, err := second.schedule().ReadDelayedWaits(context.Background())
	if err != nil || len(doc.Waits) != 1 || !doc.Waits[0].At.After(w.At) {
		t.Fatalf("claim error did not persist the retry deadline: %+v, %v", doc.Waits, err)
	}
	second.tasks.mu.Lock()
	localAt := second.tasks.limitLooks[ref]
	second.tasks.mu.Unlock()
	if !localAt.Equal(doc.Waits[0].At) {
		t.Fatalf("older map entry suppressed the rearm: local=%v durable=%v", localAt, doc.Waits[0].At)
	}
	if err := second.schedule().UpdateDelayedWaits(context.Background(), func(doc *schedule.DelayedWaitDoc) (bool, error) {
		doc.Waits[0].At = time.Now().Add(-time.Second)
		return true, nil
	}); err != nil {
		t.Fatal(err)
	}
	doc, err = second.schedule().ReadDelayedWaits(context.Background())
	if err != nil || len(doc.Waits) != 1 {
		t.Fatal(err)
	}
	second.armReceiptRecheck(doc.Waits[0], true)
	waitFor(t, "the receipt after the claim store recovers", func() bool {
		return strings.Count(feedKinds(second, "conv1"), "receipt") == 1
	})
}

func newReceiptWaitFixture(t *testing.T, at time.Time) (*Service, *fakeHub, Store, schedule.DelayedWait) {
	t.Helper()
	st := withDelayedWaitCAS(planUpdateStore{&planMemStore{memStore: &memStore{}, plans: map[string]db.TaskPlanRow{}}})
	return newReceiptWaitFixtureOn(t, st, at)
}

func TestRestoredReceiptRecheckRejectsStaleBinding(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(*Service, string)
	}{
		{name: "closed", change: func(s *Service, id string) {
			now := time.Now()
			s.todos.todos[id].DoneAt = &now
		}},
		{name: "deleted", change: func(s *Service, id string) {
			delete(s.todos.todos, id)
			for ref, todoID := range s.todos.activeBySession {
				if todoID == id {
					delete(s.todos.activeBySession, ref)
				}
			}
		}},
		{name: "reopened", change: func(s *Service, id string) {
			now := time.Now()
			s.todos.todos[id].ReopenedAt = &now
		}},
		{name: "relinked", change: func(s *Service, id string) {
			for i := range s.todos.todos[id].Agents {
				s.todos.todos[id].Agents[i].LinkedAt = s.todos.todos[id].Agents[i].LinkedAt.Add(time.Minute)
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			first, f, st, w := newReceiptWaitFixture(t, time.Now().Add(-time.Second))
			first.todos.mu.Lock()
			tc.change(first, w.Receipt.TodoID)
			first.todos.mu.Unlock()
			second := newServiceOn(t, f, st)
			copyReceiptFixtureTasks(first, second)
			second.schedule().RestoreDelayedWaits(context.Background())
			waitFor(t, "the stale recheck to be consumed", func() bool {
				doc, err := second.schedule().ReadDelayedWaits(context.Background())
				return err == nil && len(doc.Waits) == 0
			})
			if got := strings.Count(feedKinds(second, "conv1"), "receipt"); got != 0 {
				t.Fatalf("stale recheck produced %d receipts", got)
			}
		})
	}
}

func TestRestoredReceiptRecheckKeepsDeadline(t *testing.T) {
	at := time.Now().Add(5 * time.Second)
	first, f, st, _ := newReceiptWaitFixture(t, at)
	second := newServiceOn(t, f, st)
	copyReceiptFixtureTasks(first, second)
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	second.running.Store(&ctx)
	second.schedule().RestoreDelayedWaits(ctx)
	select {
	case <-time.After(75 * time.Millisecond):
	}
	if got := strings.Count(feedKinds(second, "conv1"), "receipt"); got != 0 {
		t.Fatalf("recheck ran before its deadline and produced %d receipts", got)
	}
	doc, err := second.schedule().ReadDelayedWaits(context.Background())
	if err != nil || len(doc.Waits) != 1 || !doc.Waits[0].At.Equal(at) {
		t.Fatalf("receipt deadline changed: %+v, %v", doc.Waits, err)
	}
}

func TestReceiptRecheckRetainsUnreachableAgent(t *testing.T) {
	first, f, st, w := newReceiptWaitFixture(t, time.Now().Add(-time.Second))
	attempts, backoff, maximum := agentReachAttempts, agentReachBackoff, agentReachMax
	agentReachAttempts, agentReachBackoff, agentReachMax = 1, time.Millisecond, 50*time.Millisecond
	t.Cleanup(func() { agentReachAttempts, agentReachBackoff, agentReachMax = attempts, backoff, maximum })
	second := newServiceOn(t, f, st)
	copyReceiptFixtureTasks(first, second)
	f.mu.Lock()
	f.sessionsFail["box"] = agentReachAttempts
	f.mu.Unlock()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	second.running.Store(&ctx)
	second.runReceiptRecheck(ctx, w, true)
	doc, err := second.schedule().ReadDelayedWaits(context.Background())
	if err != nil || len(doc.Waits) != 1 || doc.Waits[0].Claim != "" || !doc.Waits[0].At.After(w.At) {
		t.Fatalf("unreachable agent was not left retryable: %+v, %v", doc.Waits, err)
	}
	if got := strings.Count(feedKinds(second, "conv1"), "receipt"); got != 0 {
		t.Fatalf("unreachable agent produced %d receipts", got)
	}
}
