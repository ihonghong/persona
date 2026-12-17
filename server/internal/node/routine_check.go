package node

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"hash"
	"os"
	"os/exec"
	"regexp"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/osproc"
	"github.com/nwverse/persona/server/internal/proto"
)

var watchCheckSlots = make(chan struct{}, proto.WatchCheckConcurrency)

func init() {
	nodeRPC(proto.MethodWatchCheck, func(_ *Node, ctx context.Context, raw json.RawMessage) (proto.RoutineCheckResult, error) {
		return watchCheck(ctx, raw)
	})
	nodeRPC(proto.MethodRoutineCheck, func(_ *Node, ctx context.Context, raw json.RawMessage) (proto.RoutineCheckResult, error) {
		return routineCheck(ctx, raw)
	})
}

func routineCheck(ctx context.Context, raw json.RawMessage) (proto.RoutineCheckResult, error) {
	return executeRoutineCheck(ctx, raw, false)
}

func executeRoutineCheck(ctx context.Context, raw json.RawMessage, watch bool) (proto.RoutineCheckResult, error) {
	var p proto.RoutineCheckParams
	if err := json.Unmarshal(raw, &p); err != nil {
		return proto.RoutineCheckResult{}, err
	}
	maxTimeout := proto.RoutineCheckMaxTimeout
	if watch {
		maxTimeout = proto.WatchCheckMaxTimeout
		if runtime.GOOS == "windows" && strings.Contains(p.Command, ">") && strings.Contains(p.Command, "/dev/null") {
			return proto.RoutineCheckResult{}, errors.New("watch /dev/null redirection is only supported on POSIX nodes")
		}
	}
	if strings.TrimSpace(p.Command) == "" || len(p.Command) > proto.RoutineCheckMaxCommand ||
		p.Timeout < 1 || p.Timeout > maxTimeout || len(p.Match) > 2048 {
		return proto.RoutineCheckResult{}, errors.New("invalid routine check command or timeout")
	}
	re, err := proto.ValidateWatchPatterns(p.Match, p.MatchAny, p.MatchRegex)
	if err != nil {
		return proto.RoutineCheckResult{}, err
	}
	ctx, cancel := context.WithTimeout(ctx, time.Duration(p.Timeout)*time.Second)
	defer cancel()

	// Keep rc functions, aliases and PATH, but separate shell initialization from the check's output (#8876).
	// The subshell preserves the command's status without interactive bash printing its own "exit" afterward.
	// This unattended check needs no job control: keep its children in the group cancellation owns.
	marker := "\x1epersona-routine-" + rand.Text() + "\x1f"
	script := "set +m; builtin printf '%s' " + shellQuote(marker) + "; ( builtin eval " + shellQuote(p.Command) + " )"
	if runtime.GOOS == "windows" {
		script = "[Console]::Out.Write(" + powerShellQuote(marker) + "); & ([ScriptBlock]::Create(" + powerShellQuote(p.Command) + "))"
	}
	cmd := loginShell(ctx, script)
	cmd.Dir, _ = os.UserHomeDir()
	killGroupOnCancel(cmd)
	output := routineCheckOutput{marker: []byte(marker)}
	if watch {
		output.digest = sha256.New()
		output.match = []byte(p.Match)
		output.matchAny = p.MatchAny
		output.regex = re
		for _, literal := range p.MatchAny {
			output.matchTail = max(output.matchTail, len(literal)-1)
		}
	}
	cmd.Stdout, cmd.Stderr = &output, &output
	if err := cmd.Start(); err != nil {
		return proto.RoutineCheckResult{}, err
	}
	// exec stops watching the deadline once the shell exits, even if a child still holds the output open.
	waited := make(chan struct{})
	var cleanup sync.WaitGroup
	stop := sync.OnceFunc(func() { _ = osproc.StopGroup(cmd.Process.Pid, true) })
	cleanup.Go(func() {
		select {
		case <-ctx.Done():
			stop()
		case <-waited:
		}
	})
	err = cmd.Wait() // killGroupOnCancel also sets a bounded WaitDelay.
	close(waited)
	cleanup.Wait()
	stop() // A child may have closed its output and kept running.
	if ctx.Err() != nil {
		return proto.RoutineCheckResult{}, ctx.Err()
	}
	if watch && errors.Is(err, exec.ErrWaitDelay) {
		return proto.RoutineCheckResult{}, err
	}
	var exit *exec.ExitError
	if err != nil && !errors.Is(err, exec.ErrWaitDelay) && !errors.As(err, &exit) {
		return proto.RoutineCheckResult{}, err
	}
	result := proto.RoutineCheckResult{
		ExitCode: cmd.ProcessState.ExitCode(),
		Reason:   strings.TrimSpace(strings.ToValidUTF8(string(output.reason()), "")),
	}
	if watch {
		if !output.started {
			return proto.RoutineCheckResult{}, errors.New("watch shell exited before command started")
		}
		if output.regexOverflow {
			return proto.RoutineCheckResult{}, errors.New("watch match_regex output exceeded 1 MiB")
		}
		if output.regex != nil {
			output.matched = proto.WatchRegexMatch(output.regex, output.regexOutput)
		}
		result.Matched = output.matched
		result.OutputHash = hex.EncodeToString(output.digest.Sum(nil))
		result.Summary = strings.ToValidUTF8(string(output.summary), "")
	}
	return result, nil
}

