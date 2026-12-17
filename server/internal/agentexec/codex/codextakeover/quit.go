package codextakeover

import (
	"context"
	"slices"

	"github.com/nwverse/persona/server/internal/host"
)

// Refusal maps a stable takeover failure key ("changed", "unavailable", ...)
// to the node's localized refusal error. The leaf never builds node errors.
type Refusal func(key string) error

// Alive reports whether the writer is still the same process.
type Alive func(w Writer) bool

// Foreground reports whether writerPID is in the foreground of the tmux pane
// rooted at panePID with the given pane tty.
type Foreground func(writerPID, panePID int, paneTTY string) bool

// TmuxPaneInfo is the narrow tmux foreground snapshot the node adapter reads
// from its tmux client. Fields are unexported: the node maps its own tmux
// types through the constructor.
type TmuxPaneInfo struct {
	pid    int
	tty    string
	dead   bool
	inMode bool
}

// NewTmuxPaneInfo constructs a tmux pane foreground snapshot.
func NewTmuxPaneInfo(pid int, tty string, dead, inMode bool) TmuxPaneInfo {
	return TmuxPaneInfo{pid: pid, tty: tty, dead: dead, inMode: inMode}
}

// PID is tmux's pane process id.
func (p TmuxPaneInfo) PID() int { return p.pid }

// TTY is the pane tty name tmux reports.
func (p TmuxPaneInfo) TTY() string { return p.tty }

// Dead reports the pane is gone.
func (p TmuxPaneInfo) Dead() bool { return p.dead }

// InMode reports the pane is in copy/scroll mode.
func (p TmuxPaneInfo) InMode() bool { return p.inMode }

// TmuxInspector reads the live foreground snapshot of one tmux pane.
type TmuxInspector func(ctx context.Context) (TmuxPaneInfo, error)

// PlanHostCtrlD verifies the writer still owns the host pane and the captured
// screen is an idle Codex composer, then returns a send closure that repeats
// both checks immediately before pressing Ctrl+D. The returned owned flag is
// true when the planner recognized the pane and the caller must not try another
// terminal attachment. readSource "" selects the kind-appropriate source.
func PlanHostCtrlD(ctx context.Context, w Writer, h host.Host, ref host.PaneRef, readSource string,
	alive Alive, refuse Refusal) (send func() error, owned bool, err error) {
	if h == nil {
		return nil, false, refuse("unavailable")
	}
	if readSource == "" {
		readSource = "visible"
		if ref.Kind == host.Herdr {
			// Herdr's visible source returns scrolled-up history, and recent scrollback can hit macOS herdr's 8 KB
			// socket truncation limit; detection reads the live bottom grid directly.
			readSource = "detection"
		}
	}
	verifyOwner := func(recheck bool) (bool, error) {
		if !alive(w) {
			return false, refuse("changed")
		}
		pids, err := h.PaneProcesses(ctx, ref)
		if err != nil || !slices.Contains(pids, w.PID()) {
			if recheck {
				return false, refuse("changed")
			}
			return false, refuse("unavailable")
		}
		return true, nil
	}
	checkComposer := func() error {
		text, err := h.Read(ctx, ref, host.ReadOpts{Source: readSource, Lines: 120})
		if err != nil || !ComposerQuitReady(text) {
			return refuse("unavailable")
		}
		return nil
	}
	owned, err = verifyOwner(false)
	if err != nil {
		return nil, owned, err
	}
	if err := checkComposer(); err != nil {
		return nil, true, err
	}
	return func() error {
		if _, err := verifyOwner(true); err != nil {
			return err
		}
		if err := checkComposer(); err != nil {
			return err
		}
		// Re-verify immediately before Ctrl+D so a Codex that exited during the screen RPC cannot send Ctrl+D to a shell.
		if _, err := verifyOwner(true); err != nil {
			return err
		}
		if err := h.SendKeys(ctx, ref, "ctrl+d"); err != nil {
			return refuse("unavailable")
		}
		return nil
	}, true, nil
}

// PlanTmuxCtrlD mirrors PlanHostCtrlD with tmux's foreground/tty ancestry check
// and copy-mode detection. A nil inspector falls back to the generic host
// PaneProcesses check.
func PlanTmuxCtrlD(ctx context.Context, w Writer, h host.Host, ref host.PaneRef, inspect TmuxInspector,
	foreground Foreground, alive Alive, refuse Refusal) (send func() error, owned bool, err error) {
	if h == nil {
		return nil, false, refuse("unavailable")
	}
	verifyOwner := func(recheck bool) (bool, error) {
		if !alive(w) {
			return false, refuse("changed")
		}
		if inspect != nil {
			info, err := inspect(ctx)
			if err != nil || info.Dead() || !foreground(w.PID(), info.PID(), info.TTY()) {
				if recheck {
					return false, refuse("changed")
				}
				return false, refuse("unavailable")
			}
			if info.InMode() {
				if recheck {
					return true, refuse("changed")
				}
				return true, refuse("unavailable")
			}
			return true, nil
		}
		pids, err := h.PaneProcesses(ctx, ref)
		if err != nil || !slices.Contains(pids, w.PID()) {
			if recheck {
				return false, refuse("changed")
			}
			return false, refuse("unavailable")
		}
		return true, nil
	}
	checkComposer := func() error {
		text, err := h.Read(ctx, ref, host.ReadOpts{Source: "visible", Lines: 120})
		if err != nil || !ComposerQuitReady(text) {
			return refuse("unavailable")
		}
		return nil
	}
	owned, err = verifyOwner(false)
	if err != nil {
		return nil, owned, err
	}
	if err := checkComposer(); err != nil {
		return nil, true, err
	}
	return func() error {
		if _, err := verifyOwner(true); err != nil {
			return err
		}
		if err := checkComposer(); err != nil {
			return err
		}
		// Re-verify immediately before Ctrl+D so a Codex that exited during the screen RPC cannot send Ctrl+D to a shell.
		if _, err := verifyOwner(true); err != nil {
			return err
		}
		if err := h.SendKeys(ctx, ref, "ctrl+d"); err != nil {
			return refuse("unavailable")
		}
		return nil
	}, true, nil
}
