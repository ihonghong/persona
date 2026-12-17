package askroundwire

import (
	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/proto"
)

// AskUserQuestion is one question in an ask_user call.
type AskUserQuestion struct {
	Question    string                 `json:"question"`
	Body        string                 `json:"body,omitempty"`
	BodyFormat  string                 `json:"body_format,omitempty"`
	Header      string                 `json:"header"`
	MultiSelect bool                   `json:"multiSelect"`
	Options     []proto.QuestionOption `json:"options"`
}

// TodoID is the named task identifier an ask_user call may bind to.
type TodoID string

// AskUserArgs is the parsed shape of an ask_user tool call shared by the assistant root, its aggregated validator
// and the ask-round component. It is a wire/contract shape: validation and rendering code own the behavior.
type AskUserArgs struct {
	// TodoID optionally links an owner-facing acceptance/verification question to its task.
	// It never grants task access; an unauthorized or unknown id keeps ordinary ask_user behavior.
	TodoID        TodoID               `json:"todo_id,omitempty"`
	Questions     []AskUserQuestion    `json:"questions"`
	Wait          *bool                `json:"wait"` // Unset waits for an answer.
	DecisionScope string               `json:"decision_scope"`
	WhyOwner      string               `json:"why_owner"`
	OwnerAction   string               `json:"owner_action"`
	ContextView   wire.ContextViewJSON `json:"context_view,omitempty"`
	// HasPreview reports whether any question carries a body or explicit body format (a display preview). It is not a
	// JSON field; the validator sets it while normalizing body formats.
	HasPreview bool `json:"-"`
}
