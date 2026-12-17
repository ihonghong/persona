package schedule

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

type turnReadScript struct {
	pages     map[int][]proto.Item
	errors    map[int]bool
	onRead    func(int)
	onSession func(proto.Session)
}

type laggingTurnHost struct {
	*roundTrackingTestHost
	script              turnReadScript
	turnReads           int
	sessionReads        int
	sessionReadFailures int
	newestReads         chan struct{}
}

func (h *laggingTurnHost) Session(ctx context.Context, machine, sid string) (proto.Session, bool) {
	h.mu.Lock()
	h.sessionReads++
	if h.sessionReadFailures > 0 {
		h.sessionReadFailures--
		h.mu.Unlock()
		return proto.Session{}, false
	}
	session := h.session
	h.mu.Unlock()
	if h.script.onSession != nil {
		h.script.onSession(session)
	}
	return session, true
}

func (h *laggingTurnHost) failSessionReads(n int) {
	h.mu.Lock()
	h.sessionReadFailures = n
	h.mu.Unlock()
}

func (h *laggingTurnHost) sessionReadCount() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.sessionReads
}

func (h *laggingTurnHost) setSession(session proto.Session) {
	h.mu.Lock()
	h.session = session
	h.mu.Unlock()
}

func (h *laggingTurnHost) setItems(items ...proto.Item) {
	h.mu.Lock()
	h.items = append([]proto.Item(nil), items...)
	h.mu.Unlock()
}

func (h *laggingTurnHost) readCount() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.turnReads
}

func (h *laggingTurnHost) Call(ctx context.Context, machine, method string, params any, out any) error {
	if method != assistantwire.DeviceSessionItems {
		return h.roundTrackingTestHost.Call(ctx, machine, method, params, out)
	}
	p, ok := params.(map[string]any)
	if !ok {
		return h.roundTrackingTestHost.Call(ctx, machine, method, params, out)
	}
	turns, _ := p["turns"].(int)
	if turns == 0 {
		if limit, _ := p["limit"].(int); limit == 1 && h.newestReads != nil {
			select {
			case h.newestReads <- struct{}{}:
			default:
			}
		}
		return h.roundTrackingTestHost.Call(ctx, machine, method, params, out)
	}
	h.mu.Lock()
	h.turnReads++
	read := h.turnReads
	h.mu.Unlock()
	if h.script.onRead != nil {
		h.script.onRead(read)
	}
	if h.script.errors[read] {
		return context.DeadlineExceeded
	}
	h.mu.Lock()
	items, scripted := h.script.pages[read]
	if !scripted {
		items = append([]proto.Item(nil), h.items...)
	}
	h.mu.Unlock()
	raw, err := json.Marshal(struct {
		Items []proto.Item `json:"items"`
	}{Items: items})
	if err != nil {
		return err
	}
	return json.Unmarshal(raw, out)
}

func settlementPrompt(task Task, key string, at time.Time) proto.Item {
	task.StateRunKey = key
	text := prompts.MessageSourceText(
		TaskPrompt(task, at, at, time.UTC, false, false, true),
		TaskMessageSource(task),
	)
	return proto.Item{ID: "u-prompt", Seq: 1, TS: at, Role: "user", Kind: proto.KindText, Text: text}
}

func newLaggingHost(t *testing.T, session proto.Session) *laggingTurnHost {
	t.Helper()
	return &laggingTurnHost{
		roundTrackingTestHost: &roundTrackingTestHost{
			runCtx:  t.Context(),
			session: session,
		},
		newestReads: make(chan struct{}, 64),
	}
}

type watchExtensionGate struct {
	*transientTestHost
	deadline  time.Time
	checking  chan struct{}
	release   chan struct{}
	readDelay time.Duration
}

func (h watchExtensionGate) Session(ctx context.Context, machine, sid string) (proto.Session, bool) {
	if time.Now().Before(h.deadline) {
		return h.transientTestHost.Session(ctx, machine, sid)
	}
	select {
	case h.checking <- struct{}{}:
	default:
	}
	select {
	case <-h.release:
	case <-ctx.Done():
		return proto.Session{}, false
	}
	if !h.waitRead(ctx) {
		return proto.Session{}, false
	}
	return h.transientTestHost.Session(ctx, machine, sid)
}

func (h watchExtensionGate) Call(ctx context.Context, machine, method string, params any, out any) error {
	if p, ok := params.(map[string]any); ok && method == assistantwire.DeviceSessionItems && p["limit"] == 1 && !h.waitRead(ctx) {
		return ctx.Err()
	}
	return h.transientTestHost.Call(ctx, machine, method, params, out)
}

func (h watchExtensionGate) waitRead(ctx context.Context) bool {
	if h.readDelay == 0 || time.Now().Before(h.deadline) {
		return true
	}
	select {
	case <-time.After(h.readDelay):
		return true
	case <-ctx.Done():
		return false
	}
}

