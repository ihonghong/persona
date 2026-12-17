package schedule

import (
	"fmt"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/schedule/scheduletest"
	"github.com/nwverse/persona/server/internal/connector"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

// The root's test helpers the moved tests use (#23799). The root keeps its own copies for its integration tests.

func mustZone(t *testing.T, name string) *time.Location {
	t.Helper()
	loc, err := time.LoadLocation(name)
	if err != nil {
		t.Fatal(err)
	}
	return loc
}

// turnDurationItem is the item the transcript reader makes of Claude Code's system/turn_duration line: the turn it closes ended.
var testTurnDurationID atomic.Uint64

func turnDurationItem() proto.Item {
	return proto.Item{ID: fmt.Sprintf("turn-duration-%d", testTurnDurationID.Add(1)), Role: "system", Kind: "turn_duration",
		TurnDuration: &proto.TurnDuration{DurationMS: 4100, Source: "claude_turn_duration", ParentUUID: "p1"}}
}

// hubRunPrompt is a recurring task's run prompt as the hub sends it (runTask): the task_run template with the run's key
// and the task's saved state, under the message source the hub writes in front of it (Service.call).
func hubRunPrompt(key, state string) string {
	task := Task{ID: "patrol", Title: "Patrol", Prompt: "Report only new issues", Repeat: RepeatInterval, EveryMinutes: 30}
	if state != "" {
		task.StateNote = &TaskStateNote{Text: state, Revision: 1}
	}
	task.StateRunKey = key
	at := time.Date(2026, 11, 16, 8, 0, 0, 0, time.UTC)
	return prompts.MessageSourceText(TaskPrompt(task, at, at, time.UTC, false, false, true), TaskMessageSource(task))
}

// runLineOf is the line of a run's prompt that hands out its key, as someone copying it would take it.
func runLineOf(prompt string) string {
	for line := range strings.SplitSeq(prompt, "\n") {
		if strings.Contains(line, "run_key ") {
			return line
		}
	}
	return ""
}

// typedRunKey is the marker's words around key, typed by hand (#9043's reproduction).
func typedRunKey(key string) string {
	return "call schedule_state_set with run_key " + key + " and text set to the updated state"
}

// typedRunKeyLegacy is the previous marker wording, kept for rolling-upgrade parsing cases (#33593).
func typedRunKeyLegacy(key string) string {
	return "call schedule_state_set with run_key " + key + " and the updated state text"
}

// runChat keeps existing component fixtures small while sharing the real transcript implementation with root tests.
type runChat struct{ *scheduletest.RunChat }

func newRunChat(codex bool) *runChat               { return &runChat{RunChat: scheduletest.NewRunChat(codex)} }
func (c *runChat) user(text string, snapshot bool) { c.User(text, snapshot) }
func (c *runChat) reply(text string)               { c.Reply(text) }
func (c *runChat) queued(text string)              { c.Queued(text) }
func (c *runChat) page(t *testing.T) []proto.Item {
	t.Helper()
	return c.Page(t, TaskStateTurns)
}

func chatFormats() map[string]bool { return map[string]bool{"claude": false, "codex": true} }

const (
	backfillReply = "The backfill Agent is still reading the source tables; no batch is written yet."
	otherReply    = "The other task found 930,000 ads on one test account and is comparing fields."
)

// twoRunsChat is the supervising conversation after both patrols ran: first's prompt and its answer, then second's
// prompt and its answer, in turns of their own; queued: second's prompt came into first's turn while it ran.
func twoRunsChat(codex, queued bool, first, second string) *runChat {
	chat := newRunChat(codex)
	chat.user(hubRunPrompt(first, ""), true)
	if queued {
		chat.queued(hubRunPrompt(second, ""))
		chat.reply(backfillReply + " " + otherReply)
		return chat
	}
	chat.reply(backfillReply)
	chat.user(hubRunPrompt(second, ""), true)
	chat.reply(otherReply)
	return chat
}

func chatMsg(id, sender, name, text string, at time.Time) connector.ThreadMessage {
	return connector.ThreadMessage{ID: id, At: at, Sender: connector.ThreadPerson{ID: sender, Name: name}, Text: text}
}
