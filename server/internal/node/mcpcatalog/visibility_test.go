package mcpcatalog

import (
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

func TestPrepareCatalogRetiresStaleSnapshotsAndFlights(t *testing.T) {
	c := assistantwire.VisibilityCache[Key, Snapshots]{Flights: make(map[assistantwire.FlightKey[Key]]*assistantwire.DiscoverFlight)}
	now := time.Now()
	for _, q := range []assistantwire.MCPToolsQuery{
		{SessionID: "target", Assistant: true}, {SessionID: "target", Assistant: true, ToolSet: "current"},
		{SessionID: "target"}, {SessionID: "other", Assistant: true},
	} {
		key, _ := CacheKey(q)
		c.Snapshots.Put(key, 1, 1, assistantwire.MCPToolsReply{CatalogDigest: q.ToolSet}, now)
		c.Flights[assistantwire.FlightKey[Key]{Key: key}] = &assistantwire.DiscoverFlight{}
	}
	PrepareCatalog(&c, "target", "current")
	if c.Snapshots.Len() != 3 || len(c.Flights) != 2 {
		t.Fatalf("snapshots %d flights %d", c.Snapshots.Len(), len(c.Flights))
	}
	for k := range c.Flights {
		if k.Key.ForAssistant("target") {
			t.Fatal("retained stale flight")
		}
		if _, ok := c.Snapshots.Get(k.Key, 1, 1, now); !ok {
			t.Fatal("evicted unrelated snapshot")
		}
	}
	key, _ := CacheKey(assistantwire.MCPToolsQuery{SessionID: "target", Assistant: true, ToolSet: "current"})
	if _, ok := c.Snapshots.Get(key, 1, 1, now); !ok {
		t.Fatal("evicted matching snapshot")
	}
}
