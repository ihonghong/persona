package spacework

import (
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/rpc"
)

// ScratchUnsupportedError is the localized refusal for a node without managed scratch workspaces.
func ScratchUnsupportedError(lang i18n.Lang, machine string) error {
	return &rpc.Error{
		Code:    "scratch_unsupported",
		Message: i18n.T(lang, "assistant-tasks_workspace.scratch_unsupported", i18n.Args{"machine": machine}),
	}
}
