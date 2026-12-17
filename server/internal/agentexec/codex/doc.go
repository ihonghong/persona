// Package codex contains the Codex/TRAE adapter logic shared by the node
// runtime and the model runner: reasoning-effort and service-tier policy,
// app-server model catalog parsing, request correlation and endpoint backoff.
//
// The package is intentionally free of any dependency on the node connection
// kernel. The node package keeps the connection-scoped state and thin
// delegation wrappers around the decisions made here (#33387, Wave 4).
//
//persona:layer library
package codex
