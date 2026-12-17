package transcript

import (
	"strings"

	"github.com/nwverse/persona/server/internal/proto"
)

// IsCompactionMetaItem reports whether an item is compaction maintenance meta
// only (no wake, task, injection, tool call or named turn duration). The second
// return is true when the item carries one of the stable generic compaction
// notices, the evidence that a transcript tail is a compaction fragment.
func IsCompactionMetaItem(it proto.Item) (meta bool, compactNotice bool) {
	if it.Wake || it.Task != nil || it.Injected != nil || it.ToolUseID != "" || it.ToolName != "" {
		return false, false
	}
	switch it.Kind {
	case proto.KindNotice:
		switch strings.TrimSpace(it.Text) {
		case CompactNotice, CompactedNotice, CompactSummaryNotice:
			return true, true
		}
		// A notice with no text is meta (e.g. a bridge's compact marker that
		// carries its wording in a structured field). A text-bearing notice
		// that is not one of the three stable compaction strings is treated as
		// possible new activity and refuses.
		return strings.TrimSpace(it.Text) == "", false
	case "turn_duration":
		// A later turn duration closes a later stretch: not a compaction tail.
		return false, false
	default:
		return false, false
	}
}

// CompactionSuffixOnly reports whether every item after closeIndex is
// compaction maintenance meta and the suffix contains at least one stable
// compaction notice. An empty suffix is the ordinary stopped-turn state and
// returns false.
func CompactionSuffixOnly(items []proto.Item, closeIndex int) bool {
	sawNotice := false
	for _, it := range items[closeIndex+1:] {
		meta, compact := IsCompactionMetaItem(it)
		if !meta {
			return false
		}
		if compact {
			sawNotice = true
		}
	}
	return sawNotice
}
