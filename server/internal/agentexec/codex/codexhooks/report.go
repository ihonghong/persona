package codexhooks

import "time"

// Report forwards identity and lifecycle only from a Codex hook. Prompts and
// tool contents stay in Codex. The field declaration order is the socket wire
// order and must not change.
type Report = report

type report struct {
	SessionID           string    `json:"session_id"`
	TranscriptPath      string    `json:"transcript_path,omitempty"`
	Cwd                 string    `json:"cwd,omitempty"`
	Event               string    `json:"hook_event_name"`
	Tool                string    `json:"tool_name,omitempty"`
	ToolUseID           string    `json:"tool_use_id,omitempty"`
	TurnID              string    `json:"turn_id,omitempty"`
	AgentID             string    `json:"agent_id,omitempty"`
	AgentTranscriptPath string    `json:"agent_transcript_path,omitempty"`
	Home                string    `json:"codex_home,omitempty"`
	Terminal            string    `json:"term_session_id,omitempty"`
	OrcaHandle          string    `json:"orca_terminal_handle,omitempty"`
	ParentPID           int       `json:"parent_pid,omitempty"`
	ShellParentPID      int       `json:"shell_parent_pid,omitempty"`
	At                  time.Time `json:"observed_at"`
}
