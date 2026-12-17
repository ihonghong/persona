package codexqueue

import (
	"sync"
	"time"
)

type cacheEntry struct {
	at    time.Time
	texts []string
}

type refreshState[R any] struct {
	repoll bool
	remote R
	done   chan struct{}
}

// WireCache keeps the latest `thread/queue/list` texts per Codex thread for session projection,
// coalescing per-thread async refreshes and fencing stale responses against newer local writes.
type WireCache[R any] struct {
	initOnce   sync.Once
	mu         sync.Mutex
	m          map[string]cacheEntry
	gens       map[string]uint64
	refreshing map[string]*refreshState[R]
}

func (q *WireCache[R]) init() {
	q.initOnce.Do(func() {
		q.m = map[string]cacheEntry{}
		q.gens = map[string]uint64{}
		q.refreshing = map[string]*refreshState[R]{}
	})
}

// Remember replaces the projected queue texts for a thread at now.
func (q *WireCache[R]) Remember(threadID string, texts []string, now time.Time) {
	if threadID == "" {
		return
	}
	cp := append([]string(nil), texts...)
	q.init()
	q.mu.Lock()
	q.m[threadID] = cacheEntry{at: now, texts: cp}
	q.gens[threadID]++
	q.mu.Unlock()
}

// Append adds one text to a thread's fresh projection, dropping expired rows first.
func (q *WireCache[R]) Append(threadID, text string, now time.Time, ttl time.Duration) {
	if threadID == "" || text == "" {
		return
	}
	q.init()
	q.mu.Lock()
	e := q.m[threadID]
	if e.at.IsZero() || now.Sub(e.at) > ttl {
		e.texts = nil
	}
	e.at = now
	e.texts = append(append([]string(nil), e.texts...), text)
	q.m[threadID] = e
	q.gens[threadID]++
	q.mu.Unlock()
}

// Cached returns the fresh projected queue texts for threadID and whether a fresh entry exists.
func (q *WireCache[R]) Cached(threadID string, now time.Time, ttl time.Duration) ([]string, bool) {
	if threadID == "" {
		return nil, false
	}
	q.init()
	q.mu.Lock()
	e, ok := q.m[threadID]
	q.mu.Unlock()
	if !ok || now.Sub(e.at) > ttl {
		return nil, false
	}
	return append([]string(nil), e.texts...), true
}

// ActiveRefreshDone returns the completion channel for an in-flight refresh of threadID, if any.
func (q *WireCache[R]) ActiveRefreshDone(threadID string) <-chan struct{} {
	q.init()
	q.mu.Lock()
	defer q.mu.Unlock()
	if st := q.refreshing[threadID]; st != nil {
		return st.done
	}
	return nil
}

// Refresh schedules or coalesces an async wire refresh for threadID.
func (q *WireCache[R]) Refresh(
	threadID string,
	remote R,
	list func(R, string) ([]string, []string, error),
	onCommitted func(R, []string),
) {
	if threadID == "" {
		return
	}
	q.init()
	q.mu.Lock()
	if st, active := q.refreshing[threadID]; active {
		st.repoll = true
		st.remote = remote
		q.mu.Unlock()
		return
	}
	st := &refreshState[R]{remote: remote, done: make(chan struct{})}
	q.refreshing[threadID] = st
	startGen := q.gens[threadID]
	q.mu.Unlock()

	go func(cur R, gen uint64) {
		defer close(st.done)
		for {
			texts, clientIDs, err := list(cur, threadID)
			q.mu.Lock()
			stale := q.gens[threadID] != gen || st.repoll
			if err == nil && !stale {
				q.m[threadID] = cacheEntry{at: time.Now(), texts: texts}
				q.gens[threadID]++
				delete(q.refreshing, threadID)
				q.mu.Unlock()
				if onCommitted != nil {
					onCommitted(cur, clientIDs)
				}
				return
			}
			if st.repoll {
				st.repoll = false
				cur = st.remote
				gen = q.gens[threadID]
				q.mu.Unlock()
				continue
			}
			delete(q.refreshing, threadID)
			q.mu.Unlock()
			return
		}
	}(remote, startGen)
}
