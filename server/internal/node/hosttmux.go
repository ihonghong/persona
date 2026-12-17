package node

import (
	"github.com/nwverse/persona/server/internal/agentexec/termhost"
	"github.com/nwverse/persona/server/internal/tmux"
)

// The tmux terminal host lives in the execution domain (agentexec/termhost). These aliases and wrappers keep the
// node kernel's existing call sites and tests stable; the host carries no node state, so the delegation is direct.
type tmuxHost = termhost.TmuxHost

func newTmuxHost() *tmuxHost { return termhost.NewTmuxHost(tmux.Client{}) }

func tmuxErr(err error) error                       { return termhost.TmuxErr(err) }
func tmuxPaneOf(target, socket string) string       { return termhost.TmuxPaneOf(target, socket) }
func splitTmuxPane(id string) (socket, pane string) { return termhost.SplitTmuxPane(id) }
func tmuxSocket(env string) string                  { return termhost.TmuxSocket(env) }

// newTmuxHostWithClient builds a tmux host with an explicit client (tests inject a fake tmux binary).
func newTmuxHostWithClient(c tmux.Client) *tmuxHost { return termhost.NewTmuxHost(c) }
