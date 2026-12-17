package codextakeover

import (
	"context"
	"time"

	"github.com/nwverse/persona/server/internal/agentexec/codex/codexdiscovery"
	"github.com/nwverse/persona/server/internal/host"
)

// ExitWait is how long a graceful Ctrl+D quit is allowed to make the writer
// process disappear before the node refuses (no escalation: a stuck writer
// stays in its original terminal).
const ExitWait = 20 * time.Second

const exitPoll = 100 * time.Millisecond

// QuitPorts are the narrow node capabilities the attachment dispatch needs.
// Every field is supplied by the node, which owns the host registry, the Orca
// process table and the test-replaced process/foreground hooks. Fields are
// unexported so the library adds no exported-field record; NewQuitPorts builds
// the bundle.
type QuitPorts struct {
	writer           Writer
	alive            Alive
	refuse           Refusal
	readProcess      func(pid int) (codexdiscovery.Process, bool)
	orcaPaneForPID   func(pid int) (string, bool)
	quitOrca         func(ctx context.Context, w Writer, pane string) (func() error, error)
	quitTmux         func(ctx context.Context, w Writer, p codexdiscovery.Process) (send func() error, owned bool, err error)
	quitHost         func(ctx context.Context, w Writer, kind string, ref host.PaneRef) (send func() error, owned bool, err error)
	resolveHerdrPane func(p codexdiscovery.Process) host.PaneRef
}

// NewQuitPorts constructs the attachment-dispatch port bundle.
func NewQuitPorts(writer Writer, alive Alive, refuse Refusal,
	readProcess func(pid int) (codexdiscovery.Process, bool),
	orcaPaneForPID func(pid int) (string, bool),
	quitOrca func(ctx context.Context, w Writer, pane string) (func() error, error),
	quitTmux func(ctx context.Context, w Writer, p codexdiscovery.Process) (func() error, bool, error),
	quitHost func(ctx context.Context, w Writer, kind string, ref host.PaneRef) (func() error, bool, error),
	resolveHerdrPane func(p codexdiscovery.Process) host.PaneRef) QuitPorts {
	return QuitPorts{
		writer: writer, alive: alive, refuse: refuse, readProcess: readProcess,
		orcaPaneForPID: orcaPaneForPID, quitOrca: quitOrca, quitTmux: quitTmux,
		quitHost: quitHost, resolveHerdrPane: resolveHerdrPane,
	}
}

// PrepareQuit selects the terminal attachment that owns the writer and returns
// a verified Ctrl+D sender. It never falls back to OS signals for ordinary
// external terminals.
func PrepareQuit(ctx context.Context, q QuitPorts) (func() error, error) {
	w := q.writer
	if w.PID() <= 1 || w.Start() == "" || !q.alive(w) {
		return nil, q.refuse("changed")
	}
	if pane, ok := q.orcaPaneForPID(w.PID()); ok {
		return q.quitOrca(ctx, w, pane)
	}
	proc, ok := q.readProcess(w.PID())
	if !ok {
		return nil, q.refuse("unavailable")
	}
	if proc.TmuxPane != "" {
		send, owned, err := q.quitTmux(ctx, w, proc)
		if err == nil {
			return send, nil
		}
		if owned {
			return nil, err
		}
	}
	if proc.Pane != "" {
		ref := q.resolveHerdrPane(proc)
		send, owned, err := q.quitHost(ctx, w, host.Herdr, ref)
		if err == nil {
			return send, nil
		}
		if owned {
			return nil, err
		}
	}
	if proc.HerdrCore != "" {
		send, owned, err := q.quitHost(ctx, w, host.HerdrCore, host.PaneRef{Kind: host.HerdrCore, ID: proc.HerdrCore})
		if err == nil {
			return send, nil
		}
		if owned {
			return nil, err
		}
	}
	if proc.TernPane != "" {
		send, owned, err := q.quitHost(ctx, w, host.Tern, host.PaneRef{Kind: host.Tern, ID: proc.TernPane})
		if err == nil {
			return send, nil
		}
		if owned {
			return nil, err
		}
	}
	// Ordinary external terminals (iTerm2, Ghostty, VSCode, SSH, etc.) have no safe screen-verified quit path:
	// never fall back to OS signals.
	return nil, q.refuse("unavailable")
}

// StopWriter prepares the safe sender, re-checks the process identity, sends
// Ctrl+D and waits for the process to exit. A timeout is a writer_busy refusal;
// it never escalates to signals.
func StopWriter(ctx context.Context, q QuitPorts) error {
	send, err := PrepareQuit(ctx, q)
	if err != nil {
		return err
	}
	if !q.alive(q.writer) {
		return q.refuse("changed")
	}
	if err := send(); err != nil {
		return err
	}
	wait, cancel := context.WithTimeout(ctx, ExitWait)
	defer cancel()
	for q.alive(q.writer) {
		select {
		case <-wait.Done():
			// No escalation: a stuck writer stays in its original terminal.
			return q.refuse("writer_busy")
		case <-time.After(exitPoll):
		}
	}
	return nil
}
