// Package codexclaims defines the wire claim a runtime sends in runtime.hello to
// reserve a Codex app-server instance, plus the pure cleaning and endpoint
// canonicalization rules. The node package owns the live claim state and its
// RuntimeHost/runtimeRegistry integration (#33387, Wave 4).
//
//persona:layer library
package codexclaims
