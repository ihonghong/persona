package archive

import (
	"io"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
)

type cacheCloserFunc func() error

func (fn cacheCloserFunc) Close() error { return fn() }

func TestStreamCacheExpiresRemainingTTLAndGuardsTimerIdentity(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var c Cache
		defer c.CloseAll()

		var closed1, closed2 atomic.Bool
		s1 := &Stream{path: "/a.zip", revision: "r1", entry: "1", closers: []io.Closer{cacheCloserFunc(func() error { closed1.Store(true); return nil })}}
		s2 := &Stream{path: "/a.zip", revision: "r1", entry: "2", closers: []io.Closer{cacheCloserFunc(func() error { closed2.Store(true); return nil })}}

		c.Put(s1)
		<-time.After(10 * time.Second)
		c.Put(s2)

		// At t=30s (exact archiveStreamTTL for s1), s1 must be evicted while s2 still has 10s left.
		<-time.After(20 * time.Second)
		synctest.Wait()
		if !closed1.Load() {
			t.Fatal("s1 was not evicted at exact TTL (30s)")
		}
		if closed2.Load() {
			t.Fatal("s2 was evicted prematurely at 20s")
		}

		// At t=40s (exact archiveStreamTTL for s2), s2 must be evicted (not lingering until t=60s).
		<-time.After(10 * time.Second)
		synctest.Wait()
		if !closed2.Load() {
			t.Fatal("s2 was not evicted at its remaining TTL (t=40s)")
		}

		// Timer-identity race: an old AfterFunc callback blocked on c.mu must not clobber a newly armed timer.
		var closed3, closed4 atomic.Bool
		s3 := &Stream{path: "/b.zip", revision: "r1", entry: "3", closers: []io.Closer{cacheCloserFunc(func() error { closed3.Store(true); return nil })}}
		s4 := &Stream{path: "/b.zip", revision: "r1", entry: "4", closers: []io.Closer{cacheCloserFunc(func() error { closed4.Store(true); return nil })}}

		id3 := c.Put(s3)
		c.mu.Lock()
		<-time.After(archiveStreamTTL)
		// Old timer callback has now fired and is waiting on c.mu.Lock().
		// Simulate take(id3) stopping it and a subsequent put(s4) arming a new timer before the old callback runs.
		delete(c.streams, id3)
		if c.timer != nil {
			c.timer.Stop()
			c.timer = nil
		}
		s4.id = "s4"
		s4.lastUsed = time.Now()
		c.streams[s4.id] = s4
		c.armTimerLocked()
		newTimer := c.timer
		c.mu.Unlock()

		synctest.Wait()
		c.mu.Lock()
		gotTimer := c.timer
		c.mu.Unlock()
		if gotTimer != newTimer {
			t.Fatalf("stale timer callback clobbered newer timer: got %p, want %p", gotTimer, newTimer)
		}
		if closed4.Load() {
			t.Fatal("s4 was evicted immediately")
		}
		_ = closed3.Load()
	})
}