func TestWatchScheduledRunLongTurn(t *testing.T) {
	const firstWindow = 4 * time.Second
	for _, tc := range []struct {
		name        string
		advance     bool
		offline     bool
		pauseCheck  bool
		staleRead   bool
		readDelay   time.Duration
		legacyStart bool
		rebuiltAge  time.Duration
		cap         time.Duration
		quiet       time.Duration
	}{
		{name: "turn ends during the extension check", advance: true, pauseCheck: true},
		{name: "terminal grace survives slow reads", advance: true, pauseCheck: true, readDelay: 1100 * time.Millisecond},
		{name: "stalled fails at first deadline"},
		{name: "stale revision and timestamp do not count as progress", staleRead: true},
		{name: "quiet step extends until progress is too old", advance: true, quiet: 6 * time.Second},
		{name: "offline fails despite progress", advance: true, offline: true},
		{name: "progress stops at cap from run start", advance: true, cap: 8 * time.Second},
		{name: "rebuilt at 40 minutes saves staged state", advance: true, rebuiltAge: 40 * time.Minute},
		{name: "rebuilt just before the initial deadline", advance: true, rebuiltAge: 30*time.Minute - time.Second},
		{name: "rebuilt from a legacy dispatch start", advance: true, rebuiltAge: 40 * time.Minute, legacyStart: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				now := time.Now()
				at := now.Add(-time.Second)
				rebuilt := tc.rebuiltAge > 0
				if rebuilt {
					at = now.Add(-tc.rebuiltAge)
				}
				sess := proto.Session{MachineID: "mac", SessionID: "chat-1", Assistant: true,
					Status: proto.StatusWorking, State: proto.StateWorking, Rev: 42, UpdatedAt: at}
				task := Task{ID: "job", Title: "Routine", Prompt: "Check status", Repeat: RepeatInterval,
					EveryMinutes: 60, Enabled: true, MachineID: sess.MachineID, SessionID: sess.SessionID}
				c, host, base := newTransientHarness(t, task.ID, ctx, sess)
				run := ScheduleRun{ID: "run-long", Kind: task.Kind(), RefID: task.ID, Title: task.Title,
					At: at, Due: at, Of: at, Status: RunOK, Phase: assistantwire.ScheduleAccepted,
					MachineID: sess.MachineID, SessionID: sess.SessionID}
				if tc.legacyStart {
					run.At = time.Time{}
				}
				c.watchCap = tc.cap
				task.StateRunKey = c.OpenTaskStateDraft()
				task.promptRunID = run.ID
				c.sched.Tasks = []Task{task}
				c.RecordRun(run)
				prompt := settlementPrompt(task, task.StateRunKey, at)
				host.setItems(prompt)
				machine := assistantwire.Device{ID: sess.MachineID, Name: "Example computer", Online: true}
				if rebuilt {
					w := NewScheduledDispatchWait(task, at, at, at)
					w.Claim = "interrupted"
					w.Dispatch.SetWatching(run, machine.Name, task.promptRunID, task.QuietOK, task.StateRunKey, 0)
					if err := c.PersistScheduledDispatches(ctx, []DelayedWait{w}); err != nil {
						t.Fatal(err)
					}
					c = NewWithFeatures(host, nil, nil, host.PushRoutine)
				}
				c.SetTurnPoll(time.Second)
				if tc.readDelay > 0 {
					c.SetTurnPoll(TurnPollInterval)
				}
				c.watchStep, c.watchQuiet = firstWindow, tc.quiet
				var gate watchExtensionGate
				if tc.pauseCheck {
					gate = watchExtensionGate{transientTestHost: host, deadline: now.Add(firstWindow), checking: make(chan struct{}, 1), release: make(chan struct{}), readDelay: tc.readDelay}
					c.host = gate
				}
				var watchDone chan struct{}
				if rebuilt {
					if !c.RestoreDelayedWaits(ctx) {
						t.Fatal("failed to recover the durable watch")
					}
					c.sched.Mu.Lock()
					deadline := c.sched.StateDrafts[task.StateRunKey].deadline
					c.sched.Mu.Unlock()
					if want := at.Add(runWatchCap); !deadline.Equal(want) {
						t.Fatalf("recovered draft deadline = %v, want run cap %v", deadline, want)
					}
				} else {
					watchDone = make(chan struct{})
					go func(machine assistantwire.Device) {
						defer close(watchDone)
						c.WatchScheduledRun(run, task, machine, ScheduledRunWatch{Timeout: firstWindow})
					}(machine)
				}
				<-time.After(2 * time.Second)
				synctest.Wait()
				if tc.staleRead {
					stale := sess
					stale.Rev, stale.UpdatedAt = 0, time.Time{}
					base.SetSessions(machine.ID, stale)
					<-time.After(time.Second + time.Millisecond)
					synctest.Wait()
					base.SetSessions(machine.ID, sess)
				}
				if tc.advance {
					if rebuilt {
						sess.UpdatedAt = time.Now()
					} else {
						sess.Rev++
					}
					base.SetSessions(machine.ID, sess)
				}
				if tc.offline {
					machine.Online = false
					base.SetDevices(machine)
				}
				<-time.After(time.Until(now.Add(firstWindow + time.Millisecond)))
				synctest.Wait()
				finishTurn := func() {
					host.setItems(prompt,
						proto.Item{ID: "answer", Role: "assistant", Kind: proto.KindText, Text: "All done."},
						proto.Item{ID: "end", Kind: TurnDurationKind, TS: time.Now()},
					)
					sess.Status, sess.State = proto.StatusDone, proto.StateIdle
					base.SetSessions(machine.ID, sess)
				}
				if tc.advance && !tc.offline {
					_, runs := scheduleState(c)
					if got := runs[0].Phase; got != assistantwire.ScheduleRunning {
						t.Fatalf("phase after the first window = %s, want running", got)
					}
					if tc.pauseCheck {
						select {
						case <-gate.checking:
						default:
							t.Fatal("watch did not reach the extension check at the first deadline")
						}
					}
					if _, err := c.ToolScheduleStateSet(ctx, machine.ID, sess.SessionID, stateSetArgs(task.StateRunKey, "cursor")); err != nil {
						t.Fatalf("watch refused state after its first deadline: %v", err)
					}
					if tc.pauseCheck {
						finishTurn()
						close(gate.release)
						synctest.Wait()
					}
					if rebuilt {
						if doc, err := c.ReadDelayedWaits(ctx); err != nil || len(doc.Waits) != 1 || doc.Waits[0].Dispatch == nil || doc.Waits[0].Dispatch.RunID != run.ID {
							t.Fatalf("active rebuilt watch lost its durable record: %+v, %v", doc.Waits, err)
						}
					}
					switch {
					case tc.quiet > 0:
						// The row stays unchanged across both extended windows. Its last progress is still recent
						// at the first extension deadline, and too old at the next one.
						<-time.After(firstWindow)
						synctest.Wait()
						_, runs = scheduleState(c)
						if got := runs[0]; got.Status != RunOK || got.Phase != assistantwire.ScheduleRunning || len(host.pushList()) != 0 {
							t.Fatalf("watch did not extend across a quiet step: %+v", got)
						}
						<-time.After(firstWindow)
					case tc.cap > 0:
						sess.UpdatedAt = time.Now() // progress without a new transcript revision
						base.SetSessions(machine.ID, sess)
						<-time.After(at.Add(tc.cap).Sub(time.Now()) + time.Millisecond)
					default:
						if !tc.pauseCheck {
							finishTurn()
						}
						if tc.readDelay > 0 {
							<-time.After(20 * time.Second)
						} else {
							<-time.After(3 * time.Second)
						}
					}
				}
				synctest.Wait()
				if rebuilt {
					// Recovery owns this goroutine. Check the effects of its final settlement before reading the outcome.
					if doc, err := c.ReadDelayedWaits(ctx); err != nil || len(doc.Waits) != 0 {
						t.Fatalf("completed watch remains durable: %+v, %v", doc.Waits, err)
					}
					if _, live := c.LiveRound(machine.ID, sess.SessionID, time.Now()); live {
						t.Fatal("rebuilt watcher did not end its live round")
					}
				} else {
					select {
					case <-watchDone:
					default:
						t.Fatal("watcher did not finish at the expected settlement")
					}
				}

				tasks, runs := scheduleState(c)
				got := runs[0]
				pushes := host.pushList()
				note := tasks[0].StateNote
				if tc.advance && !tc.offline && tc.cap == 0 && tc.quiet == 0 {
					if got.Status != RunOK || got.Phase != assistantwire.ScheduleSucceeded || len(pushes) != 0 || note == nil || note.Text != "cursor" {
						t.Fatalf("settled run = %+v, pushes = %+v, saved state = %+v", got, pushes, note)
					}
				} else {
					unknown := i18n.T(host.Lang(ctx), "assistant-schedule.watch_unknown")
					if got.Status != RunFailed || got.Phase != assistantwire.ScheduleUnconfirmed || got.Error != unknown ||
						len(pushes) != 1 || pushes[0].Body != unknown || note != nil {
						t.Fatalf("expected unknown failure, got run = %+v, pushes = %+v, saved state = %+v", got, pushes, note)
					}
				}
				if _, err := c.ToolScheduleStateSet(ctx, machine.ID, sess.SessionID, stateSetArgs(task.StateRunKey, "late")); err == nil ||
					!strings.Contains(err.Error(), "no longer accepting state") {
					t.Fatalf("state after watch ended: %v", err)
				}
				if times, _ := host.sendRecords(); len(times) != 0 {
					t.Fatalf("watch resent the run: %v", times)
				}
			})
		})
	}
}

