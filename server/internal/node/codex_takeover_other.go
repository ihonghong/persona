//go:build !linux && !darwin && !windows

package node

import (
	"context"

	"github.com/nwverse/persona/server/internal/agentexec/codex/codextakeover"
)

func (*Node) stopCodexWriter(context.Context, codexWriter) error {
	return takeoverRefusal("unavailable")
}

func (*Node) prepareCodexWriterQuit(context.Context, codexWriter) (func() error, error) {
	return nil, takeoverRefusal("unavailable")
}

// codexWriterLockHeldOS is the node shim over the leaf's fail-closed lock-file
// existence probe for platforms without OS lock probing.
func codexWriterLockHeldOS(src codexSource) bool {
	return codextakeover.WriterLockHeld(src.home, src.thread)
}
