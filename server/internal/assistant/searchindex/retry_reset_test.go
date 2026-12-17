package searchindex

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestRetryWaitResetsRefusalWhenSearchVersionChanges(t *testing.T) {
	var x searchIndex
	x.init()
	k := searchKey{machine: "server", session: "logical"}
	now := time.Date(2026, 12, 10, 9, 0, 0, 0, time.UTC)
	x.retry[k] = now.Add(time.Hour)
	x.refusal[k] = searchRefusal{version: 7, delay: time.Hour, key: "private_segment"}

	if wait, blocked := x.retryWait(k, 7, now); !blocked || wait != time.Hour {
		t.Fatalf("same version: wait=%s blocked=%v", wait, blocked)
	}
	if _, blocked := x.retryWait(k, 8, now); blocked {
		t.Fatal("a new search version kept the old refusal retry wait")
	}
	if _, ok := x.retry[k]; ok {
		t.Fatal("the version change left the retry deadline behind")
	}
	if _, ok := x.refusal[k]; ok {
		t.Fatal("the version change left the refusal backoff behind")
	}
}

func TestForgetRefusalsLeavesTransientRetries(t *testing.T) {
	c := &Component{}
	c.search.init()
	now := time.Now()
	permanent := searchKey{machine: "server", session: "retired"}
	transient := searchKey{machine: "server", session: "offline"}
	c.search.retry[permanent] = now.Add(time.Hour)
	c.search.refusal[permanent] = searchRefusal{version: 1, key: "retired"}
	c.search.retry[transient] = now.Add(time.Minute)

	c.ForgetRefusals()

	if _, ok := c.search.retry[permanent]; ok {
		t.Fatal("structural invalidation left the permanent retry deadline")
	}
	if _, ok := c.search.refusal[permanent]; ok {
		t.Fatal("structural invalidation left the refusal state")
	}
	if _, ok := c.search.retry[transient]; !ok {
		t.Fatal("structural invalidation cleared an unrelated transient retry")
	}
}

// A machine another manager owns stays refused however its conversations change and through logical changes: only a
// machine that is this manager's now ends its wait, keeping the refusal's backoff and log throttle for the next one.
func TestOwnershipRefusalWaitsForTheMachineToBeOurs(t *testing.T) {
	c := &Component{}
	c.search.init()
	now := time.Date(2026, 12, 10, 9, 0, 0, 0, time.UTC)
	moved := searchKey{machine: "laptop", session: "chat"}
	still := searchKey{machine: "desk", session: "chat"}
	retired := searchKey{machine: "server", session: "retired"}
	offline := searchKey{machine: "server", session: "offline"}
	logged := now.Add(-time.Minute)
	for _, k := range []searchKey{moved, still} {
		c.search.retry[k] = now.Add(time.Hour)
		c.search.refusal[k] = searchRefusal{version: 7, delay: time.Hour, key: "another_managers_machine", logged: logged}
	}
	c.search.retry[retired] = now.Add(time.Hour)
	c.search.refusal[retired] = searchRefusal{version: 1, delay: time.Hour, key: "retired"}
	c.search.retry[offline] = now.Add(time.Minute)

	if wait, blocked := c.search.retryWait(moved, 8, now); !blocked || wait != time.Hour {
		t.Fatalf("a new search version ended another manager's wait: wait=%s blocked=%v", wait, blocked)
	}
	c.ForgetRefusals() // a logical change
	if _, ok := c.search.refusal[moved]; !ok {
		t.Fatal("a logical change dropped a refusal about another manager's machine")
	}
	if _, ok := c.search.refusal[retired]; ok {
		t.Fatal("a logical change kept a retired segment's refusal")
	}

	var asked []string
	c.RetryOwnershipRefusals(func(machine string) bool {
		asked = append(asked, machine)
		return machine == "laptop"
	})
	if len(asked) != 2 {
		t.Fatalf("asked about %v, want the two refused machines", asked)
	}
	if _, blocked := c.search.retryWait(moved, 8, now); blocked {
		t.Fatal("a machine that is ours now still waits")
	}
	if r, ok := c.search.refusal[moved]; !ok || r.delay != time.Hour || !r.logged.Equal(logged) {
		t.Fatalf("the moved machine's backoff and log throttle were dropped: %+v %v", r, ok)
	}
	if _, blocked := c.search.retryWait(still, 8, now); !blocked {
		t.Fatal("a machine still another manager's stopped waiting")
	}
	if _, ok := c.search.retry[offline]; !ok {
		t.Fatal("an offline machine's wait ended")
	}
}