func TestExtendedSettlementLeavesNewerRoundLive(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const firstWindow = 6 * time.Second
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		now := time.Now()
		at := now.Add(firstWindow - RunWatchTimeout)
		machine := assistantwire.Device{ID: "mac", Online: true}
		row := proto.Session{MachineID: machine.ID, SessionID: "chat-1", Assistant: true,
			Status: proto.StatusWorking, State: proto.StateWorking, Rev: 1}
		task := Task{ID: "job", Title: "Routine", Repeat: RepeatInterval, EveryMinutes: 30, Enabled: true, promptRunID: "run-old"}
		c, host, base := newTransientHarness(t, task.ID, ctx, row)
		c.SetTurnPoll(time.Second)
		c.watchStep = 5 * time.Second
		task.StateRunKey = c.OpenTaskStateDraft()
		c.sched.Tasks = []Task{task}
		old := ScheduleRun{ID: task.promptRunID, RefID: task.ID, At: at, Of: at,
			MachineID: machine.ID, SessionID: row.SessionID, Status: RunOK, Phase: assistantwire.ScheduleAccepted}
		c.RecordRun(old)
		c.noteRunRound(machine.ID, row.SessionID, task.ID, "", old.ID, at)
		prompt := settlementPrompt(task, task.StateRunKey, at)
		host.setItems(prompt)
		done := make(chan struct{})
		go func() {
			defer close(done)
			c.WatchScheduledRun(old, task, machine, ScheduledRunWatch{Timeout: firstWindow})
		}()
		<-time.After(time.Second)
		synctest.Wait()
		row.Status, row.State, row.Rev = proto.StatusDone, proto.StateIdle, 2
		host.setItems(prompt,
			proto.Item{ID: "launch", Role: "user", Kind: proto.KindToolResult, ToolUseID: "bg", Text: "Async agent launched successfully.\nagentId: a1"},
			proto.Item{ID: "waiting", Role: "assistant", Kind: proto.KindText, Text: "Waiting for the background task."},
			proto.Item{ID: "end", Kind: TurnDurationKind},
		)
		base.SetSessions(machine.ID, row)
		<-time.After(firstWindow)
		synctest.Wait()
		_, runs := scheduleState(c)
		if runs[0].Phase != assistantwire.ScheduleRunning || !runs[0].WatchExtendedUntil.After(time.Now()) {
			t.Fatalf("old run did not reach extended settlement: %+v", runs[0])
		}

		newer := old
		newer.ID, newer.At, newer.Of = "run-new", time.Now(), time.Now()
		c.RecordRun(newer)
		c.noteRunRound(machine.ID, row.SessionID, task.ID, "", newer.ID, newer.At)
		c.NoteCleanRound(row.SessionID, task.ID)
		newTask := task
		newTask.promptRunID = newer.ID
		host.setItems(settlementPrompt(newTask, "new-key", newer.At))
		<-time.After(3 * time.Second)
		synctest.Wait()
		select {
		case <-done:
		default:
			t.Fatal("old watcher did not settle after its prompt was superseded")
		}
		if live, ok := c.LiveRound(machine.ID, row.SessionID, time.Now()); !ok || live.runID != newer.ID || !c.CleanRoundSession(row.SessionID) {
			t.Fatalf("the newer round or its clean mark was lost: %+v", live)
		}
		c.sched.Mu.Lock()
		ended := c.sched.EndedRounds[RoundKey(machine.ID, row.SessionID)]
		c.sched.Mu.Unlock()
		if !ended.IsZero() {
			t.Fatalf("old cleanup marked the newer round ended at %v", ended)
		}
		var stored []ScheduleRun
		if found, err := base.MemStore().Setting(ctx, RunsKey, &stored); err != nil || !found || len(stored) != 2 {
			t.Fatalf("stored runs = %+v, found = %v, err = %v", stored, found, err)
		}
		if got := stored[0]; got.ID != old.ID || !got.WatchExtendedUntil.After(at.Add(RunWatchTimeout)) || got.WatchExtendedUntil.After(time.Now()) {
			t.Fatalf("settled watch did not persist its actual bound: %+v", got)
		}
	})
}

