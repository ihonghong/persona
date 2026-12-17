//go:build !assistant_shard || assistant_schedule

package assistant

import (
	"encoding/json"
	"errors"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/schedule"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestScheduledTodoEvidenceAndStreakReset(t *testing.T) {
	for _, kind := range []string{"answer", "criterion", "explicit report"} {
		t.Run(kind, func(t *testing.T) {
			s, f, todo := scheduledTodoFixture(t)
			todo.Agents = []TodoAgent{{MachineID: "box", SessionID: "worker"}}
			putTodo(s, todo)
			answer := "An existing result"
			f.answerNode(DeviceSessionItems, func(machine string, _ json.RawMessage) (any, error) {
				text := "Nothing was started because execution slots are busy."
				if machine == "box" {
					text = answer
				}
				return map[string]any{"items": []proto.Item{{Kind: proto.KindText, Role: "assistant", Text: text}}}, nil
			})
			task := todoProgressTask(todo.ID)
			setTasks(s, task)
			assessTodoBaseline(t, s, task.ID)
			_, first := assessTodoRun(t, s, task.ID, nil)
			if first.State != "no_progress" || first.NoProgress != 1 {
				t.Fatalf("first: %+v", first)
			}
			_, moved := assessTodoRun(t, s, task.ID, func() {
				switch kind {
				case "answer":
					f.mu.Lock()
					answer = "Produced a new backfill artifact."
					f.mu.Unlock()
				case "criterion":
					cur, _ := s.todoNow(todo.ID)
					cur.Supervision.Criteria[0].State = "met"
					putTodo(s, cur)
				case "explicit report":
					s.noteProgress(t.Context(), todo.ID, TaskProgress{Kind: upReportProgress, Text: "Backfilled two batches", Step: 2, Steps: 10, At: time.Now()})
				}
			})
			if moved.State != "progress" || moved.NoProgress != 0 {
				t.Fatalf("%s did not reset the streak: %+v", kind, moved)
			}
			_, next := assessTodoRun(t, s, task.ID, nil)
			if next.State != "no_progress" || next.NoProgress != 1 {
				t.Fatalf("streak did not restart: %+v", next)
			}
			cur, _ := s.todoNow(todo.ID)
			if cur.Supervision.State == reviewNeedsUser {
				t.Fatal("nonconsecutive no-progress runs escalated to the owner")
			}
		})
	}
}

func TestScheduledTodoRepeatedReportAndBookkeepingAreNotProgress(t *testing.T) {
	s, _, todo := scheduledTodoFixture(t)
	task := todoProgressTask(todo.ID)
	setTasks(s, task)
	report := TaskProgress{Kind: upReportProgress, Text: "Completed two batches", Step: 2, Steps: 10, At: time.Now()}
	s.noteProgress(t.Context(), todo.ID, report)
	assessTodoBaseline(t, s, task.ID)
	assessTodoRun(t, s, task.ID, nil)
	_, result := assessTodoRun(t, s, task.ID, func() {
		cur, _ := s.todoNow(todo.ID)
		cur.UpdatedAt = time.Now().Add(time.Hour)
		cur.Notes = "Checked again; no work started."
		cur.Supervision.UpdatedAt = cur.UpdatedAt
		cur.Supervision.Criteria[0].Evidence = "The same state checked again"
		cur.Supervision.Criteria[0].At = &cur.UpdatedAt
		putTodo(s, cur)
		report.At = cur.UpdatedAt
		report.Line = "A refreshed display summary"
		s.noteProgress(t.Context(), todo.ID, report)
	})
	if result.State != "no_progress" || result.NoProgress != 2 {
		t.Fatalf("timestamp, evidence-only edit or identical report counted as progress: %+v", result)
	}
}

func TestScheduledTodoUnknownEvidenceDoesNotCount(t *testing.T) {
	s, f, todo := scheduledTodoFixture(t)
	task := todoProgressTask(todo.ID)
	setTasks(s, task)
	assessTodoBaseline(t, s, task.ID)
	assessTodoRun(t, s, task.ID, nil)
	todo.Agents = []TodoAgent{{MachineID: "box", SessionID: "worker"}}
	putTodo(s, todo)
	f.answerNode(DeviceSessionItems, func(machine string, _ json.RawMessage) (any, error) {
		if machine == "box" {
			return nil, errors.New("unreachable")
		}
		return map[string]any{"items": []proto.Item{}}, nil
	})
	_, result := assessTodoRun(t, s, task.ID, nil)
	if result.State != "unknown" || result.NoProgress != 1 {
		t.Fatalf("unreadable evidence changed the streak: %+v", result)
	}
	cur, _ := s.todoNow(todo.ID)
	if cur.Supervision.State == reviewNeedsUser {
		t.Fatal("unknown evidence escalated as a second no-progress run")
	}
}

func TestScheduledTodoNewAgentAdvancesWithUnreadableHistory(t *testing.T) {
	f := newFakeHub().withMachine()
	f.setSessions("box")
	s := New(Options{Hub: f, Logf: testLogf(t)})
	todo := Todo{ID: "backfill", Origin: "conv1", Supervision: &Supervision{Supervisor: "conv1"},
		Agents: []TodoAgent{{MachineID: "box", SessionID: "historical"}}}
	putTodo(s, todo)
	f.answerNode(DeviceSessionItems, func(machine string, _ json.RawMessage) (any, error) {
		switch machine {
		case "box":
			return nil, errors.New("unreachable")
		case "other-box":
			return map[string]any{"items": []proto.Item{{Kind: proto.KindText, Role: "assistant", Text: "Produced a new backfill artifact."}}}, nil
		default:
			return map[string]any{"items": []proto.Item{}}, nil
		}
	})
	task := todoProgressTask(todo.ID)
	setTasks(s, task)
	assessTodoBaseline(t, s, task.ID)
	_, unchanged := assessTodoRun(t, s, task.ID, nil)
	if unchanged.State != "unknown" || unchanged.NoProgress != 0 {
		t.Fatalf("unreadable history without new evidence: %+v", unchanged)
	}
	previous, _ := taskByID(s, task.ID)
	run, result := assessTodoRun(t, s, task.ID, func() {
		f.setSessions("other-box", proto.Session{MachineID: "other-box", SessionID: "replacement", Status: proto.StatusIdle})
		todo.Agents = append(todo.Agents, TodoAgent{MachineID: "other-box", SessionID: "replacement"})
		putTodo(s, todo)
	})
	after, _ := s.scheduledTodoSnapshot(t.Context(), task, run)
	if !after.Unknown || len(after.Answers) != 1 {
		t.Fatalf("expected a new answer alongside unreadable history: %+v", after)
	}
	if result.State != "progress" || result.NoProgress != 0 {
		t.Fatalf("the new Agent's answer did not count as progress: %+v", result)
	}
	if !schedule.ScheduledTodoAdvanced(previous.TodoProgress.Snapshot, after) {
		t.Fatal("the unreadable Agent masked progress from the new Agent")
	}
}

