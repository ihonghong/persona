// Package larkcli bounds the lifetime and output of host-selected Lark commands.
//
//persona:layer application
package larkcli

import (
	"bytes"
	"context"
	"errors"
	"os/exec"
	"strings"
	"sync"
	"time"
)

const (
	defaultTimeout   = 15 * time.Second
	maxCommandStdout = 16 << 20
	maxCommandStderr = 1 << 20
)

// Command represents one host-selected invocation. The host owns the
// executable, arguments and stdin.
type Command struct {
	prepare   func(context.Context) *exec.Cmd
	startMark func(int) string
	wake      *wakeGuard // nil: the process's (wake)
}

// Bind supplies the deadline context to a host command factory. The host
// also supplies a process start marker at native OS precision to guard PID reuse.
func Bind(prepare func(context.Context) *exec.Cmd, startMark func(int) string) Command {
	return Command{prepare: prepare, startMark: startMark}
}

// Result keeps partial output separate from start failures and truncated
// replies. The caller must classify errors before returning them to users.
type Result struct {
	stdout, stderr     []byte
	started, truncated bool
}

// Captured wraps a reply the CLI reported as a successful exit. Some Lark
// commands signal failure only in their JSON envelope.
func Captured(stdout, stderr []byte) Result {
	return Result{stdout: stdout, stderr: stderr, started: true}
}

func (r Result) Stdout() []byte  { return r.stdout }
func (r Result) Stderr() []byte  { return r.stderr }
func (r Result) Started() bool   { return r.started }
func (r Result) Truncated() bool { return r.truncated }

// Run drains both pipes even after reaching the limits. A timed out command
// reports its context error independently of the process exit status.
// Right after the computer wakes it starts nothing until the wake guard's
// quiet is over (wake.go); a caller's context that ends first gets its error
// and a Result that never started.
func (c Command) Run(ctx context.Context, timeout time.Duration) (Result, error) {
	if err := c.guard().hold(ctx); err != nil {
		return Result{}, err
	}
	return c.run(ctx, timeout, maxCommandStdout, maxCommandStderr)
}

func (c Command) guard() *wakeGuard {
	if c.wake != nil {
		return c.wake
	}
	return wake
}

// Lookup reads only the short path printed by the host's executable lookup.
func (c Command) Lookup(ctx context.Context, timeout time.Duration) ([]byte, error) {
	if timeout <= 0 || timeout > 5*time.Second {
		timeout = 5 * time.Second
	}
	result, err := c.run(ctx, timeout, 64<<10, 0)
	if err != nil {
		return nil, err
	}
	if result.truncated {
		return nil, errors.New("lark-cli lookup exceeded limit")
	}
	return result.stdout, nil
}

func (c Command) run(ctx context.Context, timeout time.Duration, outLimit, errLimit int) (Result, error) {
	if timeout <= 0 {
		timeout = defaultTimeout
	}
	// The timeout counts awake time, and a wake while the command runs gives it
	// the guard's quiet on top: the sleep never runs its deadline out.
	ctx, cancel := c.guard().deadline(ctx, timeout)
	defer cancel()
	cmd := c.prepare(ctx)
	stdout, stderr := &cappedBuffer{limit: outLimit}, &cappedBuffer{limit: errLimit}
	cmd.Stdout, cmd.Stderr = stdout, stderr
	wait, err := c.start(ctx, cmd)
	if err != nil {
		return Result{}, err
	}
	err = wait()
	out, truncated := stdout.bytes()
	diagnostic, _ := stderr.bytes()
	return Result{stdout: out, stderr: diagnostic, started: true, truncated: truncated}, err
}

// StartLogin scans both streams for the host's device flow. The caller owns
// the login context and must call the returned wait function once.
func (c Command) StartLogin(ctx context.Context, line func(string)) (func() error, error) {
	cmd := c.prepare(ctx)
	stdout, stderr := &loginLineWriter{line: line}, &loginLineWriter{line: line}
	cmd.Stdout, cmd.Stderr = stdout, stderr
	wait, err := c.start(ctx, cmd)
	if err != nil {
		return nil, err
	}
	return func() error {
		err := wait()
		stdout.Flush()
		stderr.Flush()
		return err
	}, nil
}

