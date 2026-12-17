// Package termhost implements the terminal hosts Persona drives on this
// computer: Herdr, Orca and the tmux panes a user started outside Persona.
//
// It owns the host-side process, pane, screen and install mechanics that do not
// need the node connection kernel. The node package keeps the *Node/*RuntimeHost
// lifecycle, RPC routing and orchestration behind thin delegation shims and
// injects the narrow callbacks and configuration these mechanics require.
//
// The package is an execution domain: it must not import internal/node,
// internal/nodecmd or the hub/manager packages, and its payloads stay typed.
//
//persona:layer application
package termhost
