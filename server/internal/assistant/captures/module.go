package captures

import (
	"github.com/nwverse/persona/server/internal/assistant/kernel/seam"
)

// Module is quick capture as a module of the assistant's kernel ("capture-sort"): it registers the loop that sorts and
// files new captures through the same Component the routes and the root's tests use. The loop starts where the central
// Service.Run started the capture loop and ends when its context ends, exactly as before.
type Module struct{ c *Component }

// NewModule is the kernel module for c.
func NewModule(c *Component) Module { return Module{c: c} }

// Name is the module's name in the kernel.
func (Module) Name() seam.ModuleName { return seam.NewModuleName("capture-sort") }

// Register registers the capture sort loop by name.
func (m Module) Register(k seam.Kernel) {
	k.Loop(seam.NewLoopName("capture-sort"), m.c.Loop)
}
