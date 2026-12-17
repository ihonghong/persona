package orcahost

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/orcart"
)

// An Orca terminal at the phone's size (#19324, docs/integrations/terminal.md "32. Orca terminals at the phone's
// size"): Orca streams nothing over its local socket, but terminal.resizeForClient fits a terminal to a client's
// columns and rows the way its own phone app does, and gives the computer's size back. The fit is made under
// Persona's client id (orcart.ClientID), the same on every run, so a node that restarted can still give back what its
// last run fitted. An Orca without the call answers method_not_found: the host stops offering it for that runtime and
// the phone reads the screen at the computer's size, as before.

var _ host.Fitter = (*Host)(nil)

// orcaFitHold is the host's hold on a fit (host.Fitter): the terminal, the size it was given and the size it had, and
// how to tell later that someone took it back. The node keeps it on disk while the fit lasts.
type orcaFitHold struct {
	Pane        string `json:"pane"`
	Handle      string `json:"handle"`
	Incarnation string `json:"incarnation,omitempty"`
	// Cols × Rows is the size Orca gave (0 until it did); Home the size the terminal had before.
	Cols     int `json:"cols,omitempty"`
	Rows     int `json:"rows,omitempty"`
	HomeCols int `json:"home_cols,omitempty"`
	HomeRows int `json:"home_rows,omitempty"`
	// ShellPID is the terminal's shell (terminal.inspectProcess's fence): its terminal's window size says what size the
	// terminal has now. 0 when Orca did not say.
	ShellPID int `json:"shell_pid,omitempty"`
	// Mode is the terminal's display mode before the fit: a desktop Orca's "auto" turns "desktop" when someone at the
	// computer takes the terminal back. "" when Orca has no terminal.getDisplayMode.
	Mode string `json:"mode,omitempty"`
}

func (o orcaFitHold) encode() string {
	b, _ := json.Marshal(o)
	return string(b)
}

func decodeOrcaFitHold(hold string) (orcaFitHold, error) {
	var o orcaFitHold
	if err := json.Unmarshal([]byte(hold), &o); err != nil || o.Handle == "" {
		return o, fmt.Errorf("orca: not a fit of this host: %q", hold)
	}
	return o, nil
}

// CanFit: the runtime answering now has not said it lacks terminal.resizeForClient.
func (h *Host) CanFit() bool { return h.offers(orcart.FitMethod) }

// Fit fits the pane's terminal to cols × rows for Persona (resizeForClient "mobile-fit"), once it is looked up afresh
// (the call takes no incarnation fence). Orca's own phone app having it fitted is attach_busy, unless takeover: its
// fit would be fought over. On a failure whose outcome is unknown (the call timed out, Orca failed in it) the hold
// comes back with the error: the terminal may be fitted, and the node gives it back.
func (h *Host) Fit(ctx context.Context, pane host.PaneRef, cols, rows int, takeover bool, keep func(string) error) (int, int, string, error) {
	if !h.offers(orcart.FitMethod) {
		return 0, 0, "", orcaLacks(orcart.FitMethod)
	}
	t, err := h.Terminal(ctx, pane.ID, true)
	if err != nil {
		return 0, 0, "", RuntimeError(err)
	}
	if !t.IsLocal() || !t.Connected {
		return 0, 0, "", host.Mark(fmt.Errorf("orca: the terminal in %s cannot take the phone's size now", pane.ID), host.ErrUnsupported)
	}
	o := orcaFitHold{Pane: pane.ID, Handle: t.Handle, Incarnation: t.IncarnationID}
	mode, phone, err := h.c.DisplayMode(ctx, t.Target())
	switch {
	case err == nil:
		o.Mode = mode
		if phone && !takeover {
			return 0, 0, "", host.Mark(fmt.Errorf("orca: Orca's phone app has the terminal in %s at its size", pane.ID), host.ErrAttachBusy)
		}
	case !orcart.IsCode(err, "method_not_found"):
		return 0, 0, "", RuntimeError(err)
	}
	if p, ok, err := h.Inspect(ctx, pane.ID); err == nil && ok && p.Known() && p.ShellPID() > 0 {
		o.ShellPID = p.ShellPID()
		if c, r, err := h.local.TerminalSize(ctx, o.ShellPID); err == nil {
			o.HomeCols, o.HomeRows = c, r
		}
	}
	if err := keep(o.encode()); err != nil {
		return 0, 0, "", fmt.Errorf("orca: cannot keep a record of the fit, so none is made: %w", err)
	}
	fitted, err := h.c.Fit(ctx, t.Target(), orcart.ClientID, cols, rows)
	switch {
	case orcart.IsCode(err, "method_not_found"):
		return 0, 0, "", h.missingErr(orcart.FitMethod, err) // nothing done; not offered again on this runtime
	case orcart.Refused(err) || orcart.FitGone(err):
		// Nothing done (a request this Orca's schema refuses, a terminal without a process): the plain view, as before,
		// rather than an error the app would retry.
		return 0, 0, "", host.Mark(fmt.Errorf("orca: the terminal in %s cannot take the phone's size: %w", pane.ID, err), host.ErrUnsupported)
	case err != nil:
		return 0, 0, o.encode(), RuntimeError(err)
	}
	o.Cols, o.Rows = fitted.Size()
	if o.HomeCols <= 0 {
		o.HomeCols, o.HomeRows = fitted.Before()
	}
	return o.Cols, o.Rows, o.encode(), nil
}

