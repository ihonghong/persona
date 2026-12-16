package larkcli

import (
	"context"
	"fmt"
	"log"
	"sync"
	"time"
)

// The wake guard (#33744). A computer that has just woken from sleep needs some seconds to get its network back. A
// lark-cli started then hangs on its first request, which after a long sleep refreshes the user's sign-in, and Run's
// deadline kills it in the middle of the refresh: if the server had already rotated the refresh token, lark-cli never
// stored the new one, its next refresh is refused and it clears the sign-in, and every call as the user fails until the
// person signs in again. A lark-cli that was running when the computer fell asleep fares the same when what was left of
// its deadline runs out right after the wake. So for wakeQuiet after a wake no lark-cli starts (Run waits, or gives up
// without starting anything when its caller's context ends first), and a command that runs across a sleep gets the
// rest of the quiet plus its whole timeout again.
//
// A wake is read from the clock, as bus.Client reads one: Go's monotonic reading stops while the computer sleeps
// (mach_absolute_time on macOS, CLOCK_MONOTONIC on Linux) and the wall clock does not, so wall time running ahead of
// monotonic time between two samples by more than wakeJump is a sleep. Every Run takes a sample, and once lark-cli has
// been used a sampler takes one every wakeSampleEvery, so the first command after a wake knows how long ago it was to
// within that much awake time. On Windows the monotonic clock counts sleep as well: no wake is seen there, and nothing
// changes.
const (
	wakeJump        = 5 * time.Second // the lead small wall-clock corrections stay under (bus.Client's sleepThreshold)
	wakeQuiet       = 30 * time.Second
	wakeSampleEvery = 5 * time.Second
)

// wakeClock is what the guard reads: one sample of awake time (it stops while the computer sleeps) and wall time (it
// does not), and a timer over awake time. Tests replace it to simulate a sleep.
type wakeClock interface {
	sample() (awake time.Duration, wall time.Time)
	after(d time.Duration) (<-chan time.Time, func())
}

// systemClock is Go's clock: awake time is the monotonic reading since epoch, and timers run on it.
type systemClock struct{ epoch time.Time }

func (c systemClock) sample() (time.Duration, time.Time) {
	now := time.Now()
	return now.Sub(c.epoch), now.Round(0) // Sub reads both monotonic readings; Round(0) keeps only the wall clock
}

func (systemClock) after(d time.Duration) (<-chan time.Time, func()) {
	t := time.NewTimer(d)
	return t.C, func() { t.Stop() }
}

// wake is the process's guard: a sleep is the whole computer's, so every Command shares it.
var wake = newWakeGuard(systemClock{epoch: time.Now()}, log.Printf)

// wakeGuard notices wakes and keeps the quiet after each.
type wakeGuard struct {
	clock              wakeClock
	jump, quiet, every time.Duration
	logf               func(format string, args ...any)

	mu       sync.Mutex
	sampled  bool
	awake    time.Duration // the latest sample
	wall     time.Time
	until    time.Duration // the awake time the quiet after the latest wake ends at
	woke     chan struct{} // closed, and replaced, when a wake is seen
	sampling bool          // the sampler runs
}

func newWakeGuard(clock wakeClock, logf func(format string, args ...any)) *wakeGuard {
	return &wakeGuard{clock: clock, jump: wakeJump, quiet: wakeQuiet, every: wakeSampleEvery, logf: logf,
		woke: make(chan struct{})}
}

// look takes a sample and returns how much of the quiet after the latest wake is left, and a channel closed when the
// next wake is seen. The first look starts the sampler.
func (g *wakeGuard) look() (left time.Duration, next <-chan struct{}) {
	g.mu.Lock()
	awake, wall := g.clock.sample() // under the lock, so samples are compared in the order they were taken
	var slept time.Duration
	if g.sampled {
		if lead := wall.Sub(g.wall) - (awake - g.awake); lead > g.jump {
			slept = lead
			g.until = awake + g.quiet
			close(g.woke)
			g.woke = make(chan struct{})
		}
	}
	g.sampled, g.awake, g.wall = true, awake, wall
	left, next = max(g.until-awake, 0), g.woke
	start := !g.sampling && g.every > 0 // tests without a sampler set every to 0
	g.sampling = true
	g.mu.Unlock()
	if start {
		go g.sample()
	}
	if slept > 0 && g.logf != nil {
		g.logf("lark-cli: this computer woke (about %s asleep): no lark-cli starts for %s", slept.Round(time.Second), g.quiet)
	}
	return left, next
}

// sample looks every g.every of awake time for as long as the process runs, so a wake is seen within that of it even
// while no lark-cli runs.
func (g *wakeGuard) sample() {
	for {
		tick, _ := g.clock.after(g.every)
		<-tick
		g.look()
	}
}

// hold waits out the quiet after a wake before a lark-cli starts, looking again after each wait (the computer may have
// slept again meanwhile). When ctx ends first it returns ctx's error and nothing may start.
func (g *wakeGuard) hold(ctx context.Context) error {
	for {
		left, _ := g.look()
		if left <= 0 {
			return nil
		}
		done, stop := g.clock.after(left)
		select {
		case <-ctx.Done():
			stop()
			return fmt.Errorf("lark-cli not started: the computer has just woken: %w", ctx.Err())
		case <-done:
		}
	}
}

// deadline is context.WithTimeout over awake time, except that a wake while it runs moves its end to the rest of the
// quiet plus timeout after the wake: a command is never stopped by a deadline the sleep used up. It also looks when the
// timeout ends, so a wake the sampler has not seen yet still counts. Its cause is context.DeadlineExceeded.
func (g *wakeGuard) deadline(parent context.Context, timeout time.Duration) (context.Context, context.CancelFunc) {
	ctx, cancel := context.WithCancelCause(parent)
	_, woke := g.look()
	end, stop := g.clock.after(timeout)
	go func() {
		for {
			select {
			case <-ctx.Done():
				stop()
				return
			case <-woke:
			case <-end:
			}
			left, next := g.look()
			if next == woke { // no wake since the last look: the timeout is up
				cancel(context.DeadlineExceeded)
				return
			}
			stop()
			woke = next
			end, stop = g.clock.after(left + timeout)
		}
	}()
	return ctx, func() { cancel(context.Canceled) }
}
