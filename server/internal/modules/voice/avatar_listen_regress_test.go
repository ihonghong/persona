package voice

import (
	"bytes"
	"context"
	"errors"
	"log"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"
)

// Hybrid listening's regressions (#33626): a hold while the call wakes or reconnects, the listener's writer, what its
// log keeps, its timers, its quota, and what counts as a leak or a beat. No test sleeps: the listener's timers are
// fakeListenTimers, and a test waits only on what the call does.

// listenStubLink is a listener socket a test drives: its writes are kept, and fail or stall as asked.
type listenStubLink struct {
	mu           sync.Mutex
	writes       []string
	writeErr     error
	blockWrite   bool
	writeStarted chan struct{}
	closed       atomic.Bool
}

func (u *listenStubLink) Read(ctx context.Context) (websocket.MessageType, []byte, error) {
	<-ctx.Done()
	return 0, nil, ctx.Err()
}

func (u *listenStubLink) Write(ctx context.Context, _ websocket.MessageType, p []byte) error {
	if u.blockWrite {
		if u.writeStarted != nil {
			select {
			case <-u.writeStarted:
			default:
				close(u.writeStarted)
			}
		}
		<-ctx.Done()
		return ctx.Err()
	}
	u.mu.Lock()
	defer u.mu.Unlock()
	u.writes = append(u.writes, string(p))
	return u.writeErr
}

func (u *listenStubLink) Close(websocket.StatusCode, string) error { u.closed.Store(true); return nil }
func (u *listenStubLink) CloseNow() error                          { u.closed.Store(true); return nil }

func (u *listenStubLink) written() []string {
	u.mu.Lock()
	defer u.mu.Unlock()
	return slices.Clone(u.writes)
}

// A hold while the call wakes closes the listener: none opens while the woken session is not live, and the call on
// hold has none.
func TestListenRegressHoldWhileWaking(t *testing.T) {
	lc := newListenCall(t, func(c *Config) { c.AvatarListen, c.AvatarListenModels = true, []string{"m1"} },
		avatarControls{expressions: testControls.expressions, extensions: []string{avatarListenExtension}})
	first := lc.listener()
	c := lc.conv()
	waitFor(t, "the first listener started", func() bool {
		c.mu.Lock()
		defer c.mu.Unlock()
		return c.ls.cur != nil && c.ls.cur.ready
	})
	c.mu.Lock()
	c.pause(time.Now())
	c.mu.Unlock()
	waitFor(t, "closed at the pause", func() bool { return len(lc.up.frames(first, "session.close")) == 1 })

	// The wake's dial fails and waits to try again, while the avatar's new session joins.
	old := wakeBackoff
	wakeBackoff = time.Minute
	t.Cleanup(func() { wakeBackoff = old })
	c.mu.Lock()
	url := c.p.URL
	c.p.URL = "ws://127.0.0.1:1/unreachable"
	c.pl.listenDial = func(ctx context.Context, p *Provider, w wire, model string) (upLink, error) {
		again := *p
		again.URL = url
		return dialUpstream(ctx, &again, w, model)
	}
	c.rouse("test")
	c.mu.Unlock()
	lc.avatarUp()
	c.holdFrame(true)
	waitFor(t, "the wake paused on hold", func() bool {
		c.mu.Lock()
		defer c.mu.Unlock()
		return c.sus.onHold && c.sus.state == linkPaused
	})
	c.mu.Lock()
	cur := c.ls.cur != nil
	c.mu.Unlock()
	if cur || lc.up.listenerCount() != 1 {
		t.Fatalf("on hold after a wake: a listener open %v, %d listeners connected", cur, lc.up.listenerCount())
	}
}

// A hold while the call's own session reconnects closes the listener at once.
func TestListenRegressHoldWhileReconnecting(t *testing.T) {
	lc := newListenCall(t, func(c *Config) { c.AvatarListen, c.AvatarListenModels = true, []string{"m1"} },
		avatarControls{expressions: testControls.expressions, extensions: []string{avatarListenExtension}})
	conn := lc.listener()
	c := lc.conv()
	waitFor(t, "the listener started", func() bool {
		c.mu.Lock()
		defer c.mu.Unlock()
		return c.ls.cur != nil && c.ls.cur.ready
	})
	c.mu.Lock()
	c.ready, c.up = false, nil // as lost leaves it while it reconnects
	c.mu.Unlock()
	c.holdFrame(true)
	c.mu.Lock()
	cur := c.ls.cur != nil
	c.mu.Unlock()
	if cur {
		t.Fatal("on hold while reconnecting: the listener is still open")
	}
	waitFor(t, "the listener closed", func() bool { return len(lc.up.frames(conn, "session.close")) == 1 })
}

