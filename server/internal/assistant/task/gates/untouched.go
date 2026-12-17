package gates

import (
	"strings"

	"github.com/nwverse/persona/server/internal/proto"
)

// UntouchedDispatchItems reports whether a short transcript contains only the initial
// plan dispatch prompt and native read-only tool activity (Read/Glob/Grep and their results),
// with no owner follow-up, non-read tool calls, or substantive assistant output.
func UntouchedDispatchItems(items []proto.Item, prompt, inputID string, hasTaskFiles func(string) bool) bool {
	dispatchSeen := false
	readCalls := map[string]bool{}
	for _, item := range items {
		switch {
		case item.SupervisionUser || item.Kind == proto.KindVisualization:
			return false
		case item.Kind == proto.KindToolUse:
			// These native tools only read. Unknown calls can already have changed files
			// or reported a result, even when no final answer has been written.
			switch item.ToolName {
			case "Read", "Glob", "Grep":
				readCalls[item.ToolUseID] = true
			default:
				return false
			}
		case item.Kind == proto.KindToolResult || item.Kind == proto.KindImage && item.ToolUseID != "":
			if item.ToolUseID == "" || !readCalls[item.ToolUseID] {
				return false
			}
		case item.Role == "assistant" && (item.Kind == proto.KindImage || item.Kind == proto.KindText &&
			(!item.Narration || (hasTaskFiles != nil && hasTaskFiles(item.Text)))):
			return false
		case item.Role == "user" && (item.Kind == proto.KindText || item.Kind == proto.KindImage):
			text := strings.TrimSpace(item.Text)
			if dispatchSeen || item.Kind != proto.KindText || item.From != "" || item.Queued ||
				item.ClientMsgID != "" && item.ClientMsgID != inputID ||
				text != prompt && !strings.HasPrefix(text, prompt+"\n\n") {
				return false
			}
			dispatchSeen = true
		}
	}
	return true
}
