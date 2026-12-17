// Package mcpdiscovery is the assistant's answer to a personad mcp tool discovery (mcp.tools in
// docs/protocol/protocol.md): the tools a session may list, the revision that names that list, and, when the caller
// already holds the current revision, the watch that waits for the next change or a heartbeat before it answers
// again. It moved out of the root package as one component (docs/server/architecture.md "The assistant root
// package"): it reaches the rest of the assistant only through its Host, and the root reaches it only through its
// exported names. What decides the list stays in the root: the visibility policy, the dispatch guard, the module set,
// the tool language, the tools themselves and the change cursor that wakes a watch.
//
//persona:layer application
package mcpdiscovery

import (
	"context"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

// Host is what the discovery takes from the rest of the assistant (docs/server/architecture.md "The assistant root
// package"), and the platform.Base method it uses (Lang), named here rather than embedding the whole base. The root's
// mcp_tools_changes.go implements it.
type Host interface {
	// DiscoveryContext is ctx for one listing of machine's session: what the caller's space was when the listing
	// began, and a fresh capture of the dispatch guard's decision, which the listing and its revision share.
	DiscoveryContext(ctx context.Context, machine, session string, assistant bool) context.Context
	// ToolVisibilityDecision is the session's tool visibility policy, as discovery (true) or a call sees it.
	ToolVisibilityDecision(ctx context.Context, machine, session string, discovery bool) assistantwire.ToolVisibilityDecision
	// GuardDeniedForDiscovery samples the dispatch guard's decision for the session into ctx's capture and returns
	// the tools it denies.
	GuardDeniedForDiscovery(ctx context.Context, machine, session string) map[string]bool
	// ToolsSnapshot is the current change cursor and a channel closed when the next change of the tool list rotates
	// it.
	ToolsSnapshot() (cursor string, changed <-chan struct{})
	// CaptureModules pins the module set in ctx for the rest of one listing.
	CaptureModules(ctx context.Context) context.Context
	// ToolLanguage is the language the listed tools are described in.
	ToolLanguage(ctx context.Context) string
	// VisibleTools are the tools the session may list under visibility, described in language.
	VisibleTools(ctx context.Context, machine, session string, assistant, guest bool, visibility assistantwire.ToolVisibilityDecision, language string) ([]proto.Tool, error)
	// GuardDiscoveryCursor is base with what else the session's list depends on (its space, a page it writes, the
	// dispatch guard's targets): a change of any of them changes the revision. It uses the same captured page-routine
	// identity and grant as VisibleTools; an identity-read error is returned rather than issuing a revision that could
	// cache a list with the wrong page access. Discovery adds the catalog digest and visibility fingerprint afterwards.
	GuardDiscoveryCursor(ctx context.Context, machine, session string, assistant bool, base string) (string, error)
	// Heartbeat is how long a watch waits for a change before it lists again.
	Heartbeat() time.Duration
	// WatchEvent observes a watch's waits and heartbeats; the root's tests read them.
	WatchEvent(event string)
	// Lang is the user's language, for the answer when the visibility policy cannot be read.
	Lang(ctx context.Context) i18n.Lang
}

// Component is the discovery on a Host. It holds no state, so the root makes one on each use.
type Component struct {
	host Host
}

// New is the discovery on h.
func New(h Host) *Component { return &Component{host: h} }