func (c Command) start(ctx context.Context, cmd *exec.Cmd) (func() error, error) {
	cmd.SysProcAttr = groupAttr()
	cmd.WaitDelay = time.Second
	// CommandContext can cancel as soon as Start launches its watcher. Publish
	// the leader's identity before cancellation can act on a numeric PID.
	ready := make(chan struct{})
	var mark string
	cmd.Cancel = func() error {
		<-ready
		return c.stopGroup(cmd.Process, mark)
	}
	if err := cmd.Start(); err != nil {
		if ctx.Err() != nil {
			return nil, context.Cause(ctx)
		}
		return nil, err
	}
	mark = c.startMark(cmd.Process.Pid)
	close(ready)
	return func() error {
		err := cmd.Wait()
		// A failed leader's exit status takes precedence over ErrWaitDelay
		// even if a descendant held the pipes open. Keep that exit status.
		if err != nil || ctx.Err() != nil {
			c.cleanupAfterExit(cmd.Process, mark)
		}
		if errors.Is(err, exec.ErrWaitDelay) {
			err = nil
		}
		if ctx.Err() != nil {
			return context.Cause(ctx) // the deadline's context.DeadlineExceeded, or the caller's error
		}
		return err
	}, nil
}

const (
	loginLineLimit = 64 << 10
	loginScanLimit = 1 << 20
)

// loginLineWriter scans stdout/stderr lines for the device-flow login URL with bounded memory
// while always draining excess bytes so the child process never blocks on a full pipe.
type loginLineWriter struct {
	mu      sync.Mutex
	line    func(string)
	buf     []byte
	scanned int
	skip    bool
}

func (w *loginLineWriter) Write(b []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	n := len(b)
	if w.scanned >= loginScanLimit {
		return n, nil
	}
	rem := loginScanLimit - w.scanned
	truncated := len(b) > rem
	if truncated {
		b = b[:rem]
	}
	w.scanned += len(b)
	for len(b) > 0 {
		nl := bytes.IndexByte(b, '\n')
		var chunk []byte
		if nl >= 0 {
			chunk = b[:nl]
			b = b[nl+1:]
		} else {
			chunk = b
			b = nil
		}
		if !w.skip {
			if len(w.buf)+len(chunk) > loginLineLimit {
				w.buf = nil
				w.skip = true
			} else {
				w.buf = append(w.buf, chunk...)
			}
		}
		if nl >= 0 {
			if !w.skip && len(w.buf) > 0 {
				w.line(strings.TrimRight(string(w.buf), "\r"))
			}
			w.buf = w.buf[:0]
			w.skip = false
		}
	}
	if truncated || w.scanned >= loginScanLimit {
		// Discard any unterminated partial line at the scan cap so Flush cannot parse
		// a half-written URL or user_code, and release the line buffer.
		w.buf = nil
		w.skip = true
	}
	return n, nil
}

func (w *loginLineWriter) Flush() {
	w.mu.Lock()
	defer w.mu.Unlock()
	if !w.skip && len(w.buf) > 0 {
		w.line(strings.TrimRight(string(w.buf), "\r"))
	}
	w.buf = nil
	w.skip = false
}

type cappedBuffer struct {
	mu        sync.Mutex
	buf       bytes.Buffer
	limit     int
	truncated bool
}

func (b *cappedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.limit <= 0 {
		if len(p) > 0 {
			b.truncated = true
		}
		return len(p), nil
	}
	room := b.limit - b.buf.Len()
	if room > 0 {
		if len(p) <= room {
			_, _ = b.buf.Write(p)
			return len(p), nil
		}
		_, _ = b.buf.Write(p[:room])
	}
	if len(p) > room {
		b.truncated = true
	}
	return len(p), nil
}

func (b *cappedBuffer) bytes() ([]byte, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return append([]byte(nil), b.buf.Bytes()...), b.truncated
}