func TestWatchScheduledRunUnknownFirstPageKeepsRoundAndDraft(t *testing.T) {
	now := time.Now().UTC()
	task := Task{
		ID: "patrol", Title: "Patrol", Prompt: "Check status.", Repeat: RepeatInterval, EveryMinutes: 30,
		Enabled: true, MachineID: "server", SessionID: "chat-lag", LastSessionID: "chat-lag",
	}
	host := newLaggingHost(t, proto.Session{
		MachineID: "server", SessionID: "chat-lag", Assistant: true,
		Status: proto.StatusWorking, State: proto.StateWorking,
	})
	firstRead := make(chan struct{})
	workingSeen := make(chan struct{}, 1)
	reads := make(chan int, 16)
	var prompt proto.Item
	host.script.onSession = func(session proto.Session) {
		if session.State == proto.StateWorking {
			select {
			case workingSeen <- struct{}{}:
			default:
			}
		}
	}
	host.script.onRead = func(read int) {
		reads <- read
		if read != 1 {
			return
		}
		// The first page is an older run's snapshot. The newest-item read has already moved on, and the next page
		// catches up to this run's pending tool call.
		host.setItems(
			prompt,
			proto.Item{ID: "tu-current", Seq: 4, TS: now.Add(2 * time.Second), Role: "assistant", Kind: proto.KindToolUse, ToolUseID: "c-current"},
		)
		close(firstRead)
	}
	oldPrompt := settlementPrompt(task, "old-run-key", now.Add(-time.Hour))
	host.script.pages = map[int][]proto.Item{
		1: {oldPrompt, {ID: "a-old", Seq: 2, TS: now.Add(-59 * time.Minute), Role: "assistant", Kind: proto.KindText, Text: "old answer"}},
	}
	host.script.errors = map[int]bool{2: true} // a deadline on the first retry must not consume the whole grace

	c := New(host)
	c.SetTurnPoll(8 * time.Millisecond)
	c.sched.Loaded = true
	c.sched.Tasks = []Task{task}
	key := c.OpenTaskStateDraft()
	task.StateRunKey = key
	prompt = settlementPrompt(task, key, now)
	host.setItems(prompt, proto.Item{ID: "a-idle", Seq: 2, TS: now.Add(time.Second), Role: "assistant", Kind: proto.KindText, Text: "working"})
	run := ScheduleRun{
		ID: "run-lag", Kind: "followup", RefID: task.ID, Title: task.Title,
		Due: now, At: now, Status: RunOK, MachineID: "server", SessionID: "chat-lag",
	}
	c.sched.Runs = []ScheduleRun{run}
	c.NoteRound("server", "chat-lag", task.ID, "", now)

	watched := make(chan struct{})
	go func() {
		defer close(watched)
		c.WatchScheduledRun(run, task, assistantwire.Device{ID: "server", Name: "Example computer", Online: true})
	}()

	select {
	case <-workingSeen:
	case <-time.After(3 * time.Second):
		t.Fatal("watcher never observed the working session")
	}
	host.setSession(proto.Session{MachineID: "server", SessionID: "chat-lag", Assistant: true, Status: proto.StatusDone, State: proto.StateIdle})
	select {
	case <-firstRead:
	case <-time.After(3 * time.Second):
		t.Fatal("watcher never read task state history")
	}
	for {
		select {
		case read := <-reads:
			if read >= 3 {
				goto recovered
			}
		case <-time.After(3 * time.Second):
			t.Fatal("history did not recover after the deadline read")
		}
	}
recovered:
	// The settled page is still unanswered tool work: the watcher must poll for it rather than return.
	for {
		select {
		case <-host.newestReads:
			continue
		default:
		}
		break
	}
	select {
	case <-host.newestReads:
	case <-time.After(3 * time.Second):
		t.Fatal("watcher stopped polling after the recovered tool-work page")
	}
	select {
	case <-watched:
		t.Fatal("WatchScheduledRun settled on the stale first page while tool work was active")
	default:
	}
	if _, live := c.LiveRound("server", "chat-lag", time.Now()); !live {
		t.Fatal("live round was cleared by the stale page")
	}
	if _, err := c.ToolScheduleStateSet(t.Context(), "server", "chat-lag", json.RawMessage(`{"run_key":"`+key+`","text":"cursor-current"}`)); err != nil {
		t.Fatalf("schedule_state_set failed after the page recovered: %v", err)
	}
	if _, err := c.ToolScheduleRunQuiet(t.Context(), "server", "chat-lag", json.RawMessage(`{"summary":"checked the current run"}`)); err != nil {
		t.Fatalf("schedule_run_quiet failed after the page recovered: %v", err)
	}

	host.setItems(
		prompt,
		proto.Item{ID: "tu-current", Seq: 4, TS: now.Add(2 * time.Second), Role: "assistant", Kind: proto.KindToolUse, ToolUseID: "c-current"},
		proto.Item{ID: "tr-current", Seq: 5, TS: now.Add(3 * time.Second), Role: "user", Kind: proto.KindToolResult, ToolUseID: "c-current", Text: "ok"},
		proto.Item{ID: "a-final", Seq: 6, TS: now.Add(4 * time.Second), Role: "assistant", Kind: proto.KindText, Text: "All done."},
		proto.Item{ID: "end-current", Seq: 7, TS: now.Add(5 * time.Second), Role: "system", Kind: TurnDurationKind, TurnDuration: &proto.TurnDuration{DurationMS: 100}},
	)
	select {
	case <-watched:
	case <-time.After(3 * time.Second):
		t.Fatal("WatchScheduledRun did not finish after the real final answer")
	}
	c.sched.Mu.Lock()
	saved := c.sched.Tasks[0].StateNote
	c.sched.Mu.Unlock()
	if saved == nil || saved.Text != "cursor-current" {
		t.Fatalf("saved state = %+v, want cursor-current", saved)
	}
	if _, live := c.LiveRound("server", "chat-lag", time.Now()); live {
		t.Fatal("live round remained after the real final answer")
	}
}

func TestWatchScheduledRunUnreadableSessionKeepsDraftAndRound(t *testing.T) {
	now := time.Now().UTC()
	task := Task{
		ID: "patrol", Title: "Patrol", Prompt: "Check status.", Repeat: RepeatInterval, EveryMinutes: 30,
		Enabled: true, MachineID: "server", SessionID: "chat-rpc", LastSessionID: "chat-rpc",
	}
	working := proto.Session{MachineID: "server", SessionID: "chat-rpc", Assistant: true,
		Status: proto.StatusWorking, State: proto.StateWorking}
	host := newLaggingHost(t, working)
	host.failSessionReads(8)
	workingSeen := make(chan struct{}, 1)
	host.script.onSession = func(session proto.Session) {
		if session.Status == proto.StatusWorking {
			select {
			case workingSeen <- struct{}{}:
			default:
			}
		}
	}
	c := New(host)
	c.SetTurnPoll(5 * time.Millisecond)
	c.sched.Loaded = true
	c.sched.Tasks = []Task{task}
	key := c.OpenTaskStateDraft()
	task.StateRunKey = key
	prompt := settlementPrompt(task, key, now)
	host.setItems(prompt, proto.Item{ID: "a-partial", Role: "assistant", Kind: proto.KindText, Text: "working"})
	run := ScheduleRun{
		ID: "run-rpc", Kind: "followup", RefID: task.ID, Title: task.Title,
		Due: now, At: now, Status: RunOK, MachineID: "server", SessionID: "chat-rpc",
	}
	c.sched.Runs = []ScheduleRun{run}
	c.NoteRound("server", "chat-rpc", task.ID, "", now)

	watched := make(chan struct{})
	go func() {
		defer close(watched)
		c.WatchScheduledRun(run, task, assistantwire.Device{ID: "server", Name: "Example computer", Online: true})
	}()

	select {
	case <-watched:
		t.Fatal("WatchScheduledRun ended after consecutive unreadable session rows")
	case <-workingSeen:
	case <-time.After(3 * time.Second):
		t.Fatal("watcher did not recover to a readable working session")
	}
	if _, live := c.LiveRound("server", "chat-rpc", time.Now()); !live {
		t.Fatal("live round was cleared while session reads were failing")
	}
	if _, err := c.ToolScheduleStateSet(t.Context(), "server", "chat-rpc",
		json.RawMessage(`{"run_key":"`+key+`","text":"cursor-rpc"}`)); err != nil {
		t.Fatalf("schedule_state_set failed while session reads recovered: %v", err)
	}
	if _, err := c.ToolScheduleRunQuiet(t.Context(), "server", "chat-rpc",
		json.RawMessage(`{"summary":"checked during the watch"}`)); err != nil {
		t.Fatalf("schedule_run_quiet failed while session reads recovered: %v", err)
	}

	host.setSession(proto.Session{MachineID: "server", SessionID: "chat-rpc", Assistant: true,
		Status: proto.StatusDone, State: proto.StateIdle})
	host.setItems(prompt, proto.Item{ID: "a-final", Role: "assistant", Kind: proto.KindText, Text: "All done."})
	select {
	case <-watched:
	case <-time.After(3 * time.Second):
		t.Fatal("WatchScheduledRun did not finish after the final answer")
	}
	c.sched.Mu.Lock()
	saved := c.sched.Tasks[0].StateNote
	c.sched.Mu.Unlock()
	if saved == nil || saved.Text != "cursor-rpc" {
		t.Fatalf("saved state = %+v, want cursor-rpc", saved)
	}
}

