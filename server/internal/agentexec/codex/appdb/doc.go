// Package appdb reads the Codex Desktop App's local SQLite and JSON state:
// the global-state catalog (projects, ordering, migrations, unread threads)
// and the native projects/project_roots/threads tables.
//
// It is deliberately free of any dependency on the node connection kernel.
// The node package keeps the per-home refresh cache and the test-injectable
// sqlite3 program resolver, and delegates the read/decide bodies here (#33387,
// Wave 4).
//
//persona:layer library
package appdb
