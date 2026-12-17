package node

import (
	"context"
	"encoding/json"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/node/mcpcatalog"
)

func mcpToolsParams(input json.RawMessage, session string, assistant, guest bool) assistantwire.MCPToolsQuery {
	return mcpcatalog.Query(input, session, assistant, guest)
}

// Read the launch snapshot under the same lock as runner handover.
func (p *assistantProc) startupCatalog() string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.catalogDigest
}

func (n *Node) staleCatalog(ctx context.Context, p *assistantProc) bool {
	digest := mcpcatalog.Probe(ctx, n.discoverMCP, n.guestMCPSessionID(p.id), p.cwd, p.toolSet, p.guest)
	return digest != "" && digest != p.startupCatalog()
}

// Every launch, including retries and cold compactions, starts with a fresh snapshot.
// No predecessor still owns the session when the launch path reaches this point.
func (n *Node) launchCatalog(ctx context.Context, id, cwd, set string, guest bool) string {
	digest := mcpcatalog.Probe(ctx, n.discoverMCP, n.guestMCPSessionID(id), cwd, set, guest)
	if digest != "" && !guest {
		mcpcatalog.PrepareCatalog(&n.toolVisibility, id, digest)
	}
	return digest
}
