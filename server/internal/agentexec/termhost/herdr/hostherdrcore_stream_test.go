package herdr

import (
	"context"
	"testing"
	"time"
)

func watchHerdrCore(t *testing.T, h *CoreHost) (<-chan error, context.CancelFunc) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	started := make(chan struct{}, 1)
	done := make(chan error, 1)
	go func() { done <- h.Watch(ctx, nil, func(bool) { started <- struct{}{} }) }()
	select {
	case <-started:
	case err := <-done:
		t.Fatalf("watch failed to start: %v", err)
	case <-time.After(5 * time.Second):
		t.Fatal("watch did not start")
	}
	return done, cancel
}

func TestHerdrCoreObserveCapabilityFollowsConnection(t *testing.T) {
	hc := newFakeHC(t)
	h := hcHost(hc)
	support := func(map[string]any) any {
		return map[string]any{"features": []string{"framed", "attach", "resize_notifications"}}
	}
	hc.handle("hello", support)
	assertChecks := func(wantPlain bool, wantHellos int) {
		t.Helper()
		for range 3 {
			if plain := h.PlainScreen(); plain != wantPlain {
				t.Fatalf("PlainScreen = %v, want %v", plain, wantPlain)
			}
			if observe := h.CanObserve(); observe == wantPlain {
				t.Fatalf("CanObserve = %v, want %v", observe, !wantPlain)
			}
		}
		if calls := len(hc.trace("hello")); calls != wantHellos {
			t.Fatalf("hello calls = %d, want %d", calls, wantHellos)
		}
	}

	done, _ := watchHerdrCore(t, h)
	assertChecks(false, 1)
	hc.mu.Lock()
	for _, c := range hc.subs {
		_ = c.Close()
	}
	hc.subs = nil
	hc.mu.Unlock()
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("watch ended without a transport error")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("watch did not notice the disconnect")
	}
	assertChecks(true, 1)

	hc.handle("hello", func(map[string]any) any {
		return map[string]any{"features": []string{"framed", "attach"}}
	})
	done, cancel := watchHerdrCore(t, h)
	assertChecks(true, 2)
	cancel()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("watch did not stop on cancellation")
	}

	hc.handle("hello", support)
	watchHerdrCore(t, h)
	assertChecks(false, 3)
}

func TestHerdrCoreObserveCapabilityBeforeWatch(t *testing.T) {
	hc := newFakeHC(t)
	hc.handle("hello", func(map[string]any) any {
		return map[string]any{"features": []string{"framed", "attach", "resize_notifications"}}
	})
	h := hcHost(hc)
	if got := h.PlainScreen(); !got {
		t.Errorf("PlainScreen = %v without a watch connection, want plain fallback", got)
	}
	if calls := len(hc.trace("hello")); calls != 0 {
		t.Errorf("a capability check made %d hello calls without a watch connection", calls)
	}
}
