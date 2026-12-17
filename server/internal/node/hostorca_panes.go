package node

import (
	"context"

	"github.com/nwverse/persona/server/internal/agentexec/termhost/orcahost"
	"github.com/nwverse/persona/server/internal/host"
)

func (h *orcaHost) PinBox(ctx context.Context, pane host.PaneRef) (pinnedBox, error) {
	return h.Host.PinBox(ctx, pane)
}

func (h orcaLocal) ForgetOwner(key string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	delete(h.agentTabs, key)
}

func (h *orcaHost) guardedClose(ctx context.Context, pane host.PaneRef, before func() error) error {
	return h.GuardedClose(ctx, pane, before)
}

func orcaKeyBytes(key string) (string, bool) { return orcahost.KeyBytes(key) }
