package codexstart

import (
	"strings"

	"github.com/nwverse/persona/server/internal/proto"
)

// ChatStartGate is the pure preflight for starting a new chat in the Codex
// App. It trims the prompt and model settings and classifies the deterministic
// rejection reasons; the node layer maps each reason to its user-facing error
// and owns the availability/IO checks.
type ChatStartGate struct {
	prompt string
	model  string
	effort string

	planMode        bool
	emptyPrompt     bool
	invalidModel    bool
	hasModelSetting bool
}

// NewChatStartGate normalizes the raw start parameters and classifies the
// validation order: plan mode first, then an empty prompt, then an invalid
// model id.
func NewChatStartGate(prompt, model, effort, permissionMode string) ChatStartGate {
	g := ChatStartGate{
		prompt:   strings.TrimSpace(prompt),
		model:    strings.TrimSpace(model),
		effort:   strings.TrimSpace(effort),
		planMode: permissionMode == "plan",
	}
	g.emptyPrompt = g.prompt == ""
	g.hasModelSetting = g.model != "" || g.effort != ""
	g.invalidModel = g.model != "" && !proto.ValidModelID(g.model)
	return g
}

// Prompt returns the trimmed first message.
func (g ChatStartGate) Prompt() string { return g.prompt }

// Model returns the trimmed requested model.
func (g ChatStartGate) Model() string { return g.model }

// Effort returns the trimmed requested effort.
func (g ChatStartGate) Effort() string { return g.effort }

// PlanMode reports the chat requested plan permission mode, which the App
// cannot answer approvals for here.
func (g ChatStartGate) PlanMode() bool { return g.planMode }

// EmptyPrompt reports that no first message was provided.
func (g ChatStartGate) EmptyPrompt() bool { return g.emptyPrompt }

// InvalidModel reports a non-empty model id that fails the shared id grammar.
func (g ChatStartGate) InvalidModel() bool { return g.invalidModel }

// HasModelSetting reports whether a model or effort was requested.
func (g ChatStartGate) HasModelSetting() bool { return g.hasModelSetting }
