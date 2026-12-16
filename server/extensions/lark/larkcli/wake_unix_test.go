//go:build !windows

package larkcli

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"testing"
	"time"
)

// wakeCommand is a command on guard g that writes a byte to started when it starts, then copies its stdin to its
// stdout until stdin closes.
func wakeCommand(t *testing.T, g *wakeGuard) (c Command, started *os.File, release func()) {
	t.Helper()
	pipe := func() (*os.File, *os.File) {
		r, w, err := os.Pipe()
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { r.Close(); w.Close() })
		return r, w
	}
	started, signal := pipe()
	stdin, input := pipe()
	c = Command{
		prepare: func(ctx context.Context) *exec.Cmd {
			cmd := exec.CommandContext(ctx, "/bin/sh", "-c", "printf x >&3; exec cat")
			cmd.ExtraFiles = []*os.File{signal}
			cmd.Stdin = stdin
			return cmd
		},
		startMark: func(int) string { return "test-instance" },
		wake:      g,
	}
	return c, started, func() { _, _ = input.Write([]byte("done")); input.Close() }
}

// hasStarted reports whether the command has written its start byte, without waiting for it.
func hasStarted(t *testing.T, started *os.File) bool {
	t.Helper()
	if err := started.SetReadDeadline(time.Now()); err != nil {
		t.Fatal(err)
	}
	var b [1]byte
	n, _ := started.Read(b[:])
	return n == 1
}

type runResult struct {
	result Result
	err    error
}

// runAsync runs c in the background. A test that ends early stops it and waits for it before the command's pipes
// close (cleanups run last in, first out).
func runAsync(t *testing.T, ctx context.Context, c Command, timeout time.Duration) (<-chan struct{}, *runResult) {
	ctx, cancel := context.WithCancel(ctx)
	done, out := make(chan struct{}), &runResult{}
	go func() {
		out.result, out.err = c.Run(ctx, timeout)
		close(done)
	}()
	t.Cleanup(func() { cancel(); <-done })
	return done, out
}

// #33744: a lark-cli started a second after the computer wakes, while the network is still coming back, was killed by
// its timeout in the middle of refreshing the user's sign-in. Run starts none until the quiet after the wake is over.
func TestRunStartsNoLarkCLIRightAfterAWake(t *testing.T) {
	clock := newFakeClock()
	g, _ := testGuard(clock, 0)
	g.look() // the last lark-cli before the computer slept
	clock.advance(2 * time.Minute)
	clock.sleep(1900 * time.Second)
	clock.advance(time.Second)
	c, started, release := wakeCommand(t, g)
	release()

	done, out := runAsync(t, t.Context(), c, 15*time.Second)
	wake := 2*time.Minute + time.Second
	clock.waitArmed(t, wake+wakeQuiet, done, "lark-cli started one second after a wake")
	if hasStarted(t, started) {
		t.Fatal("lark-cli started during the quiet after a wake")
	}
	clock.advance(wakeQuiet)
	waitDone(t, done, "Run did not start lark-cli once the quiet was over")
	if out.err != nil || !out.result.Started() || string(out.result.Stdout()) != "done" {
		t.Fatalf("Run after the quiet = %+v, %v", out.result, out.err)
	}
}

// A caller whose context ends during the quiet gets its error and a Result that never started: nothing ran.
func TestRunHeldAfterAWakeEndsWithItsCaller(t *testing.T) {
	clock := newFakeClock()
	g, _ := testGuard(clock, 0)
	g.look()
	clock.sleep(time.Hour)
	clock.advance(time.Second)
	c, started, _ := wakeCommand(t, g)

	ctx, cancel := context.WithCancel(t.Context())
	done, out := runAsync(t, ctx, c, 15*time.Second)
	clock.waitArmed(t, time.Second+wakeQuiet, done, "lark-cli started one second after a wake")
	cancel()
	waitDone(t, done, "Run outlived its caller")
	if !errors.Is(out.err, context.Canceled) || out.result.Started() || hasStarted(t, started) {
		t.Fatalf("Run = %+v, %v; want context.Canceled and nothing started", out.result, out.err)
	}
}

// #33744: a lark-cli that was running when the computer fell asleep is not killed at the wake by the rest of its
// timeout: it has the quiet plus its whole timeout from the wake, and finishes normally.
func TestRunKeepsALarkCLIRunningAcrossASleep(t *testing.T) {
	clock := newFakeClock()
	g, _ := testGuard(clock, 0)
	c, started, release := wakeCommand(t, g)

	done, out := runAsync(t, t.Context(), c, 10*time.Second)
	clock.waitArmed(t, 10*time.Second, done, "Run ended before its command started")
	if err := started.SetReadDeadline(time.Now().Add(10 * time.Second)); err != nil {
		t.Fatal(err)
	}
	if _, err := started.Read(make([]byte, 1)); err != nil {
		t.Fatalf("the command did not start: %v", err)
	}
	clock.advance(9 * time.Second)
	clock.sleep(1900 * time.Second)
	clock.advance(time.Second) // the rest of the timeout runs out a second after the wake
	clock.waitArmed(t, 10*time.Second+wakeQuiet+10*time.Second, done, "the timeout killed lark-cli a second after the wake")
	clock.advance(wakeQuiet)
	notDone(t, done, "the timeout killed lark-cli before the quiet after the wake and its timeout")
	release()
	waitDone(t, done, "Run did not end with its command")
	if out.err != nil || string(out.result.Stdout()) != "done" {
		t.Fatalf("Run across a sleep = %+v, %v", out.result, out.err)
	}
}

// After a wake the command is still bounded: the quiet plus its timeout, then context.DeadlineExceeded.
func TestRunAcrossASleepStillTimesOut(t *testing.T) {
	clock := newFakeClock()
	g, _ := testGuard(clock, 0)
	c, _, _ := wakeCommand(t, g)

	done, out := runAsync(t, t.Context(), c, 10*time.Second)
	clock.waitArmed(t, 10*time.Second, done, "Run ended before its command started")
	clock.advance(5 * time.Second)
	clock.sleep(time.Hour)
	clock.advance(5 * time.Second)
	end := 10*time.Second + wakeQuiet + 10*time.Second
	clock.waitArmed(t, end, done, "the timeout killed lark-cli at the wake")
	clock.advance(end - 10*time.Second)
	waitDone(t, done, "Run outlived the quiet and its timeout")
	if !errors.Is(out.err, context.DeadlineExceeded) {
		t.Fatalf("Run = %v, want context.DeadlineExceeded", out.err)
	}
}
