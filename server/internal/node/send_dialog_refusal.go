package node

import (
	"context"
	"encoding/json"
	"errors"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/screen"
)

func (n *Node) namedSendRefusal(ctx context.Context, id string, err error) error {
	var re *rpc.Error
	if !errors.As(err, &re) || re.Code != screen.DialogOpen {
		return err
	}
	var data map[string]any
	if json.Unmarshal(re.Data, &data) != nil || data["delivered"] != deliveredNone {
		return err
	}
	data["session_id"] = id
	head, _ := data["dialog"].(string)
	if a, ok := n.agent(id); ok && a.Agent == "codex" && head == "" {
		if text, readErr := n.readPane(ctx, a.PaneID, "recent", 60); readErr == nil {
			head = screen.CodexDialogHead(text)
		}
	}
	if head == "" {
		return err
	}
	data["dialog"] = clipDialog(head, 120)
	key := "rpc-errors.dialog_open_agent"
	if data["picker"] == "effort" { // Claude Code's /effort picker: Esc closes it, and dismiss_notice may (#34199)
		key = "rpc-errors.dialog_open_agent_effort_picker"
	}
	message := i18n.T(i18n.From(ctx), key, i18n.Args{"agent": id, "dialog": data["dialog"]})
	return refusal(re.Code, message, data)
}
