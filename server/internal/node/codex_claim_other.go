//go:build !windows

package node

import "github.com/nwverse/persona/server/internal/agentexec/codex/codextakeover"

// claimBusy: a rename of codex-start's file failed because another program has it open right now. Only Windows refuses
// a rename for that; the leaf's non-Windows probe reports false.
func claimBusy(err error) bool { return codextakeover.ClaimBusy(err) }
