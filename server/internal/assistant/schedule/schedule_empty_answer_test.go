package schedule

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistant/schedulebackoff"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

// emptyAnswerHost turns the transient harness into a fake empty-answer host (#26235): every turn the task sends
// ends with nothing from the model (no reply, no tool call) unless reply is set.
type emptyAnswerHost struct {
	*transientTestHost
	base interface {
		SetSessions(string, ...proto.Session)
	}
	turns atomic.Int32
	reply atomic.Value // string: "" answers with nothing
}

const emptyTaskPrompt = "Check status"

// noOwnModel is a task without its own launcher / model / effort (no task.<id> model record).
var noOwnModel assistantwire.ModelBinding

func (e *emptyAnswerHost) DirectionTaskPrompt(_ context.Context, t Task, due, now time.Time, loc *time.Location, manual, kb bool) string {
	return TaskPrompt(t, due, now, loc, manual, kb, false)
}

func emptyAnswerPrompt(params map[string]any) string {
	text, _ := params["text"].(string)
	source, _ := params["message_source"].(*proto.MessageSource)
	return prompts.MessageSourceText(text, source)
}

// endTurn makes the conversation's latest turn the exact scheduled prompt sent by the component, followed by nothing
// (or by reply), ended.
func (e *emptyAnswerHost) endTurn(promptText string) {
	n := e.turns.Add(1)
	items := []proto.Item{{ID: fmt.Sprintf("ask-%d", n), Role: "user", Kind: proto.KindText, Text: promptText}}
	if reply, _ := e.reply.Load().(string); reply != "" {
		items = append(items, proto.Item{ID: fmt.Sprintf("reply-%d", n), Role: "assistant", Kind: proto.KindText, Text: reply})
	}
	items = append(items, proto.Item{ID: fmt.Sprintf("end-%d", n), Role: "assistant", Kind: "turn_duration"})
	e.setItems(items...)
	e.base.SetSessions("mac", proto.Session{MachineID: "mac", SessionID: "chat-1", Assistant: true,
		Status: proto.StatusDone, State: proto.StateIdle, UpdatedAt: time.Now().UTC()})
}

func newEmptyAnswerHarness(t *testing.T, runCtx context.Context, task Task) (*Component, *emptyAnswerHost) {
	t.Helper()
	now := time.Now().UTC()
	c, h, base := newTransientHarness(t, task.ID, runCtx, proto.Session{MachineID: "mac", SessionID: "chat-1", Assistant: true,
		Status: proto.StatusWorking, State: proto.StateWorking, UpdatedAt: now})
	c.SetTurnPoll(time.Second)
	e := &emptyAnswerHost{transientTestHost: h, base: base}
	c.host = e
	e.reply.Store("")
	h.onSend = func(_ int, params map[string]any) error {
		e.endTurn(emptyAnswerPrompt(params)) // the automatic retry's turn ends the same way
		return nil
	}
	c.sched.Tasks = []Task{task}
	return c, e
}

func emptyTestTask(now time.Time) Task {
	return Task{ID: "job", Title: "Routine", Prompt: emptyTaskPrompt, Repeat: RepeatInterval, EveryMinutes: 60,
		Enabled: true, MachineID: "mac", SessionID: "chat-1", LastRun: now, At: now.Add(time.Hour)}
}

// watchOneRun watches the task's run whose turn ends as the host says, then lets any automatic retry play out.
func watchOneRun(t *testing.T, c *Component, e *emptyAnswerHost, task Task) {
	t.Helper()
	now := time.Now().UTC()
	run := ScheduleRun{ID: fmt.Sprintf("run_%d", now.UnixNano()), Kind: "routine", RefID: task.ID, Title: task.Title,
		Due: now, At: now, Of: now, Status: RunOK, MachineID: "mac", SessionID: "chat-1"}
	c.sched.Mu.Lock()
	c.sched.Runs = append(c.sched.Runs, run)
	c.sched.Tasks[0].LastRun = now
	c.sched.Mu.Unlock()
	e.base.SetSessions("mac", proto.Session{MachineID: "mac", SessionID: "chat-1", Assistant: true,
		Status: proto.StatusWorking, State: proto.StateWorking, UpdatedAt: now})
	go c.WatchScheduledRun(run, task, assistantwire.Device{ID: "mac", Name: "mac", Online: true})
	synctest.Wait()
	<-time.After(2 * time.Second)
	synctest.Wait()
	prompt := settlementPrompt(task, task.StateRunKey, time.Now().UTC())
	e.endTurn(prompt.Text)
	<-time.After(10 * time.Minute) // past the fixed replay (RunRetryDelay) and its own turn
	synctest.Wait()
}

