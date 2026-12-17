// Package codexhistory writes and reads the projected JSONL transcripts for
// Codex Desktop chats whose rollout has been moved into the App's history
// SQLite database: the <file>.mark cursor, rollout lineage segments and the
// history-query CTE. It is node-free; the node package injects the zstd rollout
// opener and keeps the per-node file/path orchestration (#33387, Wave 4).
//
//persona:layer library
package codexhistory
