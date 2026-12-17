package assistantwire

import (
	"encoding/json"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/wireids"
)

// HandoffRead and HandoffContext are the existing assistant.handoff node request and reply.
type HandoffRead struct {
	SessionID wireids.SessionID `json:"session_id"`
}

type HandoffContext struct {
	Summary string        `json:"summary"`
	Recent  []HandoffTurn `json:"recent"`
}

type HandoffRole string

const (
	HandoffRoleUser      HandoffRole = "user"
	HandoffRoleAssistant HandoffRole = "assistant"
	HandoffRoleUnknown   HandoffRole = "unknown"
)

func (r HandoffRole) Normalized() HandoffRole {
	switch r {
	case HandoffRoleUser, HandoffRoleAssistant:
		return r
	default:
		return HandoffRoleUnknown
	}
}

func (r *HandoffRole) UnmarshalJSON(data []byte) error {
	var role string
	if err := json.Unmarshal(data, &role); err != nil {
		return err
	}
	*r = HandoffRole(role).Normalized()
	return nil
}

type HandoffTurn struct {
	Role HandoffRole `json:"role"`
	Text string      `json:"text"`
}

// ConversationInput is the non-guest part of POST /assistant/conversations.
// A negotiated handoff constructs it from the source instead of decoding client input.
type ConversationInput struct {
	Prompt         string                    `json:"prompt,omitempty"`
	Images         []proto.Image             `json:"images,omitempty"`
	Launcher       string                    `json:"launcher,omitempty"`
	Runtime        string                    `json:"runtime,omitempty"`
	Channel        string                    `json:"channel,omitempty"`
	Model          string                    `json:"model,omitempty"` // the first message's model (#5033): a model id, typed or listed
	PermissionMode string                    `json:"permission_mode,omitempty"`
	Effort         string                    `json:"effort,omitempty"`
	ServiceTier    string                    `json:"service_tier,omitempty"` // native Codex speed for the first turn, independent of effort
	Orchestrator   *proto.OrchestratorConfig `json:"orchestrator,omitempty"`
	Main           bool                      `json:"main,omitempty"` // becomes the main conversation
	// Purpose defaults to assistant. MachineID overrides the assistant's default machine.
	Purpose   string            `json:"purpose,omitempty"`
	MachineID wireids.MachineID `json:"machine_id,omitempty"`
	Space     string            `json:"space,omitempty"` // a registered space, e.g. "health" (docs/assistant/health.md)
	// Via marks indirect input (intent, share, card or handoff). It is never the user's own words.
	Via string `json:"via,omitempty"`
}
