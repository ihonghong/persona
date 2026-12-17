// Package mcpcatalog handles discovery queries and snapshots for resident processes.
//
//persona:layer library
package mcpcatalog

import (
	"bytes"
	"context"
	"encoding/json"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/wireids"
)

// A watch cursor is not caller identity. Always use the node's current resolution
// and discard the cursor when an initially unknown pane becomes identifiable.
func Query(input json.RawMessage, session string, assistant, guest bool) assistantwire.MCPToolsQuery {
	var cursor struct {
		Revision string `json:"revision"`
		Session  string `json:"session"`
	}
	_ = json.Unmarshal(input, &cursor)
	params := assistantwire.MCPToolsQuery{Assistant: assistant, SessionID: wireids.SessionID(session), Guest: guest, WithVisibility: true}
	if cursor.Session == session {
		params.Revision = cursor.Revision
	}
	return params
}

func Clone(res assistantwire.MCPToolsReply) assistantwire.MCPToolsReply {
	out := res
	out.SOTALoading = slices.Clone(res.SOTALoading)
	if res.Tools != nil {
		tools := make([]proto.Tool, len(res.Tools))
		for i, t := range res.Tools {
			t.InputSchema = bytes.Clone(t.InputSchema)
			t.Shell = slices.Clone(t.Shell)
			tools[i] = t
		}
		out.Tools = tools
	}
	if res.SOTABudgets != nil {
		b := *res.SOTABudgets
		out.SOTABudgets = &b
	}
	if res.ToolVisibility != nil {
		v := *res.ToolVisibility
		v.Allowlist = slices.Clone(v.Allowlist)
		v.Denylist = slices.Clone(v.Denylist)
		out.ToolVisibility = &v
	}
	return out
}

// Probe bypasses the directory cache. A failed probe or an older hub provides
// no evidence of a change, so leave the resident process alone.
func Probe(ctx context.Context, discover func(context.Context, assistantwire.MCPToolsQuery) (assistantwire.MCPToolsReply, error), session, cwd, set string, guest bool) string {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	q := assistantwire.MCPToolsQuery{SessionID: wireids.SessionID(session), Assistant: true, Guest: guest, CallerCwd: cwd, ToolSet: set, WithVisibility: true, CatalogOnly: true}
	res, err := discover(ctx, q)
	if err != nil || res.Error != "" {
		return ""
	}
	return res.CatalogDigest
}
