package proto

import (
	"time"

	"github.com/nwverse/persona/server/internal/wireids"
)

// ActionBatch is manager-to-node only. Neither the origin nor the deadline
// comes from tool arguments. The second RPC approves the same frozen values.
type ActionBatch struct {
	MachineID     wireids.MachineID     `json:"machine_id"`
	SessionID     wireids.SessionID     `json:"session_id"`
	InteractionID wireids.InteractionID `json:"interaction_id"`
	ExpiresAt     time.Time             `json:"expires_at"`
	Items         []ExternalAction      `json:"items"`
}

type ExternalAction struct {
	Connector string `json:"connector"`
	Command   string `json:"command"`
	Account   string `json:"account"`
	Method    string `json:"method"`
	Path      string `json:"path"`
	Query     string `json:"query,omitempty"`
	Body      string `json:"body"`
}

// ActionContext is advisory metadata from the gate, never an override of the target or payload.
type ActionContext struct {
	Chat    string `json:"chat,omitempty"`
	Sender  string `json:"sender,omitempty"`
	Excerpt string `json:"excerpt,omitempty"`
}
