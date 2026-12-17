// Package autocompact runs the automatic idle compaction of the main conversation and the direction leads (#14686)
// for the assistant: it notes the input and turn ends of the conversations it tracks, watches their session lists,
// schedules and makes the attempts, holds a preemptible relay back while one runs, and says what holds a conversation
// back from one (its session row, queued relays, a meeting turn, a pending question or interaction). The policy, the
// transcript-load evaluation and the per-session book are internal/assistant/maincompact's; the root's
// main_auto_compact.go reads the settings for it. It moved out of the root package as one component
// (docs/server/architecture.md "The assistant root package"): it reaches the rest of the assistant only through its
// Host, and the book is the Service's, which the root hands to New.
//
//persona:layer application
package autocompact

import (
	"context"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/maincompact"
	"github.com/nwverse/persona/server/internal/proto"
)

// Host is what automatic compaction takes from the rest of the assistant (docs/server/architecture.md "The assistant
// root package"): the platform.Base methods it uses (Call, Logf), named here rather than embedding the whole base,
// the settings it reads, the session row it judges, and what holds a conversation back. The root's
// main_auto_compact.go implements it (autoCompactHost).
type Host interface {
	// Call is a device.call to one of the user's machines, its answer read into out (platform.Base's).
	Call(ctx context.Context, device, method string, params, out any) error
	// Logf writes to the assistant's log (platform.Base's).
	Logf(format string, args ...any)

	// Settings is the settings as automatic compaction reads them, at one read of them.
	Settings(ctx context.Context) View
	// ReadSession is machine's session sid with the assistant's decorations on it, else as the machine lists it.
	ReadSession(ctx context.Context, machine, sid string) (proto.Session, bool)
	// BackgroundRunning is whether background work of sess is still running.
	BackgroundRunning(sess proto.Session) bool
	// HasNonPreemptibleQueuedRelay is whether a relay that may not wait behind a compaction is queued for id.
	HasNonPreemptibleQueuedRelay(id string) bool
	// QueuedFor is how many relays are queued for id.
	QueuedFor(id string) int
	// MeetingTurnNow is whether machine's session is taking a meeting's turn now.
	MeetingTurnNow(machine, session string) bool
	// PendingQuestions are the questions the assistant's conversations asked that wait for an answer.
	PendingQuestions() []proto.Interaction
	// FleetOn is whether the assistant holds the fleet.
	FleetOn() bool
	// PendingInteractions are the fleet's interactions that wait for an answer.
	PendingInteractions() []proto.Interaction
	// SettleDelay is how long a turn's end settles before it is acted on.
	SettleDelay(ctx context.Context) time.Duration
	// SchedulePendingSupervision schedules the supervision that waited while a compaction ran.
	SchedulePendingSupervision()
}

// View is the settings as automatic compaction reads them, at one read: the policy, and the role of a conversation
// ("main", "leader", "space" or "", the root's compactRole), asked only when it is needed.
type View struct {
	policy maincompact.Policy
	role   func(machine, sid string) string
}

// NewView is the settings with policy, and with role telling a conversation's role.
func NewView(policy maincompact.Policy, role func(machine, sid string) string) View {
	return View{policy: policy, role: role}
}

// Component is automatic compaction on a Host and the Service's book. It holds no state of its own, so the root makes
// it at each call.
type Component struct {
	host Host
	book *maincompact.Book
}

// New is automatic compaction on h, keeping its per-session state in book.
func New(h Host, book *maincompact.Book) *Component { return &Component{host: h, book: book} }