func (c *Component) testTask() Task {
	c.sched.Mu.Lock()
	defer c.sched.Mu.Unlock()
	return c.sched.Tasks[0]
}

func TestEmptyAnswersBackOffThenPauseForCooldown(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		runCtx, cancel := context.WithCancel(context.Background())
		defer func() { cancel(); synctest.Wait() }()
		task := emptyTestTask(time.Now().UTC())
		c, e := newEmptyAnswerHarness(t, runCtx, task)

		// One occurrence: its empty answer keeps the existing bounded retry (one replay), which comes back empty too.
		watchOneRun(t, c, e, task)
		if times, _ := e.sendRecords(); len(times) != 1 {
			t.Fatalf("automatic retries after the first empty answer = %d, want the one bounded replay", len(times))
		}
		got := c.testTask()
		if got.EmptyAnswerFails != 2 || !schedulebackoff.Active(got.EmptyAnswerUntil, time.Now()) {
			t.Fatalf("after two empty answers: fails %d, backoff until %v; want 2 and an armed backoff", got.EmptyAnswerFails, got.EmptyAnswerUntil)
		}
		if got.DeterministicFails != 0 || !got.FailureBackoffUntil.IsZero() {
			t.Fatalf("empty answers armed the deterministic backoff: %d, %v", got.DeterministicFails, got.FailureBackoffUntil)
		}
		// The task is due by its cadence, but the backoff holds it; a plain tick neither runs it nor clears the streak.
		c.sched.Mu.Lock()
		c.sched.Tasks[0].At = time.Now().Add(-time.Minute)
		c.sched.Mu.Unlock()
		c.RunDue(context.Background(), time.Now())
		synctest.Wait()
		if times, _ := e.sendRecords(); len(times) != 1 {
			t.Fatalf("a tick dispatched the task during its empty-answer backoff (%d sends)", len(times))
		}
		if got := c.testTask(); got.EmptyAnswerFails != 2 {
			t.Fatalf("a tick changed the streak to %d", got.EmptyAnswerFails)
		}
		if next := c.NextDue(context.Background(), time.Now()); !next.Equal(got.EmptyAnswerUntil) {
			t.Fatalf("next due %v, want the backoff deadline %v", next, got.EmptyAnswerUntil)
		}

		// The next occurrence comes back empty again: the cap pauses automatic runs for one cooldown, with one notice.
		pushesBefore := len(e.pushList())
		watchOneRun(t, c, e, c.testTask())
		if times, _ := e.sendRecords(); len(times) != 1 {
			t.Fatalf("an automatic retry went out after the cap (%d sends)", len(times))
		}
		got = c.testTask()
		resume := got.EmptyAnswerUntil
		paused := i18n.T(e.Lang(context.Background()), "assistant-schedule.empty_answer_paused", i18n.Args{
			"n": schedulebackoff.EmptyAnswerCap, "resume": resume.In(e.Location(context.Background())).Format("2006-01-02 15:04")})
		if got.EmptyAnswerFails != schedulebackoff.EmptyAnswerCap || got.LastError != paused {
			t.Fatalf("at the cap: fails %d, last error %q; want %d and %q", got.EmptyAnswerFails, got.LastError, schedulebackoff.EmptyAnswerCap, paused)
		}
		pushes := e.pushList()[pushesBefore:]
		if len(pushes) != 1 || !strings.Contains(pushes[0].Body, paused) {
			t.Fatalf("notices at the cap = %+v, want one saying when it resumes", pushes)
		}

		// Before the cooldown ends, ticks still do not run it and the view points at the resume deadline.
		before := resume.Add(-time.Minute)
		c.RunDue(context.Background(), before)
		synctest.Wait()
		if times, _ := e.sendRecords(); len(times) != 1 {
			t.Fatalf("a tick dispatched the task during its cooldown (%d sends)", len(times))
		}
		got = c.testTask()
		if got.EmptyAnswerFails != schedulebackoff.EmptyAnswerCap {
			t.Fatalf("a cooldown tick changed the streak to %d", got.EmptyAnswerFails)
		}
		if next := c.NextDue(context.Background(), before); !next.Equal(resume) {
			t.Fatalf("next due %v during the cooldown, want %v", next, resume)
		}
		if next := got.nextAfterEmptyHold(got.Next(before, time.UTC), before, got.emptyInput(noOwnModel)); !next.Equal(resume) {
			t.Fatalf("the view would show next run %v during the cooldown, want %v", next, resume)
		}

		// At the deadline the next scheduled run proceeds and starts a fresh empty-answer streak.
		c.RunDue(context.Background(), resume)
		synctest.Wait()
		if times, _ := e.sendRecords(); len(times) != 2 {
			t.Fatalf("the task was not dispatched after its cooldown (%d sends)", len(times))
		}
		got = c.testTask()
		if got.EmptyAnswerFails != 0 || !got.EmptyAnswerUntil.IsZero() || got.EmptyAnswerInput != "" {
			t.Fatalf("cooldown left the old streak: (%d, %v, %q)", got.EmptyAnswerFails, got.EmptyAnswerUntil, got.EmptyAnswerInput)
		}
		cancel()
		synctest.Wait()
	})
}