// The writer ends its session's context whichever way it ends: here a failed write.
func TestListenRegressWriterEndsItsContext(t *testing.T) {
	c := listenConv(t, listenCfg(), nil)
	ctx, cancel := context.WithCancel(c.ctx)
	t.Cleanup(cancel)
	s := &listenSession{n: 1, ready: true, cancel: cancel, frames: make(chan []byte, 4), done: make(chan struct{}), opened: time.Now()}
	c.mu.Lock()
	c.ls.n, c.ls.cur = 1, s
	c.mu.Unlock()
	s.frames <- []byte{1, 2, 3, 4}
	c.listenWrite(ctx, s, &listenStubLink{writeErr: errors.New("broken pipe")})
	if ctx.Err() == nil {
		t.Fatal("the writer ended on a failed write and left its session's context going")
	}
	c.mu.Lock()
	c.listenCloseLocked("test over")
	c.mu.Unlock()
}

// A stop cuts a write the socket holds: the writer does not wait for upWriteTimeout.
func TestListenRegressStopCutsAStalledWrite(t *testing.T) {
	old := upWriteTimeout
	upWriteTimeout = time.Minute
	t.Cleanup(func() { upWriteTimeout = old })
	c := listenConv(t, listenCfg(), nil)
	ctx, cancel := context.WithCancel(c.ctx)
	t.Cleanup(cancel)
	s := &listenSession{n: 1, ready: true, cancel: cancel, frames: make(chan []byte, 4), done: make(chan struct{}), opened: time.Now()}
	c.mu.Lock()
	c.ls.n, c.ls.cur = 1, s
	c.mu.Unlock()
	stalled := &listenStubLink{blockWrite: true, writeStarted: make(chan struct{})}
	var ended atomic.Bool
	go func() {
		c.listenWrite(ctx, s, stalled)
		ended.Store(true)
	}()
	s.frames <- []byte{1, 2, 3, 4}
	recv(t, "the write began", stalled.writeStarted)
	c.mu.Lock()
	c.listenCloseLocked("the app stopped showing the avatar")
	c.mu.Unlock()
	waitForWithin(t, 2*time.Second, "the writer ended at the stop", ended.Load)
	if !stalled.closed.Load() {
		t.Fatal("the stalled socket was not closed")
	}
}

// A stop comes before any frame still queued: none of them is sent after it.
func TestListenRegressStopBeatsQueuedFrames(t *testing.T) {
	sent := 0
	for range 20 {
		c := listenConv(t, listenCfg(), nil)
		ctx, cancel := context.WithCancel(c.ctx)
		s := &listenSession{n: 1, ready: true, cancel: cancel, frames: make(chan []byte, 50), done: make(chan struct{}), opened: time.Now()}
		for range 50 {
			s.frames <- make([]byte, 320)
		}
		close(s.done)
		up := &listenStubLink{}
		c.listenWrite(ctx, s, up)
		cancel()
		for _, raw := range up.written() {
			if strings.Contains(raw, "session.input_audio.append") {
				sent++
			}
		}
		if got := up.written(); len(got) == 0 || !strings.Contains(got[len(got)-1], "session.close") {
			t.Fatalf("the stopped writer did not say session.close: %q", got)
		}
	}
	if sent != 0 {
		t.Fatalf("%d queued frames went after the stop", sent)
	}
}

// The log keeps only identifiers of what the listener's service says: never a tool name, error code or modality that
// is free text (a link, a name).
func TestListenRegressLogKeepsOnlyIdentifiers(t *testing.T) {
	var buf bytes.Buffer
	var mu sync.Mutex
	c := listenConv(t, listenCfg(), nil)
	c.pl.logger = log.New(lockedWriter{&mu, &buf}, "", 0)
	s := listening(c)
	c.mu.Lock()
	c.listenEventLocked(s, event{kind: evAssistant, text: "SECRET TRANSCRIPT"})
	c.listenEventLocked(s, event{kind: evToolCall, name: listenTool, args: `{"channel":"https://secret.example/u/Name","action":"Name"}`})
	c.listenEventLocked(s, event{kind: evToolCall, name: "https://secret.example/Name", args: `{}`})
	c.listenEventLocked(s, event{kind: evToolCall, name: "search_knowledge", args: `{}`})
	c.listenEventLocked(s, event{kind: evError, code: "err https://secret.example/p"})
	line := c.listenEndLocked()
	c.mu.Unlock()
	c.logf("%s", line)
	mu.Lock()
	logged := buf.String()
	mu.Unlock()
	for _, secret := range []string{"SECRET", "secret.example", "Name"} {
		if strings.Contains(logged, secret) {
			t.Errorf("the log has %q:\n%s", secret, logged)
		}
	}
	for _, want := range []string{"called search_knowledge: ignored", "called -: ignored", "its service said error -"} {
		if !strings.Contains(logged, want) {
			t.Errorf("the log lacks %q:\n%s", want, logged)
		}
	}
}