func TestWatchScheduledRunTransientNeedsYouKeepsDraftAndRound(t *testing.T) {
	now := time.Now().UTC()
	task := Task{
		ID: "patrol-ny", Title: "Patrol", Prompt: "Check status.", Repeat: RepeatInterval, EveryMinutes: 30,
		Enabled: true, MachineID: "server", SessionID: "chat-ny", LastSessionID: "chat-ny",
	}
	working := proto.Session{MachineID: "server", SessionID: "chat-ny", Assistant: true,
		Status: proto.StatusWorking, State: proto.StateWorking}
	blocked := proto.Session{MachineID: "server", SessionID: "chat-ny", Assistant: true,
		Status: proto.StatusBlocked, State: proto.StateNeedsYou}
	host := newLaggingHost(t, working)
	workingSeen := make(chan struct{}, 1)
	needsYouSeen := make(chan struct{}, 16)
	host.script.onSession = func(session proto.Session) {
		switch session.State {
		case proto.StateWorking:
			select {
			case workingSeen <- struct{}{}:
			default:
			}
		case proto.StateNeedsYou:
			select {
			case needsYouSeen <- struct{}{}:
			default:
			}
		}
	}
	c := New(host)
	c.SetTurnPoll(5 * time.Millisecond)
	c.sched.Loaded = true
	c.sched.Tasks = []Task{task}
	key := c.OpenTaskStateDraft()
	task.StateRunKey = key
	prompt := settlementPrompt(task, key, now)
	host.setItems(prompt, proto.Item{ID: "a-partial", Role: "assistant", Kind: proto.KindText, Text: "working"})
	run := ScheduleRun{
		ID: "run-ny", Kind: "followup", RefID: task.ID, Title: task.Title,
		Due: now, At: now, Status: RunOK, MachineID: "server", SessionID: "chat-ny",
	}
	c.sched.Runs = []ScheduleRun{run}
	c.NoteRound("server", "chat-ny", task.ID, "", now)

	watched := make(chan struct{})
	go func() {
		defer close(watched)
		c.WatchScheduledRun(run, task, assistantwire.Device{ID: "server", Name: "Example computer", Online: true})
	}()
	select {
	case <-workingSeen:
	case <-time.After(3 * time.Second):
		t.Fatal("watcher never observed the working session")
	}

	host.setSession(blocked)
	for range 3 {
		select {
		case <-needsYouSeen:
		case <-time.After(3 * time.Second):
			t.Fatal("watcher did not observe the transient needs-you state")
		}
	}
	select {
	case <-watched:
		t.Fatal("WatchScheduledRun ended on a transient needs-you state without a pending interaction")
	case <-time.After(100 * time.Millisecond):
	}
	if _, live := c.LiveRound("server", "chat-ny", time.Now()); !live {
		t.Fatal("live round was cleared by the transient needs-you state")
	}
	if _, err := c.ToolScheduleStateSet(t.Context(), "server", "chat-ny",
		json.RawMessage(`{"run_key":"`+key+`","text":"cursor-ny"}`)); err != nil {
		t.Fatalf("schedule_state_set failed after the transient needs-you polls: %v", err)
	}
	if _, err := c.ToolScheduleRunQuiet(t.Context(), "server", "chat-ny",
		json.RawMessage(`{"summary":"checked after the transient state"}`)); err != nil {
		t.Fatalf("schedule_run_quiet failed after the transient needs-you polls: %v", err)
	}

	host.setSession(proto.Session{MachineID: "server", SessionID: "chat-ny", Assistant: true,
		Status: proto.StatusDone, State: proto.StateIdle})
	host.setItems(prompt, proto.Item{ID: "a-final", Role: "assistant", Kind: proto.KindText, Text: "All done."})
	select {
	case <-watched:
	case <-time.After(3 * time.Second):
		t.Fatal("WatchScheduledRun did not finish after the final answer")
	}
	c.sched.Mu.Lock()
	saved := c.sched.Tasks[0].StateNote
	c.sched.Mu.Unlock()
	if saved == nil || saved.Text != "cursor-ny" {
		t.Fatalf("saved state = %+v, want cursor-ny", saved)
	}
}

func TestWaitRunBackgroundBoundsPersistentUnknownPrompt(t *testing.T) {
	host := newLaggingHost(t, proto.Session{SessionID: "chat-unknown", Assistant: true, Status: proto.StatusDone, State: proto.StateIdle})
	host.setItems(proto.Item{ID: "old-a", Role: "assistant", Kind: proto.KindText, Text: "older answer"})
	c := New(host)
	c.SetTurnPoll(5 * time.Millisecond)
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	start := time.Now()
	items, _, ok, why := c.waitRunBackground(&scheduledWatchWindow{ctx: ctx}, "server", "chat-unknown", "missing-key")
	if ok || why != "prompt_unknown_limit" {
		t.Fatalf("waitRunBackground = (ok=%v, why=%q), want false/prompt_unknown_limit", ok, why)
	}
	if items == nil {
		t.Fatal("returned no last page for the decision log")
	}
	if elapsed := time.Since(start); elapsed > time.Second {
		t.Fatalf("unknown grace took %s, want a short bounded wait", elapsed)
	}
	if reads := host.readCount(); reads < taskStateUnknownLimit {
		t.Fatalf("history reads = %d, want at least %d", reads, taskStateUnknownLimit)
	}
}

