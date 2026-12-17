package assistantwire

import (
	"crypto/sha256"
	"fmt"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/wireids"
)

// A2ATaskID identifies one peer assignment.
type A2ATaskID string

// DelegatedReadScopes is a hub-issued snapshot. Only the selectors are accepted
// from a tool call. Bindings pin each tool to its provider across registry changes.
type DelegatedReadScopes struct {
	Sources       []string          `json:"sources"`
	Tools         []string          `json:"tools"`
	ChatScope     ChatReadScope     `json:"chat_scope"`
	Bindings      map[string]string `json:"bindings"`
	TodoID        wireids.TodoID    `json:"todo_id,omitempty"`
	A2ATaskID     A2ATaskID         `json:"a2a_task_id,omitempty"`
	ParentMachine wireids.MachineID `json:"parent_machine,omitempty"`
	ParentSession wireids.SessionID `json:"parent_session,omitempty"`
}

type ChatReadScope struct {
	ExcludeDirectChats bool     `json:"exclude_direct_chats"`
	AllowedChats       []string `json:"allowed_chats,omitempty"`
}

// ReadOffer exists only in the manager process.
type ReadOffer struct {
	Tool   proto.Tool
	Source string
	Chat   bool
}

// ReadHint identifies a guessed name without distributing an unauthorized
// provider's tool definition. It never participates in authorization.
func ReadHint(name string) string {
	sum := sha256.Sum256([]byte(name))
	return fmt.Sprintf("%x", sum[:16])
}