func TestScheduledTodoAdvancedWithIncompleteBaseline(t *testing.T) {
	store := &memStore{}
	store.FailKey(originsKey, errors.New("conversation origins unavailable"))
	s := New(Options{Hub: newFakeHub(), Store: func() Store { return store }, Logf: testLogf(t)})
	worker := TodoAgent{MachineID: "box", SessionID: "worker"}
	todo := Todo{ID: "backfill", Origin: "conv1", Supervision: &Supervision{Supervisor: "conv1"}, Agents: []TodoAgent{worker}}
	putTodo(s, todo)
	global, active := s.scheduledTodoSnapshot(t.Context(), todoProgressTask(todo.ID), schedule.ScheduleRun{})
	key := evidenceHash([2]string{worker.MachineID, worker.SessionID})
	if !active || !global.Unknown || !global.Unreadable[key] {
		t.Fatalf("expected an unreadable origins baseline: %+v", global)
	}

	partial := schedule.ScheduleTodoSnapshot{Unknown: true, Unreadable: map[string]bool{key: true}}
	recovered := schedule.ScheduleTodoSnapshot{Answers: map[string]string{key: "pre-existing answer"}}
	other := schedule.ScheduleTodoSnapshot{Answers: map[string]string{"another-agent": "answer"}}
	report := schedule.ScheduleTodoSnapshot{Report: "reported progress"}
	for _, tc := range []struct {
		name          string
		before, after schedule.ScheduleTodoSnapshot
		advanced      bool
	}{
		{"recovered Agent's old answer", partial, recovered, false},
		{"unseen Agent after origins read failure", global, other, false},
		{"unseen Agent after legacy global failure", schedule.ScheduleTodoSnapshot{Unknown: true}, other, false},
		{"unseen Agent after retaining a readable baseline", schedule.RetainTodoEvidence(schedule.ScheduleTodoSnapshot{}, global), other, true},
		{"first report with unreadable Agent", partial, report, true},
		{"first report after origins read failure", global, report, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := schedule.ScheduledTodoAdvanced(tc.before, tc.after); got != tc.advanced {
				t.Fatalf("scheduledTodoAdvanced = %v, want %v", got, tc.advanced)
			}
		})
	}
}

func TestScheduledTodoProgressAfterUnknownReadResetsKnownStreak(t *testing.T) {
	s, f, todo := scheduledTodoFixture(t)
	todo.Agents = []TodoAgent{{MachineID: "box", SessionID: "worker"}}
	putTodo(s, todo)
	unreadable, answer := false, "An existing artifact"
	f.answerNode(DeviceSessionItems, func(machine string, _ json.RawMessage) (any, error) {
		if machine == "box" && unreadable {
			return nil, errors.New("unreachable")
		}
		return map[string]any{"items": []proto.Item{{Kind: proto.KindText, Role: "assistant", Text: answer}}}, nil
	})
	task := todoProgressTask(todo.ID)
	setTasks(s, task)
	assessTodoBaseline(t, s, task.ID)
	assessTodoRun(t, s, task.ID, nil)
	f.mu.Lock()
	unreadable = true
	f.mu.Unlock()
	_, unknown := assessTodoRun(t, s, task.ID, nil)
	if unknown.State != "unknown" || unknown.NoProgress != 1 {
		t.Fatalf("unreadable run: %+v", unknown)
	}
	f.mu.Lock()
	unreadable, answer = false, "A new artifact produced while the node was unreachable"
	f.mu.Unlock()
	_, recovered := assessTodoRun(t, s, task.ID, nil)
	if recovered.State != "progress" || recovered.NoProgress != 0 {
		t.Fatalf("recovery lost observable progress against the last readable baseline: %+v", recovered)
	}
	_, next := assessTodoRun(t, s, task.ID, nil)
	if next.State != "no_progress" || next.NoProgress != 1 {
		t.Fatalf("an unknown read bridged two unrelated no-progress stretches: %+v", next)
	}
}

func TestScheduledTodoPersistedStreakOutlivesHistoryAndRestart(t *testing.T) {
	store := &memStore{}
	s, _ := newQuietServiceOn(t, store)
	s.superviseTimes.gather = time.Hour
	todo := Todo{ID: "persisted", Title: "Backfill", Origin: "conv1", Supervision: &Supervision{Supervisor: "conv1"}}
	putTodo(s, todo)
	task := todoProgressTask(todo.ID)
	setTasks(s, task)
	assessTodoBaseline(t, s, task.ID)
	first, _ := assessTodoRun(t, s, task.ID, nil)
	for i := 0; i <= schedule.MaxRuns; i++ {
		s.schedule().RecordRun(schedule.ScheduleRun{RefID: task.ID, Status: schedule.RunOK})
	}
	_, runs := scheduleState(s)
	for _, r := range runs {
		if r.ID == first.ID {
			t.Fatal("fixture did not evict the first assessment")
		}
	}
	other, _ := newQuietServiceTimed(t, store, heldSuperviseTimings())
	other.todoAskAfter = time.Nanosecond
	putTodo(other, todo)
	_, result := assessTodoRun(t, other, task.ID, nil)
	if result.State != "no_progress" || result.NoProgress != 2 {
		t.Fatalf("restart or bounded history lost the streak: %+v", result)
	}
	cur, _ := other.todoNow(todo.ID)
	if cur.Supervision.State != reviewNeedsUser || len(cur.Supervision.Reviews) != 1 {
		t.Fatalf("persisted second no-progress run did not create one decision: %+v", cur.Supervision)
	}
}

func TestScheduledTodoCompletionIsIdempotentAndOrdered(t *testing.T) {
	s, _, todo := scheduledTodoFixture(t)
	task := todoProgressTask(todo.ID)
	setTasks(s, task)
	assessTodoBaseline(t, s, task.ID)
	first, _ := assessTodoRun(t, s, task.ID, nil)
	s.schedule().FinishScheduledTodo(t.Context(), task, first)
	current, _ := taskByID(s, task.ID)
	if current.TodoProgress.NoProgress != 1 {
		t.Fatal("replaying the first completed run counted it twice")
	}
	second, _ := assessTodoRun(t, s, task.ID, nil)
	s.schedule().FinishScheduledTodo(t.Context(), task, second)
	s.schedule().FinishScheduledTodo(t.Context(), task, first)
	cur, _ := s.todoNow(todo.ID)
	current, _ = taskByID(s, task.ID)
	if current.TodoProgress.NoProgress != 2 || len(cur.Supervision.Reviews) != 1 {
		t.Fatalf("replays duplicated or replaced the decision: %+v %+v", current.TodoProgress, cur.Supervision)
	}
	older := schedule.ScheduleRun{RefID: task.ID, At: first.At.Add(-time.Minute), Status: schedule.RunOK, MachineID: "server", SessionID: "old"}
	older.ID = s.schedule().RecordRun(older)
	s.schedule().FinishScheduledTodo(t.Context(), task, older)
	current, _ = taskByID(s, task.ID)
	if current.TodoProgress.Run != second.ID || current.TodoProgress.NoProgress != 2 {
		t.Fatal("a late older run overwrote the current streak")
	}
}

func TestScheduledTodoInactiveAndExistingDecisionGuards(t *testing.T) {
	for _, kind := range []string{"done", "cancelled", "superseded", "paused", "existing decision"} {
		t.Run(kind, func(t *testing.T) {
			s, _, todo := scheduledTodoFixture(t)
			task := todoProgressTask(todo.ID)
			setTasks(s, task)
			assessTodoBaseline(t, s, task.ID)
			assessTodoRun(t, s, task.ID, nil)
			_, result := assessTodoRun(t, s, task.ID, func() {
				cur, _ := s.todoNow(todo.ID)
				now := time.Now()
				switch kind {
				case "done":
					cur.DoneAt = &now
				case "cancelled":
					cur.CancelledAt = &now
				case "superseded":
					cur.Lineage = []LineageStep{{TodoID: cur.ID, SupersededBy: "successor"}}
				case "paused":
					sc := s.schedule().LoadSchedule(t.Context())
					sc.Mu.Lock()
					sc.Tasks[0].Enabled = false
					sc.Mu.Unlock()
				case "existing decision":
					cur.Supervision.State = reviewNeedsUser
					cur.Supervision.Reviews = []TaskReview{{Verdict: reviewNeedsUser, Reason: "An existing owner question"}}
				}
				putTodo(s, cur)
			})
			cur, _ := s.todoNow(todo.ID)
			if kind == "existing decision" {
				if result.NoProgress != 2 || len(cur.Supervision.Reviews) != 1 || cur.Supervision.Reviews[0].Reason != "An existing owner question" {
					t.Fatal("a no-progress assessment overwrote another owner decision")
				}
			} else if result.State != "inactive" || result.NoProgress != 0 || len(cur.Supervision.Reviews) != 0 {
				t.Fatalf("inactive work escalated: %+v %+v", result, cur.Supervision)
			}
		})
	}
}

