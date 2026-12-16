package larkcli

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// fakeClock simulates the computer's clock: advance moves awake and wall time on together, sleep only the wall clock,
// as a sleeping computer's monotonic clock stands still. Timers run on awake time.
type fakeClock struct {
	mu      sync.Mutex
	awake   time.Duration
	wall    time.Time
	timers  map[*fakeTimer]struct{}
	changed chan struct{} // closed and replaced whenever a timer is armed or stopped
}

type fakeTimer struct {
	at time.Duration
	c  chan time.Time
}

func newFakeClock() *fakeClock {
	return &fakeClock{wall: time.Date(2026, 12, 16, 22, 0, 0, 0, time.UTC), timers: map[*fakeTimer]struct{}{},
		changed: make(chan struct{})}
}

func (f *fakeClock) sample() (time.Duration, time.Time) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.awake, f.wall
}

func (f *fakeClock) after(d time.Duration) (<-chan time.Time, func()) {
	f.mu.Lock()
	defer f.mu.Unlock()
	t := &fakeTimer{at: f.awake + d, c: make(chan time.Time, 1)}
	if d <= 0 {
		t.c <- f.wall
		return t.c, func() {}
	}
	f.timers[t] = struct{}{}
	f.changedLocked()
	return t.c, func() {
		f.mu.Lock()
		delete(f.timers, t)
		f.changedLocked()
		f.mu.Unlock()
	}
}

func (f *fakeClock) changedLocked() {
	close(f.changed)
	f.changed = make(chan struct{})
}

// advance lets d of awake time pass and fires the timers due.
func (f *fakeClock) advance(d time.Duration) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.awake += d
	f.wall = f.wall.Add(d)
	for t := range f.timers {
		if t.at <= f.awake {
			t.c <- f.wall
			delete(f.timers, t)
		}
	}
}

// sleep is the computer sleeping for d: wall time goes on, awake time does not.
func (f *fakeClock) sleep(d time.Duration) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.wall = f.wall.Add(d)
}

func (f *fakeClock) pending() []time.Duration {
	f.mu.Lock()
	defer f.mu.Unlock()
	var at []time.Duration
	for t := range f.timers {
		at = append(at, t.at)
	}
	return at
}

// waitArmed waits until a timer due at awake time at is armed. It fails the test when ended closes first (what ended
// says what that means) or after ten seconds of real time.
func (f *fakeClock) waitArmed(t *testing.T, at time.Duration, ended <-chan struct{}, what string) {
	t.Helper()
	f.waitTimers(t, func(armed []time.Duration) bool { return slices.Contains(armed, at) }, ended, what,
		fmt.Sprintf("no timer armed for awake time %s", at))
}

// waitTimers waits until ok holds for the armed timers' times.
func (f *fakeClock) waitTimers(t *testing.T, ok func([]time.Duration) bool, ended <-chan struct{}, what, timeout string) {
	t.Helper()
	bound := time.NewTimer(10 * time.Second)
	defer bound.Stop()
	for {
		f.mu.Lock()
		changed := f.changed
		f.mu.Unlock()
		if ok(f.pending()) {
			return
		}
		select {
		case <-changed:
		case <-ended:
			t.Fatal(what)
		case <-bound.C:
			t.Fatalf("%s (armed: %v)", timeout, f.pending())
		}
	}
}

// testGuard is a guard on clock that samples every every (0: no sampler) and keeps what it logs.
func testGuard(clock *fakeClock, every time.Duration) (*wakeGuard, func() []string) {
	var mu sync.Mutex
	var lines []string
	g := newWakeGuard(clock, func(format string, args ...any) {
		mu.Lock()
		lines = append(lines, fmt.Sprintf(format, args...))
		mu.Unlock()
	})
	g.every = every
	return g, func() []string {
		mu.Lock()
		defer mu.Unlock()
		return append([]string(nil), lines...)
	}
}

func notDone(t *testing.T, done <-chan struct{}, what string) {
	t.Helper()
	select {
	case <-done:
		t.Fatal(what)
	default:
	}
}

func waitDone(t *testing.T, done <-chan struct{}, what string) {
	t.Helper()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal(what)
	}
}

// The computer sleeps half an hour and wakes: nothing may start for the quiet after the wake, then it may at once.
func TestWakeGuardHoldsTheQuietAfterAWake(t *testing.T) {
	clock := newFakeClock()
	g, logged := testGuard(clock, 0)
	g.look() // a lark-cli ran before the computer slept
	clock.advance(time.Minute)
	clock.sleep(1900 * time.Second)
	clock.advance(time.Second)

	done := make(chan struct{})
	var err error
	go func() { err = g.hold(t.Context()); close(done) }()
	wakeAt := 61 * time.Second
	clock.waitArmed(t, wakeAt+wakeQuiet, done, "hold let a lark-cli start one second after a wake")
	clock.advance(wakeQuiet - time.Second)
	notDone(t, done, "hold ended before the quiet did")
	clock.advance(time.Second)
	waitDone(t, done, "hold outlived the quiet")
	if err != nil {
		t.Fatalf("hold = %v, want nil once the quiet is over", err)
	}
	if lines := logged(); len(lines) != 1 || !strings.Contains(lines[0], "woke (about 31m40s asleep)") {
		t.Fatalf("logged %q, want one line about the wake", lines)
	}
	if err := g.hold(t.Context()); err != nil {
		t.Fatalf("hold after the quiet = %v", err)
	}
}

