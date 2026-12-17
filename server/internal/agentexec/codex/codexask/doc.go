// Package codexask contains the node-free Codex ASK/approval protocol core:
// the app-server request wire types, the typed reply/decision builders, the
// card and text helpers and the pure waiting/question predicates. The node
// package keeps the deep *Node/*codexRemote orchestration, the live screen and
// rollout integration and thin aliases/wrappers over this core (#33387,
// Wave 4).
//
//persona:layer library
package codexask
