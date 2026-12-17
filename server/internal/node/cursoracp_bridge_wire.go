package node

import (
	"context"

	"net"

	"strings"

	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

func (rh *RuntimeHost) setCursorACPDefaultMode(mode string) {
	mode = strings.TrimSpace(mode)
	if mode != "" {
		mode = normalizeCursorACPMode(mode)
	}
	if !cursorACPPermissionModes.Has(mode) {
		mode = proto.ModeBypass
	}
	rh.cursorACP.mu.Lock()
	rh.cursorACP.defaultMode = mode
	active := rh.cursorACP.active
	rh.cursorACP.mu.Unlock()
	if active != nil {
		active.SetDefaultMode(mode)
	}
}

func (rh *RuntimeHost) setCursorACPBridge(on bool) {
	if !on {
		rh.stopCursorACPBridge("cursor ACP bridge disabled")
		return
	}
	b := &rh.cursorACP
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.cancel != nil {
		return
	}
	base := rh.ctx
	if base == nil {
		base = context.Background()
	}
	ctx, cancel := context.WithCancel(base)
	b.cancel, b.done = cancel, make(chan struct{})
	go rh.cursorACPBridgeLoop(ctx, b.done)
}

func (rh *RuntimeHost) stopCursorACPBridge(reason string) {
	b := &rh.cursorACP
	b.mu.Lock()
	if b.cancel == nil {
		b.mu.Unlock()
		return
	}
	b.cancel()
	b.cancel = nil
	done := b.done
	b.mu.Unlock()
	<-done
	if reason != "" && rh.logger != nil {
		rh.logger.Printf("cursor-acp bridge: stopped (%s)", reason)
	}
}

func (rh *RuntimeHost) cursorACPBridgeLoop(ctx context.Context, done chan struct{}) {
	defer close(done)
	for ctx.Err() == nil {
		err := rh.runCursorACPBridge(ctx)
		if ctx.Err() != nil {
			return
		}
		if rh.logger != nil {
			rh.logger.Printf("cursor-acp bridge: %v (restarting in %s)", err, cursorACPBridgeRestart)
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(cursorACPBridgeRestart):
		}
	}
}

func (rh *RuntimeHost) runCursorACPBridge(ctx context.Context) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	hostEnd, bridgeEnd := net.Pipe()
	go func() {
		rh.serveConn(ctx, hostEnd, "")
		cancel()
	}()
	home := userHome()
	if n := rh.current(); n != nil {
		if dir, _, _ := n.runtimePaths(); dir != "" {
			home = dir
		}
	}
	logf := func(string, ...any) {}
	if rh.logger != nil {
		logf = rh.logger.Printf
	}
	b := newCursorACPBridge(home, bridgeEnd, logf)
	b.SetNodeInfo(func() (bin, dir string) {
		if n := rh.current(); n != nil {
			_, bin, dir := n.runtimePaths()
			return bin, dir
		}
		return "", ""
	})
	rh.cursorACP.mu.Lock()
	defMode := rh.cursorACP.defaultMode
	if defMode == "" {
		if n := rh.current(); n != nil {
			defMode = n.cursorDefaultPermissionMode()
		}
	}
	if defMode != "" {
		b.SetDefaultMode(defMode)
	}
	rh.cursorACP.instance = b.InstanceID()
	rh.cursorACP.active = b
	rh.cursorACP.mu.Unlock()
	defer func() {
		rh.cursorACP.mu.Lock()
		if rh.cursorACP.instance == b.InstanceID() {
			rh.cursorACP.instance = ""
			rh.cursorACP.active = nil
		}
		rh.cursorACP.mu.Unlock()
	}()
	return b.RunContext(ctx, rh.version)
}
