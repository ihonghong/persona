// Package codexdiscovery classifies Codex processes from argv and environment
// listings and reassembles split ps(1) command lines. It is node-free: the node
// package keeps the process-table walk (which reads this user's /proc or the
// platform table) and maps Process back to its connection-scoped type (#33387).
//
//persona:layer library
package codexdiscovery