func TestFinishTaskStateRunAcceptsFreshPromptReplacement(t *testing.T) {
	now := time.Now().UTC()
	task := Task{ID: "patrol", Title: "Patrol", Repeat: RepeatInterval, EveryMinutes: 30, StateRunKey: "own-key"}
	other := settlementPrompt(task, "other-key", now)
	host := newLaggingHost(t, proto.Session{SessionID: "chat-next", Assistant: true, Status: proto.StatusDone, State: proto.StateIdle})
	host.setItems(other, proto.Item{ID: "a-other", Role: "assistant", Kind: proto.KindText, Text: "next answer"})
	c := New(host)
	c.SetTurnPoll(5 * time.Millisecond)
	run := ScheduleRun{ID: "run-old", SessionID: "chat-next", MachineID: "server"}
	_, decision := c.finishTaskStateRun(t.Context(), &scheduledWatchWindow{ctx: t.Context()}, task, run, "server", host.session)
	if decision.exitReason != "prompt_superseded" || decision.promptStatus != promptStatusSuperseded {
		t.Fatalf("decision = %+v, want prompt_superseded", decision)
	}
}

func TestCurrentRunTerminalEvidenceDoesNotBorrowOrdinaryUserTurn(t *testing.T) {
	now := time.Now().UTC()
	task := Task{ID: "patrol", Title: "Patrol", Prompt: "Check status.", Repeat: RepeatInterval, EveryMinutes: 30, StateRunKey: "own-key"}
	own := settlementPrompt(task, "own-key", now)
	question := proto.Item{ID: "human-question", Role: "user", Kind: proto.KindText, Text: "a separate question"}
	ownAnswer := proto.Item{ID: "own-answer", Role: "assistant", Kind: proto.KindText, Text: "scheduled answer"}
	userAnswer := proto.Item{ID: "user-answer", Role: "assistant", Kind: proto.KindText, Text: "user turn answer"}
	end := turnDurationItem()
	if currentRunTerminalEvidence([]proto.Item{own, question, userAnswer, end}, "own-key") {
		t.Fatal("a later ordinary user turn supplied the scheduled run's terminal evidence")
	}
	if !currentRunTerminalEvidence([]proto.Item{own, ownAnswer, end, question, userAnswer, end}, "own-key") {
		t.Fatal("the scheduled run's own earlier terminal evidence was not preserved")
	}
}

func TestFinishTaskStateRunExitsForHardStops(t *testing.T) {
	for _, tc := range []struct {
		name string
		sess proto.Session
		want string
	}{
		{name: "turn error", sess: proto.Session{TurnError: "model failed"}, want: "hard_stop"},
		{name: "user interrupted", sess: proto.Session{Status: proto.StatusInterrupted}, want: "hard_stop"},
		{name: "starting", sess: proto.Session{Starting: true}, want: "starting"},
		{name: "needs you", sess: proto.Session{State: proto.StateNeedsYou, PendingInteractions: 1}, want: "needs_you"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			host := newLaggingHost(t, tc.sess)
			c := New(host)
			task := Task{StateRunKey: "key"}
			_, decision := c.finishTaskStateRun(t.Context(), &scheduledWatchWindow{ctx: t.Context()}, task, ScheduleRun{}, "server", tc.sess)
			if decision.exitReason != tc.want {
				t.Fatalf("exit reason = %q, want %q", decision.exitReason, tc.want)
			}
		})
	}
}

func TestFinishTaskStateRunWithoutPendingInteractionKeepsWaiting(t *testing.T) {
	now := time.Now().UTC()
	task := Task{ID: "patrol", Repeat: RepeatInterval, StateRunKey: "key"}
	sess := proto.Session{SessionID: "chat-ny", Assistant: true, Status: proto.StatusBlocked, State: proto.StateNeedsYou}
	host := newLaggingHost(t, sess)
	prompt := settlementPrompt(task, "key", now)
	host.setItems(prompt, proto.Item{ID: "a-partial", Role: "assistant", Kind: proto.KindText, Text: "still working"})
	c := New(host)
	c.SetTurnPoll(5 * time.Millisecond)
	ctx, cancel := context.WithTimeout(t.Context(), 120*time.Millisecond)
	defer cancel()
	_, decision := c.finishTaskStateRun(t.Context(), &scheduledWatchWindow{ctx: ctx}, task, ScheduleRun{SessionID: "chat-ny"}, "server", sess)
	if decision.exitReason == "needs_you" {
		t.Fatal("an unconfirmed needs-you state ended state settlement immediately")
	}
	if decision.exitReason != "watch_context" {
		t.Fatalf("exit reason = %q, want watch_context while the state stays unconfirmed", decision.exitReason)
	}
}

func TestWaitRunBackgroundHistoryReadFailuresDoNotSettle(t *testing.T) {
	now := time.Now().UTC()
	task := Task{ID: "patrol", Repeat: RepeatInterval, StateRunKey: "key"}
	sess := proto.Session{SessionID: "chat-history", Assistant: true, Status: proto.StatusDone, State: proto.StateIdle}
	host := newLaggingHost(t, sess)
	prompt := settlementPrompt(task, "key", now)
	host.setItems(prompt, proto.Item{ID: "a-final", Role: "assistant", Kind: proto.KindText, Text: "All done."})
	host.script.errors = map[int]bool{1: true, 2: true, 3: true}
	c := New(host)
	c.SetTurnPoll(5 * time.Millisecond)
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	items, _, ok, why := c.waitRunBackground(&scheduledWatchWindow{ctx: ctx}, "server", "chat-history", "key")
	if !ok || why != "answered" {
		t.Fatalf("waitRunBackground = (ok=%v, why=%q), want true/answered after history reads recover", ok, why)
	}
	if len(items) == 0 {
		t.Fatal("returned no recovered history page")
	}
}

func TestWaitRunBackgroundTurnErrorWithMissingPromptExitsPromptly(t *testing.T) {
	host := newLaggingHost(t, proto.Session{SessionID: "chat-error", Assistant: true, Status: proto.StatusDone, State: proto.StateIdle})
	host.setItems(proto.Item{ID: "err-a", Role: "assistant", Kind: proto.KindText,
		Text: "API Error: 400 invalid_request_error: immediate failure"})
	c := New(host)
	c.SetTurnPoll(5 * time.Millisecond)
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	_, _, ok, why := c.waitRunBackground(&scheduledWatchWindow{ctx: ctx}, "server", "chat-error", "missing-key")
	if ok || why != "turn_error" {
		t.Fatalf("waitRunBackground = (ok=%v, why=%q), want false/turn_error", ok, why)
	}
}

