package node

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/screen"
)

// Claude Code's /effort picker is a settings picker: Esc closes it ("Cancelled") and nothing changes. Persona opens it
// to change a running session's effort (tuiSetEffort). When the picker is drawn late (a loaded computer), or a step
// after it is opened fails, the picker can be left open. It then holds the terminal: herdr calls the agent blocked,
// sends are refused as dialog_open and a later effort change takes the blocked agent for a working one. So every way out
// of tuiSetEffort after /effort was typed closes it and checks that it stayed closed. A picker that one of Persona's
// earlier changes left behind (or the user opened and walked away from) is closed before the next effort change, and
// by a send that asked to close notices (dismiss_notice).

// effortPickerSettle is how long a closed picker must stay off the screen before it counts as closed: a picker drawn
// after the Esc meant for it would otherwise stay. effortPickerPoll is the interval between reads. Tests shorten both.
var (
	effortPickerSettle = time.Second
	effortPickerPoll   = 200 * time.Millisecond
)

// errEffortPickerStuck: the picker did not close.
var errEffortPickerStuck = errors.New("思考强度的选择器没有关闭，已取消")

// effortPickerShown reports whether the bottom of a plain screen is Claude Code's /effort picker: its "Effort" heading
// above the "←/→ to adjust … Esc to cancel" footer (whatever the confirm keys between, which change with the version and
// the level), with only blank lines or rules under that footer. A footer in the scrollback
// with the input box under it does not count, so a picker that already closed is never closed again.
func effortPickerShown(s string) bool {
	i := strings.LastIndex(s, "←/→")
	if i < 0 || !effortSliderTitle.MatchString(s[:i]) {
		return false
	}
	tail := strings.ToLower(s[i:])
	j := strings.LastIndex(tail, "cancel")
	if j < 0 || !strings.Contains(tail[:j], "adjust") || !strings.Contains(tail[:j], "esc") {
		return false
	}
	for _, l := range strings.Split(tail[j+len("cancel"):], "\n") {
		if t := strings.TrimSpace(l); t != "" && !strings.HasPrefix(t, "─") {
			return false
		}
	}
	return true
}

// closeEffortPicker presses Esc on the /effort picker in pane until it stays off the screen for effortPickerSettle,
// within a few seconds of its own: the caller's context may be the one that ran out mid-change. Only a picker at the bottom of
// the screen (effortPickerShown) gets Esc: a second Esc on Claude's empty box would open its rewind. A screen that cannot be read is an error; a picker still there after that is
// errEffortPickerStuck. Nothing but Esc is pressed, and only while a picker is on the screen.
func (n *Node) closeEffortPicker(ctx context.Context, pane string) error {
	cctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	var gone time.Time // when the picker was last seen gone, zero while it is shown
	for {
		s, err := n.readPane(cctx, pane, "visible", 60)
		if err != nil {
			return err
		}
		if effortPickerShown(screen.Plain(s)) {
			gone = time.Time{}
			if err := n.sendKeys(cctx, pane, "esc"); err != nil {
				return err
			}
			n.forgetDialog(pane)
		} else if gone.IsZero() {
			gone = time.Now()
		} else if time.Since(gone) >= effortPickerSettle {
			return nil
		}
		select {
		case <-cctx.Done():
			return errEffortPickerStuck
		case <-time.After(effortPickerPoll):
		}
	}
}

// strayEffortPicker reports whether pane's screen shows a /effort picker that holds it, and closes it when it does:
// closed true once it is gone (err nil). A screen with no picker leaves closed false and presses nothing.
func (n *Node) strayEffortPicker(ctx context.Context, pane string) (closed bool, err error) {
	s, err := n.readPane(ctx, pane, "visible", 60)
	if err != nil || !effortPickerShown(screen.Plain(s)) {
		return false, err
	}
	n.logf("pane %s: closing a /effort picker left open", pane)
	if err := n.closeEffortPicker(ctx, pane); err != nil {
		return false, err
	}
	return true, nil
}

// effortPickerNotice is the end of a dialog_open refusal for a /effort picker: Esc closes it with nothing changed, and a
// send that asks to close notices (dismiss_notice) closes it first. The hub matches it to word it (devices/held.go).
const effortPickerNotice = "它是 Claude Code 的思考强度选择框，按 Esc 关掉不会改动任何设置，可以让发送先关掉它再发。"

// closeStrayEffortPicker closes the /effort picker a send that asked to close notices (dismiss_notice) found on pane,
// and returns the screen after it (with colors when ansi, as the send's own check reads it). A picker that does not
// close refuses the send as the dialog it is: nothing was typed.
func (n *Node) closeStrayEffortPicker(ctx context.Context, pane string, ansi bool) (string, error) {
	n.logf("closing a /effort picker in %s before sending (dismiss_notice)", pane)
	if err := n.closeEffortPicker(ctx, pane); err != nil {
		if s, rerr := n.readPane(ctx, pane, "visible", 60); rerr == nil && effortPickerShown(screen.Plain(s)) {
			return "", dialogRefusal(screen.Plain(s))
		}
		return "", err
	}
	if ansi {
		if s, err := n.readPaneANSI(ctx, pane, "visible", 60); err == nil {
			return s, nil
		}
	}
	return n.readPane(ctx, pane, "visible", 60)
}

// staleBlockSettle is how long a send waits for the host's blocked status to catch up with a screen that shows no
// dialog; staleBlockPoll the interval between tries. Tests shorten both.
var (
	staleBlockSettle = 4 * time.Second
	staleBlockPoll   = 300 * time.Millisecond
)

// promptPastStaleBlock retries a prompt to Claude that the host refused as blocked (blocked, nothing typed) while the
// screen, read just before, showed no dialog: the host's status lags the screen. An Esc that closed the dialog (an
// interrupt, closeEffortPicker) leaves herdr calling the agent blocked for a moment, and the interrupt's next
// instruction was refused for a dialog already gone. Before each try the screen is read again: a dialog on it now
// refuses the send as that dialog (its first line), nothing typed; one the screen cannot show keeps the host's refusal.
// The first answer other than blocked is returned.
func (n *Node) promptPastStaleBlock(ctx context.Context, pane, text string, blocked error) error {
	for end := time.Now().Add(staleBlockSettle); time.Now().Before(end); {
		select {
		case <-ctx.Done():
			return blocked
		case <-time.After(staleBlockPoll):
		}
		s, err := n.readPane(ctx, pane, "visible", 60)
		if err != nil {
			return blocked
		}
		if plain := screen.Plain(s); screen.DialogHead(plain) != "" || screen.Choosing(plain) {
			return dialogRefusal(plain)
		}
		if err := n.prompt(ctx, pane, text); !hostSaysBlocked(err) {
			if err == nil {
				n.logf("send to %s: went in once the host stopped calling the agent blocked", pane)
			}
			return err
		}
	}
	n.logf("send to %s refused: the host still calls the agent blocked though its screen shows no dialog", pane)
	return blocked
}

// hostSaysBlocked: the host refused a prompt, nothing typed, because it holds the agent blocked on a dialog (herdr's
// agent_blocked, herdr-core's blocked, Orca's permission wait).
func hostSaysBlocked(err error) bool {
	return errors.Is(err, host.ErrAgentBlocked) || errors.Is(err, host.ErrNotDelivered) && errors.Is(err, host.ErrDialogOpen)
}