func TestScheduledTodoPersistenceFailureIsVisibleWithoutDoubleCount(t *testing.T) {
	for _, key := range []string{schedule.TasksKey, schedule.RunsKey} {
		t.Run(key, func(t *testing.T) {
			store := &scheduleWriteStore{Store: &memStore{}}
			s, _ := newQuietServiceOn(t, store)
			s.superviseTimes.gather = time.Hour
			todo := Todo{ID: "write-failure", Origin: "conv1", Supervision: &Supervision{Supervisor: "conv1"},
				Agents: []TodoAgent{{MachineID: "box", SessionID: "worker"}}}
			putTodo(s, todo)
			task := todoProgressTask(todo.ID)
			setTasks(s, task)
			assessTodoBaseline(t, s, task.ID)
			before, _ := s.scheduledTodoSnapshot(t.Context(), task, schedule.ScheduleRun{})
			task.TodoBefore = &before
			run := schedule.ScheduleRun{RefID: task.ID, Status: schedule.RunOK, At: time.Now(), MachineID: "server", SessionID: "check",
				TodoProgress: &schedule.ScheduleTodoAssessment{TodoID: todo.ID, State: "pending"}}
			run.ID = s.schedule().RecordRun(run)
			store.failWrites(key)
			s.schedule().FinishScheduledTodo(t.Context(), task, run)
			s.supervise.mu.Lock()
			signals := len(s.supervise.pending)
			told := false
			for _, signal := range s.supervise.pending {
				// The hub's check failed, about the task's Agent: never the check run's own conversation.
				told = told || signal.Todo == todo.ID && signal.Kind == sigCheck && signal.Report == checkErrorReport &&
					strings.Contains(signal.Detail, run.ID) && signal.Machine == "box" && signal.Session == "worker"
			}
			s.supervise.mu.Unlock()
			if signals == 0 || !told {
				t.Fatal("a failed assessment disappeared without a check signal to the supervisor")
			}
			runOf := func(runs []schedule.ScheduleRun) *schedule.ScheduleRun {
				t.Helper()
				i := slices.IndexFunc(runs, func(r schedule.ScheduleRun) bool { return r.ID == run.ID })
				if i < 0 {
					t.Fatal("the run under test is not in the history")
				}
				return &runs[i]
			}
			_, failedRuns := scheduleState(s)
			wantState := "error"
			if key == schedule.RunsKey {
				wantState = "no_progress"
			}
			if failed := runOf(failedRuns); failed.TodoProgress.State != wantState || failed.TodoProgress.Reason == "" {
				t.Fatalf("the failed write misrepresented the assessment: %+v", failed.TodoProgress)
			}
			if key == schedule.TasksKey {
				cur, _ := taskByID(s, task.ID)
				if cur.TodoProgress == nil || cur.TodoProgress.Run == run.ID {
					t.Fatal("a failed snapshot write published undurable no-progress evidence")
				}
				var persisted []schedule.ScheduleRun
				if _, err := store.Setting(t.Context(), schedule.RunsKey, &persisted); err != nil {
					t.Fatal(err)
				}
				if len(persisted) != 2 || runOf(persisted).TodoProgress.State != "error" {
					t.Fatal("the visible assessment error was not saved in run history")
				}
			}
			store.failWrites("")
			s.schedule().FinishScheduledTodo(t.Context(), task, run)
			cur, _ := taskByID(s, task.ID)
			if cur.TodoProgress == nil || cur.TodoProgress.NoProgress != 1 || !cur.TodoProgress.Signaled {
				t.Fatalf("a retried persistence write lost or double-counted the run: %+v", cur.TodoProgress)
			}
		})
	}
}

func TestScheduledTodoPartialWriteReplayAfterRestart(t *testing.T) {
	store := &scheduleWriteStore{Store: &memStore{}}
	s, _ := newQuietServiceOn(t, store)
	s.superviseTimes.gather = time.Hour
	todo := Todo{ID: "partial-write", Origin: "conv1", Supervision: &Supervision{Supervisor: "conv1"}}
	putTodo(s, todo)
	task := todoProgressTask(todo.ID)
	setTasks(s, task)
	assessTodoBaseline(t, s, task.ID)
	task.TodoBefore = &schedule.ScheduleTodoSnapshot{}
	run := schedule.ScheduleRun{RefID: task.ID, Status: schedule.RunOK, At: time.Now(), MachineID: "server", SessionID: "check",
		TodoProgress: &schedule.ScheduleTodoAssessment{TodoID: todo.ID, State: "pending"}}
	run.ID = s.schedule().RecordRun(run)
	store.failWrites(schedule.RunsKey)
	s.schedule().FinishScheduledTodo(t.Context(), task, run)
	current, _ := taskByID(s, task.ID)
	_, runs := scheduleState(s)
	i := slices.IndexFunc(runs, func(r schedule.ScheduleRun) bool { return r.ID == run.ID })
	if i < 0 || *runs[i].TodoProgress != current.TodoProgress.Assessment {
		t.Fatalf("history lost the committed assessment before restart: %+v %+v", runs, current.TodoProgress)
	}
	store.failWrites("")
	other, _ := newQuietServiceTimed(t, store, heldSuperviseTimings())
	putTodo(other, todo)
	current, _ = taskByID(other, task.ID)
	other.schedule().FinishScheduledTodo(t.Context(), current, run)
	current, _ = taskByID(other, task.ID)
	if current.TodoProgress.NoProgress != 1 || !current.TodoProgress.Signaled {
		t.Fatalf("a partially persisted assessment counted twice after restart: %+v", current.TodoProgress)
	}
	cur, _ := other.todoNow(todo.ID)
	if cur.Supervision.State == reviewNeedsUser {
		t.Fatal("one physical run became two no-progress runs after restart")
	}
}

func TestScheduledTodoHistoryFailureDoesNotSwallowEscalation(t *testing.T) {
	store := &scheduleWriteStore{Store: &memStore{}}
	s, _ := newQuietServiceOn(t, store)
	s.superviseTimes.gather = time.Hour
	s.todoAskAfter = time.Nanosecond
	todo := Todo{ID: "history-failure", Origin: "conv1", Supervision: &Supervision{Supervisor: "conv1"}}
	putTodo(s, todo)
	task := todoProgressTask(todo.ID)
	setTasks(s, task)
	assessTodoBaseline(t, s, task.ID)
	assessTodoRun(t, s, task.ID, nil)
	run, result := assessTodoRun(t, s, task.ID, func() { store.failWrites(schedule.RunsKey) })
	current, _ := taskByID(s, task.ID)
	cur, _ := s.todoNow(todo.ID)
	if result.State != "no_progress" || result.NoProgress != 2 || result != current.TodoProgress.Assessment ||
		current.TodoProgress.NoProgress != 2 || !current.TodoProgress.Escalated ||
		cur.Supervision.State != reviewNeedsUser || len(cur.Supervision.Reviews) != 1 {
		t.Fatalf("a failed history write swallowed escalation from durable evidence: assessment=%+v progress=%+v supervision=%+v",
			result, current.TodoProgress, cur.Supervision)
	}
	store.failWrites("")
	s.schedule().FinishScheduledTodo(t.Context(), current, run)
	cur, _ = s.todoNow(todo.ID)
	_, runs := scheduleState(s)
	last := runs[len(runs)-1].TodoProgress
	if len(cur.Supervision.Reviews) != 1 || last.State != "no_progress" || last.NoProgress != 2 {
		t.Fatalf("recovering history duplicated the decision or count: %+v %+v", last, cur.Supervision)
	}
}