type pageEvidenceTurnHost struct {
	*laggingTurnHost
	status  string
	writer  db.AssistantPageWriter
	at      time.Time
	version int64
	calls   int
}

func (h *pageEvidenceTurnHost) PageRoutineRunEvidence(context.Context, Task, ScheduleRun) (string, db.AssistantPageWriter, time.Time, int64) {
	h.calls++
	return h.status, h.writer, h.at, h.version
}
func (h *pageEvidenceTurnHost) PageStatusChanged(string)       {}
func (h *pageEvidenceTurnHost) Lang(context.Context) i18n.Lang { return i18n.En }

func TestWatchScheduledRunPageEvidenceGatesSuccess(t *testing.T) {
	for _, tc := range []struct {
		name        string
		status      string
		interrupted bool
		wantOK      bool
	}{
		{name: "current", status: "current", wantOK: true},
		{name: "missing", status: "missing"},
		{name: "superseded", status: "superseded"},
		{name: "unreadable", status: "unreadable"},
		{name: "interrupted", status: "current", interrupted: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			now := time.Now().UTC()
			working := proto.Session{MachineID: "server", SessionID: "chat-page", Assistant: true, Status: proto.StatusWorking, State: proto.StateWorking}
			host := &pageEvidenceTurnHost{laggingTurnHost: newLaggingHost(t, working), status: tc.status,
				writer: db.AssistantPageWriter{Kind: db.AssistantPageByRoutine, Machine: "server", Session: "chat-page", RunID: "run-page"}, at: now, version: 3}
			c := New(host)
			c.SetTurnPoll(5 * time.Millisecond)
			task := Task{ID: "patrol", Title: "Patrol", Prompt: "Check status.", Repeat: RepeatInterval, EveryMinutes: 30,
				Enabled: true, MachineID: "server", SessionID: "chat-page", LastSessionID: "chat-page", PageID: "pg_test"}
			c.sched.Loaded = true
			c.sched.Tasks = []Task{task}
			key := c.OpenTaskStateDraft()
			task.StateRunKey = key
			prompt := settlementPrompt(task, key, now)
			run := ScheduleRun{ID: "run-page", Kind: "routine", RefID: task.ID, Title: task.Title, Due: now, At: now,
				Status: RunOK, MachineID: "server", SessionID: "chat-page"}
			c.sched.Runs = []ScheduleRun{run}
			c.NoteRound("server", "chat-page", task.ID, "", now)
			host.setItems(prompt, proto.Item{ID: "reply", Role: "assistant", Kind: proto.KindText, Text: "Done"}, turnDurationItem())
			if _, err := c.ToolScheduleStateSet(t.Context(), "server", "chat-page", json.RawMessage(`{"run_key":"`+key+`","text":"page-cursor"}`)); err != nil {
				t.Fatal(err)
			}
			workingSeen := make(chan struct{}, 1)
			host.script.onSession = func(session proto.Session) {
				if session.Status == proto.StatusWorking {
					select {
					case workingSeen <- struct{}{}:
					default:
					}
				}
			}
			watched := make(chan struct{})
			go func() {
				defer close(watched)
				c.WatchScheduledRun(run, task, assistantwire.Device{ID: "server", Name: "Example computer", Online: true})
			}()
			<-workingSeen
			final := proto.Session{MachineID: "server", SessionID: "chat-page", Assistant: true, Status: proto.StatusDone, State: proto.StateIdle}
			if tc.interrupted {
				final.Status = proto.StatusInterrupted
			}
			host.setSession(final)
			select {
			case <-watched:
			case <-time.After(3 * time.Second):
				t.Fatal("page routine watcher did not settle")
			}
			c.sched.Mu.Lock()
			note, outcome := c.sched.Tasks[0].StateNote, c.sched.Runs[0].Status
			c.sched.Mu.Unlock()
			if tc.wantOK {
				if outcome != RunOK || note == nil || note.Text != "page-cursor" {
					t.Fatalf("verified page run: status=%s state=%+v", outcome, note)
				}
			} else if outcome != RunFailed || note != nil {
				t.Fatalf("non-current page run: status=%s state=%+v", outcome, note)
			}
			if host.calls == 0 && !tc.interrupted {
				t.Fatal("page evidence was not checked")
			}
		})
	}
}

type decisionLogHost struct {
	*roundTrackingTestHost
	lines []string
}

func (h *decisionLogHost) Logf(format string, args ...any) {
	h.lines = append(h.lines, fmt.Sprintf(format, args...))
}

func TestWatchDecisionLogHasEvidenceButNoPromptOrStateText(t *testing.T) {
	host := &decisionLogHost{roundTrackingTestHost: &roundTrackingTestHost{runCtx: t.Context()}}
	c := New(host)
	key := c.OpenTaskStateDraft()
	c.sched.Mu.Lock()
	c.sched.StateDrafts[key] = TaskStateDraft{Session: "chat-log", Text: "private state contents"}
	c.sched.Mu.Unlock()
	items := []proto.Item{
		{ID: "prompt-private", Role: "user", Kind: proto.KindText, Text: "private prompt contents"},
		{ID: "tu-last", Role: "assistant", Kind: proto.KindToolUse, ToolUseID: "c1"},
	}
	d := watchSettlement{exitReason: "prompt_unknown_limit"}
	d.observe(items, key)
	d.staged = true
	c.logWatchSettlement(ScheduleRun{ID: "run-log", SessionID: "chat-log"}, key, d)
	if len(host.lines) != 1 {
		t.Fatalf("logged %d lines, want 1", len(host.lines))
	}
	line := host.lines[0]
	for _, field := range []string{
		"exit_reason=prompt_unknown_limit", "prompt_status=missing", "prompt_found=false",
		"last_item_id=tu-last", "last_item_kind=tool_use", "terminal=false", "staged=true", "items=2",
	} {
		if !strings.Contains(line, field) {
			t.Fatalf("decision log %q does not contain %q", line, field)
		}
	}
	if strings.Contains(line, "private prompt contents") || strings.Contains(line, "private state contents") {
		t.Fatalf("decision log leaked prompt or state text: %q", line)
	}
}

