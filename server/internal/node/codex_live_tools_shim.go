package node

import "github.com/nwverse/persona/server/internal/agentexec/codex/codexlivetools"

// The Codex live rollout reader, its record/item shapes and title folding live in
// agentexec/codex/codexlivetools (node-free). This file keeps the historical
// node names as aliases/shims so the watch wiring and white-box tests compile
// unchanged (#33387, Wave 4 Track 4-Codex).

type codexLiveToolReader = codexlivetools.Reader

type codexLiveRecord = codexlivetools.Record
