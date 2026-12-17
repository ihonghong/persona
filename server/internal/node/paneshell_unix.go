//go:build !windows

package node

import (
	"cmp"
	"context"

	"github.com/nwverse/persona/server/internal/herdr"
	"github.com/nwverse/persona/server/internal/host"
)

// adoptedPaneShells keeps an adopted pane's programs as they are on Unix: a pwsh there gets the command typed as
// before, and no Git Bash handoff. A var for tests, which put Windows' windowsAdoptedPaneShells in its place.
var adoptedPaneShells = func(names []string) []string { return names }

// paneShellProgram is shellProgram on Unix: whether a program in front of a pane is its shell (shellBackOrUnknown).
// A var for tests, which put Windows' windowsShellProgram in its place.
var paneShellProgram = shellProgram

// freshPaneShells resolves the shell that reads a new pane's typed line. A classic herdr pane's original shell
// can run another shell while reading startup files. When the pane shell is unknown, use herdr's configured default.
// Other hosts keep their existing fallback: herdr's terminal configuration does not describe their panes.
func (n *Node) freshPaneShells(ctx context.Context, launch host.Launcher, created *host.Created) []string {
	if created.Shell != "" {
		return []string{created.Shell}
	}
	if created.Pane.Kind == host.Herdr {
		if h, ok := launch.(*herdrHost); ok {
			if shell := herdrHostPaneShell(h, ctx, created.Pane); shellProgram(shell) {
				return []string{shell}
			}
		}
		if shell := herdr.TerminalDefaultShell(n.home); shell != "" {
			return []string{shell}
		}
	}
	return []string{herdrPaneShell()}
}

// herdrHostPaneShell reports the shell program herdr names for the pane
// (argv0/name); "" when it cannot be read. It is a node-side extension of the
// moved classic host.
func herdrHostPaneShell(h *herdrHost, ctx context.Context, pane host.PaneRef) string {
	t, err := h.Target(ctx, pane.ID)
	if err != nil {
		return ""
	}
	p, err := t.Client().PaneShell(ctx, t.PaneID())
	if err != nil {
		return ""
	}
	return cmp.Or(p.Argv0, p.Name)
}