// Both streams share one pipe, so the shell's marker precedes all command output, including stderr.
// Retain only enough startup bytes to recognize a split marker and the first line if startup fails before it.
type routineCheckOutput struct {
	marker, pending  []byte
	startup, command routineCheckLine
	started          bool
	digest           hash.Hash
	summary          []byte
	match, tail      []byte
	matched          bool
	matchAny         []string
	matchTail        int
	regex            *regexp.Regexp
	regexOutput      []byte
	regexOverflow    bool
}

func (w *routineCheckOutput) Write(p []byte) (int, error) {
	n := len(p)
	if w.started {
		w.observe(p)
		return w.command.Write(p)
	}
	_, _ = w.startup.Write(p)
	data := append(w.pending, p...)
	if i := bytes.Index(data, w.marker); i >= 0 {
		w.started = true
		w.observe(data[i+len(w.marker):])
		_, _ = w.command.Write(data[i+len(w.marker):])
		w.pending = nil
	} else {
		w.pending = append(w.pending[:0], data[max(0, len(data)-len(w.marker)+1):]...)
	}
	return n, nil
}

func (w *routineCheckOutput) reason() []byte {
	if w.started {
		return w.command.line
	}
	return w.startup.line
}

type routineCheckLine struct {
	line []byte
	done bool
}

func (w *routineCheckLine) Write(p []byte) (int, error) {
	n := len(p)
	if w.done {
		return n, nil
	}
	if i := bytes.IndexByte(p, '\n'); i >= 0 {
		p = p[:i]
		w.done = true
	}
	room := 512 - len(w.line)
	w.line = append(w.line, p[:min(room, len(p))]...)
	w.done = w.done || len(w.line) == 512
	return n, nil
}

// observe hashes every command byte while retaining a bounded, untrusted excerpt.
func (w *routineCheckOutput) observe(p []byte) {
	if w.digest == nil {
		return
	}
	_, _ = w.digest.Write(p)
	if len(w.match) > 0 && !w.matched {
		data := append(w.tail, p...)
		w.matched = bytes.Contains(data, w.match)
		start := max(0, len(data)-len(w.match)+1)
		w.tail = append(w.tail[:0], data[start:]...)
	}
	if len(w.matchAny) > 0 && !w.matched {
		data := append(w.tail, p...)
		for _, literal := range w.matchAny {
			if bytes.Contains(data, []byte(literal)) {
				w.matched = true
				break
			}
		}
		w.tail = append(w.tail[:0], data[max(0, len(data)-w.matchTail):]...)
	}
	if w.regex != nil && !w.regexOverflow {
		if len(p) > proto.WatchCheckRegexOutputBytes-len(w.regexOutput) {
			w.regexOverflow = true
			w.regexOutput = nil
		} else {
			w.regexOutput = append(w.regexOutput, p...)
		}
	}
	room := proto.WatchCheckSummaryBytes - len(w.summary)
	w.summary = append(w.summary, p[:min(room, len(p))]...)
}

// watchCheck refuses excess work instead of leaving an unbounded node queue.
func watchCheck(ctx context.Context, raw json.RawMessage) (proto.RoutineCheckResult, error) {
	select {
	case watchCheckSlots <- struct{}{}:
		defer func() { <-watchCheckSlots }()
	default:
		return proto.RoutineCheckResult{}, errors.New("watch check concurrency limit reached")
	}
	return executeRoutineCheck(ctx, raw, true)
}
