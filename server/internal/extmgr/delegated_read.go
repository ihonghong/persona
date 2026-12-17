package extmgr

import (
	"context"
	"encoding/json"
	"strings"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/connector"
	"github.com/nwverse/persona/server/internal/extmgr/guestdm"
	"github.com/nwverse/persona/server/internal/proto"
)

func delegableName(name string) bool {
	for _, prefix := range []string{"computer_", "browser_", "iphone_", "phone_"} {
		if strings.HasPrefix(name, prefix) {
			return false
		}
	}
	return name != guestdm.WorkspaceProviderTool && connector.WorkspaceOperation(name) == ""
}

// ReadOffers excludes action tools, private memory outlets, device controls
// and unlisted tools even when a caller asks for an entire source.
func (h *Manager) ReadOffers(ctx context.Context) map[string]assistantwire.ReadOffer {
	if !h.startedNow() {
		return nil
	}
	defer h.containPanic()
	out := map[string]assistantwire.ReadOffer{}
	if h.connectors != nil {
		for _, tool := range h.connectors.Tools(ctx) {
			c := h.connectors.Owner(tool.Name)
			if delegableName(tool.Name) && h.connectors.ReadOnly(tool.Name) && connector.DelegableRead(c, tool.Name) && !h.memoryWithheld(tool.Name) {
				out[tool.Name] = assistantwire.ReadOffer{Tool: tool, Source: "connector:" + c.ID(), Chat: connector.ChatProvider(c)}
			}
		}
	}
	for _, t := range h.offeredTools(ctx) {
		name := string(t.item.ID)
		if delegableName(name) && t.item.Access == wire.MCPToolAccessRead {
			out[name] = assistantwire.ReadOffer{Tool: h.toolDef(ctx, t), Source: "ext:" + string(t.ext.Record.ID)}
		}
	}
	return out
}

// callDelegated never falls back to an agent action or assistant dispatch.
// Resolve and invoke the very same extension offer.
func (h *Manager) callDelegated(ctx context.Context, by asker, name string, args json.RawMessage, source string, chat bool) proto.ToolResult {
	denied := proto.TextResult("Read access unavailable. Ask your supervisor to check read_scopes.", true)
	main, guest, known := connector.ToolCallScopeOf(ctx)
	if !known || guest || by.machine == "" || by.session == "" || !delegableName(name) || !connector.VerifyDelegation(ctx, by.machine, by.session, name) {
		return denied
	}
	ctx = connector.WithoutOwnerCaller(ctx)
	if cc, ok := connector.CallContextOf(ctx); ok {
		cc.ConversationID = ""
		ctx = connector.WithCallContext(ctx, cc)
	}
	if strings.HasPrefix(source, "connector:") && h.connectors != nil {
		c := h.connectors.Owner(name)
		if !connector.DelegableRead(c, name) || source != "connector:"+c.ID() || chat != connector.ChatProvider(c) || h.memoryWithheld(name) {
			return denied
		}
		return h.callConnector(ctx, by, name, args)
	}
	if main && !chat {
		if t, ok := h.offered(ctx, name, true); ok && t.item.Access == wire.MCPToolAccessRead && source == "ext:"+string(t.ext.Record.ID) {
			return h.callMCPTool(ctx, by, t, args, false)
		}
	}
	return denied
}
