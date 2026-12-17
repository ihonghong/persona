package orcahost

import (
	"context"
	"errors"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/orcart"
)

const (
	HandleToken      = "orca_terminal_handle"
	IncarnationToken = "orca_terminal_incarnation"
)

// CloseTarget uses a direct inventory. A missing key is idempotent only
// when the inventory is complete and the old handle did not move elsewhere.
func (h *Host) CloseTarget(ctx context.Context, pane string, expected orcart.Terminal, task bool, changed func() error) (orcart.Terminal, error) {
	list, err := h.c.CloseInventory(ctx, task)
	if err != nil {
		return orcart.Terminal{}, RuntimeError(err)
	}
	if list.InventoryIncomplete || expected.Handle == "" || expected.IncarnationID == "" {
		return orcart.Terminal{}, changed()
	}
	key := host.ParsePane(pane).ID
	var found orcart.Terminal
	for _, t := range list.Terminals {
		if t.PaneKey() != key && t.Handle != expected.Handle {
			continue
		}
		if found.Handle != "" || t.Handle != expected.Handle || t.IncarnationID != expected.IncarnationID ||
			t.WorktreeID != expected.WorktreeID || !t.Local() || !t.Connected || t.Verdict == "unverifiable" {
			return orcart.Terminal{}, changed()
		}
		if t.Orphaned {
			// An orphan has no tab layout to authorize task acceptance. For a
			// stopped shell, follow only a re-key of the terminal this host made,
			// not a user-moved pane or an unproved orphan after reconnect.
			if task || t.PaneKey() == key || t.TabID == "" || t.LeafID == "" || !h.originalOrcaPlacement(key, t) {
				return orcart.Terminal{}, changed()
			}
		} else if t.PaneKey() != key {
			return orcart.Terminal{}, changed()
		}
		found = t
	}
	if task && found.Handle != "" && !orcaTaskTabInBackground(list, found) {
		return orcart.Terminal{}, changed()
	}
	return found, nil
}

// originalOrcaPlacement is the live creation record for the old pane key.
// A close additionally compares the same identity with the durable session record.
func (h *Host) originalOrcaPlacement(key string, current orcart.Terminal) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	made, ok := h.made[key]
	return ok && made.Handle == current.Handle && made.IncarnationID == current.IncarnationID &&
		made.WorktreeID == current.WorktreeID
}

func orcaTaskTabInBackground(list *orcart.TerminalList, terminal orcart.Terminal) bool {
	var target, neighbors int
	for _, tab := range list.Tabs {
		if tab.WorktreeID != terminal.WorktreeID {
			continue
		}
		if tab.ID != terminal.TabID {
			neighbors++
			continue
		}
		if !tab.FocusKnown || tab.Active || tab.PaneCount != 1 {
			return false
		}
		target++
	}
	if target != 1 || neighbors == 0 {
		return false
	}
	panes := 0
	for _, t := range list.Terminals {
		if t.TabID == terminal.TabID {
			if t.WorktreeID != terminal.WorktreeID || t.Orphaned {
				return false
			}
			panes++
		}
	}
	return panes == 1
}

type CloseTerminal = orcart.Terminal

func (h *Host) CloseVerified(ctx context.Context, terminal CloseTerminal) error {
	return h.c.CloseVerified(ctx, terminal.Target())
}

func RuntimeReplied(err error) bool {
	var remote *orcart.Error
	return errors.As(err, &remote)
}

func (h *Host) IdleShellPID(ctx context.Context, terminal CloseTerminal) (int, bool) {
	process, err := h.c.InspectProcess(ctx, terminal.Target())
	if err != nil || !IdleShell(process) {
		return 0, false
	}
	return process.ShellPID(), true
}

func (h *Host) ForegroundShellPID(ctx context.Context, terminal CloseTerminal) (int, string) {
	process, err := h.c.InspectProcess(ctx, terminal.Target())
	if err != nil || !process.Known() || process.IdleShell() {
		return 0, ""
	}
	return process.ShellPID(), process.Foreground()
}
