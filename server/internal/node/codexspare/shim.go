// Package codexspare is a compatibility shim. The implementation lives in
// server/internal/agentexec/codex/codexspare; this path keeps the node
// composition root compiling during the incremental extraction tracked by
// #33387.
//
//persona:layer library
package codexspare

import cdxspare "github.com/nwverse/persona/server/internal/agentexec/codex/codexspare"

type Port = cdxspare.Port

var BeforeColdStart = cdxspare.BeforeColdStart
var LockFor = cdxspare.LockFor
