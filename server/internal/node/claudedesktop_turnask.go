package node

import "github.com/nwverse/persona/server/internal/agentexec/claude"

// The end-of-turn AskUserQuestion detector lives in agentexec/claude; this
// wrapper keeps the node call site in claudebg.go stable.
func endOfTurnAsk(p string) string { return claude.EndOfTurnAsk(p) }

const endOfTurnTool = claude.EndOfTurnTool
