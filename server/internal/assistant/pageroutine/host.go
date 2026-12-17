// Package pageroutine is a dashboard page's bound routine (#13020, docs/assistant/dashboards.md "The routine"): the
// routine follows its page (removing the page turns the routine off, restoring the page turns it on again, deleting it
// for good deletes the routine, and an orphan's routine goes at start-up), the data grant a routine's run gets for its
// own page, the run's header and the checks that skip a run, and the routine's rule in the owner's words for a watch
// draft's preview. The routines are the schedule's tasks and the pages are the views'; this package holds the rules
// between them. It moved out of the root package as one component (docs/server/architecture.md "The assistant root
// package"): it reaches the rest of the assistant only through its Host, and the root reaches it only through its
// exported names.
//
//persona:layer application
package pageroutine

import (
	"context"

	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistant/schedule"
	"github.com/nwverse/persona/server/internal/assistant/sessionauth"
	"github.com/nwverse/persona/server/internal/assistant/views"
)

// Runtime is the narrow in-flight authorization port used by page routines. It exposes no general Service methods.
type Runtime interface {
	Starts() *sessionauth.PageRoutineStartBook
	StartingCount(machine string) int
	AccessChanged(ctx context.Context)
	DiscoveryChanged()
}

// Host is what the page routines take from the rest of the assistant: shared platform ports, the schedule and views,
// and narrowed answers about the caller and its current run. The root's pageroutine_wire.go implements it.
type Host interface {
	platform.Base
	platform.SessionLookup

	// CanonicalMachine returns the machine ID a grant uses for its run's conversation.
	CanonicalMachine(machine string) string
	// GuestOf is whether a conversation is a meeting guest's, which writes no dashboard.
	GuestOf(ctx context.Context, machine string, session string) ([]string, bool, error)
	// BackgroundSupervisor reports whether session is the background supervisor's conversation.
	BackgroundSupervisor(ctx context.Context, session string) bool
	// OutwardReader reports whether a conversation writes to other people.
	OutwardReader(ctx context.Context, machine string, session string) bool
	// SameMachine reports whether two machine ids name one machine.
	SameMachine(a string, b string) bool
	// Schedule is the schedule component itself: the routines are its tasks and runs.
	Schedule() *schedule.Component
	// PageRoutineRuntime returns the narrow in-flight authorization and cache-invalidation port.
	PageRoutineRuntime() Runtime
	// SessionOrigin is what the assistant recorded of where session came from. found is false for a successful read
	// with no matching record; err means identity is unknown and must not fall through to another authorization path.
	SessionOrigin(ctx context.Context, machine string, session string) (origin, originMachine, ref string, found bool, err error)
	// Views is the views component itself: the pages, their store and their drawing.
	Views() *views.Component
}

// Component is the page routines on a Host. It holds no state of its own: the routines are the schedule's, the pages
// and their grants the views' store.
type Component struct {
	host Host
}

// New is the page routines on h.
func New(h Host) *Component { return &Component{host: h} }
