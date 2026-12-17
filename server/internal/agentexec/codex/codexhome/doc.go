// Package codexhome holds the node-free Codex HOME INDEX / pane-home / goal
// cores: bounded scan budgets and absent-home backoff, the unavailable-failure
// classification and rollout-snapshot gating, the herdr pane-owner and title
// selection decisions, and the goal sync/start planning plus the rollout goal
// readers. The node package owns the index cache state, locks, goroutines,
// filesystem/process reads and orchestration, injecting them through narrow
// ports (#33387, Wave 4).
//
//persona:layer library
package codexhome
