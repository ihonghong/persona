package node

import (
	"cmp"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/nwverse/persona/server/internal/proto"
)

func (n *Node) setCursorACP(on bool) {
	n.cursorACPOff.Store(!on)
}

func (n *Node) setCursorDefaultPermissionMode(mode string) {
	mode = strings.TrimSpace(mode)
	if mode != "" {
		mode = normalizeCursorACPMode(mode)
	}
	if !cursorACPPermissionModes.Has(mode) {
		mode = proto.ModeBypass
	}
	v := mode
	n.cursorDefaultMode.Store(&v)
	if n.runtimeHost != nil {
		n.runtimeHost.setCursorACPDefaultMode(mode)
	}
}

func (n *Node) cursorDefaultPermissionMode() string {
	if p := n.cursorDefaultMode.Load(); p != nil && cursorACPPermissionModes.Has(*p) {
		return *p
	}
	return proto.ModeBypass
}

func (n *Node) cursorACPEnabled() bool {
	if n.cursorACPOff.Load() {
		return false
	}
	switch strings.ToLower(strings.TrimSpace(os.Getenv("PERSONA_CURSOR_ACP"))) {
	case "0", "false", "no", "off":
		return false
	}
	if n.dir != "" {
		if _, err := os.Stat(filepath.Join(n.dir, "cursor-acp.off")); err == nil {
			return false
		}
	}
	return true
}

func (n *Node) isCursorACPSession(id string) bool {
	if id == "" {
		return false
	}
	if n.runtimes != nil {
		if h, _, _ := n.runtimes.belongs(id); h != nil && h.id() == cursorACPRuntimeID {
			return true
		}
	}
	uuid, ok := cursorACPUUIDFromID(id)
	if !ok {
		return false
	}
	dir := filepath.Join(cursorACPSessionsRoot(n.home), uuid)
	_, ok = readCursorACPDiskSession(dir, uuid)
	return ok
}

func (n *Node) willRouteCursorACPStart(ctx context.Context, host, inPane, resume, launcher, agentType string) bool {
	if inPane != "" || adoptedPane(ctx) != nil {
		return false
	}
	startCtx := withStartHost(ctx, host)
	if _, engine := engineRuntimes[n.startKind(startCtx)]; engine {
		return false
	}
	if n.runtimes == nil {
		return false
	}
	n.runtimes.mu.Lock()
	h := n.runtimes.byRuntime(cursorACPRuntimeID)
	n.runtimes.mu.Unlock()
	if h == nil {
		return false
	}
	if resume != "" {
		return n.isCursorACPSession(resume)
	}
	kind := n.startAgentType(launcher, agentType)
	return workAgentKind(launcher, kind) == cursorAgent && n.cursorACPEnabled()
}

func (n *Node) tryStartCursorACP(ctx context.Context, host, inPane, resume, launcher, agentType string, rp runtimeStartParams) (*proto.Session, error, bool) {
	// Never intercept starts targeted at an existing terminal pane.
	if inPane != "" || adoptedPane(ctx) != nil {
		return nil, nil, false
	}
	// Never intercept starts explicitly targeting an engine runtime (Paseo/Orca/Cindy/T3Code).
	startCtx := withStartHost(ctx, host)
	if _, engine := engineRuntimes[n.startKind(startCtx)]; engine {
		return nil, nil, false
	}

	h := (*runtimeConn)(nil)
	if n.runtimes != nil {
		n.runtimes.mu.Lock()
		h = n.runtimes.byRuntime(cursorACPRuntimeID)
		n.runtimes.mu.Unlock()
	}

	if strings.EqualFold(strings.TrimSpace(rp.Model), "default") {
		rp.Model = ""
	}

	// Resuming a known Cursor ACP session routes directly to cursor-acp.
	if resume != "" {
		if !n.isCursorACPSession(resume) {
			return nil, nil, false
		}
		if h == nil {
			return nil, refusal(codeCursorACPUnavailable, "Cursor ACP runtime is not connected to resume this session.", nil), true
		}
		if rp.Model != "" {
			if concrete, err := n.cursorPaneStartModel(ctx, cmp.Or(launcher, cursorAgent), rp.Model, rp.Effort); err == nil && concrete != "" {
				rp.Model = concrete
			}
		}
		rp.Resume = resume
		s, _, err := n.runtimeStartOn(startCtx, h, rp)
		return s, err, true
	}

	// Only handle Cursor launches.
	kind := n.startAgentType(launcher, agentType)
	if workAgentKind(launcher, kind) != cursorAgent {
		return nil, nil, false
	}

	// Global switch to fall back to terminal mode.
	if !n.cursorACPEnabled() {
		return nil, nil, false
	}

	// Resolve folded model + effort into concrete `--model` ID before starting ACP.
	// If the CLI model catalog is unavailable (e.g. cursor-agent not in PATH during tests),
	// still let cursor-acp validate and apply (model, effort) against live ACP configOptions.
	if rp.Model != "" {
		if concrete, err := n.cursorPaneStartModel(ctx, launcher, rp.Model, rp.Effort); err == nil && concrete != "" {
			rp.Model = concrete
		} else if err != nil && h == nil {
			return nil, err, true
		}
	}

	if h == nil {
		// Bridge not connected: fall back to terminal if local terminal engine is available.
		if _, termErr := n.launcherFor(n.startKind(startCtx)); termErr == nil {
			return nil, nil, false
		} else {
			return nil, refusal(codeCursorACPUnavailable, fmt.Sprintf("Cursor ACP runtime is unavailable and no local terminal engine is available (%v).", termErr), nil), true
		}
	}

	s, _, err := n.runtimeStartOn(startCtx, h, rp)
	if err == nil {
		return s, nil, true
	}

	switch rpcCode(err) {
	case codeCursorACPAuthRequired:
		// Never fall back to terminal when Cursor CLI is simply not signed in.
		return nil, err, true
	case codeCursorACPUnavailable, codeCursorACPHandshakeFailed:
		// Automatically fall back to terminal ONLY when a local terminal engine is available.
		if _, termErr := n.launcherFor(n.startKind(startCtx)); termErr == nil {
			n.logf("cursor-acp start failed (%v); falling back to terminal", err)
			return nil, nil, false
		} else {
			return nil, refusal(rpcCode(err), fmt.Sprintf("Cursor ACP failed (%s) and no local terminal engine is available (%v).", err.Error(), termErr), nil), true
		}
	default:
		return nil, err, true
	}
}
