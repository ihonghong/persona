// Package schedulewatch holds pure transcript and session-state predicates used by the scheduled-run watcher
// and recurring-task state settlement in the assistant root package. Keeping these classifiers in a leaf library
// package keeps the assistant root package shrinking while letting unit tests cover tool-batch, auto-compaction,
// and background-work edge cases directly.
//
//persona:layer library
package schedulewatch

import (
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/transcript"
)

// IsCompactionNotice reports whether it is a transcript compaction boundary or continuation summary notice.
func IsCompactionNotice(it proto.Item) bool {
	if it.Kind != proto.KindNotice || it.Task != nil {
		return false
	}
	if it.Compact != nil {
		return true
	}
	switch it.Text {
	case transcript.CompactedNotice, transcript.CompactSummaryNotice, transcript.CompactNotice:
		return true
	}
	return false
}

// ItemShowsTurnEnded reports whether it is a terminal turn item (turn_duration or assistant text reply),
// as opposed to an in-progress step such as tool_use, thinking, tool_result, user prompt, or system notice.
func ItemShowsTurnEnded(it proto.Item, turnDurationKind string) bool {
	if it.TurnDuration != nil || (turnDurationKind != "" && it.Kind == turnDurationKind) {
		return true
	}
	return it.Role == "assistant" && (it.Kind == "" || it.Kind == proto.KindText)
}

// IsToolResultMedia reports whether it is an image attached to a tool result rather than a user upload or
// assistant answer.
func IsToolResultMedia(it proto.Item) bool {
	return it.Kind == proto.KindImage && it.ToolUseID != ""
}

// ItemShowsMidTurnWork reports whether a single newest item unambiguously proves the turn is still mid-execution
// (an in-flight tool_use, thinking step, tool_result, or tool-result media attachment awaiting the model's follow-up).
func ItemShowsMidTurnWork(it proto.Item) bool {
	if it.Kind == proto.KindToolResult || IsToolResultMedia(it) {
		return true
	}
	return it.Role == "assistant" && (it.Kind == proto.KindToolUse || it.Kind == proto.KindThinking)
}

// TailShowsMidTurnWork reports whether a recent slice of transcript items ends in unfinished mid-turn work.
// In addition to tool_use, thinking, and tool_result, a trailing compaction notice counts as mid-turn work unless
// a turn_duration item immediately precedes the compaction notice(s) (post-turn or checkpoint compaction).
func TailShowsMidTurnWork(items []proto.Item, turnDurationKind string) bool {
	if len(items) == 0 {
		return false
	}
	last := items[len(items)-1]
	if ItemShowsMidTurnWork(last) {
		return true
	}
	if !IsCompactionNotice(last) {
		return false
	}
	for i := len(items) - 2; i >= 0; i-- {
		if IsCompactionNotice(items[i]) {
			continue
		}
		if items[i].TurnDuration != nil || (turnDurationKind != "" && items[i].Kind == turnDurationKind) {
			return false
		}
		return true
	}
	return true
}

// SessionInProgress reports whether the session row shows active turn execution, startup, queued input, or
// an active compaction that must keep the scheduled-run watcher and state draft open.
func SessionInProgress(c proto.Session) bool {
	return c.Status == proto.StatusWorking ||
		(c.State == proto.StateWorking && !c.BackgroundWorking) ||
		c.Starting ||
		len(c.Queued) > 0 ||
		(c.Compaction != nil && c.Compaction.State == proto.CompactionRunning)
}

// SessionHardStopped reports whether the session row already terminated abnormally (turn error, offline, or
// user-interrupted), so trailing mid-turn transcript items must not keep a watcher waiting.
func SessionHardStopped(c proto.Session) bool {
	return c.TurnError != "" || c.Status == proto.StatusOffline || c.Status == proto.StatusInterrupted
}

// UnconfirmedNeedsYouGrace is how long a needs-you row without a concrete unanswered interaction must remain
// unchanged before the watch accepts it as a real wait. A runtime can report blocked/needs_you briefly while a tool
// or model turn is still moving, so the ordinary two-poll debounce is not enough without a card or question.
const UnconfirmedNeedsYouGrace = 30 * time.Second

// ConcreteUserWait reports whether the row carries an actual unanswered interaction or question rather than only a
// transient blocked status. Manager-owned questions are stripped before the scheduled watcher sees the row.
func ConcreteUserWait(c proto.Session) bool {
	return c.PendingInteractions > 0 || c.AwaitsReply || strings.TrimSpace(c.Asks) != ""
}

// NeedsYouConfirmation tracks consecutive needs-you observations. Its zero value is ready for use.
type NeedsYouConfirmation struct {
	polls  int
	since  time.Time
	itemID string
}

// Reset clears the streak after a readable non-needs-you session or an unknown observation.
func (n *NeedsYouConfirmation) Reset() { *n = NeedsYouConfirmation{} }

// Settled reports whether the observed needs-you state is enough to end a scheduled watch. A concrete interaction
// settles after the ordinary two-poll debounce. Without one, active tool/thinking items keep the run open, and any
// other unchanged state must survive UnconfirmedNeedsYouGrace. An unreadable item is unknown and resets the streak.
func (n *NeedsYouConfirmation) Settled(c proto.Session, last proto.Item, hasLast bool, now time.Time) bool {
	if !hasLast {
		n.Reset()
		return false
	}
	concrete := ConcreteUserWait(c)
	if n.polls == 0 {
		n.since = now
		n.itemID = last.ID
	} else if last.ID != n.itemID {
		n.itemID = last.ID
		if ItemShowsMidTurnWork(last) {
			n.Reset()
			return false
		}
		n.since = now
	}
	if !concrete && ItemShowsMidTurnWork(last) {
		// The same tool item can still be running; blocked/needs_you alone must not close the run around it.
		n.Reset()
		return false
	}
	n.polls++
	if concrete {
		return n.polls >= 2
	}
	return now.Sub(n.since) >= UnconfirmedNeedsYouGrace
}