func TestEmptyAnswerThenSuccessClearsTheStreak(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		runCtx, cancel := context.WithCancel(context.Background())
		defer func() { cancel(); synctest.Wait() }()
		task := emptyTestTask(time.Now().UTC())
		c, e := newEmptyAnswerHarness(t, runCtx, task)
		// A transient empty answer: the run comes back empty, its bounded replay answers.
		e.transientTestHost.onSend = func(_ int, params map[string]any) error {
			e.reply.Store("All good")
			e.endTurn(emptyAnswerPrompt(params))
			return nil
		}
		watchOneRun(t, c, e, task)
		if times, _ := e.sendRecords(); len(times) != 1 {
			t.Fatalf("bounded replay sends = %d, want 1", len(times))
		}
		if got := c.testTask(); got.EmptyAnswerFails != 0 || !got.EmptyAnswerUntil.IsZero() || got.LastStatus != RunOK {
			t.Fatalf("after the replay succeeded: fails %d, until %v, status %q; want a cleared streak", got.EmptyAnswerFails, got.EmptyAnswerUntil, got.LastStatus)
		}
		cancel()
		synctest.Wait()
	})
}

func TestEmptyAnswerCapStopsAConsumedOneOffRetry(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		runCtx, cancel := context.WithCancel(context.Background())
		defer func() { cancel(); synctest.Wait() }()
		now := time.Now().UTC()
		task := emptyTestTask(now)
		task.Repeat, task.EveryMinutes, task.At, task.Enabled = RepeatOnce, 0, now, false // consumed when it was dispatched
		task.EmptyAnswerFails, task.EmptyAnswerUntil, task.EmptyAnswerInput = schedulebackoff.EmptyAnswerCap-1, now, task.emptyInput(noOwnModel)
		c, e := newEmptyAnswerHarness(t, runCtx, task)
		watchOneRun(t, c, e, task)
		if times, _ := e.sendRecords(); len(times) != 0 {
			t.Fatalf("the capped one-off sent %d automatic retries, want none", len(times))
		}
		got := c.testTask()
		if got.EmptyAnswerFails != schedulebackoff.EmptyAnswerCap {
			t.Fatalf("one-off streak %d, want %d", got.EmptyAnswerFails, schedulebackoff.EmptyAnswerCap)
		}
		// Any later automatic retry of it (a recovered durable wait included) is refused too.
		if _, ok := c.RetryStillDue(context.Background(), task.ID, ScheduleRun{RefID: task.ID, At: now.Add(-time.Hour), Status: RunFailed}); ok {
			t.Fatal("a capped, consumed one-off's retry is still due")
		}
		cancel()
		synctest.Wait()
	})
}