// A beat timer that fired as the listener was replaced does nothing: the newer timer stays armed until the call ends,
// and then none is.
func TestListenRegressStaleBeatTimer(t *testing.T) {
	c := listenConv(t, listenCfg(), nil)
	ft := useFakeListenTimers(c.pl)
	listening(c)
	now := time.Now()
	c.mu.Lock()
	c.listenHeardLocked(now, tone(320, 3000), true)
	c.mu.Unlock()
	ft.mu.Lock()
	if len(ft.timers) != 1 {
		ft.mu.Unlock()
		t.Fatalf("%d timers", len(ft.timers))
	}
	stale := ft.timers[0].f
	ft.timers[0].stopped = true // it fired
	ft.mu.Unlock()
	c.mu.Lock()
	ran := make(chan struct{})
	go func() { // waits for mu, as a fired timer does
		defer close(ran)
		stale()
	}()
	runtime.Gosched()
	c.listenCloseLocked("replaced")
	s2 := &listenSession{n: 2, ready: true, frames: make(chan []byte, 64), done: make(chan struct{}), cancel: func() {}, opened: time.Now()}
	c.ls.n, c.ls.cur = 2, s2
	c.listenHeardLocked(now.Add(100*time.Millisecond), tone(320, 3000), true)
	c.mu.Unlock()
	<-ran
	c.mu.Lock()
	kept := c.ls.beatStop != nil
	c.listenEndLocked()
	c.mu.Unlock()
	if !kept {
		t.Fatal("the stale timer dropped the newer one's stop")
	}
	if armed := ft.armed(); len(armed) != 0 {
		t.Fatalf("timers still armed after the call ended: %v", armed)
	}
}

// A breaker timer that fired as the breaker tripped again does nothing: the newer one stays, and the call's end stops
// it.
func TestListenRegressStaleBreakerTimer(t *testing.T) {
	c := listenConv(t, listenCfg(), nil)
	ft := useFakeListenTimers(c.pl)
	listening(c)
	c.mu.Lock()
	c.listenBreakLocked(time.Now())
	c.mu.Unlock()
	ft.mu.Lock()
	stale := ft.timers[len(ft.timers)-1].f
	ft.timers[len(ft.timers)-1].stopped = true // it fired
	ft.mu.Unlock()
	c.mu.Lock()
	listeningLocked(c, 2)
	c.listenBreakLocked(time.Now()) // tripped again: a new timer
	c.mu.Unlock()
	stale()
	c.mu.Lock()
	kept, open := c.ls.breakStop != nil, c.ls.cur != nil
	c.listenEndLocked()
	c.mu.Unlock()
	if !kept || open {
		t.Fatalf("the stale breaker timer: newer stop kept %v, a listener opened %v", kept, open)
	}
	if armed := ft.armed(); len(armed) != 0 {
		t.Fatalf("timers still armed after the call ended: %v", armed)
	}
}

// listeningLocked gives c a started listener session numbered n (mu held).
func listeningLocked(c *conversation, n int) {
	c.ls.n, c.ls.cur = n, &listenSession{n: n, ready: true, frames: make(chan []byte, 64), done: make(chan struct{}),
		cancel: func() {}, opened: time.Now()}
}

// A listener calling without end never takes the replies' controls: its motions have a quota of their own and at
// most two follow an utterance.
func TestListenRegressMotionsKeepTheRepliesQuota(t *testing.T) {
	c := listenConv(t, listenCfg(), nil)
	listening(c)
	now := time.Now()
	c.mu.Lock()
	for range avatarCtlPerSecond {
		c.listenMotionLocked(now, `{"channel":"head","action":"nod","intensity":0.4,"duration_ms":800}`)
	}
	sent := c.ls.sent
	reply := c.avatarControl(avatarCtlExpression, "smile", map[string]any{"name": "smile"}, nil)
	c.listenCloseLocked("test over")
	c.mu.Unlock()
	if !reply {
		t.Fatal("the reply's expression was dropped after the listener's motions")
	}
	if sent != 2 {
		t.Fatalf("%d motions went after one utterance", sent)
	}
}

// Empty text deltas carry no words: they are no leak.
func TestListenRegressEmptyDeltasAreNoLeak(t *testing.T) {
	c := listenConv(t, listenCfg(), nil)
	s := listening(c)
	c.mu.Lock()
	for range 3 {
		c.listenEventLocked(s, event{kind: evAssistant, text: ""})
	}
	leaks, off, open := c.ls.textLeaks, c.ls.off, c.ls.cur != nil
	c.listenCloseLocked("test over")
	c.mu.Unlock()
	if leaks != 0 || off != "" || !open {
		t.Fatalf("empty deltas: %d leaks, off %q, open %v", leaks, off, open)
	}
}