func TestScheduledTodoOptionsAreLocalizedAndNeverAutoApplied(t *testing.T) {
	for _, lang := range []i18n.Lang{i18n.En, i18n.ZhHans, i18n.Ja} {
		t.Run(string(lang), func(t *testing.T) {
			s, f, todo := scheduledTodoFixture(t)
			f.mu.Lock()
			f.hello.Locale = string(lang)
			f.mu.Unlock()
			task := todoProgressTask(todo.ID)
			setTasks(s, task)
			ctx := t.Context()
			before, _ := s.scheduledTodoSnapshot(ctx, task, schedule.ScheduleRun{})
			task.TodoBefore = &before
			for i := 0; i < 3; i++ { // the baseline, then two runs without progress
				run := schedule.ScheduleRun{RefID: task.ID, At: time.Now(), Status: schedule.RunOK, MachineID: "server", SessionID: "check",
					TodoProgress: &schedule.ScheduleTodoAssessment{TodoID: todo.ID, State: "pending"}}
				run.ID = s.schedule().RecordRun(run)
				s.schedule().FinishScheduledTodo(ctx, task, run)
			}
			cur, _ := s.todoNow(todo.ID)
			review := cur.Supervision.Reviews[len(cur.Supervision.Reviews)-1]
			if len(review.Options) != 2 || review.Options[0].Label != i18n.T(lang, "assistant-schedule.todo_change") ||
				review.Options[1].Label != i18n.T(lang, "assistant-schedule.todo_wait") ||
				review.Reversible == nil || *review.Reversible || review.Deadline == nil {
				t.Fatalf("missing localized choices or an automatic strategy change: %+v", review)
			}
		})
	}
}

func TestScheduledTodoPromptAndUnlinkedExclusions(t *testing.T) {
	s, _, todo := scheduledTodoFixture(t)
	task := todoProgressTask(todo.ID)
	now := time.Now()
	if text := schedule.TaskPrompt(task, now, now, time.UTC, false, false, false); !strings.Contains(text, "Linked to-do: "+todo.ID) {
		t.Fatal("the scheduled run was not told its associated to-do")
	}
	for _, kind := range []string{"unlinked", "one shot"} {
		t.Run(kind, func(t *testing.T) {
			other := task
			if kind == "unlinked" {
				other.TodoID = ""
			} else {
				other.Repeat = schedule.RepeatOnce
			}
			setTasks(s, other)
			run := schedule.ScheduleRun{RefID: other.ID, At: now, Status: schedule.RunOK}
			run.ID = s.schedule().RecordRun(run)
			s.schedule().FinishScheduledTodo(t.Context(), other, run)
			cur, _ := taskByID(s, other.ID)
			if cur.TodoProgress != nil {
				t.Fatal("unlinked or one-shot work entered progress supervision")
			}
		})
	}
}

func TestScheduledTodoEditsKeepOrExplicitlyClearAssociation(t *testing.T) {
	s, f, todo := scheduledTodoFixture(t)
	attestScheduleOwnerTurn(t, s, f, "server", "conv1", "每天定时帮我新建或修改这个周期任务")
	task := todoProgressTask(todo.ID)
	task.At = time.Now().Add(time.Hour)
	task.TodoProgress = &schedule.ScheduleTodoProgress{Run: "previous", NoProgress: 1}
	setTasks(s, task)
	if _, err := runJSON(t, s, "conv1", "schedule_routine", map[string]any{"id": task.ID, "title": "Renamed", "user_requested": true}); err != nil {
		t.Fatal(err)
	}
	cur, _ := taskByID(s, task.ID)
	if cur.TodoID != todo.ID || cur.TodoProgress == nil || cur.TodoProgress.NoProgress != 1 {
		t.Fatal("omitting the association on an edit discarded the baseline")
	}
	raw := scheduleJSON(t, cur)
	raw["todo_id"] = "another-to-do"
	raw["todo_progress"] = map[string]any{"no_progress": 100}
	body, _ := json.Marshal(raw)
	if w := scheduleRequest(s, "PUT", "tasks/"+task.ID, string(body)); w.Code != 200 {
		t.Fatalf("client edit: %d %s", w.Code, w.Body)
	}
	cur, _ = taskByID(s, task.ID)
	if cur.TodoID != todo.ID || cur.TodoProgress.NoProgress != 1 {
		t.Fatal("a client spoofed hub-owned evidence or changed the scoped association")
	}
	if _, err := runJSON(t, s, "conv1", "schedule_routine", map[string]any{"id": task.ID, "todo_id": "", "user_requested": true}); err != nil {
		t.Fatal(err)
	}
	cur, _ = taskByID(s, task.ID)
	if cur.TodoID != "" || cur.TodoProgress != nil {
		t.Fatal("explicitly unlinking kept a previous task's progress state")
	}
}

func TestScheduledTodoNonOutputDoesNotResetStreak(t *testing.T) {
	// A tool's result alone is no call; tool calls themselves are TestScheduledTodoToolCallsAreWorkWaitsAreNot's.
	for _, kind := range []string{"API error", "tool result", "own summary", "released agent", "blocked report"} {
		t.Run(kind, func(t *testing.T) {
			s, f, todo := scheduledTodoFixture(t)
			todo.Agents = []TodoAgent{{MachineID: "box", SessionID: "worker"}}
			putTodo(s, todo)
			items := []proto.Item{{Kind: proto.KindText, Role: "assistant", Text: "An earlier artifact"}}
			f.answerNode(DeviceSessionItems, func(string, json.RawMessage) (any, error) {
				return map[string]any{"items": items}, nil
			})
			task := todoProgressTask(todo.ID)
			if kind == "own summary" {
				task.MachineID, task.SessionID = "box", "worker"
			}
			setTasks(s, task)
			assessTodoBaseline(t, s, task.ID)
			_, result := assessTodoRun(t, s, task.ID, func() {
				f.mu.Lock()
				items = []proto.Item{{Kind: proto.KindText, Role: "assistant", Text: "Another status summary"}}
				if kind == "API error" {
					items[0].Text = "API Error: overloaded"
				} else if kind == "tool result" {
					items[0].Kind = proto.KindToolResult
				}
				f.mu.Unlock()
				switch kind {
				case "released agent":
					cur, _ := s.todoNow(todo.ID)
					now := time.Now()
					cur.Agents[0].ReleasedAt = &now
					putTodo(s, cur)
				case "blocked report":
					f.mu.Lock()
					items[0].Text = "An earlier artifact"
					f.mu.Unlock()
					s.noteProgress(t.Context(), todo.ID, TaskProgress{Kind: upReportBlocked, Text: "Still waiting for a slot", At: time.Now()})
				}
			})
			if result.State != "no_progress" || result.NoProgress != 1 {
				t.Fatalf("%s counted as new task output: %+v", kind, result)
			}
		})
	}
}