// A caller that stops waiting during the quiet gets its context's error, and nothing started.
func TestWakeGuardHoldEndsWithItsCaller(t *testing.T) {
	clock := newFakeClock()
	g, _ := testGuard(clock, 0)
	g.look()
	clock.sleep(time.Hour)
	clock.advance(time.Second)

	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	var err error
	go func() { err = g.hold(ctx); close(done) }()
	clock.waitArmed(t, time.Second+wakeQuiet, done, "hold did not wait for the quiet")
	cancel()
	waitDone(t, done, "hold outlived its caller")
	if !errors.Is(err, context.Canceled) || !strings.Contains(err.Error(), "not started") {
		t.Fatalf("hold = %v, want context.Canceled saying lark-cli did not start", err)
	}
}

// Without a sleep nothing is held, whatever the time between samples, and a small wall-clock correction is no wake.
func TestWakeGuardNoHoldWithoutASleep(t *testing.T) {
	clock := newFakeClock()
	g, logged := testGuard(clock, 0)
	g.look()
	clock.advance(3 * time.Hour)
	clock.sleep(wakeJump - time.Second) // the wall clock set forward a little
	if left, _ := g.look(); left != 0 {
		t.Fatalf("quiet left = %s without a sleep", left)
	}
	if err := g.hold(t.Context()); err != nil || len(clock.pending()) != 0 {
		t.Fatalf("hold = %v with timers %v, want no wait", err, clock.pending())
	}
	if lines := logged(); len(lines) != 0 {
		t.Fatalf("logged %q without a sleep", lines)
	}
}

// The sampler sees a wake while no lark-cli runs, so a lark-cli started long after the wake is not held for a quiet
// that is already over.
func TestWakeGuardSamplerDatesTheWake(t *testing.T) {
	clock := newFakeClock()
	g, logged := testGuard(clock, 5*time.Second)
	g.look()
	clock.waitArmed(t, 5*time.Second, nil, "")
	clock.sleep(1900 * time.Second)
	for at := 5 * time.Second; at <= 40*time.Second; at += 5 * time.Second {
		clock.advance(5 * time.Second) // the sampler's tick
		clock.waitArmed(t, at+5*time.Second, nil, "")
	}
	if len(logged()) != 1 {
		t.Fatalf("logged %q, want the wake once", logged())
	}
	done := make(chan struct{})
	go func() { _ = g.hold(t.Context()); close(done) }()
	waitDone(t, done, "a lark-cli 40 s after the wake was held")
}

// deadline ends after its timeout of awake time, with context.DeadlineExceeded as its cause.
func TestWakeGuardDeadlineWithoutAWake(t *testing.T) {
	clock := newFakeClock()
	g, _ := testGuard(clock, 0)
	ctx, cancel := g.deadline(t.Context(), 10*time.Second)
	defer cancel()
	clock.waitArmed(t, 10*time.Second, nil, "")
	clock.advance(9 * time.Second)
	notDone(t, ctx.Done(), "deadline ended early")
	clock.advance(time.Second)
	waitDone(t, ctx.Done(), "deadline did not end")
	if !errors.Is(context.Cause(ctx), context.DeadlineExceeded) {
		t.Fatalf("cause = %v, want context.DeadlineExceeded", context.Cause(ctx))
	}
}

// A command that runs across a sleep is not stopped at the wake by the rest of its deadline: from the wake it has the
// quiet plus its whole timeout, whether the wake is first seen when its timeout ends or by another look before.
func TestWakeGuardDeadlineOutlastsAWake(t *testing.T) {
	for _, tc := range []struct {
		name          string
		before        time.Duration // awake time before the sleep
		seenByAnother bool
	}{
		{name: "seen when the timeout ends", before: 9 * time.Second},
		{name: "seen by another look first", before: 4 * time.Second, seenByAnother: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			clock := newFakeClock()
			g, _ := testGuard(clock, 0)
			ctx, cancel := g.deadline(t.Context(), 10*time.Second)
			defer cancel()
			clock.waitArmed(t, 10*time.Second, nil, "")
			clock.advance(tc.before)
			clock.sleep(1900 * time.Second)
			clock.advance(time.Second)
			wake := tc.before + time.Second
			if tc.seenByAnother {
				g.look()
			}
			clock.waitArmed(t, wake+wakeQuiet+10*time.Second, ctx.Done(), "the deadline stopped the command at the wake")
			clock.advance(wakeQuiet + 10*time.Second - time.Second)
			notDone(t, ctx.Done(), "the deadline ended before the quiet and its timeout")
			clock.advance(time.Second)
			waitDone(t, ctx.Done(), "the deadline after the wake did not end")
			if !errors.Is(context.Cause(ctx), context.DeadlineExceeded) {
				t.Fatalf("cause = %v, want context.DeadlineExceeded", context.Cause(ctx))
			}
		})
	}
}

// Ending a deadline's context early stops its timer.
func TestWakeGuardDeadlineCancel(t *testing.T) {
	clock := newFakeClock()
	g, _ := testGuard(clock, 0)
	ctx, cancel := g.deadline(t.Context(), 10*time.Second)
	clock.waitArmed(t, 10*time.Second, nil, "")
	cancel()
	if !errors.Is(context.Cause(ctx), context.Canceled) {
		t.Fatalf("cause = %v, want context.Canceled", context.Cause(ctx))
	}
	clock.waitTimers(t, func(armed []time.Duration) bool { return len(armed) == 0 }, nil, "", "the deadline's timer is still armed")
}
