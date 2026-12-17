// Package codexdaemon holds the node-free core of the shared Codex app-server
// daemon handling: bounded join backoff, argv classification, the dangling
// control-socket diagnosis and restart environment, and the idle/active turn
// classification used before a daemon restart. The node package owns the live
// registry, locks, process table, hooks and orchestration (#33387, Wave 4).
//
//persona:layer library
package codexdaemon