func pendingTodoRun(t *testing.T, s *Service, id string, at time.Time) (schedule.Task, schedule.ScheduleRun) {
	t.Helper()
	task, ok := taskByID(s, id)
	if !ok {
		t.Fatal("missing recurring task")
	}
	before, _ := s.scheduledTodoSnapshot(t.Context(), task, schedule.ScheduleRun{})
	task.TodoBefore = &before
	run := schedule.ScheduleRun{RefID: task.ID, At: at, Status: schedule.RunOK, MachineID: "server", SessionID: "check",
		TodoProgress: &schedule.ScheduleTodoAssessment{TodoID: task.TodoID, State: "pending"}}
	run.ID = s.schedule().RecordRun(run)
	return task, run
}

func TestScheduledTodoPriorConversationsRemainExcluded(t *testing.T) {
	store := &memStore{}
	s, f := newQuietServiceOn(t, store)
	s.superviseTimes.gather = time.Hour
	todo := Todo{ID: "prior-conversations", Origin: "conv1", Supervision: &Supervision{Supervisor: "conv1"}}
	putTodo(s, todo)
	task := todoProgressTask(todo.ID)
	task.FreshEachRun = true
	task.RunMachineID, task.RunSessionID = "server", "latest-patrol"
	setTasks(s, task)
	s.originSet(t.Context(), "server", "older-patrol", OriginTask, task.ID, "")
	s.originSet(t.Context(), "server", "latest-patrol", OriginTask, task.ID, "")
	f.answerNode(DeviceSessionItems, func(string, json.RawMessage) (any, error) {
		return map[string]any{"items": []proto.Item{{Kind: proto.KindText, Role: "assistant", Text: "Checked again; no batch started"}}}, nil
	})
	assessTodoBaseline(t, s, task.ID)
	_, result := assessTodoRun(t, s, task.ID, func() {
		cur, _ := s.todoNow(todo.ID)
		cur.Agents = []TodoAgent{{MachineID: "server", SessionID: "older-patrol"}}
		putTodo(s, cur)
	})
	if result.State != "no_progress" || result.NoProgress != 1 {
		t.Fatalf("an older FreshEachRun conversation counted its own output as task progress: %+v", result)
	}
	for i := 0; i <= schedule.MaxRuns; i++ {
		s.schedule().RecordRun(schedule.ScheduleRun{RefID: "unrelated", Status: schedule.RunOK})
	}
	cur, _ := s.todoNow(todo.ID)
	// The database holds the first manager's pending signal: the second one's timings are set before its timer is.
	s, f = newQuietServiceTimed(t, store, heldSuperviseTimings())
	putTodo(s, cur)
	f.answerNode(DeviceSessionItems, func(string, json.RawMessage) (any, error) {
		return map[string]any{"items": []proto.Item{{Kind: proto.KindText, Role: "assistant", Text: "A different patrol summary, still no batch"}}}, nil
	})
	_, result = assessTodoRun(t, s, task.ID, nil)
	if result.State != "no_progress" || result.NoProgress != 2 {
		t.Fatalf("restart or bounded history lost the old conversation's ownership: %+v", result)
	}
}

func TestScheduledTodoUnknownBaselineDoesNotInventProgress(t *testing.T) {
	for _, initialStreak := range []bool{false, true} {
		t.Run(strconv.FormatBool(initialStreak), func(t *testing.T) {
			s, f, todo := scheduledTodoFixture(t)
			task := todoProgressTask(todo.ID)
			setTasks(s, task)
			if initialStreak {
				assessTodoBaseline(t, s, task.ID)
				assessTodoRun(t, s, task.ID, nil)
			}
			todo.Agents = []TodoAgent{{MachineID: "box", SessionID: "worker"}}
			putTodo(s, todo)
			unreadable := true
			f.answerNode(DeviceSessionItems, func(machine string, _ json.RawMessage) (any, error) {
				if machine == "box" && unreadable {
					return nil, errors.New("temporarily unreachable")
				}
				return map[string]any{"items": []proto.Item{{Kind: proto.KindText, Role: "assistant", Text: "A pre-existing artifact"}}}, nil
			})
			_, unknown := assessTodoRun(t, s, task.ID, nil)
			// The first linked run is a baseline even when it cannot read an Agent; a later one is unknown.
			if want := map[bool]string{false: "baseline", true: "unknown"}[initialStreak]; unknown.State != want {
				t.Fatalf("an unreadable baseline was not %s: %+v", want, unknown)
			}
			f.mu.Lock()
			unreadable = false
			f.mu.Unlock()
			_, recovered := assessTodoRun(t, s, task.ID, nil)
			if recovered.State == "progress" || initialStreak && recovered.NoProgress != 2 {
				t.Fatalf("revealing an unchanged, pre-existing answer fabricated progress: %+v", recovered)
			}
		})
	}
}

func TestScheduledTodoNewWorkerAfterDispatchCanMakeProgress(t *testing.T) {
	for _, beforeDispatch := range []bool{false, true} {
		t.Run(strconv.FormatBool(beforeDispatch), func(t *testing.T) {
			s, f, todo := scheduledTodoFixture(t)
			task := todoProgressTask(todo.ID)
			setTasks(s, task)
			// A different schedule's conversation is not this schedule's own patrol output.
			s.originSet(t.Context(), "box", "worker", OriginTask, "another-schedule", "")
			f.answerNode(DeviceSessionItems, func(string, json.RawMessage) (any, error) {
				return map[string]any{"items": []proto.Item{{Kind: proto.KindText, Role: "assistant", Text: "Produced a new batch"}}}, nil
			})
			assessTodoRun(t, s, task.ID, nil)
			linkWorker := func() {
				cur, _ := s.todoNow(todo.ID)
				cur.Agents = []TodoAgent{{MachineID: "box", SessionID: "worker"}}
				putTodo(s, cur)
			}
			if beforeDispatch {
				linkWorker()
			}
			_, result := assessTodoRun(t, s, task.ID, func() {
				if !beforeDispatch {
					linkWorker()
				}
			})
			if result.State != "progress" || result.NoProgress != 0 {
				t.Fatalf("a real worker's new output was mistaken for old patrol output: %+v", result)
			}
		})
	}
}

func TestScheduledTodoPartialBaselineRetainsKnownEvidence(t *testing.T) {
	s, f, todo := scheduledTodoFixture(t)
	todo.Agents = []TodoAgent{{MachineID: "box", SessionID: "readable"}, {MachineID: "box", SessionID: "unreadable"}}
	putTodo(s, todo)
	answer := "An existing artifact"
	f.answerNode(DeviceSessionItems, func(machine string, raw json.RawMessage) (any, error) {
		var args struct {
			SessionID string `json:"session_id"`
		}
		_ = json.Unmarshal(raw, &args)
		if machine == "box" && args.SessionID == "unreadable" {
			return nil, errors.New("temporarily unreachable")
		}
		return map[string]any{"items": []proto.Item{{Kind: proto.KindText, Role: "assistant", Text: answer}}}, nil
	})
	task := todoProgressTask(todo.ID)
	setTasks(s, task)
	assessTodoRun(t, s, task.ID, nil)
	_, result := assessTodoRun(t, s, task.ID, func() {
		f.mu.Lock()
		answer = "A new artifact from the readable worker"
		f.mu.Unlock()
	})
	if result.State != "progress" || result.NoProgress != 0 {
		t.Fatalf("an unreadable peer hid a real change against known Agent evidence: %+v", result)
	}
}

