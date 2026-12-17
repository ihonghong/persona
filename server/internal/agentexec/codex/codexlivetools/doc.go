// Package codexlivetools reads one Codex rollout JSONL file for the live tool
// indicators shown while a turn runs: active tool rows, thinking/compacting
// state, the running-summary heading and the last model activity timestamp.
//
// It is node-free: the node package keeps the file watch lifecycle, the
// connection-scoped watch state and thin wrappers over the line scanners and
// Reader below (#33387, Wave 4).
//
//persona:layer library
package codexlivetools
