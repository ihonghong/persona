package savedplaces

import (
	"context"
	"encoding/json"

	"github.com/nwverse/persona/server/internal/assistant/kernel/seam"
)

// ListToolName is the read-only saved-places tool this module answers. Its description and schema stay in
// internal/prompts (mcp/places) and its name stays in package assistant's tool list; the kernel module only answers
// it, behind the checks package assistant runs on every call.
const ListToolName = "list_places"

// Module is the saved places as a module of the assistant's kernel ("saved-places"): it answers list_places through
// the same Component the root's routes and save_place use, so the book and the Host are one boundary.
type Module struct{ c *Component }

// NewModule is the kernel module for c.
func NewModule(c *Component) Module { return Module{c: c} }

// Name is the module's name in the kernel.
func (Module) Name() seam.ModuleName { return seam.NewModuleName("saved-places") }

// Register registers list_places. The caller's identity, visibility and Inbox policy are checked by package assistant
// before the call reaches the kernel; the answer here only reads the places.
func (m Module) Register(k seam.Kernel) {
	k.Tool(seam.NewTool(ListToolName, m.answerList))
}

// answerList adapts the tool's raw arguments (list_places takes none) to ListTool.
func (m Module) answerList(ctx context.Context, _ json.RawMessage) (string, error) {
	return m.c.ListTool(ctx)
}
