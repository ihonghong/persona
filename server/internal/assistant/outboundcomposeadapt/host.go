package outboundcomposeadapt

import (
	"context"
	"strings"

	"github.com/nwverse/persona/server/internal/ai"
	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/kb"
	"github.com/nwverse/persona/server/internal/outboundcompose"
)

// TodoContext is an immutable, privacy-tagged snapshot of the active to-do associated with an
// outbound message draft. All fields are unexported.
type TodoContext struct {
	id          string
	title       string
	notes       string
	projectSlug string
	restricted  bool
}

// NewTodoContext constructs an immutable TodoContext. restricted MUST be true whenever the todo
// belongs to a HideFromExtensions, NoKBWrite, Redact, personal, or health track so its notes are
// tagged PrivacyOwnerPrivate and fail closed before reaching any external send.
func NewTodoContext(id, title, notes, projectSlug string, restricted bool) TodoContext {
	return TodoContext{
		id:          strings.TrimSpace(id),
		title:       strings.TrimSpace(title),
		notes:       strings.TrimSpace(notes),
		projectSlug: strings.TrimSpace(projectSlug),
		restricted:  restricted,
	}
}

func (t TodoContext) ID() string          { return t.id }
func (t TodoContext) Title() string       { return t.title }
func (t TodoContext) Notes() string       { return t.notes }
func (t TodoContext) ProjectSlug() string { return t.projectSlug }
func (t TodoContext) Restricted() bool    { return t.restricted }

// Host is the narrow capability interface outboundcomposeadapt requires from the assistant root.
type Host interface {
	platform.Base
	// ComposeModel returns the direct API client bound to model_config.outbound.compose (never a CLI runner).
	ComposeModel(ctx context.Context) *ai.Client
	// ComposeMode returns the active assistant.outbound_compose_mode (off | shadow | enforce).
	ComposeMode(ctx context.Context) outboundcompose.Mode
	// Knowledge returns the currently open local KB engine and local data directory without network RPCs.
	Knowledge() (*kb.Engine, string)
	// ActiveTodoContext looks up the active todo for (machine, session) or explicitTodoID locally.
	ActiveTodoContext(ctx context.Context, machine, session, explicitTodoID string) (TodoContext, bool)
}
