//go:build !assistant_shard || assistant_schedule

package assistant

import (
	"encoding/json"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/schedule"
	"github.com/nwverse/persona/server/internal/assistant/schedule/scheduletest"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestTaskStateSurvivesRestartAndSkippedRun(t *testing.T) {
	s, _, store := scheduleStorageFixture(t)
	body := `{"title":"Daily","prompt":"Example","repeat":"daily","time":"09:00","enabled":true,"fresh_each_run":true,"state_text":"last issue #12"}`
	if response := scheduleRequest(s, "PUT", "tasks/daily", body); response.Code != 200 {
		t.Fatalf("saving note: %d %s", response.Code, response.Body)
	}
	s.schedule().RecordRun(schedule.ScheduleRun{RefID: "daily", Status: schedule.RunSkipped})
	s.schedule().RecordRun(schedule.ScheduleRun{RefID: "daily", Status: schedule.RunFailed, SessionID: "failed"})
	assertScheduleStored(t, s, store)
	restarted := newServiceOn(t, newFakeHub(), store)
	task, ok := taskByID(restarted, "daily")
	if !ok || !task.FreshEachRun || task.StateNote == nil || task.StateNote.Text != "last issue #12" || task.StateNote.Revision != 1 {
		t.Fatalf("reloaded state: %+v", task)
	}
}

func TestTaskStateRecurringFollowupLeavesMainChat(t *testing.T) {
	node := readyHub()
	node.settings = &Settings{Main: "main", Timezone: "UTC"}
	s := newStorelessService(t, node)
	before := len(s.schedule().TasksView(t.Context(), nil))
	attestScheduleOwner(t, s, "server", "main")
	if _, err := s.schedule().ToolScheduleFollowup(t.Context(), "server", "main", json.RawMessage(
		`{"title":"Public issue patrol","prompt":"Report only changes","every":"30m","user_requested":true}`,
	)); err != nil {
		t.Fatal(err)
	}
	tasks := s.schedule().TasksView(t.Context(), nil)
	if len(tasks) != before+1 {
		t.Fatalf("expected one new task, got %d", len(tasks)-before)
	}
	for _, task := range tasks {
		if task.Title != "Public issue patrol" {
			continue
		}
		if task.SessionID != "" || task.FreshEachRun {
			t.Fatalf("expected the task's own reusable chat: %+v", task)
		}
		first, err := runNow(t, s, task.ID)
		if err != nil {
			t.Fatal(err)
		}
		second, err := runNow(t, s, task.ID)
		if err != nil {
			t.Fatal(err)
		}
		if first.SessionID == "" || first.SessionID == "main" || second.SessionID != first.SessionID {
			t.Fatalf("recurring runs should share a task chat: first %q, second %q", first.SessionID, second.SessionID)
		}
		return
	}
	t.Fatal("the patrol was not saved")
}

// hubRunPrompt is a recurring task's run prompt as the hub sends it (runTask): the task_run template with the run's key
// and the task's saved state, under the message source the hub writes in front of it (Service.call).
func hubRunPrompt(key, state string) string {
	task := schedule.Task{ID: "patrol", Title: "Patrol", Prompt: "Report only new issues", Repeat: schedule.RepeatInterval, EveryMinutes: 30}
	if state != "" {
		task.StateNote = &schedule.TaskStateNote{Text: state, Revision: 1}
	}
	task.StateRunKey = key
	at := time.Date(2026, 11, 16, 8, 0, 0, 0, time.UTC)
	return prompts.MessageSourceText(schedule.TaskPrompt(task, at, at, time.UTC, false, false, true), schedule.TaskMessageSource(task))
}

// runChat keeps the root fixtures' method shape while sharing the real transcript implementation with schedule tests.
type runChat struct{ *scheduletest.RunChat }

func newRunChat(codex bool) *runChat               { return &runChat{RunChat: scheduletest.NewRunChat(codex)} }
func (c *runChat) user(text string, snapshot bool) { c.User(text, snapshot) }
func (c *runChat) reply(text string)               { c.Reply(text) }
func (c *runChat) queued(text string)              { c.Queued(text) }
func (c *runChat) page(t *testing.T) []proto.Item {
	t.Helper()
	return c.Page(t, schedule.TaskStateTurns)
}

// endWatchers lets the run watchers a failed test left behind time out, so the bubble ends and the failure is reported
// instead of "deadlock: main bubble goroutine has exited".
func endWatchers(t *testing.T) {
	t.Cleanup(func() {
		<-time.After(schedule.RunWatchTimeout + time.Hour)
		synctest.Wait()
	})
}
