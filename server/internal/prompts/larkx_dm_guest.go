package prompts

// LarkxDMGuestSource is one explicitly selected and bounded piece of reference material.
type LarkxDMGuestSource struct {
	ID   string
	Text string
}

// LarkxDMGuestTurn is the first turn of a private-DM visitor. The source text and question are rendered as data.
type LarkxDMGuestTurn struct {
	Owner     string
	Language  string
	Max       int
	Sender    string
	RequestID string
	Question  string
	// Empty is a request with no question: only the trigger or a mention of the owner.
	Empty bool
	// Workspace marks a scoped read-only research request: the guest receives the listed workspace_* tools.
	Workspace      bool
	WorkspaceTools []string
	// ReadOnlyTools marks the standard read-only hub tool tier (KB/task/todo/agent reads).
	ReadOnlyTools     bool
	ReadOnlyToolNames []string
	Projects          []LarkxDMGuestSource
	Memories          []LarkxDMGuestSource
	Published         []LarkxDMGuestSource
	OwnerNote         string
}

// HasContext tells the template whether any owner-selected material exists.
func (d LarkxDMGuestTurn) HasContext() bool {
	return len(d.Projects)+len(d.Memories)+len(d.Published) > 0 || d.OwnerNote != ""
}

// RenderLarkxDMGuestTurn renders one isolated visitor turn.
func RenderLarkxDMGuestTurn(d LarkxDMGuestTurn) string {
	return render("assistant/larkx_dm_guest_turn", d)
}

// LarkxDMFullTurn is one visitor turn routed into an opt-in ordinary Persona conversation.
type LarkxDMFullTurn struct {
	Owner     string
	Language  string
	Max       int
	RequestID string
	Question  string
	Empty     bool
	OwnerNote string
}

// RenderLarkxDMFullTurn renders one full-session visitor turn.
func RenderLarkxDMFullTurn(d LarkxDMFullTurn) string {
	return render("assistant/larkx_dm_full_turn", d)
}

// LarkxDMReview is the cheap model's output-boundary review prompt. OwnerNote is the owner's configured answer
// boundary for this visitor (or the per-visitor rules); CustomPrompt is the owner's supplementary review guidance.
// Both are owner-authored data rendered through the context escaper; neither can remove the built-in safety floor.
type LarkxDMReview struct {
	Language     string
	OwnerNote    string
	CustomPrompt string
}

// RenderLarkxDMReview renders the strict-JSON review instruction.
func RenderLarkxDMReview(d LarkxDMReview) string {
	return render("assistant/larkx_dm_review", d)
}
