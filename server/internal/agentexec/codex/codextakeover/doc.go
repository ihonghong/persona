// Package codextakeover holds the node-free Codex takeover machinery: the
// writer identity and thread-writer lock probes, process-tree foreground
// checks, safe Ctrl+D composer verification, transcript continuation and
// settling rules, argv/endpoint helpers, and the terminal attachment quit
// planners driven by narrow host/process ports.
//
// The node package keeps the *Node/*codexRemote orchestration, the live plan
// store and the host registries; it supplies the ports this package calls
// (#33387, Wave 4).
//
//persona:layer library
package codextakeover