func TestEmptyAnswerStreakSurvivesReload(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		runCtx, cancel := context.WithCancel(context.Background())
		defer func() { cancel(); synctest.Wait() }()
		now := time.Now().UTC()
		task := emptyTestTask(now)
		task.At = now.Add(-time.Minute) // due
		task.EmptyAnswerFails, task.EmptyAnswerUntil, task.EmptyAnswerInput = schedulebackoff.EmptyAnswerCap, now.Add(time.Hour), task.emptyInput(noOwnModel)
		c, e := newEmptyAnswerHarness(t, runCtx, task)
		c.sched.Mu.Lock()
		if err := c.SaveLocked(&c.sched, []Task{task}); err != nil {
			c.sched.Mu.Unlock()
			t.Fatal(err)
		}
		c.sched.Mu.Unlock()

		// A restarted manager reads the schedule back from the store.
		again := NewWithFeatures(e.transientTestHost, nil, nil, e.PushRoutine)
		loaded := again.LoadSchedule(context.Background())
		loaded.Mu.Lock()
		if len(loaded.Tasks) != 1 {
			loaded.Mu.Unlock()
			t.Fatalf("reloaded %d tasks", len(loaded.Tasks))
		}
		got := loaded.Tasks[0]
		loaded.Mu.Unlock()
		if got.EmptyAnswerFails != task.EmptyAnswerFails || !got.EmptyAnswerUntil.Equal(task.EmptyAnswerUntil) || got.EmptyAnswerInput != task.EmptyAnswerInput {
			t.Fatalf("reloaded streak = (%d, %v, %q), want (%d, %v, %q)", got.EmptyAnswerFails, got.EmptyAnswerUntil, got.EmptyAnswerInput,
				task.EmptyAnswerFails, task.EmptyAnswerUntil, task.EmptyAnswerInput)
		}
		e.base.SetSessions("mac", proto.Session{MachineID: "mac", SessionID: "chat-1", Assistant: true,
			Status: proto.StatusDone, State: proto.StateIdle, UpdatedAt: now})
		again.RunDue(context.Background(), now)
		synctest.Wait()
		if times, _ := e.sendRecords(); len(times) != 0 {
			t.Fatalf("the reloaded capped task was dispatched (%d sends)", len(times))
		}
		// The same persisted deadline releases the reloaded task and starts a fresh streak after the cooldown.
		again.RunDue(context.Background(), now.Add(2*time.Hour))
		synctest.Wait()
		if times, _ := e.sendRecords(); len(times) != 1 {
			t.Fatalf("the reloaded task was not dispatched after its cooldown (%d sends)", len(times))
		}
		if got := again.testTask(); got.EmptyAnswerFails != 0 || !got.EmptyAnswerUntil.IsZero() || got.EmptyAnswerInput != "" {
			t.Fatalf("the reloaded cooldown left the old streak: (%d, %v, %q)", got.EmptyAnswerFails, got.EmptyAnswerUntil, got.EmptyAnswerInput)
		}
		cancel()
		synctest.Wait()
	})
}

func TestEmptyAnswerStreakClearsOnOwnerAction(t *testing.T) {
	now := time.Now().UTC()
	capped := emptyTestTask(now)
	capped.EmptyAnswerFails, capped.EmptyAnswerUntil, capped.EmptyAnswerInput = schedulebackoff.EmptyAnswerCap, now.Add(time.Hour), capped.emptyInput(noOwnModel)

	// Bookkeeping a run or a tick changes (its time, its status, its own conversation) keeps the task held.
	ticked := capped
	ticked.Started(now.Add(time.Hour))
	ticked.ended(RunSkipped, "x", now.Add(time.Hour))
	ticked.RunSessionID, ticked.At, ticked.Title = "chat-2", now.Add(2*time.Hour), "Renamed"
	if held, _ := ticked.emptyHold(now.Add(time.Minute), ticked.emptyInput(noOwnModel)); !held {
		t.Fatal("run bookkeeping or a rename released the capped task")
	}
	// A meaningful change of what it runs releases it.
	for name, edit := range map[string]func(*Task){
		"prompt":  func(t *Task) { t.Prompt = "Check status and say why" },
		"model":   func(t *Task) { t.Model, t.ModelRevision = "other", 2 },
		"machine": func(t *Task) { t.ExecutionMachineID = "mini" },
	} {
		changed := capped
		edit(&changed)
		if held, backoff := changed.emptyHold(now, changed.emptyInput(noOwnModel)); held || backoff {
			t.Fatalf("a %s change did not release the capped task", name)
		}
	}
	// Switching it back on is the owner's explicit retry.
	off := capped
	off.Enabled = false
	on := off
	on.Enabled = true
	DisabledTransition(off, &on, now)
	if on.EmptyAnswerFails != 0 || !on.EmptyAnswerUntil.IsZero() {
		t.Fatalf("re-enable kept the streak: %d, %v", on.EmptyAnswerFails, on.EmptyAnswerUntil)
	}
}

