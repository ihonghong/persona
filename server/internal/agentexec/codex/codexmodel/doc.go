// Package codexmodel reads and reconciles Codex model metadata: the Desktop
// models_cache.json catalog, the top-level model/effort keys in config.toml,
// slug suggestion and the local-CLI default projection. It is node-free; the
// node package keeps the connection-scoped model records, the app-server/CLI
// probes and thin adapters (#33387, Wave 4).
//
//persona:layer library
package codexmodel
