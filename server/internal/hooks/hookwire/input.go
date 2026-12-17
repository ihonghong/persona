// Package hookwire describes the local hook input shared by the socket and plugin adapters.
//
//persona:layer contract
package hookwire

import (
	"encoding/json"

	"github.com/nwverse/persona/server/internal/wireids"
)

type AgentID string
type ToolUseID string
type PromptID string
type ElicitationID string

type AgentType string

// Payload preserves the tool's own JSON, including numbers and duplicate
// keys. Each tool decodes its arguments or schema at the adapter boundary.
type Payload json.RawMessage

func (p Payload) MarshalJSON() ([]byte, error)  { return json.RawMessage(p).MarshalJSON() }
func (p *Payload) UnmarshalJSON(b []byte) error { return (*json.RawMessage)(p).UnmarshalJSON(b) }

type Input struct {
	HookEventName        string            `json:"hook_event_name"`
	Source               string            `json:"source"`
	SessionID            wireids.SessionID `json:"session_id"`
	TranscriptPath       string            `json:"transcript_path"`
	Cwd                  string            `json:"cwd"`
	PermissionMode       string            `json:"permission_mode"`
	ToolName             string            `json:"tool_name"`
	ToolInput            Payload           `json:"tool_input"`
	ToolResponse         Payload           `json:"tool_response,omitempty"`
	ToolUseID            ToolUseID         `json:"tool_use_id"`
	Message              string            `json:"message"`
	LastAssistantMessage string            `json:"last_assistant_message"`
	StopHookActive       bool              `json:"stop_hook_active"`
	Prompt               string            `json:"prompt"`
	PromptID             PromptID          `json:"prompt_id"` // the turn's user line (its promptId in the transcript)
	AgentID              AgentID           `json:"agent_id"`
	AgentType            AgentType         `json:"agent_type"`
	MCPServerName        string            `json:"mcp_server_name"`
	MCPConfigSource      string            `json:"mcp_config_source"`
	MCPServer            *struct {
		Name   string `json:"name"`
		Source string `json:"source"`
	} `json:"mcp_server"`
	Mode            string        `json:"mode"`
	URL             string        `json:"url"`
	ElicitationID   ElicitationID `json:"elicitation_id"`
	RequestedSchema Payload       `json:"requested_schema"`
}
