// Package codexrewrite is a compatibility shim. The implementation lives in
// server/internal/agentexec/codex/codexrewrite; this path keeps existing node
// and usagemeter callers compiling during the incremental extraction tracked
// by #33387.
//
//persona:layer library
package codexrewrite

import cdxrewrite "github.com/nwverse/persona/server/internal/agentexec/codex/codexrewrite"

var CollectOpenThreads = cdxrewrite.CollectOpenThreads
var IsUUID = cdxrewrite.IsUUID
var MatchesAncestorTitle = cdxrewrite.MatchesAncestorTitle
var OpenThreadIDs = cdxrewrite.OpenThreadIDs
var ReadThreadTitleIndex = cdxrewrite.ReadThreadTitleIndex
var Resolve = cdxrewrite.Resolve
var RolloutID = cdxrewrite.RolloutID
var ScanOpenRollouts = cdxrewrite.ScanOpenRollouts
var TitleName = cdxrewrite.TitleName