func TestRunNowClearsTheEmptyAnswerStreak(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		runCtx, cancel := context.WithCancel(context.Background())
		defer func() { cancel(); synctest.Wait() }()
		now := time.Now().UTC()
		task := emptyTestTask(now)
		task.EmptyAnswerFails, task.EmptyAnswerUntil, task.EmptyAnswerInput = schedulebackoff.EmptyAnswerCap, now.Add(time.Hour), task.emptyInput(noOwnModel)
		c, e := newEmptyAnswerHarness(t, runCtx, task)
		e.reply.Store("All good")
		if _, err := c.RunTaskNow(context.Background(), task.ID, now); err != nil {
			t.Fatal(err)
		}
		if got := c.testTask(); got.EmptyAnswerFails != 0 || !got.EmptyAnswerUntil.IsZero() || got.EmptyAnswerInput != "" {
			t.Fatalf("Run now kept the streak: (%d, %v, %q)", got.EmptyAnswerFails, got.EmptyAnswerUntil, got.EmptyAnswerInput)
		}
		cancel()
		synctest.Wait()
	})
}

// TestEmptyAnswerCapReleasedByTheTaskOwnModel: the apps and the schedule tools keep a task's own launcher, model and
// effort in its model record (task.<id>), not in the Task. Changing only that releases the cap; a change of the main
// chat's model, which is not the task's own, does not.
func TestEmptyAnswerCapReleasedByTheTaskOwnModel(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		runCtx, cancel := context.WithCancel(context.Background())
		defer cancel()
		now := time.Now().UTC()
		task := emptyTestTask(now)
		task.At = now.Add(-time.Minute) // due
		c, e := newEmptyAnswerHarness(t, runCtx, task)
		ctx := context.Background()
		// An effort of its own: the task keeps running into its source conversation, where a model of its own would
		// need a conversation of its own (taskExecutionNeedsOwnChat).
		own := assistantwire.ModelBinding{Effort: "low"}
		saveOwn := func(b assistantwire.ModelBinding) {
			t.Helper()
			r, err := c.host.Models().ModelRecord(ctx, "task."+task.ID)
			if err == nil {
				err = c.host.Models().SaveModelRecord(ctx, "task."+task.ID, r.Revision, b)
			}
			if err != nil {
				t.Fatal(err)
			}
		}
		saveOwn(own)
		// Capped while it ran with that binding: the fingerprint the record path keeps (emptyInputOf).
		c.sched.Mu.Lock()
		c.sched.Tasks[0].EmptyAnswerFails, c.sched.Tasks[0].EmptyAnswerUntil = schedulebackoff.EmptyAnswerCap, now.Add(time.Hour)
		c.sched.Tasks[0].EmptyAnswerInput = c.emptyInputOf(ctx, c.sched.Tasks[0])
		c.sched.Mu.Unlock()
		e.base.SetSessions("mac", proto.Session{MachineID: "mac", SessionID: "chat-1", Assistant: true,
			Status: proto.StatusDone, State: proto.StateIdle, UpdatedAt: now})
		c.RunDue(ctx, now)
		synctest.Wait()
		if times, _ := e.sendRecords(); len(times) != 0 {
			t.Fatalf("the capped task was dispatched (%d sends)", len(times))
		}
		// The main chat's model changes: not the task's own, so it stays held.
		if err := c.host.Models().SaveModelRecord(ctx, models.PurposeMain, 0, assistantwire.ModelBinding{Provider: "launcher.claude", Model: "main-model"}); err != nil {
			t.Fatal(err)
		}
		c.RunDue(ctx, now)
		synctest.Wait()
		if times, _ := e.sendRecords(); len(times) != 0 {
			t.Fatalf("a main chat model change released the capped task (%d sends)", len(times))
		}
		if next := c.NextDue(ctx, now); !next.Equal(now.Add(time.Hour)) {
			t.Fatalf("next due %v during the empty-answer cooldown, want %v", next, now.Add(time.Hour))
		}
		// A change of only the task's own launcher, model or effort, as the task editor and SetTaskModel write it,
		// releases it; the stored Task is untouched.
		stored := c.testTask()
		for name, change := range map[string]assistantwire.ModelBinding{
			"launcher": {Provider: "launcher.codex", Effort: "low"},
			"model":    {Model: "other-model", Effort: "low"},
			"effort":   {Effort: "high"},
		} {
			saveOwn(change)
			if capped, backoff := c.emptyHoldOf(ctx, stored, now); capped || backoff {
				t.Fatalf("a change of the task's own %s did not release it", name)
			}
			saveOwn(own)
			if capped, _ := c.emptyHoldOf(ctx, stored, now); !capped {
				t.Fatalf("restoring the task's own %s left it released", name)
			}
		}
		saveOwn(assistantwire.ModelBinding{Effort: "high"})
		if after := c.testTask(); after.emptyInput(noOwnModel) != stored.emptyInput(noOwnModel) {
			t.Fatal("the model change touched the stored Task's fingerprint fields; the test no longer covers the record")
		}
		if next := c.NextDue(ctx, now); next.IsZero() {
			t.Fatal("no next due after the task's own effort changed")
		}
		c.RunDue(ctx, now)
		synctest.Wait()
		if times, _ := e.sendRecords(); len(times) != 1 {
			t.Fatalf("the task was not dispatched after its own effort changed (%d sends)", len(times))
		}
		cancel()
		synctest.Wait()
	})
}

