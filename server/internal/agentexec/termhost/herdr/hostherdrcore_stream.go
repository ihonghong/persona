package herdr

import (
	"context"

	"github.com/nwverse/persona/server/internal/host"
)

var _ host.Streamer = (*CoreHost)(nil)

func (h *CoreHost) CanObserve() bool {
	support := h.observer.Load()
	return support != nil && support.Load()
}

func (h *CoreHost) PaneSize(ctx context.Context, pane host.PaneRef) (int, int, error) {
	t, err := h.c.Get(ctx, pane.ID)
	if err != nil {
		return 0, 0, hcErr(err)
	}
	return t.Cols, t.Rows, nil
}

func (h *CoreHost) Observe(ctx context.Context, pane host.PaneRef, _, _ int, fn func(host.Frame)) error {
	return hcErr(h.c.Observe(ctx, pane.ID, fn))
}
