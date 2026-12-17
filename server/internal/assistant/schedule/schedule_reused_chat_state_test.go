package schedule

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/schedule/scheduletest"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestReusedChatEveryRunSavesItsOwnState(t *testing.T) {
	for name, codex := range chatFormats() {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				runCtx, cancel := context.WithCancel(context.Background())
				defer func() { cancel(); synctest.Wait() }()
				c, host, base := newTransientHarness(t, "patrol", runCtx)
				c.SetTurnPoll(time.Second)
				chat := scheduletest.NewTranscriptChat(t, codex)
				task := Task{ID: "patrol", Title: "Patrol", Prompt: "Report only new issues", Repeat: RepeatInterval,
					EveryMinutes: 30, Enabled: true, MachineID: "mac", LastSessionID: "chat-reused"}
				var keys []string
				for round := 1; round <= 4; round++ {
					if round == 3 {
						chat.User("how is it going?")
						chat.Assistant("fine")
						chat.End()
					}
					key := c.OpenTaskStateDraft()
					task.StateRunKey = key
					c.sched.Tasks = []Task{task}
					now := time.Now().UTC()
					run := ScheduleRun{ID: fmt.Sprintf("run-reused-%d", round), RefID: task.ID, At: now, Status: RunOK,
						MachineID: "mac", SessionID: "chat-reused"}
					c.sched.Runs = append(c.sched.Runs, run)
					c.NoteRound("mac", "chat-reused", task.ID, "", now)
					chat.User(settlementPrompt(task, key, now).Text)
					host.setItems(chat.Page(TaskStateTurns)...)
					base.SetSessions("mac", proto.Session{MachineID: "mac", SessionID: "chat-reused", Assistant: true, Status: proto.StatusWorking, State: proto.StateWorking})
					watched := make(chan struct{})
					go func() {
						defer close(watched)
						c.WatchScheduledRun(run, task, assistantwire.Device{ID: "mac", Name: "Example computer", Online: true})
					}()
					<-time.After(2 * c.TurnPoll())
					chat.ToolCall("a tool result in the turn")
					host.setItems(chat.Page(TaskStateTurns)...)
					note := fmt.Sprintf("cursor %d", round)
					if result, err := c.ToolScheduleStateSet(t.Context(), "mac", "chat-reused", stateSetArgs(key, note)); err != nil || !strings.Contains(result, "not yet saved") {
						t.Fatalf("run %d: its own key was refused: %q, %v", round, result, err)
					}
					for i, earlier := range keys {
						if _, err := c.ToolScheduleStateSet(t.Context(), "mac", "chat-reused", stateSetArgs(earlier, "stale")); err == nil || !strings.Contains(err.Error(), "current scheduled turn") {
							t.Fatalf("run %d: the key of run %d was not refused: %v", round, i+1, err)
						}
					}
					keys = append(keys, key)
					chat.Assistant(fmt.Sprintf("New issue %d", round))
					chat.End()
					host.setItems(chat.Page(TaskStateTurns)...)
					base.SetSessions("mac", proto.Session{MachineID: "mac", SessionID: "chat-reused", Assistant: true, Status: proto.StatusDone, State: proto.StateIdle})
					<-time.After(4 * c.TurnPoll())
					synctest.Wait()
					select {
					case <-watched:
					default:
						t.Fatalf("run %d watcher is still open", round)
					}
					task.StateNote = c.sched.Tasks[0].StateNote
					if task.StateNote == nil || task.StateNote.Text != note || task.StateNote.Revision != uint64(round) {
						t.Fatalf("run %d did not save its cursor: %+v", round, task.StateNote)
					}
				}
			})
		})
	}
}
