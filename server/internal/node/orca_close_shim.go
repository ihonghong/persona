package node

import (
	"context"

	"github.com/nwverse/persona/server/internal/agentexec/termhost"
)

// The Orca shell/process detection helpers live in the execution domain
// (agentexec/termhost). These wrappers keep the node call sites and tests stable.
func orcaShellMatchesTerminal(pid int, pane string) bool {
	return termhost.OrcaShellMatchesTerminal(pid, pane)
}

func orcaCloseForeground(pid int) bool { return termhost.OrcaCloseForeground(pid) }
func orcaCloseCwd(ctx context.Context, pid int) string {
	return termhost.OrcaCloseCwd(ctx, pid)
}
