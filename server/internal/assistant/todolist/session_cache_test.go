package todolist

import (
	"context"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/devicelist"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestTodoListCacheRemoteSnapshot(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var cache SessionSnapshots
		now := time.Now()
		cache.machines.Store("server", devicelist.New[map[string]proto.Session](func() time.Time { return now }))
		var calls atomic.Int32
		gate := make(chan struct{})
		fetch := func(ctx context.Context, _ string) ([]proto.Session, map[string]bool, error) {
			calls.Add(1)
			select {
			case <-gate:
				return []proto.Session{{SessionID: "first"}, {SessionID: "second"}}, nil, nil
			case <-ctx.Done():
				return nil, nil, ctx.Err()
			}
		}
		read := func(id string) {
			rows := cache.Lists(WithRunDeadline(t.Context()), map[string]map[string]bool{"server": {id: true}}, fetch)["server"]
			if len(rows) != 1 || rows[0].SessionID != id {
				t.Errorf("read %s: %v", id, rows)
			}
		}
		go read("first")
		go read("second")
		synctest.Wait()
		if calls.Load() != 1 {
			t.Fatalf("concurrent reads made %d calls", calls.Load())
		}
		close(gate)
		synctest.Wait()
		read("first")
		if calls.Load() != 1 {
			t.Fatal("snapshot missed")
		}
		now = now.Add(4 * time.Second)
		read("first")
		cache.Invalidate("server")
		read("second")
		cache.Invalidate("")
		read("first")
		if calls.Load() != 4 {
			t.Fatalf("after invalidations and expiry: %d calls", calls.Load())
		}
	})
}

func TestTodoListCacheRemoteTimeout(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var cache SessionSnapshots
		var calls atomic.Int32
		fetch := func(ctx context.Context, machine string) ([]proto.Session, map[string]bool, error) {
			calls.Add(1)
			if machine == "slow" {
				<-ctx.Done()
				return nil, nil, ctx.Err()
			}
			return []proto.Session{{SessionID: "run"}}, nil, nil
		}
		want := map[string]map[string]bool{"slow": {"run": true}, "healthy": {"run": true}}
		start := time.Now()
		request := WithRunDeadline(t.Context())
		for range 2 {
			got := cache.Lists(request, want, fetch)
			if _, ok := got["slow"]; ok || len(got["healthy"]) != 1 {
				t.Fatalf("timeout affected healthy machine: %v", got)
			}
		}
		if time.Since(start) > todoRunReadTimeout || calls.Load() != 2 {
			t.Fatal("validation and rebuild exceeded the shared budget")
		}
		synctest.Wait()
		got := cache.Lists(WithRunDeadline(t.Context()), want, func(context.Context, string) ([]proto.Session, map[string]bool, error) {
			return []proto.Session{{SessionID: "run"}}, nil, nil
		})
		if len(got["slow"]) != 1 {
			t.Fatal("failure survived recovery")
		}
	})
}
