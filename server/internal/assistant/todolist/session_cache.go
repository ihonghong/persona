package todolist

import (
	"context"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/devicelist"
	"github.com/nwverse/persona/server/internal/proto"
)

// One budget covers every machine, including a list validation followed by a rebuild.
const todoRunReadTimeout = 750 * time.Millisecond

type todoRunDeadlineKey struct{}

type runRequest struct {
	deadline time.Time
	local    SessionSnapshots
	scoped   bool
	// Successful machines remain available if validation spends the budget
	// waiting on a different machine and the page must be rebuilt.
	indexes sync.Map
}

// WithRunDeadline opts a display request into bounded, shared session reads.
func WithRunDeadline(ctx context.Context) context.Context {
	return withRunDeadline(ctx, false)
}

func withRunDeadline(ctx context.Context, scoped bool) context.Context {
	return context.WithValue(ctx, todoRunDeadlineKey{}, &runRequest{deadline: time.Now().Add(todoRunReadTimeout), scoped: scoped})
}

// Only the bus delivers invalidations for a remote inventory. Other Hub
// implementations can change their answers without emitting an event.
type SessionSnapshots struct {
	machines sync.Map // machine -> *devicelist.Cache[map[string]proto.Session]
}

func (c *SessionSnapshots) Invalidate(machine string) {
	if c == nil {
		return
	}
	// Detach the entire flight so late results cannot repopulate the next snapshot.
	if machine == "" {
		c.machines.Clear()
		return
	}
	c.machines.Delete(machine)
}

type sessionFetch func(context.Context, string) ([]proto.Session, map[string]bool, error)

// Lists returns nil outside list requests. Within a request, an absent machine
// signals failure, while an empty reply is a successful list with no matches.
func (snapshots *SessionSnapshots) Lists(ctx context.Context, want map[string]map[string]bool, fetch sessionFetch) map[string][]proto.Session {
	request, _ := ctx.Value(todoRunDeadlineKey{}).(*runRequest)
	if request == nil || len(want) == 0 {
		return nil
	}
	if snapshots == nil || request.scoped {
		snapshots = &request.local // no event source, so reuse ends with this request
	}
	ctx, cancel := context.WithDeadline(ctx, request.deadline)
	defer cancel()
	out := make(map[string][]proto.Session, len(want))
	var mu sync.Mutex
	var group sync.WaitGroup
	for machine, ids := range want {
		group.Go(func() {
			list, err := snapshots.read(ctx, request, machine, ids, fetch)
			if err == nil {
				mu.Lock()
				out[machine] = list
				mu.Unlock()
			}
		})
	}
	group.Wait()
	return out
}

func (snapshots *SessionSnapshots) read(ctx context.Context, request *runRequest, machine string, want map[string]bool, fetch sessionFetch) ([]proto.Session, error) {
	entry, _ := snapshots.machines.LoadOrStore(machine, devicelist.New[map[string]proto.Session](time.Now))
	if index, ok := request.indexes.Load(entry); ok {
		return selectRows(index.(map[string]proto.Session), want), nil
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	index, err := entry.(*devicelist.Cache[map[string]proto.Session]).Read(devicelist.WithCachedDevices(ctx), func(ctx context.Context) (map[string]proto.Session, error) {
		// The shared flight outlives any individual waiter. Bound the RPC itself too.
		ctx, cancel := context.WithTimeout(ctx, todoRunReadTimeout)
		defer cancel()
		list, _, err := fetch(ctx, machine)
		if err != nil {
			return nil, err
		}
		rows := make(map[string]proto.Session, len(list))
		for _, row := range list {
			rows[row.SessionID] = row
		}
		return rows, ctx.Err()
	})
	if err != nil {
		return nil, err
	}
	request.indexes.Store(entry, index)
	return selectRows(index, want), nil
}

func selectRows(index map[string]proto.Session, want map[string]bool) []proto.Session {
	kept := make([]proto.Session, 0, len(want))
	for id := range want {
		if row, ok := index[id]; ok {
			kept = append(kept, row)
		}
	}
	return kept
}