// RunPromptAnswered reports whether the scheduled prompt at items[start] already has a completed assistant answer
// after it. Pending tool_use calls, trailing tool_result items awaiting model follow-up, trailing thinking blocks,
// and mid-turn compaction notices (not preceded by turn_duration) mean the turn is still executing.
func RunPromptAnswered(items []proto.Item, start int, turnDurationKind string) bool {
	if start < 0 || start >= len(items) {
		return false
	}
	var hasAnswer, unkeyedPendingTool, trailingWork, closedByTurnDuration bool
	pendingTools := map[string]bool{}
	for _, it := range items[start+1:] {
		if it.TurnDuration != nil || (turnDurationKind != "" && it.Kind == turnDurationKind) {
			clear(pendingTools)
			unkeyedPendingTool = false
			trailingWork = false
			hasAnswer = true
			closedByTurnDuration = true
			continue
		}
		if IsCompactionNotice(it) {
			if !closedByTurnDuration {
				trailingWork = true
			}
			continue
		}
		switch {
		case it.Kind == proto.KindToolResult:
			closedByTurnDuration = false
			if it.ToolUseID != "" {
				delete(pendingTools, it.ToolUseID)
			} else {
				unkeyedPendingTool = false
			}
			// A tool result is user-role input fed back to the model; the model has not answered it yet.
			trailingWork = true
		case IsToolResultMedia(it):
			closedByTurnDuration = false
			// An image returned by a tool (for example reading a screenshot) is part of the tool output,
			// not an assistant answer or user message.
			trailingWork = true
		case it.Role == "assistant" && it.Kind == proto.KindToolUse:
			closedByTurnDuration = false
			if it.ToolUseID != "" {
				pendingTools[it.ToolUseID] = true
			} else {
				unkeyedPendingTool = true
			}
			trailingWork = true
		case it.Role == "assistant" && it.Kind == proto.KindThinking:
			closedByTurnDuration = false
			trailingWork = true
		case it.Role == "assistant":
			closedByTurnDuration = false
			trailingWork = false
			hasAnswer = true
		case it.Role == "user" || it.Wake:
			closedByTurnDuration = false
		}
	}
	return hasAnswer && !trailingWork && !unkeyedPendingTool && len(pendingTools) == 0
}

// RunHasTerminalOutput reports whether a run prompt has a complete visible answer or its own turn_duration. Empty
// assistant text alone is not output; pending tools and results awaiting a follow-up keep the run open.
func RunHasTerminalOutput(items []proto.Item, start int, turnDurationKind string) bool {
	if !RunPromptAnswered(items, start, turnDurationKind) {
		return false
	}
	for _, it := range items[start+1:] {
		if it.TurnDuration != nil || (turnDurationKind != "" && it.Kind == turnDurationKind) {
			return true
		}
		if it.Role == "assistant" && (it.Kind == "" || it.Kind == proto.KindText) && strings.TrimSpace(it.Text) != "" {
			return true
		}
	}
	return false
}

// RunBackground counts background tasks launched after items[start] that have not reported a terminal status yet.
func RunBackground(items []proto.Item, start int) int {
	if start < 0 || start >= len(items) {
		return 0
	}
	waiting := map[string]bool{}
	for _, it := range items[start+1:] {
		switch {
		case it.Kind == proto.KindToolResult && it.ToolUseID != "" && StartsBackground(it.Text):
			waiting[it.ToolUseID] = true
		case it.Task != nil && it.Task.ToolUseID != "" && TaskEnded(it.Task.Status):
			delete(waiting, it.Task.ToolUseID)
		}
	}
	return len(waiting)
}

// StartsBackground reports whether a tool result announces background work that will report back on completion.
func StartsBackground(result string) bool {
	return transcript.LaunchedBackgroundID(result) != "" && !strings.HasPrefix(strings.TrimSpace(result), "Monitor started")
}

// TaskEnded reports whether a background task notice carries a terminal status.
func TaskEnded(status string) bool {
	switch status {
	case "completed", "failed", "killed", "stopped", "ended":
		return true
	}
	return false
}

// NativeLoopStart returns the native scheduled-loop wake item that started the latest turn in items,
// or the zero item if another wake or real user input superseded the scheduled check.
// Automated role="user" deliveries carrying MessageSource provenance (structured Source or persisted
// <persona-context kind="message-source"> metadata) are ignored so relays, supervision messages, and
// notices do not falsely supersede a scheduled check.
func NativeLoopStart(items []proto.Item) proto.Item {
	sawEnd := false
	for i := len(items) - 1; i >= 0; i-- {
		it := items[i]
		switch {
		case it.Kind == "turn_duration":
			if sawEnd {
				return proto.Item{}
			}
			sawEnd = true
		case it.NativeLoopID != "":
			return it
		case it.Wake, it.Kind == proto.KindText && it.Role == "user" && prompts.ItemSource(it) == nil:
			return proto.Item{} // a different wake or real user input superseded the scheduled check
		}
	}
	return proto.Item{}
}
