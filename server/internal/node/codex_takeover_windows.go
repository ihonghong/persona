//go:build windows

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

// codexWriterLockHeldOS is the node shim over the leaf's non-destructive
// LockFileEx probe. It never creates, writes, or deletes the lock file.
func codexWriterLockHeldOS(src codexSource) bool {
	return codextakeover.WriterLockHeld(src.home, src.thread)
}
