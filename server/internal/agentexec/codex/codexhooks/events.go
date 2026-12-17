package codexhooks

// Codex hooks.json event names, kept exactly as Codex writes and dispatches
// them. EventQuestion is not an event: it is the matcher value Codex uses for
// request_user_input tool hooks.
const (
	EventStart         = "SessionStart"
	EventPrompt        = "UserPromptSubmit"
	EventStop          = "Stop"
	EventInterrupt     = "Interrupt"
	EventSubagentStart = "SubagentStart"
	EventSubagentStop  = "SubagentStop"
	EventPreTool       = "PreToolUse"
	EventPostTool      = "PostToolUse"
	EventQuestion      = "request_user_input"
)

// Events are the eight lifecycle and tool events Persona installs, in the
// write order hooks.json uses.
var Events = [...]string{EventStart, EventPrompt, EventStop, EventInterrupt,
	EventSubagentStart, EventSubagentStop, EventPreTool, EventPostTool}
