//go:build linux || darwin

package node

import (
	"context"

	"github.com/nwverse/persona/server/internal/agentexec/codex/codexdiscovery"
	"github.com/nwverse/persona/server/internal/agentexec/codex/codextakeover"
	"github.com/nwverse/persona/server/internal/agentexec/termhost/orcahost"
	"github.com/nwverse/persona/server/internal/herdr"
	"github.com/nwverse/persona/server/internal/herdrcore"
	"github.com/nwverse/persona/server/internal/host"
)

// Test hooks for OS process-environment and tmux-foreground verification.
var (
	readCodexWriterProcess    = readCodexWriterProcessOS
	checkTmuxWriterForeground = sameTmuxPaneForegroundOS
)

// codexWriterLockHeldOS is the node shim over the leaf's non-destructive
// flock/LockFileEx probe. It never creates, writes, or deletes the lock file.
func codexWriterLockHeldOS(src codexSource) bool {
	return codextakeover.WriterLockHeld(src.home, src.thread)
}

// Ctrl+D enters Codex's shutdown-first TUI path. Process signals do not: never
// replace this with SIGTERM/SIGKILL, or treat a timeout as a released writer.
func (n *Node) stopCodexWriter(ctx context.Context, writer codexWriter) error {
	return codextakeover.StopWriter(ctx, n.quitPorts(writer))
}

func (n *Node) prepareCodexWriterQuit(ctx context.Context, writer codexWriter) (func() error, error) {
	return codextakeover.PrepareQuit(ctx, n.quitPorts(writer))
}

// quitPorts adapts the node host registry, Orca table and test hooks to the
// leaf's narrow quit-dispatch ports.
func (n *Node) quitPorts(writer codexWriter) codextakeover.QuitPorts {
	w := codextakeover.NewWriter(writer.PID, writer.Start)
	alive := func(p codextakeover.Writer) bool { return sameProcess(p.PID(), p.Start()) }
	readProcess := func(pid int) (codexdiscovery.Process, bool) {
		p, ok := readCodexWriterProcess(pid)
		if !ok {
			return codexdiscovery.Process{}, false
		}
		return codexDiscoveryFromProcess(p), true
	}
	orcaPane := func(pid int) (string, bool) {
		procs, err := scanOrcaProcs()
		if err != nil {
			return "", false
		}
		for key, ps := range procs {
			for _, p := range ps {
				if p.pid == pid {
					return key, true
				}
			}
		}
		return "", false
	}
	quitOrca := func(ctx context.Context, qw codextakeover.Writer, pane string) (func() error, error) {
		return codexQuitTerminal(ctx, codexWriter{PID: qw.PID(), Start: qw.Start()}, pane)
	}
	quitTmux := func(ctx context.Context, qw codextakeover.Writer, p codexdiscovery.Process) (func() error, bool, error) {
		return n.codexQuitTmux(ctx, codexWriter{PID: qw.PID(), Start: qw.Start()}, p.TmuxPane, p.TmuxSocket)
	}
	quitHost := func(ctx context.Context, qw codextakeover.Writer, kind string, ref host.PaneRef) (func() error, bool, error) {
		return n.codexQuitHostPane(ctx, n.takeoverScreenHost(kind), ref, codexWriter{PID: qw.PID(), Start: qw.Start()})
	}
	resolveHerdr := func(p codexdiscovery.Process) host.PaneRef {
		h := n.takeoverScreenHost(host.Herdr)
		paneID := p.Pane
		if hh, ok := h.(*herdrHost); ok {
			paneID = herdr.PaneOf(p.Pane, p.HerdrSession, hh.OwnSession())
		} else if n != nil && n.hosts != nil {
			paneID = n.herdrPaneIn(p.Pane, p.HerdrSession)
		} else if p.HerdrSession != "" {
			paneID = herdr.PaneOf(p.Pane, p.HerdrSession, "")
		}
		return host.ParsePane(paneID)
	}
	return codextakeover.NewQuitPorts(w, alive, takeoverRefusal, readProcess, orcaPane, quitOrca, quitTmux, quitHost, resolveHerdr)
}

func readCodexWriterProcessOS(pid int) (codexProcess, bool) {
	p, ok := codextakeover.ReadWriterProcess(pid)
	return mapCodexDiscoveryProcess(p), ok
}

func sameTmuxPaneForegroundOS(writerPID, panePID int, paneTTY string) bool {
	return codextakeover.SameTmuxForeground(writerPID, panePID, paneTTY)
}

func (n *Node) takeoverScreenHost(kind string) host.Host {
	if n != nil && n.hosts != nil {
		if h := n.hosts.Get(kind); h != nil {
			return h
		}
	}
	switch kind {
	case host.Tmux:
		return newTmuxHost()
	case host.Herdr:
		return newHerdrHost(herdr.New(), nil)
	case host.HerdrCore:
		return newHerdrCoreHost(herdrcore.New())
	case host.Tern:
		return engineDrivers.host(kind, nil)
	}
	return nil
}

func (n *Node) codexQuitTmux(ctx context.Context, writer codexWriter, pane, socket string) (func() error, bool, error) {
	paneStr := tmuxPaneOf(pane, socket)
	if paneStr == "" {
		return nil, false, takeoverRefusal("unavailable")
	}
	ref := host.ParsePane(paneStr)
	h := n.takeoverScreenHost(host.Tmux)
	if h == nil {
		return nil, false, takeoverRefusal("unavailable")
	}
	var inspect codextakeover.TmuxInspector
	if th, ok := h.(*tmuxHost); ok {
		sock, id := splitTmuxPane(ref.ID)
		inspect = func(ctx context.Context) (codextakeover.TmuxPaneInfo, error) {
			info, err := th.ClientFor(sock).PaneInfo(ctx, id)
			if err != nil {
				return codextakeover.TmuxPaneInfo{}, err
			}
			return codextakeover.NewTmuxPaneInfo(info.PID, info.TTY, info.Dead, info.InMode), nil
		}
	}
	w := codextakeover.NewWriter(writer.PID, writer.Start)
	alive := func(qw codextakeover.Writer) bool { return sameProcess(qw.PID(), qw.Start()) }
	return codextakeover.PlanTmuxCtrlD(ctx, w, h, ref, inspect, checkTmuxWriterForeground, alive, takeoverRefusal)
}

func (n *Node) codexQuitHostPane(ctx context.Context, h host.Host, ref host.PaneRef, writer codexWriter) (func() error, bool, error) {
	w := codextakeover.NewWriter(writer.PID, writer.Start)
	alive := func(qw codextakeover.Writer) bool { return sameProcess(qw.PID(), qw.Start()) }
	return codextakeover.PlanHostCtrlD(ctx, w, h, ref, "", alive, takeoverRefusal)
}

func codexQuitTerminal(ctx context.Context, writer codexWriter, pane string) (func() error, error) {
	return orcahost.PrepareCodexQuit(ctx, writer.PID, pane, codexQuitComposer, func() bool {
		return sameProcess(writer.PID, writer.Start)
	}, takeoverRefusal)
}

func codexQuitComposer(text string) bool {
	return codextakeover.ComposerQuitReady(text)
}