// A call that is not a motion is no beat: a listener that only sends those trips the breaker.
func TestListenRegressBadArgsAreNoBeat(t *testing.T) {
	c := listenConv(t, listenCfg(), nil)
	useFakeListenTimers(c.pl)
	listening(c)
	t0 := time.Now()
	c.mu.Lock()
	defer c.mu.Unlock()
	for i := range 3 {
		at := t0.Add(time.Duration(i) * 5 * time.Second)
		for j := range 40 {
			c.listenHeardLocked(at.Add(time.Duration(j)*20*time.Millisecond), tone(320, 3000), true)
		}
		c.listenMotionLocked(at.Add(time.Second), `{"not":"a motion"}`)
		c.listenBeatCheckLocked(at.Add(780*time.Millisecond + listenBeatMost))
	}
	if c.ls.breakUntil.IsZero() || c.ls.cur != nil {
		t.Fatalf("three utterances answered only with bad calls: breaker %v, open %v", c.ls.breakUntil, c.ls.cur != nil)
	}
	c.listenEndLocked()
}

// A listener opened again has not heard the user's voice yet: the reply that went before it does not make its first
// motion late.
func TestListenRegressReopenedListenerIsNotLate(t *testing.T) {
	c := listenConv(t, listenCfg(), nil)
	listening(c)
	now := time.Now()
	c.mu.Lock()
	c.ls.asst = now.Add(-10 * time.Second) // the last reply, before this listener opened
	c.ls.beats = listenBeats{}             // as a new listener starts
	c.listenMotionLocked(now, `{"channel":"head","action":"nod","intensity":0.4,"duration_ms":800}`)
	sent, dropped := c.ls.sent, c.ls.dropped
	c.listenCloseLocked("test over")
	c.mu.Unlock()
	if sent != 1 {
		t.Fatalf("the first motion of a reopened listener was dropped: %v", dropped)
	}
}

// A hold that came and went while the call reconnected, its session up meanwhile, leaves the call live and not paused:
// the listener the hold closed opens again at hold-off.
func TestListenRegressBriefHoldWhileReconnecting(t *testing.T) {
	c := listenConv(t, listenCfg(), nil)
	first := listening(c)
	c.mu.Lock()
	c.ready, c.up = false, nil // as lost leaves it while it reconnects
	c.mu.Unlock()
	c.holdFrame(true)
	select {
	case <-first.done:
	default:
		t.Fatal("the hold left the listener open")
	}
	c.mu.Lock()
	c.ready, c.up = true, newFakeLink() // its session comes up on hold
	c.listenMaybeOpenLocked("the call's own session is up")
	held := c.ls.cur != nil
	c.mu.Unlock()
	if held {
		t.Fatal("a listener opened on hold")
	}
	c.holdFrame(false) // before the speaker would pause the call
	c.mu.Lock()
	n, open, state := c.ls.n, c.ls.cur != nil, c.sus.state
	c.listenEndLocked()
	c.mu.Unlock()
	if !open || n != 2 || state != "" {
		t.Fatalf("off hold with the call live: listener open %v (session %d), state %q", open, n, state)
	}
}

// A listener opened again starts its own count of motions per utterance: the last one's two do not hold back its
// first, even when the utterance it answers was too quiet to count as voice.
func TestListenRegressReopenedListenerCountsItsOwnMotions(t *testing.T) {
	const nod = `{"channel":"head","action":"nod","intensity":0.4,"duration_ms":800}`
	c := listenConv(t, listenCfg(), nil)
	listening(c)
	now := time.Now()
	c.mu.Lock()
	defer c.mu.Unlock()
	for range listenMotionsPerUtterance {
		c.listenMotionLocked(now, nod)
	}
	c.listenCloseLocked("the call paused")
	c.listenMaybeOpenLocked("the call woke")
	c.listenMotionLocked(now.Add(2*time.Second), nod)
	sent, dropped := c.ls.sent, c.ls.dropped
	c.listenEndLocked()
	if sent != listenMotionsPerUtterance+1 {
		t.Fatalf("the reopened listener's first motion was dropped: %v", dropped)
	}
}

// The log keeps at most listenSafeListMost items of a service's list, and counts the rest.
func TestListenRegressSafeListIsCapped(t *testing.T) {
	list := []string{"a", "b", "c", "d", "e", "f", "g", "h", "i", "j"}
	if got, want := listenSafeList(list), "a b c d e f g h +2"; got != want {
		t.Fatalf("listenSafeList(%d items) = %q, want %q", len(list), got, want)
	}
	if got := listenSafeList([]string{"text", "Audio"}); got != "text -" {
		t.Fatalf("listenSafeList kept %q", got)
	}
}
