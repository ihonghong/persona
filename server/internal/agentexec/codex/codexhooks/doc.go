// Package codexhooks owns the pure Codex hook configuration core: the hook event
// names and command line, recognition of Persona-owned hook handlers, the
// order-preserving hooks.json settings editor, hook trust/doctor analysis and
// the socket report shape. The node package keeps the Node and watcher
// orchestration, the live hook state and the Codex remote RPC (#33387, Wave 4).
//
//persona:layer library
package codexhooks
