// Package inboxsettings keeps a short-lived snapshot of persisted inbox overrides.
//
//persona:layer application
package inboxsettings

import (
	"context"
	"encoding/json"
	"sync/atomic"
	"time"
)

type Store interface {
	Setting(context.Context, string, any) (bool, error)
}
type batchStore interface {
	Settings(context.Context, []string) (map[string]json.RawMessage, error)
}

type Values map[string]json.RawMessage
type snapshot struct {
	values Values
	until  time.Time
}
type Cache struct{ current atomic.Pointer[snapshot] }

// Invalidate replaces the generation even on a cold miss so a racing read cannot repopulate it.
func (c *Cache) Invalidate() { c.current.Store(&snapshot{}) }

// Read is for one fixed store and key set. Treat the returned values as immutable.
func (c *Cache) Read(ctx context.Context, store Store, keys []string, cached bool) (Values, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if store == nil {
		return nil, nil
	}
	old := c.current.Load()
	if cached && old != nil && time.Now().Before(old.until) {
		return old.values, nil
	}
	var values Values
	if batch, ok := store.(batchStore); ok {
		var err error
		values, err = batch.Settings(ctx, keys)
		if err != nil {
			return nil, err
		}
	} else {
		// Compatibility for stores that only implement the single-key contract.
		values = make(Values)
		for _, key := range keys {
			var raw json.RawMessage
			found, err := store.Setting(ctx, key, &raw)
			if err != nil {
				return nil, err
			}
			if found {
				values[key] = raw
			}
		}
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if cached {
		c.current.CompareAndSwap(old, &snapshot{values, time.Now().Add(5 * time.Second)})
	}
	return values, nil
}