func TestScheduledTodoKnownReportSurvivesUnreadableAgent(t *testing.T) {
	s, f, todo := scheduledTodoFixture(t)
	todo.Agents = []TodoAgent{{MachineID: "box", SessionID: "worker"}}
	putTodo(s, todo)
	unreadable := false
	f.answerNode(DeviceSessionItems, func(machine string, _ json.RawMessage) (any, error) {
		if machine == "box" && unreadable {
			return nil, errors.New("temporarily unreachable")
		}
		return map[string]any{"items": []proto.Item{{Kind: proto.KindText, Role: "assistant", Text: "An existing artifact"}}}, nil
	})
	task := todoProgressTask(todo.ID)
	setTasks(s, task)
	assessTodoRun(t, s, task.ID, nil)
	f.mu.Lock()
	unreadable = true
	f.mu.Unlock()
	_, result := assessTodoRun(t, s, task.ID, func() {
		s.noteProgress(t.Context(), todo.ID, TaskProgress{Kind: upReportProgress, Text: "Finished a new batch", At: time.Now()})
	})
	if result.State != "progress" || result.NoProgress != 0 {
		t.Fatalf("an unrelated Agent read failure hid an explicit new progress report: %+v", result)
	}
}

func TestScheduledTodoDelayedHistoryReplayPreservesNewerAssessment(t *testing.T) {
	for _, mode := range []string{"later", "same time", "same time restart", "same time evicted"} {
		t.Run(mode, func(t *testing.T) {
			store := &scheduleWriteStore{Store: &memStore{}}
			s, _ := newQuietServiceOn(t, store)
			s.superviseTimes.gather = time.Hour
			s.todoAskAfter = time.Nanosecond
			todo := Todo{ID: "delayed-replay", Origin: "conv1", Supervision: &Supervision{Supervisor: "conv1"}}
			putTodo(s, todo)
			task := todoProgressTask(todo.ID)
			setTasks(s, task)
			at := time.Now().UTC()
			baselineTask, baseline := pendingTodoRun(t, s, task.ID, at.Add(-time.Minute))
			s.schedule().FinishScheduledTodo(t.Context(), baselineTask, baseline)
			firstTask, first := pendingTodoRun(t, s, task.ID, at)
			store.failWrites(schedule.RunsKey)
			s.schedule().FinishScheduledTodo(t.Context(), firstTask, first)
			store.failWrites("")
			if mode == "later" {
				at = at.Add(time.Minute)
			}
			nextTask, next := pendingTodoRun(t, s, task.ID, at)
			s.schedule().FinishScheduledTodo(t.Context(), nextTask, next)
			current, _ := taskByID(s, task.ID)
			if current.TodoProgress.Run != next.ID || current.TodoProgress.NoProgress != 2 {
				t.Fatalf("a distinct physical run at the same time was lost: %+v", current.TodoProgress)
			}
			if strings.HasSuffix(mode, "evicted") {
				for i := 0; i <= schedule.MaxRuns; i++ {
					s.schedule().RecordRun(schedule.ScheduleRun{RefID: task.ID, Status: schedule.RunOK})
				}
			}
			if strings.HasSuffix(mode, "restart") {
				cur, _ := s.todoNow(todo.ID)
				s, _ = newQuietServiceTimed(t, store, heldSuperviseTimings())
				s.todoAskAfter = time.Nanosecond
				putTodo(s, cur)
			}
			s.schedule().FinishScheduledTodo(t.Context(), firstTask, first)
			current, _ = taskByID(s, task.ID)
			cur, _ := s.todoNow(todo.ID)
			if current.TodoProgress.Run != next.ID || current.TodoProgress.NoProgress != 2 || len(cur.Supervision.Reviews) != 1 {
				t.Fatalf("a delayed history replay replaced or double-counted newer evidence: %+v %+v",
					current.TodoProgress, cur.Supervision)
			}
			_, runs := scheduleState(s)
			i := slices.IndexFunc(runs, func(r schedule.ScheduleRun) bool { return r.ID == first.ID })
			wantState, wantCount := "no_progress", 1
			if strings.HasSuffix(mode, "evicted") {
				// Only an evicted assessment has to be reconstructed as superseded.
				wantState, wantCount = "superseded", 0
			}
			if i < 0 || runs[i].TodoProgress.State != wantState || runs[i].TodoProgress.NoProgress != wantCount {
				t.Fatalf("the old replay lost its committed result or counted again: %+v", runs)
			}
		})
	}
}

// replyAfterEachSend makes f answer each assistant send in a new idle session with reply. The run's watcher first reads the
// prompt it sent (text and source, as a node keeps them), then that prompt, the reply (its id stays put) and the turn's end.
func replyAfterEachSend(f *fakeHub, reply string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	sends, reads, prompt := 0, 0, proto.Item{ID: "prompt0", Kind: proto.KindText, Role: "user"}
	f.page = func(int) []proto.Item {
		if reads++; reads > 1 {
			return []proto.Item{prompt, {ID: strconv.Itoa(sends), Kind: proto.KindText, Role: "assistant", Text: reply}, {ID: "end" + strconv.Itoa(sends), Kind: "turn_duration"}}
		}
		return []proto.Item{prompt}
	}
	f.onAssistantSend = func(f *fakeHub, args map[string]any) {
		sends, reads = sends+1, 0
		text, _ := args["text"].(string)
		source, _ := args["message_source"].(map[string]any)
		kind, _ := source["kind"].(string) // without its schedule_run_id the run is matched by its run key, as for older nodes
		prompt = proto.Item{ID: "prompt" + strconv.Itoa(sends), Kind: proto.KindText, Role: "user", Text: text, Source: &proto.MessageSource{Kind: kind}}
		sid, _ := args["session_id"].(string)
		if sid == "" {
			sid, _ = args["new_session_id"].(string)
		}
		if sid == "" {
			sid = "s" + strconv.Itoa(f.made+1)
		}
		f.sessions["server"] = append(f.sessions["server"], proto.Session{MachineID: "server",
			SessionID: sid, Status: proto.StatusIdle, State: proto.StateIdle})
	}
}

func TestScheduledTodoFailedAttemptsDoNotCountAsNoProgress(t *testing.T) {
	s, f, todo := scheduledTodoFixture(t)
	s.runRetry = time.Millisecond
	replyAfterEachSend(f, "API Error: 503 upstream attempt budget is exhausted")
	if _, err := withConsentApproved(t, s, func() (string, error) {
		return runJSON(t, s, "conv1", "schedule_followup", map[string]any{
			"title": "Backfill check", "prompt": "Advance the backfill", "todo_id": todo.ID,
			"every": "30m", "new_conversation": true, "push": "asked",
		})
	}); err != nil {
		t.Fatal(err)
	}
	tasks, _ := scheduleState(s)
	if _, err := runNow(t, s, tasks[0].ID); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the failed attempt and its one automatic retry to finish", func() bool {
		_, runs := scheduleState(s)
		return len(runs) == 2 && slices.ContainsFunc(runs, func(r schedule.ScheduleRun) bool { return r.Retried }) &&
			!slices.ContainsFunc(runs, func(r schedule.ScheduleRun) bool {
				return r.Status != schedule.RunFailed || r.TodoProgress == nil || r.TodoProgress.State == "pending"
			})
	})
	current, _ := taskByID(s, tasks[0].ID)
	cur, _ := s.todoNow(todo.ID)
	_, runs := scheduleState(s)
	if current.TodoProgress != nil || cur.Supervision.State == reviewNeedsUser {
		t.Fatalf("one API failure and its retry became two no-progress checks: %+v %+v", current.TodoProgress, cur.Supervision)
	}
	for _, run := range runs {
		if run.TodoProgress.State != "not_run" || run.TodoProgress.Reason == "" {
			t.Fatalf("a runtime failure was treated as an evidence assessment: %+v", run)
		}
	}
}

