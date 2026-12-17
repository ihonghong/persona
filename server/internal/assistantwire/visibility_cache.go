package assistantwire

import (
	"sync"
	"time"
)

// FlightKey identifies one discovery variant on one transport and invalidation epoch.
type FlightKey[K comparable] struct {
	Transport uint64
	Epoch     uint64
	Key       K
}

// DiscoverFlight is one in-flight hub discovery shared by matching callers.
type DiscoverFlight struct {
	Done chan struct{}
	Res  MCPToolsReply
	Err  error
}

// VisibilityCache is the node's discovery state shape. Cache behavior lives in internal/node/mcpcatalog; this contract
// only shares the fields the transport adapter locks and mutates.
type VisibilityCache[K comparable, S any] struct {
	Mu        sync.Mutex
	Epoch     uint64
	Transport uint64
	Decisions map[string]ToolVisibilityDecision
	Snapshots S
	Flights   map[FlightKey[K]]*DiscoverFlight
	Now       func() time.Time
}
