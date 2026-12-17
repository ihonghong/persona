// Package orca is the node-root Orca terminal-host driver and orchestration cluster: it lists the agent processes in
// Orca's terminals, drives the Orca host's panes and worktrees, keeps the bridge's book of structured chats, closes
// stopped and task terminals behind verified process trees, and probes the Orca engine.
//
// It is an execution domain built on termhost/orcahost and termhost/hostproc. It must not import internal/node,
// internal/nodecmd or the hub/manager packages; the node package owns the *Node/*RuntimeHost lifecycle and adapts its
// state, session and process kernel to the narrow Deps/ports this package declares. Its payloads stay typed.
//
//persona:layer application
package orca