func TestScheduledTodoEvictedPendingRunStillAssessed(t *testing.T) {
	store := &memStore{}
	s, _ := newQuietServiceOn(t, store)
	s.superviseTimes.gather = time.Hour
	s.todoAskAfter = time.Nanosecond
	todo := Todo{ID: "evicted-pending", Origin: "conv1", Supervision: &Supervision{Supervisor: "conv1"}}
	putTodo(s, todo)
	task := todoProgressTask(todo.ID)
	setTasks(s, task)
	assessTodoBaseline(t, s, task.ID)
	for count := 1; count <= 2; count++ {
		dispatched, run := pendingTodoRun(t, s, task.ID, time.Now().UTC())
		for i := 0; i <= schedule.MaxRuns; i++ {
			s.schedule().RecordRun(schedule.ScheduleRun{RefID: task.ID, Status: schedule.RunOK})
		}
		s.schedule().FinishScheduledTodo(t.Context(), dispatched, run)
		current, _ := taskByID(s, task.ID)
		if current.TodoProgress == nil || current.TodoProgress.Run != run.ID || current.TodoProgress.NoProgress != count {
			t.Fatalf("bounded history prevented a completed run's durable assessment: %+v", current.TodoProgress)
		}
		var runs []schedule.ScheduleRun
		if _, err := store.Setting(t.Context(), schedule.RunsKey, &runs); err != nil {
			t.Fatal(err)
		}
		i := slices.IndexFunc(runs, func(r schedule.ScheduleRun) bool { return r.ID == run.ID })
		if len(runs) > schedule.MaxRuns || i < 0 || runs[i].TodoProgress.State != "no_progress" {
			t.Fatal("recovering the run lost its identity, assessment, or history bound")
		}
		s.schedule().FinishScheduledTodo(t.Context(), dispatched, run)
		current, _ = taskByID(s, task.ID)
		if current.TodoProgress.NoProgress != count {
			t.Fatal("replaying a recovered run counted it twice")
		}
	}
	cur, _ := s.todoNow(todo.ID)
	if cur.Supervision.State != reviewNeedsUser || len(cur.Supervision.Reviews) != 1 {
		t.Fatalf("two evicted no-progress runs never escalated: %+v", cur.Supervision)
	}
}

func scheduledTodoFixture(t *testing.T) (*Service, *fakeHub, Todo) {
	t.Helper()
	s, f := newQuietService(t)
	setTasks(s)
	s.schedule().SetTurnPoll(time.Millisecond)
	s.superviseTimes.gather = time.Hour
	s.todoAskAfter = time.Nanosecond // the escalation's mechanics, not its floor (TestScheduledTodoAskWaitsForTheFloor)
	todo := Todo{ID: "todo-backfill", Title: "Backfill", Origin: "conv1",
		Supervision: &Supervision{Supervisor: "conv1", DoneWhen: []string{"Backfill verified"},
			Criteria: []db.TodoCriterion{{Criterion: "Backfill verified", State: "pending"}}}}
	putTodo(s, todo)
	return s, f, todo
}

func scheduleJSON(t *testing.T, v any) map[string]any {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	var out map[string]any
	if err := json.Unmarshal(b, &out); err != nil {
		t.Fatal(err)
	}
	return out
}

func TestScheduleTodoAssociationRegression(t *testing.T) {
	for _, tool := range []string{"schedule_followup", "schedule_routine"} {
		t.Run(tool, func(t *testing.T) {
			s, f, todo := scheduledTodoFixture(t)
			attestScheduleOwnerTurn(t, s, f, "server", "conv1", "每天定时帮我新建或修改这个周期任务")
			args := map[string]any{"title": "Backfill check", "prompt": "Advance the backfill",
				"todo_id": todo.ID, "push": "asked", "user_requested": true}
			if tool == "schedule_followup" {
				args["every"] = "30m"
			} else {
				args["time"] = "22:00"
			}
			if _, err := runJSON(t, s, "conv1", tool, args); err != nil {
				t.Fatal(err)
			}
			tasks, _ := scheduleState(s)
			if len(tasks) != 1 || scheduleJSON(t, tasks[0])["todo_id"] != todo.ID {
				t.Fatalf("the recurring schedule lost its explicit to-do association: %+v", tasks)
			}
		})
	}
}

func TestScheduleTodoAuthorityRegression(t *testing.T) {
	for _, tc := range []struct {
		name, self, todo string
		once             bool
	}{
		{"missing", "conv1", "missing", false},
		{"another supervisor", "unrelated", "todo-backfill", false},
		{"one shot missing", "conv1", "missing", true},
		{"one shot another supervisor", "unrelated", "todo-backfill", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, _, _ := scheduledTodoFixture(t)
			args := map[string]any{"prompt": "Advance the backfill", "todo_id": tc.todo}
			if tc.once {
				args["at"] = "30m"
			} else {
				args["every"] = "30m"
			}
			if _, err := runJSON(t, s, tc.self, "schedule_followup", args); err == nil {
				t.Fatal("an invalid or unauthorized to-do association was accepted")
			}
			if tasks, _ := scheduleState(s); len(tasks) != 0 {
				t.Fatal("a refused association left a schedule behind")
			}
		})
	}
}

func TestScheduledTodoQuietNoProgressRegression(t *testing.T) {
	s, f, todo := scheduledTodoFixture(t)
	attestScheduleOwnerTurn(t, s, f, "server", "conv1", "每天定时帮我新建或修改这个周期任务")
	if _, err := runJSON(t, s, "conv1", "schedule_followup", map[string]any{
		"title": "Backfill check", "prompt": "Advance the backfill", "todo_id": todo.ID,
		"every": "30m", "new_conversation": true, "push": "asked", "user_requested": true,
	}); err != nil {
		t.Fatal(err)
	}
	tasks, _ := scheduleState(s)
	id := tasks[0].ID
	replyAfterEachSend(f, "All six execution slots are busy; no backfill work was started.")
	// The first run sets the baseline; the two after it see no progress.
	for n, want := range []struct {
		state string
		count float64
	}{{"baseline", 0}, {"no_progress", 1}, {"no_progress", 2}} {
		if _, err := runNow(t, s, id); err != nil {
			t.Fatal(err)
		}
		waitFor(t, "a completed run's persisted progress assessment", func() bool {
			_, runs := scheduleState(s)
			if len(runs) != n+1 {
				return false
			}
			p, _ := scheduleJSON(t, runs[n])["todo_progress"].(map[string]any)
			return p != nil && p["state"] == want.state
		})
		_, runs := scheduleState(s)
		p := scheduleJSON(t, runs[n])["todo_progress"].(map[string]any)
		if got, _ := p["no_progress"].(float64); got != want.count {
			t.Fatalf("no-progress count lost: %+v", p)
		}
		// The reason is what the hub saw, never the run's own summary (#11587).
		if reason := p["reason"].(string); want.state == "no_progress" &&
			(strings.Contains(reason, "six execution slots") || !strings.Contains(reason, "没有新回复")) {
			t.Fatalf("the no-progress reason is not the hub's evidence: %+v", p)
		}
		if n == 1 { // the signal is queued after the run's progress is saved: wait for it, do not read it once
			waitFor(t, "the first quiet no-progress run's signal to its supervisor", func() bool {
				s.supervise.mu.Lock()
				defer s.supervise.mu.Unlock()
				return len(s.supervise.pending) > 0
			})
		}
	}
	waitFor(t, "an actionable owner decision", func() bool {
		cur, _ := s.todoNow(todo.ID)
		return cur.Supervision.State == reviewNeedsUser
	})
	cur, _ := s.todoNow(todo.ID)
	review := cur.Supervision.Reviews[len(cur.Supervision.Reviews)-1]
	if len(review.Options) != 2 || review.Reason == "" || review.Recommend != review.Options[0].Label ||
		strings.Contains(review.Reason, "six execution slots") || !strings.Contains(review.Note, "没有新回复") {
		t.Fatalf("the owner cannot choose a different approach or keep waiting, or is told the run's summary: %+v", review)
	}
	if cur.DoneAt != nil {
		t.Fatal("escalation closed the to-do")
	}
}

