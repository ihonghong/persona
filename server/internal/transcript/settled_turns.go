package transcript

import (
	"slices"
	"strings"

	"github.com/nwverse/persona/server/internal/proto"
)

type settledInputGroup struct {
	active bool
	seq    int
	prefix string
	ids    []string
}

func settledInputPrefix(id string) string {
	if i := strings.LastIndexByte(id, '#'); i > 0 {
		return id[:i]
	}
	return ""
}

// observe updates the active turn-starting user input group and reports whether it continues
// the immediately preceding multi-item user prompt (e.g. text + image items from one record).
func (g *settledInputGroup) observe(it proto.Item) bool {
	prefix := settledInputPrefix(it.ID)
	sameRecord := g.active && (it.Seq > 0 && it.Seq == g.seq ||
		it.Seq == 0 && g.seq == 0 && prefix != "" && prefix == g.prefix && !slices.Contains(g.ids, it.ID))
	if sameRecord {
		if it.ID != "" && !slices.Contains(g.ids, it.ID) {
			g.ids = append(g.ids, it.ID)
		}
		return true
	}
	g.active = true
	g.seq = it.Seq
	g.prefix = prefix
	if it.ID != "" {
		g.ids = append(g.ids[:0], it.ID)
	} else {
		g.ids = g.ids[:0]
	}
	return false
}

func (g *settledInputGroup) matches(userItemID string) bool {
	return userItemID != "" && slices.Contains(g.ids, userItemID)
}

// isSettledTurnInput reports whether it starts a new turn, closing any preceding turn replies.
// Tool results, mid-turn queued interjections (Queued==true), and mid-turn non-wake background
// task notices remain inside the open turn and do not settle prior assistant output.
func isSettledTurnInput(it proto.Item) bool {
	if it.Queued {
		return false
	}
	if it.Wake {
		return true
	}
	if it.Role != "user" || it.ToolUseID != "" || it.Task != nil {
		return false
	}
	return it.Kind == proto.KindText || it.Kind == proto.KindImage
}

// isSettledTurnClose reports whether it explicitly closes the turn ending at or before it.
// A turn_duration bound to an earlier UserItemID than the latest turn input group is ignored so a
// late closing record from turn N cannot falsely close an active turn N+1.
func isSettledTurnClose(it proto.Item, input *settledInputGroup) bool {
	if it.Compact != nil {
		return true
	}
	if it.Kind == proto.KindNotice && it.Text == InterruptedNotice {
		return true
	}
	if it.Kind == "turn_duration" {
		if it.TurnDuration == nil || it.TurnDuration.UserItemID == "" {
			return true
		}
		return input != nil && input.matches(it.TurnDuration.UserItemID)
	}
	return false
}

// isActiveTurnContent reports whether an item appearing after a closing marker indicates a
// subsequent turn has live activity (preventing the trailing turn from being treated as closed).
func isActiveTurnContent(it proto.Item) bool {
	if isSettledTurnInput(it) {
		return true
	}
	switch it.Kind {
	case proto.KindText, proto.KindToolUse, proto.KindToolResult, proto.KindThinking, proto.KindImage, proto.KindFold:
		return true
	}
	return it.Role == "user" || it.Role == "assistant" || it.Wake || it.Task != nil || it.Injected != nil
}

// SettledTurnMask reports, for each element of items (ordered chronologically), whether that item
// belongs to a turn that is provably settled from items alone:
//   - it belongs to a frozen retired logical segment (RetiredSegment == true), or
//   - it precedes a newer turn-starting user input (strictly greater Seq when it.Seq > 0), or
//   - it precedes a valid explicit turn-close marker (matching turn_duration, interrupt, or compact).
func SettledTurnMask(items []proto.Item) []bool {
	mask := make([]bool, len(items))
	if len(items) == 0 {
		return mask
	}
	maxStrictIdx, maxStrictSeq := -1, 0
	maxCloseIdx, maxCloseSeq := -1, 0
	maxZeroIdx := -1
	var input settledInputGroup
	for i, it := range items {
		switch {
		case isSettledTurnInput(it):
			continued := input.observe(it)
			if it.Seq > 0 {
				if it.Seq > maxStrictSeq || (!continued && it.Seq == maxStrictSeq) {
					maxStrictSeq, maxStrictIdx = it.Seq, i
				}
			} else if !continued {
				maxZeroIdx = i
			}
		case isSettledTurnClose(it, &input):
			input.active = false
			if it.Seq > 0 {
				if it.Seq >= maxCloseSeq {
					maxCloseSeq, maxCloseIdx = it.Seq, i
				}
			} else {
				maxZeroIdx = i
			}
		default:
			input.active = false
		}
	}
	for i, it := range items {
		if it.RetiredSegment {
			mask[i] = true
			continue
		}
		if it.Seq > 0 {
			if (i < maxStrictIdx && maxStrictSeq > it.Seq) || (i < maxCloseIdx && maxCloseSeq >= it.Seq) {
				mask[i] = true
			}
			continue
		}
		if i < maxStrictIdx || i < maxCloseIdx || i < maxZeroIdx {
			mask[i] = true
		}
	}
	return mask
}

// SettledTurnItems returns the subset of items that are provably settled according to SettledTurnMask.
func SettledTurnItems(items []proto.Item) []proto.Item {
	mask := SettledTurnMask(items)
	var out []proto.Item
	for i, ok := range mask {
		if ok {
			out = append(out, items[i])
		}
	}
	return out
}

// ActiveTurnStartSeq inspects a live transcript tail (ordered chronologically) to determine the
// sequence boundary separating earlier settled turns from the currently open trailing turn:
//   - If the trailing turn has an explicit closing marker with no subsequent live activity,
//     returns throughSeq > 0 (every item with 0 < Seq <= throughSeq is settled).
//   - Otherwise, if a turn-starting user input with Seq > 0 is present, returns beforeSeq > 0
//     (every item with 0 < Seq < beforeSeq belongs to an earlier settled turn).
//   - Otherwise returns ok=false so callers fail closed.
func ActiveTurnStartSeq(items []proto.Item) (beforeSeq int, throughSeq int, ok bool) {
	var input settledInputGroup
	lastInputSeq := 0
	closedTrailing := false
	closedSeq := 0
	for _, it := range items {
		switch {
		case isSettledTurnInput(it):
			input.observe(it)
			if it.Seq > 0 {
				lastInputSeq = it.Seq
			}
			closedTrailing = false
		case isSettledTurnClose(it, &input):
			input.active = false
			if it.Seq > 0 {
				closedTrailing = true
				closedSeq = it.Seq
			}
		case isActiveTurnContent(it):
			input.active = false
			closedTrailing = false
		default:
			input.active = false
		}
	}
	if closedTrailing && closedSeq > 0 {
		return 0, closedSeq, true
	}
	if lastInputSeq > 0 {
		return lastInputSeq, 0, true
	}
	return 0, 0, false
}
