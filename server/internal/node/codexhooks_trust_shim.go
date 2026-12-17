package node

import (
	"context"
	"errors"
	"fmt"

	"github.com/nwverse/persona/server/internal/agentexec/codex/codexhooks"
	"github.com/nwverse/persona/server/internal/i18n"
)

// The hooks/list wire entry shape and trust/doctor issue analysis live in
// agentexec/codex/codexhooks. The Codex remote RPC stays here (#33387, Wave 4).

// Codex 0.172 hooks/list uses data, command metadata and path/message errors.
type codexHooksListEntry = codexhooks.HooksListEntry

func (c *codexRemote) codexHooksTrust(ctx context.Context) ([]codexHooksListEntry, error) {
	c.mu.Lock()
	wire, ready := c.wire, c.ready
	c.mu.Unlock()
	if !ready || wire == nil {
		return nil, nil
	}
	ctx, cancel := context.WithTimeout(ctx, doctorDialTimeout)
	defer cancel()
	var reply struct {
		Data *[]codexHooksListEntry `json:"data"`
	}
	err := wire.call(ctx, "hooks/list", map[string]any{"cwds": []string{}}, &reply)
	var rpcErr *codexError
	if errors.As(err, &rpcErr) && rpcErr.Code == -32601 {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if reply.Data == nil {
		return nil, fmt.Errorf("hooks/list: missing data")
	}
	return *reply.Data, nil
}

func codexHooksTrustIssues(entries []codexHooksListEntry, home string, lang i18n.Lang, installed bool) []string {
	return codexhooks.TrustIssues(entries, home, lang, installed)
}
