package claude

import "github.com/nwverse/persona/server/internal/proto"

// IsOutsideTurnPrompt reports whether it starts a new user turn (clearing any
// earlier turn's unanswered AskUserQuestion). Tool results, tool-returned
// screenshots (which carry ToolUseID != ""), and queued user messages belong to
// the current turn and do not clear it; genuine user text/image prompts and
// wakes do.
func IsOutsideTurnPrompt(it proto.Item) bool {
	if it.Wake {
		return true
	}
	return it.Role == "user" && it.Kind != proto.KindToolResult && it.ToolUseID == "" && !it.Queued
}