func TestSearchFetchPassesBackfillLimitAndLazyImages(t *testing.T) {
	base := platformtest.NewBase(t)
	var gotMethod string
	var gotParams map[string]any
	base.HandleCalls(func(_ context.Context, _, method string, params any) (any, error) {
		gotMethod = method
		if m, ok := params.(map[string]any); ok {
			gotParams = m
		}
		return searchPage{}, nil
	})
	c := New(&fakeHost{FakeBase: base})
	if _, err := c.searchFetch(context.Background(), "m1", "s1", 42); err != nil {
		t.Fatalf("searchFetch failed: %v", err)
	}
	if gotMethod != assistantwire.DeviceSessionItems {
		t.Fatalf("method = %q, want %q", gotMethod, assistantwire.DeviceSessionItems)
	}
	limit, _ := gotParams["limit"].(int)
	if limit < 200 || limit != searchPageLimit {
		t.Fatalf("limit = %v, want %d (>= 200 for backfill classification)", gotParams["limit"], searchPageLimit)
	}
	if gotParams["after_seq"] != 42 || gotParams["lazy_images"] != true {
		t.Fatalf("params = %#v, want after_seq=42 and lazy_images=true", gotParams)
	}
}

func TestSearchSweepTreatsMissingMachineAsPermanentBackoff(t *testing.T) {
	base := platformtest.NewBase(t)
	base.SetDevices(assistantwire.Device{ID: "server", Online: true})
	var inventoryCalls int
	base.HandleCalls(func(_ context.Context, target, method string, _ any) (any, error) {
		if target == assistantwire.DeviceAll && method == assistantwire.DeviceDevicesList {
			inventoryCalls++
			return map[string]any{
				"devices":  []assistantwire.Device{{ID: "server", Online: true}},
				"complete": true,
				"others":   []string{"pending-box"},
			}, nil
		}
		return nil, assistantwire.ErrNoDevice
	})
	var calls int
	h := &fakeHost{
		FakeBase: base,
		list: []proto.Session{
			{
				SessionID: "old-chat-1",
				MachineID: "deleted-box",
				UpdatedAt: time.Date(2026, 12, 10, 9, 0, 0, 0, time.UTC),
			},
			{
				SessionID: "old-chat-2",
				MachineID: "deleted-box",
				UpdatedAt: time.Date(2026, 12, 10, 8, 0, 0, 0, time.UTC),
			},
			{
				SessionID: "pending-chat",
				MachineID: "pending-box",
				UpdatedAt: time.Date(2026, 12, 10, 7, 0, 0, 0, time.UTC),
			},
			{
				SessionID: "known-chat",
				MachineID: "server",
				UpdatedAt: time.Date(2026, 12, 10, 6, 0, 0, 0, time.UTC),
			},
		},
	}
	c := New(h)
	c.search.store = emptyIndex{}
	c.search.fetch = func(_ context.Context, machine, _ string, _ int) (searchPage, error) {
		calls++
		return searchPage{}, fmt.Errorf("%w %q", assistantwire.ErrNoDevice, machine)
	}
	c.searchSweep(context.Background())
	if calls != 4 {
		t.Fatalf("calls = %d, want 4", calls)
	}
	if inventoryCalls != 1 {
		t.Fatalf("inventoryCalls = %d, want 1 (memoized per sweep)", inventoryCalls)
	}
	for _, sid := range []string{"old-chat-1", "old-chat-2"} {
		k := searchKey{machine: "deleted-box", session: sid}
		c.search.mu.Lock()
		r, ok := c.search.refusal[k]
		retryAt := c.search.retry[k]
		c.search.mu.Unlock()
		if !ok || r.key != assistantwire.CodeNoDevice || r.delay < 5*time.Minute || time.Until(retryAt) < 4*time.Minute {
			t.Fatalf("%s: expected permanent no_device backoff >= 5m, got refusal=%+v retry=%s ok=%v", sid, r, retryAt, ok)
		}
	}
	for _, k := range []searchKey{
		{machine: "pending-box", session: "pending-chat"},
		{machine: "server", session: "known-chat"},
	} {
		c.search.mu.Lock()
		_, refused := c.search.refusal[k]
		retryAt := c.search.retry[k]
		c.search.mu.Unlock()
		if refused {
			t.Fatalf("%+v: expected transient retry, got permanent refusal", k)
		}
		if d := time.Until(retryAt); d <= 0 || d > searchRetryAfter+time.Second {
			t.Fatalf("%+v: retry wait = %s, want <= %s", k, d, searchRetryAfter)
		}
	}

	// Re-adding a previously removed machine wakes its wait immediately on ownership refresh.
	c.RetryOwnershipRefusals(func(machine string) bool { return machine == "deleted-box" })
	c.search.mu.Lock()
	_, blocked := c.search.retry[searchKey{machine: "deleted-box", session: "old-chat-1"}]
	c.search.mu.Unlock()
	if blocked {
		t.Fatal("re-added machine still waited after RetryOwnershipRefusals")
	}
}

