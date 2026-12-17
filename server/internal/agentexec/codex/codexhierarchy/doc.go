// Package codexhierarchy resolves a Codex project's repository root from its
// working directory using .git markers and git rev-parse. It is node-free: the
// node package keeps the TTL/single-flight root cache and injects the real-path
// and git runners (#33387, Wave 4).
//
//persona:layer library
package codexhierarchy
