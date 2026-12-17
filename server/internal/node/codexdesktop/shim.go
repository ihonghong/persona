// Package codexdesktop is a compatibility shim. The implementation lives in
// server/internal/agentexec/codex/codexdesktop; this path keeps existing node
// callers compiling during the incremental extraction tracked by #33387.
//
//persona:layer library
package codexdesktop

import cdxdesktop "github.com/nwverse/persona/server/internal/agentexec/codex/codexdesktop"

type HistoryReply = cdxdesktop.HistoryReply

var AppBundle = cdxdesktop.AppBundle
var Args = cdxdesktop.Args
var CheckSettings = cdxdesktop.CheckSettings
var FileStamp = cdxdesktop.FileStamp
var HasFlag = cdxdesktop.HasFlag
var IsContinuationPath = cdxdesktop.IsContinuationPath
var LatestDatabase = cdxdesktop.LatestDatabase
var PruneHistory = cdxdesktop.PruneHistory
var ReadArchivedIDs = cdxdesktop.ReadArchivedIDs
var Receipt = cdxdesktop.Receipt
var Run = cdxdesktop.Run
var StripRolloutExtension = cdxdesktop.StripRolloutExtension