func TestScheduledTodoMultiAgentSnapshotPostgres(t *testing.T) {
	database := todoTestDB(t)
	ctx := t.Context()
	seedTodos(t, database, db.TodoRow{ID: "multi-agent-progress", Title: "Backfill", Origin: "conv1"})
	if err := database.PutTodoSupervision(ctx, db.TodoSupervisionRow{
		TodoID: "multi-agent-progress", Supervisor: "conv1", UpdatedAt: time.Now(),
	}); err != nil {
		t.Fatal(err)
	}
	s, f := newQuietServiceOn(t, database)
	s.superviseTimes.gather = time.Hour
	s.todoAskAfter = time.Nanosecond
	if err := s.ensureTodosLoaded(ctx); err != nil {
		t.Fatal(err)
	}
	todo, _ := s.todoNow("multi-agent-progress")
	// These pairs would collide if joined with an unescaped slash.
	todo.Agents = []TodoAgent{
		{MachineID: "worker/a", SessionID: "b"},
		{MachineID: "worker", SessionID: "a/b"},
	}
	putTodo(s, todo)
	for _, agent := range todo.Agents {
		f.setSessions(agent.MachineID, proto.Session{MachineID: agent.MachineID, SessionID: agent.SessionID})
	}
	answer := "An existing batch result"
	f.answerNode(DeviceSessionItems, func(machine string, _ json.RawMessage) (any, error) {
		text := "No batch was started.\x00 Literal text: \\u0000"
		if machine == "worker/a" {
			text = "First worker's existing result"
		} else if machine == "worker" {
			text = answer
		}
		return map[string]any{"items": []proto.Item{{Kind: proto.KindText, Role: "assistant", Text: text}}}, nil
	})
	task := todoProgressTask(todo.ID)
	setTasks(s, task)
	for i, want := range []struct {
		state string
		count int
	}{{"baseline", 0}, {"no_progress", 1}, {"progress", 0}, {"no_progress", 1}, {"no_progress", 2}} {
		var change func()
		if i == 2 {
			change = func() {
				f.mu.Lock()
				answer = "Second worker produced a new batch"
				f.mu.Unlock()
			}
		}
		run, result := assessTodoRun(t, s, task.ID, change)
		if result.State != want.state || result.NoProgress != want.count {
			t.Fatalf("round %d: assessment=%+v", i+1, result)
		}
		// Only a progress assessment quotes the run's own reply; the others say what the hub saw.
		if strings.ContainsRune(result.Reason, 0) || want.state == "progress" && !strings.Contains(result.Reason, `\u0000`) {
			t.Fatalf("NUL was not removed, or literal backslash-u0000 text was lost: %q", result.Reason)
		}
		var storedTasks []schedule.Task
		if _, err := database.Setting(ctx, schedule.TasksKey, &storedTasks); err != nil {
			t.Fatal(err)
		}
		index := slices.IndexFunc(storedTasks, func(v schedule.Task) bool { return v.ID == task.ID })
		if index < 0 || storedTasks[index].TodoProgress == nil {
			t.Fatalf("round %d: no durable snapshot", i+1)
		}
		progress := storedTasks[index].TodoProgress
		if progress.Assessment.State != want.state || progress.NoProgress != want.count || len(progress.Snapshot.Answers) != 2 {
			t.Fatalf("round %d: incomplete persisted multi-agent assessment: %+v", i+1, progress)
		}
		for key := range progress.Snapshot.Answers {
			if strings.ContainsRune(key, 0) {
				t.Fatal("the persisted snapshot contains a NUL-delimited Agent key")
			}
		}
		var storedRuns []schedule.ScheduleRun
		if _, err := database.Setting(ctx, schedule.RunsKey, &storedRuns); err != nil {
			t.Fatal(err)
		}
		index = slices.IndexFunc(storedRuns, func(v schedule.ScheduleRun) bool { return v.ID == run.ID })
		if index < 0 || storedRuns[index].TodoProgress == nil || storedRuns[index].TodoProgress.State != want.state {
			t.Fatalf("round %d: run history did not commit its assessment", i+1)
		}
	}
	cur, _ := s.todoNow(todo.ID)
	if cur.Supervision.State != reviewNeedsUser || len(cur.Supervision.Reviews) != 1 ||
		len(cur.Supervision.Reviews[0].Options) != 2 {
		t.Fatalf("two durable no-progress rounds did not create one actionable decision: %+v", cur.Supervision)
	}
	t.Log("PostgreSQL committed 5 assessments with 2 distinct Agent snapshots; one needs_user decision has 2 options")
}

func TestScheduledTodoSnapshotNULGuard(t *testing.T) {
	for _, tc := range []struct {
		name, criterion, state string
		reject                 bool
	}{
		{"criterion key", "Batch\x00verified", "pending", true},
		{"literal escape", `Batch \u0000 verified`, "pending", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, _, todo := scheduledTodoFixture(t)
			store := &memStore{}
			s.setStore(func() Store { return store })
			todo.Supervision.DoneWhen = []string{tc.criterion}
			todo.Supervision.Criteria = []db.TodoCriterion{{Criterion: tc.criterion, State: tc.state}}
			putTodo(s, todo)
			task := todoProgressTask(todo.ID)
			setTasks(s, task)
			if err := store.PutSetting(t.Context(), schedule.TasksKey, []schedule.Task{task}); err != nil {
				t.Fatal(err)
			}
			_, result := assessTodoRun(t, s, task.ID, nil)
			want := "baseline"
			if tc.reject {
				want = "error"
			}
			if result.State != want {
				t.Fatalf("invalid snapshot was not rejected before persistence: %+v", result)
			}
			var stored []schedule.Task
			if _, err := store.Setting(t.Context(), schedule.TasksKey, &stored); err != nil {
				t.Fatal(err)
			}
			if len(stored) != 1 || (stored[0].TodoProgress == nil) != tc.reject {
				t.Fatalf("snapshot validation published an invalid candidate: %+v", stored)
			}
			if tc.reject {
				s.supervise.mu.Lock()
				blocked := false
				for _, signal := range s.supervise.pending {
					blocked = blocked || signal.Todo == todo.ID && signal.Kind == sigCheck && signal.Report == checkErrorReport &&
						strings.Contains(signal.Detail, "progress snapshot contains NUL")
				}
				s.supervise.mu.Unlock()
				if !blocked {
					t.Fatal("rejecting invalid snapshot data swallowed the supervisor signal")
				}
			}
		})
	}
}
