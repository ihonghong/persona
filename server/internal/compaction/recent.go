package compaction

import (
	"strings"

	"github.com/nwverse/persona/server/internal/compat"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

const (
	handoffTurnMax   = 800  // characters of each recent message
	handoffRecentMax = 6000 // characters of the recent messages together
	handoffTurns     = 12
)

type HandoffTurn = prompts.HandoffTurn

// RecentTurns are the text of the user's and the assistant's messages after line `after`, the newest last, within
// handoffTurns messages and handoffRecentMax characters. With skipBackground, the messages of background rounds
// (prompts.BackgroundRounds: supervision, follow-ups, patrols, other conversations' messages, task notices, and the
// replies to them) are left out, so only the owner's own exchanges are carried.
func RecentTurns(items []proto.Item, after int, skipBackground bool) []HandoffTurn {
	out := []HandoffTurn{}
	var rounds prompts.BackgroundRounds
	for _, it := range items {
		if background := rounds.In(it); skipBackground && background {
			continue
		}
		if it.Seq <= after || it.Kind != proto.KindText || (it.Role != "user" && it.Role != "assistant") {
			continue
		}
		text := strings.TrimSpace(compat.StripContextBlocks(it.Text, "", true))
		if text == "" {
			continue
		}
		out = append(out, HandoffTurn{Role: it.Role, Text: clipHandoff(text, handoffTurnMax)})
	}
	if len(out) > handoffTurns {
		out = out[len(out)-handoffTurns:]
	}
	total := 0
	for i := len(out) - 1; i >= 0; i-- { // the newest are kept
		total += len([]rune(out[i].Text))
		if total > handoffRecentMax {
			return out[i+1:]
		}
	}
	return out
}

// clipHandoff clips one recent message turn in runes. Compaction summaries use the shared byte ceiling in
// textfmt.ClipHandoffSummaryBytes instead.
func clipHandoff(s string, max int) string {
	r := []rune(s)
	if len(r) <= max {
		return s
	}
	return string(r[:max]) + "…"
}