// TestTaskEditKeepsEmptyAnswerRecordedDuringValidation: the owner's edit reads the task, waits for its validation
// (a structured prompt's edit can wait on the node for seconds) and only then commits. A run that records an empty
// answer in that window neither refuses the edit as a conflict nor loses the streak it recorded.
func TestTaskEditKeepsEmptyAnswerRecordedDuringValidation(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		runCtx, cancel := context.WithCancel(context.Background())
		defer cancel()
		now := time.Now().UTC()
		task := emptyTestTask(now)
		c, _ := newEmptyAnswerHarness(t, runCtx, task)
		ctx := context.Background()
		run := ScheduleRun{ID: "run_1", Kind: "routine", RefID: task.ID, Title: task.Title, Due: now, At: now, Of: now,
			Status: RunOK, MachineID: "mac", SessionID: "chat-1"}
		c.sched.Mu.Lock()
		c.sched.Runs = append(c.sched.Runs, run)
		c.sched.Mu.Unlock()

		// The edit starts: the route reads the task and prepares its execution change.
		old := c.testTask()
		edited := old
		edited.EveryMinutes = 30
		edit, err := c.prepareTaskExecutionEdit(ctx, old, &edited, map[string]json.RawMessage{})
		if err != nil {
			t.Fatal(err)
		}
		// While it is validated, the run's turn ends with an empty answer and the record path saves the streak.
		empty := run
		empty.emptyAnswer = true
		if _, err := c.UpdateRunResult(empty, RunFailed, emptyModelAnswer); err != nil {
			t.Fatal(err)
		}
		recorded := c.testTask()
		if recorded.EmptyAnswerFails != 1 {
			t.Fatalf("the run recorded a streak of %d, want 1", recorded.EmptyAnswerFails)
		}

		if err := c.commitTaskExecutionEdit(ctx, &old, edited, edit); err != nil {
			t.Fatalf("the edit raced by an empty-answer run was refused: %v", err)
		}
		got := c.testTask()
		if got.EveryMinutes != 30 {
			t.Fatalf("the edit was not saved: every %d minutes", got.EveryMinutes)
		}
		if got.EmptyAnswerFails != 1 || !got.EmptyAnswerUntil.Equal(recorded.EmptyAnswerUntil) || got.EmptyAnswerInput != recorded.EmptyAnswerInput {
			t.Fatalf("the edit lost the run's streak: (%d, %v, %q), want (1, %v, %q)", got.EmptyAnswerFails, got.EmptyAnswerUntil,
				got.EmptyAnswerInput, recorded.EmptyAnswerUntil, recorded.EmptyAnswerInput)
		}
		if got.LastStatus != RunFailed {
			t.Fatalf("the edit lost the run's status: %q", got.LastStatus)
		}
		cancel()
		synctest.Wait()
	})
}