func TestWatchScheduledRunNonConcreteNeedsYouWaitsForEvidenceOrCap(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		runCtx, cancel := context.WithCancel(context.Background())
		defer func() { cancel(); synctest.Wait() }()
		now := time.Now().UTC()
		working := proto.Session{MachineID: "mac", SessionID: "chat-wait", Assistant: true,
			Status: proto.StatusWorking, State: proto.StateWorking, UpdatedAt: now}
		c, host, base := newTransientHarness(t, "patrol", runCtx, working)
		c.SetTurnPoll(time.Second)
		task := Task{ID: "patrol", Title: "Patrol", Prompt: "Check status.", Repeat: RepeatInterval, EveryMinutes: 30,
			Enabled: true, MachineID: "mac", SessionID: "chat-wait", LastSessionID: "chat-wait"}
		key := c.OpenTaskStateDraft()
		task.StateRunKey = key
		run := ScheduleRun{ID: "run-wait", Kind: "routine", RefID: task.ID, Title: task.Title, Due: now, At: now, Of: now,
			Status: RunOK, Phase: assistantwire.ScheduleAccepted, MachineID: "mac", SessionID: "chat-wait"}
		task.promptRunID = run.ID
		c.sched.Tasks = []Task{task}
		c.RecordRun(run)
		prompt := settlementPrompt(task, key, now)
		host.setItems(prompt)
		c.noteRunRound("mac", "chat-wait", task.ID, "", run.ID, now)

		watched := make(chan struct{})
		go func() {
			defer close(watched)
			c.WatchScheduledRun(run, task, assistantwire.Device{ID: "mac", Name: "Example computer", Online: true}, ScheduledRunWatch{Timeout: 90 * time.Second})
		}()
		<-time.After(2 * time.Second)
		synctest.Wait()
		base.SetSessions("mac", proto.Session{MachineID: "mac", SessionID: "chat-wait", Assistant: true,
			Status: proto.StatusBlocked, State: proto.StateNeedsYou, Rev: 1, UpdatedAt: now})

		// Cross both the turn watcher's and state settlement's 30-second non-concrete needs-you grace. Neither is
		// current-run terminal evidence, so the phased run must still own its live round and draft.
		<-time.After(65 * time.Second)
		synctest.Wait()
		select {
		case <-watched:
			t.Fatal("non-concrete needs-you without terminal evidence settled before the watch cap")
		default:
		}
		if _, live := c.LiveRound("mac", "chat-wait", time.Now()); !live {
			t.Fatal("non-concrete needs-you closed the live round")
		}
		if _, err := c.ToolScheduleStateSet(t.Context(), "mac", "chat-wait", stateSetArgs(key, "cursor-wait")); err != nil {
			t.Fatalf("non-concrete needs-you closed the state draft: %v", err)
		}

		<-time.After(30 * time.Second)
		synctest.Wait()
		select {
		case <-watched:
		default:
			t.Fatal("non-concrete needs-you did not settle at the hard watch cap")
		}
		got := c.sched.Runs[0]
		if got.Status != RunFailed || got.Phase != assistantwire.ScheduleUnconfirmed {
			t.Fatalf("watch-cap outcome = %+v, want unknown without a confirmed result", got)
		}
		if sends, _ := host.sendRecords(); len(sends) != 0 {
			t.Fatalf("unknown needs-you outcome caused %d replacement sends", len(sends))
		}
	})
}

type newerDraftStore struct {
	*stateCommitStore
	afterSave func()
}

func (s *newerDraftStore) PutSetting(ctx context.Context, key string, value any) error {
	if err := s.stateCommitStore.PutSetting(ctx, key, value); err != nil {
		return err
	}
	if key == TasksKey && s.afterSave != nil {
		after := s.afterSave
		s.afterSave = nil
		after()
	}
	return nil
}

func TestWatchScheduledRunStateCommitDoesNotDiscardNewerDraft(t *testing.T) {
	now := time.Now().UTC()
	working := proto.Session{MachineID: "mac", SessionID: "chat-state", Assistant: true,
		Status: proto.StatusWorking, State: proto.StateWorking}
	c, host, base := newTransientHarness(t, "patrol", t.Context(), working)
	store := &newerDraftStore{stateCommitStore: &stateCommitStore{Store: base.MemStore()}}
	base.SetStore(store)
	c.SetTurnPoll(5 * time.Millisecond)
	c.SetTransientRetryPolicy(1, 1, 5*time.Millisecond, 10*time.Millisecond, 5*time.Millisecond, 10*time.Millisecond)

	task := Task{ID: "patrol", Title: "Patrol", Prompt: "Check status.", Repeat: RepeatInterval, EveryMinutes: 30,
		Enabled: true, MachineID: "mac", SessionID: "chat-state", LastSessionID: "chat-state"}
	key := c.OpenTaskStateDraft()
	task.StateRunKey = key
	c.sched.Tasks = []Task{task}
	prompt := settlementPrompt(task, key, now)
	run := ScheduleRun{ID: "run-state", Kind: "routine", RefID: task.ID, Title: task.Title, Due: now, At: now,
		Status: RunOK, MachineID: "mac", SessionID: "chat-state"}
	c.sched.Runs = []ScheduleRun{run}
	c.sched.Mu.Lock()
	c.sched.StateDrafts[key] = TaskStateDraft{Machine: "mac", Session: "chat-state", Text: "cursor-before"}
	c.sched.Mu.Unlock()
	host.setItems(prompt, proto.Item{ID: "reply", Role: "assistant", Kind: proto.KindText, Text: "Done"}, turnDurationItem())

	store.afterSave = func() {
		// SaveLocked holds the schedule lock through this call. Stage a newer value before the exact-snapshot deletion.
		draft := c.sched.StateDrafts[key]
		draft.Text = "cursor-after"
		c.sched.StateDrafts[key] = draft
	}
	watched := make(chan struct{})
	go func() {
		defer close(watched)
		c.WatchScheduledRun(run, task, assistantwire.Device{ID: "mac", Name: "Example computer", Online: true})
	}()
	<-time.After(2 * c.TurnPoll())
	base.SetSessions("mac", proto.Session{MachineID: "mac", SessionID: "chat-state", Assistant: true,
		Status: proto.StatusDone, State: proto.StateIdle})
	select {
	case <-watched:
	case <-time.After(3 * time.Second):
		t.Fatal("watcher did not settle after the draft changed during its commit")
	}

	c.sched.Mu.Lock()
	draft, open := c.sched.StateDrafts[key]
	note, got := c.sched.Tasks[0].StateNote, c.sched.Runs[0]
	c.sched.Mu.Unlock()
	if !open || draft.Text != "cursor-after" {
		t.Fatalf("the watcher's deferred cleanup discarded the newer draft: %+v, open=%t", draft, open)
	}
	if note == nil || note.Text != "cursor-before" {
		t.Fatalf("the durably saved snapshot = %+v, want cursor-before", note)
	}
	if got.Status != RunFailed || got.Phase != assistantwire.ScheduleUnconfirmed {
		t.Fatalf("a changed state snapshot became a confirmed outcome: %+v", got)
	}
	if sends, _ := host.sendRecords(); len(sends) != 0 {
		t.Fatalf("the unknown state outcome caused %d replacement sends", len(sends))
	}
}
