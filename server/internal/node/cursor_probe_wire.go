package node

import (
	"github.com/nwverse/persona/server/internal/agentexec/cursor"
	"github.com/nwverse/persona/server/internal/proto"
)

// Wire the Cursor adapter's read-only proof seams to the shared node inbox policy.
// The cursor package never imports node; these narrow callbacks preserve the exact
// home-scoped proof the Cursor permission helper used via its temporary &Node{home}
// construction.
func init() {
	cursor.PathAllowedProbe = func(home, arg, baseCwd string, recursive bool) bool {
		return (&Node{home: home}).inboxReadOnlyPathAllowed(arg, baseCwd, recursive)
	}
	cursor.LocalBashProbe = func(home, command, cwd, launchCwd string) bool {
		return (&Node{home: home}).inboxLocalReadOnlyBash(command, cwd, launchCwd, proto.AssistantLark{}, larkVerdict{})
	}
	cursor.LocalCommandProbe = func(home, name string, args []string, cwd string, piped bool) bool {
		return (&Node{home: home}).inboxReadOnlyLocalCommand(name, args, cwd, piped)
	}
	cursor.StableHookBinIn = stableAgyHookBinIn
}
