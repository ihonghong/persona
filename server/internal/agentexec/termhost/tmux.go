package termhost

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/tmux"
)

// TmuxHost is a pane of a tmux server Persona did not open: a Claude Code the user started in tmux (#2562). Only what
// an approval needs — read the pane's screen and press keys in it. The pane is named by tmux itself ("%11"), as
// Claude Code wrote it down in sessions/<pid>.json ("tmux": "orc:@11.%11"). A pane id repeats across servers, so the
// server travels in the id too, as the claude process's own TMUX names it (claudebg.go outsidePane): "%11" for the
// default one, "<socket>|%11" for a server started with -L or -S. The node's own TMUX plays no part. The layout is
// not read and no space, slot or agent comes from here: the session that runs there is listed by claudebg.go, on its
// own pid file.
type TmuxHost struct {
	// client is the tmux to run: Bin, and the socket used when a pane's id names none (tests).
	client tmux.Client
}

var (
	_ host.Host         = (*TmuxHost)(nil)
	_ host.ScreenDriver = (*TmuxHost)(nil)
)

// NewTmuxHost builds a tmux host. A zero Client runs the tmux on PATH against the default server.
func NewTmuxHost(c tmux.Client) *TmuxHost { return &TmuxHost{client: c} }

func (h *TmuxHost) Kind() string    { return host.Tmux }
func (h *TmuxHost) PaneEnv() string { return "TMUX_PANE" }

// CanDriveScreen: a tmux pane is read and typed into through the tmux command, which works off the pane's own server.
func (h *TmuxHost) CanDriveScreen() bool { return true }

func (h *TmuxHost) Version(ctx context.Context) string { return h.clientFor("").Version(ctx) }

// clientFor is the tmux command for the server a pane's id names, the default one when it names none.
func (h *TmuxHost) clientFor(socket string) tmux.Client {
	if socket == "" {
		socket = h.client.Socket
	}
	return tmux.Client{Bin: h.client.Bin, Socket: socket}
}

// ClientFor returns the tmux command for the named server socket ("" for the default server). It lets node-side
// takeover checks query pane metadata through the same socket selection as the host's screen calls.
func (h *TmuxHost) ClientFor(socket string) tmux.Client { return h.clientFor(socket) }

// Snapshot lists nothing: tmux sessions the user opened are not Persona's spaces or slots, and the agents in them are
// listed by claudebg.go. It never fails: a machine without tmux simply has no panes this host can reach.
func (h *TmuxHost) Snapshot(context.Context) (*host.Layout, error) { return &host.Layout{}, nil }

// Agents lists nothing, for Snapshot's reason.
func (h *TmuxHost) Agents(context.Context) ([]host.Agent, error) { return nil, nil }

// Agent is none: this host detects no agents.
func (h *TmuxHost) Agent(context.Context, host.PaneRef) (*host.Agent, error) {
	return nil, fmt.Errorf("%w: tmux", host.ErrNoAgent)
}

func (h *TmuxHost) Read(ctx context.Context, pane host.PaneRef, o host.ReadOpts) (string, error) {
	socket, id := SplitTmuxPane(pane.ID)
	text, err := h.clientFor(socket).Capture(ctx, id, o.Source, o.Lines, o.ANSI)
	return text, TmuxErr(err)
}

func (h *TmuxHost) SendText(ctx context.Context, pane host.PaneRef, text string) error {
	socket, id := SplitTmuxPane(pane.ID)
	return TmuxErr(h.clientFor(socket).SendText(ctx, id, text))
}

func (h *TmuxHost) SendKeys(ctx context.Context, pane host.PaneRef, keys ...string) error {
	socket, id := SplitTmuxPane(pane.ID)
	return TmuxErr(h.clientFor(socket).Keys(ctx, id, keys...))
}

func (h *TmuxHost) Prompt(ctx context.Context, pane host.PaneRef, text string) error {
	socket, id := SplitTmuxPane(pane.ID)
	return TmuxErr(h.clientFor(socket).Prompt(ctx, id, text))
}

// PaneProcesses is not read: a tmux pane's processes are not needed to read its screen or press its keys.
func (h *TmuxHost) PaneProcesses(context.Context, host.PaneRef) ([]int, error) { return nil, nil }

// TmuxErr marks a tmux that is gone as the host being gone: the pane with it.
func TmuxErr(err error) error {
	if errors.Is(err, tmux.ErrNoServer) {
		return host.Mark(err, host.ErrNotRunning)
	}
	return err
}

// TmuxPaneOf is the pane tmux names in Claude Code's own record ("orc:@11.%11", its session:window.pane) as this
// node's tmux pane ref ("tmux:%11"), "" when it names none. The pane id is unique within its server, so the session and
// window before it add nothing; the server does not repeat, so it is kept (socket, "" for the default one).
func TmuxPaneOf(target, socket string) string {
	id := target
	if i := strings.LastIndex(id, "."); i >= 0 {
		id = id[i+1:]
	}
	if !strings.HasPrefix(id, "%") || len(id) < 2 {
		return ""
	}
	if socket != "" {
		id = socket + "|" + id
	}
	return host.PaneRef{Kind: host.Tmux, ID: id}.String()
}

// SplitTmuxPane splits a pane id into the socket of its server and the pane's own id ("%11"), as TmuxPaneOf formed it.
func SplitTmuxPane(id string) (socket, pane string) {
	if i := strings.LastIndex(id, "|"); i >= 0 {
		return id[:i], id[i+1:]
	}
	return "", id
}

// TmuxSocket is the server socket a process's TMUX names ("<socket>,<server pid>,<session index>"): "" for the
// default server, which is the one tmux runs against without -S.
func TmuxSocket(env string) string {
	socket, _, _ := strings.Cut(env, ",")
	if socket == "" || filepath.Base(socket) == "default" {
		return ""
	}
	return socket
}
