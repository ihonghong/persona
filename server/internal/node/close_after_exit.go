package node

import (
	"context"
	"path/filepath"

	"github.com/nwverse/persona/server/internal/herdr"
	"github.com/nwverse/persona/server/internal/host"
)

// samePaneDir reports whether a pane's directory matches the session's recorded directory, allowing symlink spellings
// (such as /var vs /private/var on macOS) to agree without relaxing distinct directories.
func samePaneDir(pane, cwd string) bool {
	if pane == "" || cwd == "" {
		return false
	}
	cleanPane, cleanCwd := filepath.Clean(pane), filepath.Clean(cwd)
	return cleanPane == cleanCwd || realPath(cleanPane) == realPath(cleanCwd)
}

// closeAfterExit finishes an explicit Close or after-exit retire whose Agent exited before lookup.
// Its caller holds the session's recovery and typing locks. It returns closed true when it closed the kept terminal
// (or confirmed it vanished during close).
func (n *Node) closeAfterExit(ctx context.Context, id string, st sessionState, beforeClose func() error) (bool, error) {
	pane := st.Pane
	if pane == "" {
		if p, ok := n.keptPane(id); ok {
			pane = p.PaneID // A discovery hint, never authority to close it.
		}
	}
	if pane == "" {
		return false, nil // Preserve idempotent Close for older state with no terminal identity.
	}
	if host.ParsePane(pane).Kind == host.Orca {
		h, ref, err := n.paneHost(pane)
		if err != nil {
			return false, err
		}
		o, ok := h.(*orcaHost)
		if !ok {
			return false, unsupported(h)
		}
		return n.closeStoppedOrca(ctx, o, id, ref.String(), st, beforeClose)
	}
	if host.ParsePane(pane).Kind != host.Herdr {
		return false, nil
	}
	h, ref, err := n.paneHost(pane)
	if err != nil {
		return false, err
	}
	hh, ok := h.(*herdrHost)
	if !ok {
		return false, unsupported(h)
	}
	target, err := hh.Target(ctx, ref.ID)
	if err != nil {
		return false, err
	}
	busy := terminalChangedRefusal
	// closeIt closes just this pane (herdr removes its parent tab only if it becomes empty), after quitting the agent in
	// it when quit. Snapshot checks and close are separate calls, not an atomic engine claim.
	closeIt := func(quit, saveTail bool) (bool, error) {
		if saveTail {
			if err := n.saveFinishedTerminalTail(ctx, hh, ref, id); err != nil {
				if herdr.IsPaneNotFound(err) {
					return n.herdrPaneGone(ctx, id, pane)
				}
				return false, err
			}
		}
		if quit {
			gone, err := n.quitAgentInPane(ctx, pane, beforeClose)
			if err != nil {
				return false, err
			}
			if gone {
				return n.herdrPaneGone(ctx, id, pane)
			}
		}
		if beforeClose != nil {
			if err := beforeClose(); err != nil {
				return false, err
			}
		}
		err := target.Client().PaneClose(ctx, target.PaneID())
		if herdr.IsPaneNotFound(err) {
			return n.herdrPaneGone(ctx, id, pane)
		}
		if err != nil {
			return false, err
		}
		n.forgetFinishedPane(pane)
		return true, nil
	}
	// occupied: the pane holds something else now (close_occupant.go, #22965): said, and closed only on confirmation.
	occupied := func(look keptPaneLook) (bool, error) {
		quit, gone, err := n.confirmOccupiedHerdrPane(ctx, hh, target, id, pane, st, look)
		if err != nil {
			return false, err
		}
		if gone {
			return false, nil // the target server confirms the pane is gone, as below
		}
		return closeIt(quit, false)
	}
	before, err := n.lookKeptHerdrPane(ctx, hh, target, id, pane, st)
	if err != nil || !before.present {
		return false, err
	}
	if before.same(id) {
		// This very conversation still runs there (its process's session file says so): the user's Stop and Close
		// of it closes it as a running Agent's does.
		return closeIt(true, true)
	}
	if before.foreign {
		return occupied(before)
	}
	rest, err := hh.PaneShellAtRest(ctx, ref)
	if herdr.IsPaneNotFound(err) {
		return n.herdrPaneGone(ctx, id, pane)
	}
	if err != nil {
		return false, err
	}
	if !rest {
		return occupied(before) // the Agent's own shell runs something now
	}
	after, err := n.lookKeptHerdrPane(ctx, hh, target, id, pane, st)
	if err != nil || !after.present {
		return false, err
	}
	if after.foreign || after.pane.TabID != before.pane.TabID || after.pane.WorkspaceID != before.pane.WorkspaceID ||
		paneDir(after.pane) != paneDir(before.pane) {
		return false, busy()
	}
	return closeIt(false, true)
}

func (n *Node) forgetFinishedPane(pane string) {
	n.mu.Lock()
	delete(n.finishedSince, pane)
	delete(n.herdrTabMarks, pane)
	n.mu.Unlock()
}
