// Package tooltelemetry records Manager-scoped capability usage and owns the loading controls and reports.
//
//persona:layer application
package tooltelemetry

import (
	"cmp"
	"context"
	"encoding/json"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/toolfold"
)

const (
	flushInterval = 30 * time.Second
	flushTimeout  = 3 * time.Second
)

// Database is the Manager's Postgres store.
type Database interface {
	Transaction(context.Context, func(pgx.Tx) error) error
	Setting(context.Context, string, any) (bool, error)
	UpdateSetting(context.Context, string, func(json.RawMessage) (json.RawMessage, error)) (json.RawMessage, error)
}

// DatabaseOf narrows the Manager's store to the capability component's database port.
func DatabaseOf(store any) Database {
	database, _ := store.(Database)
	return database
}

// Component owns the capability state for one Manager process.
type Component struct {
	managerID string
	database  func() Database
	logf      func(string, ...any)
	observer  sessionObserver
	budget    mainBudgetCache
	// toolBudgets returns the manager's saved budget settings; nil keeps the shipped defaults.
	toolBudgets func(context.Context) assistantwire.ToolBudgets

	mu      sync.Mutex
	pending map[bucketKey]dailyRow
	closed  bool
}

func New(managerID string, database func() Database, logf func(string, ...any)) *Component {
	return &Component{managerID: cmp.Or(managerID, assistantwire.AssistantID), database: database, logf: logf, observer: newSessionObserver(time.Now())}
}

// WithToolBudgets sets the saved budget provider read for compact discovery and pinned skills.
func (c *Component) WithToolBudgets(fn func(context.Context) assistantwire.ToolBudgets) *Component {
	c.toolBudgets = fn
	return c
}

type bucketKey struct {
	day   time.Time
	kind  assistantwire.CapabilityUsageKind
	name  string
	scene string
}

// Record adds a completed call to its UTC day bucket. Passive MCP and skill observers can call this with their
// resolved capability name. The recorder accepts only identity and timing/outcome metadata.
func (c *Component) Record(kind assistantwire.CapabilityUsageKind, name string, scene toolfold.Scene, folded, failed bool, duration time.Duration, at time.Time) {
	var via assistantwire.MCPCallVia
	if folded {
		via = assistantwire.MCPCallViaFold
	}
	c.record(kind, name, scene, via, failed, duration, at)
}

func (c *Component) record(kind assistantwire.CapabilityUsageKind, name string, scene toolfold.Scene, via assistantwire.MCPCallVia, failed bool, duration time.Duration, at time.Time) {
	if c == nil || !kind.Valid() || !validName(name) || !scene.Valid() {
		return
	}
	at = at.UTC()
	key := bucketKey{day: at.Truncate(24 * time.Hour), kind: kind, name: name, scene: scene.Name()}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		return
	}
	if c.pending == nil {
		c.pending = make(map[bucketKey]dailyRow)
	}
	row := c.pending[key]
	row.CallsTotal++
	if via == assistantwire.MCPCallViaFold {
		row.CallsFolded++
	} else {
		row.CallsDirect++
	}
	if via == assistantwire.MCPCallViaDiscovered && scene.SupportsSOTASurface() {
		row.CallsDiscovered++
	}
	if failed {
		row.CallsError++
	}
	row.TotalDurationMS += max(0, duration.Milliseconds())
	if at.After(row.LastUsedAt) {
		row.LastUsedAt = at
	}
	c.pending[key] = row
}

func validName(name string) bool {
	if len(name) == 0 || len(name) > 255 {
		return false
	}
	for i := range len(name) {
		b := name[i]
		if !(b >= 'a' && b <= 'z' || b >= 'A' && b <= 'Z' || b >= '0' && b <= '9' || b == '_' || b == '-' || b == '.') {
			return false
		}
	}
	return true
}

// Start starts the periodic writer. The returned stop function waits for a bounded final flush after the Manager
// drains its in-flight calls. Record and the writer never hold the bucket lock during database access.
func (c *Component) Start() func() {
	if c == nil {
		return func() {}
	}
	stop, done := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(done)
		ticker := time.NewTicker(flushInterval)
		defer ticker.Stop()
		for {
			select {
			case batch := <-c.observer.queue:
				c.observeSession(batch, time.Now())
			case <-ticker.C:
				c.observer.expire(time.Now())
				c.flush(false)
			case <-stop:
				c.drainObservations()
				c.flush(true)
				return
			}
		}
	}()
	return func() { close(stop); <-done }
}
