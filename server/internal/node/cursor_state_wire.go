package node

import (
	"context"
	"maps"
	"sync"
	"sync/atomic"
	"time"
)

type cursorState struct {
	on atomic.Bool

	mu     sync.Mutex
	root   string
	at     time.Time
	titles map[string]cursorTitleEntry
	order  []cursorChat // newest first
	byID   map[string]cursorChat

	smu   sync.Mutex
	snaps map[string]*cursorSnapshot
	lru   []string

	wmu     sync.Mutex
	watches map[string]*cursorWatchHandle

	hooksMu   sync.Mutex
	hooksWait sync.WaitGroup
}

type cursorPanes struct {
	mu       sync.Mutex
	reports  map[string]cursorPaneReport // pane -> what its hooks last said
	launches map[string]cursorLaunch     // pane -> Persona's last start there
	guesses  map[string]cursorGuess      // pane -> its last guess
	procs    map[string]cursorProcProbe  // pane -> its foreground pid's open-file probe
	paths    map[string]string           // uuid -> transcript path
	missing  map[string]time.Time        // uuid -> when its transcript was last looked for in vain
	tails    map[string]cursorTail       // transcript path -> its tail
	linked   map[string]string           // cursor-cli-<uuid> -> the pane row that runs it, from the last list
}

func (c *cursorPanes) hasLaunch(pane string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	_, ok := c.launches[pane]
	return ok
}

func (c *cursorPanes) linkedIDs() map[string]bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := make(map[string]bool, len(c.linked))
	for id := range c.linked {
		out[id] = true
	}
	return out
}

func (c *cursorPanes) report(pane string) (cursorPaneReport, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	r, ok := c.reports[pane]
	if !ok || r.Conversation() == "" {
		return cursorPaneReport{}, false
	}
	if l, ok := c.launches[pane]; ok && r.At().Before(l.At()) {
		return cursorPaneReport{}, false
	}
	return r, true
}

func (c *cursorPanes) setLinked(linked map[string]string) {
	c.mu.Lock()
	c.linked = linked
	c.mu.Unlock()
}

type cursorACPBridgeState struct {
	mu          sync.Mutex
	cancel      context.CancelFunc
	done        chan struct{}
	instance    string
	defaultMode string
	active      *cursorACPBridge
}

type cursorAsks struct {
	mu    sync.Mutex
	first map[string]time.Time
}

func (c *cursorAsks) createdAt(id string, now time.Time) time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.first == nil {
		c.first = map[string]time.Time{}
	}
	if at, ok := c.first[id]; ok {
		return at
	}
	c.first[id] = now
	return now
}

func (c *cursorAsks) keep(open map[string]bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	maps.DeleteFunc(c.first, func(id string, _ time.Time) bool { return !open[id] })
}

func (c *cursorAsks) seen(id string) (time.Time, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	at, ok := c.first[id]
	return at, ok
}

type cursorWatchHandle struct {
	cancel context.CancelFunc
	stored bool
}