// FitHeld: the terminal is still there with the same process, its display mode did not turn "desktop" (a desktop
// Orca's restore), Orca's phone app does not have it, and its window size is still the fit's. Each is checked only
// where Orca or the platform says it.
func (h *Host) FitHeld(ctx context.Context, hold string) error {
	o, err := decodeOrcaFitHold(hold)
	if err != nil {
		return err
	}
	t, ok, at := h.termByHandle(o.Handle)
	if !ok || time.Since(at) > FitListAge {
		// The node's own refresh lists every second; a drive without one (or a terminal missing from it) lists again.
		if _, _, err := h.terminals(ctx); err != nil {
			return err
		}
		if t, ok, _ = h.termByHandle(o.Handle); !ok {
			return host.Mark(fmt.Errorf("orca: the terminal in %s is gone", o.Pane), host.ErrGone)
		}
	}
	if o.Incarnation != "" && t.IncarnationID != "" && t.IncarnationID != o.Incarnation {
		return host.Mark(fmt.Errorf("orca: the terminal in %s runs another process now", o.Pane), host.ErrGone)
	}
	mode, phone, err := h.c.DisplayMode(ctx, t.Target())
	switch {
	case err == nil:
		if phone {
			return host.Mark(fmt.Errorf("orca: Orca's phone app took the terminal in %s", o.Pane), host.ErrTakenOver)
		}
		if o.Mode != "" && o.Mode != "desktop" && mode == "desktop" {
			return takenBack(fmt.Errorf("orca: the terminal in %s was taken back at the computer", o.Pane))
		}
	case !orcart.IsCode(err, "method_not_found"):
		return RuntimeError(err)
	}
	if o.ShellPID > 0 && o.Cols > 0 {
		if c, r, err := h.local.TerminalSize(ctx, o.ShellPID); err == nil && (c != o.Cols || r != o.Rows) {
			return takenBack(fmt.Errorf("orca: the terminal in %s is %d×%d now, not the phone's %d×%d", o.Pane, c, r, o.Cols, o.Rows))
		}
	}
	return nil
}

// takenBack marks a fit someone at the computer took back (Orca's restore, its window laying the terminal out again).
func takenBack(err error) error {
	return host.Mark(host.Mark(err, host.ErrTakenOver), host.ErrTakenBack)
}

// FitListAge: a listing older than this is not trusted to say a fitted terminal is still there.
var FitListAge = 3 * time.Second

// termByHandle is the terminal with that handle in the last listing, whatever pane key Orca gives it now, and when
// that listing came.
func (h *Host) termByHandle(handle string) (orcart.Terminal, bool, time.Time) {
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, t := range h.terms {
		if t.Handle == handle {
			return t, true, h.termsAt
		}
	}
	return orcart.Terminal{}, false, h.termsAt
}

// Unfit gives the terminal back its size from before (resizeForClient "restore"). Orca refusing it because no fit of
// Persona's is on the terminal (taken back, another client's fit, the terminal gone) leaves nothing to give back.
func (h *Host) Unfit(ctx context.Context, hold string) error {
	o, err := decodeOrcaFitHold(hold)
	if err != nil {
		return nil // nothing this host can give back
	}
	_, err = h.c.Unfit(ctx, orcart.Target{Handle: o.Handle}, orcart.ClientID)
	switch {
	case err == nil, orcart.FitGone(err), orcart.FitNotOwned(err), orcart.IsCode(err, "method_not_found"),
		orcart.IsCode(err, "terminal_handle_stale"), orcart.IsCode(err, "terminal_gone"), orcart.IsCode(err, "terminal_exited"):
		return nil
	case errors.Is(err, orcart.ErrIncompatible):
		return nil // an Orca Persona cannot speak to holds no fit of Persona's
	}
	return RuntimeError(err)
}
