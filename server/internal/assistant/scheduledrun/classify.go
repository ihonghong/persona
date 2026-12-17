package scheduledrun

import (
	"strings"

	"github.com/nwverse/persona/server/internal/assistant/schedulewatch"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/transcript"
)

// SilentRun reports whether the latest, already-delimited turn is the scheduled run's silent terminal turn.
func SilentRun(items []proto.Item, promptRunID, prompt string) bool {
	return silentTurn(items) && CurrentRunEnded(items, promptRunID, prompt)
}

// CurrentRunSettled reports whether the latest, already-delimited turn belongs to this run and has a complete visible
// answer or its own terminal marker. Unlike SilentRun, it supports runtimes that end a normal reply without a
// turn_duration item. Pending tools, tool results awaiting a follow-up and empty assistant text are not completion.
func CurrentRunSettled(items []proto.Item, promptRunID, prompt string) bool {
	return ownRunTurn(items, promptRunID, prompt) && runHasTerminalOutput(items)
}

func runHasTerminalOutput(items []proto.Item) bool {
	return schedulewatch.RunHasTerminalOutput(items, 0, "turn_duration")
}

// CurrentRunEnded reports whether the latest, already-delimited turn belongs to this run and carries its own terminal
// marker. Observed working or idle session states are not terminal evidence: the model can still be before its first
// tool call, and a NeedsYou or unreadable snapshot cannot prove otherwise. Post-turn compaction notices may follow the
// marker; any other newer item means the conversation has moved past that boundary.
func CurrentRunEnded(items []proto.Item, promptRunID, prompt string) bool {
	if !ownRunTurn(items, promptRunID, prompt) {
		return false
	}
	for i := len(items) - 1; i >= 0; i-- {
		if schedulewatch.IsCompactionNotice(items[i]) {
			continue
		}
		return items[i].TurnDuration != nil || items[i].Kind == "turn_duration"
	}
	return false
}

func ownRunTurn(items []proto.Item, promptRunID, prompt string) bool {
	if len(items) == 0 {
		return false
	}
	if promptRunID != "" {
		item := items[0]
		source := prompts.ItemSource(item)
		if item.Role != "user" || item.Kind != proto.KindText || item.Queued || item.ClientMsgID != "" || item.From != "" {
			return false
		}
		if source != nil {
			return source.ScheduleRunID == promptRunID && (source.Kind == proto.SourcePatrol || source.Kind == proto.SourceFollowup)
		}
		// Older nodes return the exact plain-text prompt even when the manager preassigned a run ID. A present but
		// different structured source above never falls back to text matching.
	}
	ask := ""
	for _, it := range items {
		if it.Kind == proto.KindText && it.Role == "user" && strings.TrimSpace(it.Text) != "" {
			ask = strings.TrimSpace(it.Text)
			break
		}
	}
	return RunAsk(ask, prompt)
}

func silentTurn(items []proto.Item) bool {
	if len(items) == 0 {
		return false
	}
	stopped := false
	for _, it := range items {
		if it.Kind == proto.KindNotice && it.Text == transcript.InterruptedNotice {
			stopped = true
		}
		if it.Role != "assistant" {
			continue
		}
		switch it.Kind {
		case proto.KindToolUse, proto.KindImage:
			return false
		case proto.KindText:
			if strings.TrimSpace(it.Text) != "" {
				return false
			}
		}
	}
	return !stopped
}

// RunAsk reports whether ask is the exact scheduled prompt, optionally following its rendered header.
func RunAsk(ask, prompt string) bool {
	ask, prompt = strings.TrimSpace(ask), strings.TrimSpace(prompt)
	if prompt == "" {
		return false
	}
	if ask == prompt {
		return true
	}
	_, rest, ok := strings.Cut(ask, "\n\n"+prompt)
	return ok && (rest == "" || strings.HasPrefix(rest, "\n"))
}
