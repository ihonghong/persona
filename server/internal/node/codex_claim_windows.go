//go:build windows

package node

import "github.com/nwverse/persona/server/internal/agentexec/codex/codextakeover"

// claimBusy: a rename of codex-start's file failed because another program has it open right now (an antivirus scanner,
// a search indexer): worth trying again, unlike a file that is gone. The platform probe lives in codextakeover.
func claimBusy(err error) bool { return codextakeover.ClaimBusy(err) }
