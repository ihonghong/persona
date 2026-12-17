package phonetools

import (
	"context"
	"slices"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

// Cache is the phone's tools as the hub last listed them (ok: it has answered since the manager started).
type Cache struct {
	mu    sync.Mutex
	tools []proto.Tool
	ok    bool
}

func (k *Cache) Recognizes(name string) bool {
	k.mu.Lock()
	defer k.mu.Unlock()
	return slices.ContainsFunc(k.tools, func(tool proto.Tool) bool { return tool.Name == name })
}

// List returns the phone's tools for a tool list, as the hub lists them now. Tool refresh is driven by task links,
// not phone connectivity, and older MCP clients list only once. A list made while the hub can't answer (restarting,
// its link coming back) must not leave the model thinking the phone has no tools (#6422):
// the hub is asked again briefly, then the list it last gave is used. A call is still the phone's to refuse (a source
// turned off since). Only a manager the hub never answered lists none, as before.
func (k *Cache) List(ctx context.Context, tries int, retry time.Duration, fetch func(context.Context, any) error, augment func([]proto.Tool) []proto.Tool, logf func(string, ...any)) []proto.Tool {
	var err error
	for try := 1; ; try++ {
		var phone struct {
			Tools []proto.Tool `json:"tools"`
		}
		if err = fetch(ctx, &phone); err == nil {
			tools := augment(phone.Tools)

			k.mu.Lock()
			k.tools, k.ok = slices.Clone(tools), true
			k.mu.Unlock()
			return tools
		}
		if try >= tries || ctx.Err() != nil {
			break
		}
		t := time.NewTimer(retry)
		select {
		case <-ctx.Done():
			t.Stop()
		case <-t.C:
		}
		if ctx.Err() != nil {
			break
		}
	}

	k.mu.Lock()
	tools, ok := slices.Clone(k.tools), k.ok
	k.mu.Unlock()
	if !ok {
		logf("mcp tools: the phone's: %v; none listed yet, so none", err)
		return nil
	}
	logf("mcp tools: the phone's: %v; the %d the hub last listed", err, len(tools))
	return tools
}
