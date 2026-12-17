package spacework

import (
	"context"
	"encoding/json"
)

// DeletionStore reads a computer's deletion tombstones in one batch.
type DeletionStore interface {
	ConversationDeletions(ctx context.Context, machine string, sessions []string) (map[string]json.RawMessage, error)
}

// CollectDeleted queries each origin computer for its own ID group, decodes durable rows as T, and merges the
// results by conversation ID. A computer that cannot answer contributes no rows; fallback serves managers without a
// durable deletion store.
func CollectDeleted[T any](
	ctx context.Context,
	primary string,
	ids []string,
	origins map[string]string,
	store DeletionStore,
	fallback func(context.Context, string, string) (T, bool, error),
	logf func(string, ...any),
) map[string]T {
	return Collect(primary, ids, origins, func(machine string, want []string) map[string]T {
		out := map[string]T{}
		if store != nil {
			raws, err := store.ConversationDeletions(ctx, machine, want)
			if err != nil {
				if logf != nil {
					logf("conversation spaces: deleted conversations on %s: %v", machine, err)
				}
				return out
			}
			for id, raw := range raws {
				var row T
				if json.Unmarshal(raw, &row) == nil {
					out[id] = row
				}
			}
			return out
		}
		for _, id := range want {
			if row, ok, err := fallback(ctx, machine, id); err == nil && ok {
				out[id] = row
			}
		}
		return out
	})
}