func TestSearchSweepKeepsBareNoDeviceTransientWhenInventoryIncomplete(t *testing.T) {
	base := platformtest.NewBase(t)
	base.HandleCalls(func(_ context.Context, target, method string, _ any) (any, error) {
		if target == assistantwire.DeviceAll && method == assistantwire.DeviceDevicesList {
			return map[string]any{
				"devices":  []assistantwire.Device{},
				"complete": false,
				"others":   []string{},
			}, nil
		}
		return nil, assistantwire.ErrNoDevice
	})
	h := &fakeHost{
		FakeBase: base,
		list: []proto.Session{{
			SessionID: "warming-chat",
			MachineID: "new-box",
			UpdatedAt: time.Date(2026, 12, 10, 9, 0, 0, 0, time.UTC),
		}},
	}
	c := New(h)
	c.search.store = emptyIndex{}
	c.search.fetch = func(_ context.Context, machine, _ string, _ int) (searchPage, error) {
		return searchPage{}, fmt.Errorf("%w %q", assistantwire.ErrNoDevice, machine)
	}
	c.searchSweep(context.Background())
	k := searchKey{machine: "new-box", session: "warming-chat"}
	c.search.mu.Lock()
	_, refused := c.search.refusal[k]
	retryAt := c.search.retry[k]
	c.search.mu.Unlock()
	if refused {
		t.Fatal("incomplete inventory turned bare no_device into permanent refusal")
	}
	if d := time.Until(retryAt); d <= 0 || d > searchRetryAfter+time.Second {
		t.Fatalf("retry wait = %s, want transient <= %s", d, searchRetryAfter)
	}
}

func TestSearchSweepPreservesOtherManagerRefusalWithoutInventoryCall(t *testing.T) {
	base := platformtest.NewBase(t)
	var inventoryCalls int
	base.HandleCalls(func(_ context.Context, target, method string, _ any) (any, error) {
		if target == assistantwire.DeviceAll && method == assistantwire.DeviceDevicesList {
			inventoryCalls++
			return map[string]any{"devices": []assistantwire.Device{}, "complete": true, "others": []string{}}, nil
		}
		return nil, assistantwire.ErrNoDevice
	})
	h := &fakeHost{
		FakeBase: base,
		list: []proto.Session{{
			SessionID: "shared-chat",
			MachineID: "peer-box",
			UpdatedAt: time.Date(2026, 12, 10, 9, 0, 0, 0, time.UTC),
		}},
	}
	c := New(h)
	c.search.store = emptyIndex{}
	c.search.fetch = func(_ context.Context, _, _ string, _ int) (searchPage, error) {
		return searchPage{}, fmt.Errorf("read: %w", otherManagersMachine{})
	}
	c.searchSweep(context.Background())
	if inventoryCalls != 0 {
		t.Fatalf("inventoryCalls = %d, want 0 for explicit other-manager refusal", inventoryCalls)
	}
	k := searchKey{machine: "peer-box", session: "shared-chat"}
	c.search.mu.Lock()
	r, ok := c.search.refusal[k]
	c.search.mu.Unlock()
	if !ok || r.key != devicewire.RefusalOtherManager {
		t.Fatalf("refusal = %+v (ok=%v), want key %q", r, ok, devicewire.RefusalOtherManager)
	}
}
