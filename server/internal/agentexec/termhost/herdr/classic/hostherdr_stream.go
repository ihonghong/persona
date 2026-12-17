package classic

import (
	"context"
	"errors"
	"runtime"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/herdr"
	"github.com/nwverse/persona/server/internal/host"
)

// SupportCache caches per-binary support probes (`herdr terminal session observe|control --help`) so a missing
// default binary or one test's fake script cannot poison another binary path in the same process.
type SupportCache struct {
	mu    sync.Mutex
	byBin map[string]bool
}

func (c *SupportCache) getOrProbe(bin string, probe func() bool) bool {
	c.mu.Lock()
	if ok, seen := c.byBin[bin]; seen {
		c.mu.Unlock()
		return ok
	}
	c.mu.Unlock()
	ok := probe()
	c.mu.Lock()
	if c.byBin == nil {
		c.byBin = map[string]bool{}
	}
	if prev, seen := c.byBin[bin]; seen {
		c.mu.Unlock()
		return prev
	}
	c.byBin[bin] = ok
	c.mu.Unlock()
	return ok
}

func (c *SupportCache) Set(bin string, ok bool) {
	c.mu.Lock()
	if c.byBin == nil {
		c.byBin = map[string]bool{}
	}
	c.byBin[bin] = ok
	c.mu.Unlock()
}

func (c *SupportCache) Clear(bin string) {
	c.mu.Lock()
	delete(c.byBin, bin)
	c.mu.Unlock()
}

// ObserveSupport, ControlSupport cache whether each herdr binary has
// `terminal session observe` / `control` (herdr 0.9 on Unix). They are shared
// pointers so the node's tests seed the same cache the Host probes.
var ObserveSupport = &SupportCache{}
var ControlSupport = &SupportCache{}

func (h *Host) CanObserve() bool {
	return h.Has(ObserveSupport, "terminal", "session", "observe")
}
func (h *Host) CanControl() bool {
	return h.Has(ControlSupport, "terminal", "session", "control")
}

// PaneSize is the size the pane's programs see: its terminal's, else its rect in pane.layout. The layout alone is not:
// while no herdr client is attached it holds herdr's default (120 × 40) while the pane keeps the last client's size, and
// an observe at a smaller size than the pane's is its top left cut out (#5409; docs/integrations/terminal.md section 1).
func (h *Host) PaneSize(ctx context.Context, pane host.PaneRef) (int, int, error) {
	t, err := h.Target(ctx, pane.ID)
	if err != nil {
		return 0, 0, err
	}
	if cols, rows, err := t.c.TermSize(ctx, t.id); err == nil {
		return cols, rows, nil
	}
	return t.c.PaneSize(ctx, t.id)
}

func (h *Host) Observe(ctx context.Context, pane host.PaneRef, cols, rows int, fn func(host.Frame)) error {
	t, err := h.Target(ctx, pane.ID)
	if err != nil {
		return err
	}
	return t.c.Observe(ctx, t.id, cols, rows, func(f herdr.Frame) { fn(host.Frame(f)) })
}

func (h *Host) Control(ctx context.Context, pane host.PaneRef, cols, rows int, takeover bool, fn func(host.Frame)) (host.Control, error) {
	t, err := h.Target(ctx, pane.ID)
	if err != nil {
		return nil, err
	}
	c, err := t.c.StartControl(ctx, t.id, cols, rows, takeover, func(f herdr.Frame) { fn(host.Frame(f)) })
	if err != nil {
		if errors.Is(err, herdr.ErrAttachBusy) {
			err = host.Mark(err, host.ErrAttachBusy)
		}
		return nil, err
	}
	return herdrControl{c}, nil
}

// herdrControl is herdr's control with its errors marked for the host package.
type herdrControl struct{ *herdr.Control }

func (c herdrControl) Mouse(e host.MouseEvent) error { return c.Control.Mouse(herdr.MouseEvent(e)) }

func (c herdrControl) Err() error {
	err := c.Control.Err()
	if errors.Is(err, herdr.ErrTakenOver) {
		return host.Mark(err, host.ErrTakenOver)
	}
	return err
}

// CanFullClient: herdr on Unix, with this client's socket one of herdr's sessions.
func (h *Host) CanFullClient() bool {
	if runtime.GOOS == "windows" {
		return false
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	_, err := h.c.SessionName(ctx)
	return err == nil
}

// StartFullClient attaches to the session of opts.Pane (the own server's without one) and shows that pane.
func (h *Host) StartFullClient(ctx context.Context, opts host.FullClientOptions, onData func([]byte)) (host.FullClient, error) {
	t := Route{c: h.c}
	if opts.Pane != nil && opts.Pane.ID != "" {
		var err error
		if t, err = h.Target(ctx, opts.Pane.ID); err != nil {
			return nil, err
		}
	}
	session := t.session
	if session == "" {
		var err error
		if session, err = h.c.SessionName(ctx); err != nil {
			return nil, err
		}
	}
	if t.id != "" {
		_ = t.c.FocusPane(ctx, t.id) // the client then opens on it; not worth failing the open for
	}
	fc, err := t.c.StartFull(herdr.FullOptions{Session: session, Cols: opts.Cols, Rows: opts.Rows}, onData)
	if err != nil {
		return nil, err
	}
	return fc, nil
}

// Focused is the focus the own server shows now (host.Focuser): the computer's own herdr window, which the named
// sessions' focus is not.
func (h *Host) Focused(ctx context.Context) (host.FocusState, error) {
	f, err := h.c.Focused(ctx)
	return host.FocusState{Space: f.Workspace, Slot: f.Tab, Pane: f.Pane}, err
}

func (h *Host) WatchFocus(ctx context.Context, changed func()) error {
	return h.c.WatchFocus(ctx, changed)
}

func (h *Host) FocusPane(ctx context.Context, pane host.PaneRef) error {
	t, err := h.Target(ctx, pane.ID)
	if err != nil {
		return err
	}
	return t.c.FocusPane(ctx, t.id)
}
