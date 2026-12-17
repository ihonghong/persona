package transcript

import (
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

// LastTurnEnd finds the end of the latest turn in items (a session's last turn as its node pages it). The key is empty while the
// turn is open, or when the transcript has no end to go by. A turn ends where the runtime says so: Codex's
// task_complete, Claude Code's turn_duration, and Antigravity's agy_turn_end (all turn_duration items), or the user's
// stop (the interrupted notice, Codex's turn_aborted). Anything after that end that the agent wrote or that starts a
// turn (a message, a wake, a background task's notice, an injected line) belongs to a turn still going, or to one that
// left no end: it is not the turn that ended. A notice of the transcript's own after the end (a compaction) changes nothing.
func LastTurnEnd(items []proto.Item) (key string, at time.Time) {
	for i := len(items) - 1; i >= 0; i-- {
		it := items[i]
		switch {
		case it.Kind == "turn_duration":
			key = it.ID
			if d := it.TurnDuration; d != nil && d.TurnID != "" {
				key = d.TurnID
			}
			return key, it.TS
		case it.Kind == proto.KindNotice && it.Text == InterruptedNotice:
			return it.ID, it.TS
		case it.Kind == proto.KindText, it.Kind == proto.KindToolUse, it.Kind == proto.KindToolResult, it.Kind == proto.KindThinking,
			it.Kind == proto.KindImage, it.Role == "user", it.Wake, it.Task != nil, it.Injected != nil:
			return "", time.Time{}
		}
	}
	return "", time.Time{}
}

// LastTurnEndForSession excludes standalone compaction from task turn recovery. Older runtimes without turn_duration
// may confirm a completed assistant reply with StatusDone. Claude Code and Codex require a native end.
func LastTurnEndForSession(row proto.Session, items []proto.Item) (key string, at time.Time) {
	if row.Compaction.Running() {
		return "", time.Time{}
	}
	key, at = LastTurnEnd(items)
	if key == "" {
		key, at = replyTurnEnd(row, items)
	}
	if c := row.Compaction; c != nil && c.FinishedAt != nil && !c.StartedAt.IsZero() &&
		!at.Before(c.StartedAt) && !at.After(*c.FinishedAt) {
		return "", time.Time{}
	}
	return key, at
}

func replyTurnEnd(row proto.Session, items []proto.Item) (key string, at time.Time) {
	if row.Status != proto.StatusDone || row.Agent == "" && row.Launcher == "" ||
		row.Agent == "claude" || row.Agent == "codex" ||
		row.Launcher == "claude" || row.Launcher == "codex" {
		return "", time.Time{}
	}
	for i := len(items) - 1; i >= 0; i-- {
		it := items[i]
		switch {
		case it.Kind == proto.KindText && it.Role == "assistant" && !it.Narration:
			if it.ID == "" || it.TS.IsZero() || it.IsError || it.ModelRefusal != nil || it.CodexHeartbeatQuiet ||
				assistantwire.CutOff(it.Text) || (it.FullSize == 0 && strings.TrimSpace(it.Text) == "") {
				return "", time.Time{}
			}
			return "reply:" + it.ID, it.TS
		case it.Kind == proto.KindNotice && !it.IsError && it.ModelRefusal == nil &&
			it.Text != InterruptedNotice && !strings.HasPrefix(it.Text, APIErrorPrefix) && !assistantwire.CutOff(it.Text) &&
			!it.Wake && it.Task == nil && it.Injected == nil:
			continue
		default:
			return "", time.Time{}
		}
	}
	return "", time.Time{}
}
