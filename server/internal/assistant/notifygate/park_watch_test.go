package notifygate

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistantwire"
)

// parkHitStore is the gate's narrow park-watch read for tests. It embeds the in-memory platform store so it also
// satisfies the full platform.Store the Host carries.
type parkHitStore struct {
	*platformtest.MemStore
	hit    bool
	err    error
	gotM   string
	gotS   string
	gotAge time.Duration
	calls  int
}

func newParkHitStore(hit bool) *parkHitStore {
	return &parkHitStore{MemStore: &platformtest.MemStore{}, hit: hit}
}

func (s *parkHitStore) RecentParkWatchHit(_ context.Context, machine, session string, _ time.Time, maxAge time.Duration) (bool, error) {
	s.calls++
	s.gotM, s.gotS, s.gotAge = machine, session, maxAge
	return s.hit, s.err
}

func TestClassifyParkWatchHitRingsAsSubscribed(t *testing.T) {
	ctx := context.Background()
	now := time.Now().UTC()
	h := newFakeHost(t)
	store := newParkHitStore(true)
	h.SetStore(store)
	g := h.gate()

	d := g.Classify(ctx, "n37-012-073", "main-chat", "", "", "notify_user", now)
	if d.GateClass != assistantwire.PushGateSubscribed || d.CardSource != testScheduledCard {
		t.Fatalf("park watch hit: Classify = %+v, want subscribed/%s", d, testScheduledCard)
	}
	if store.calls != 1 || store.gotM != "n37-012-073" || store.gotS != "main-chat" || store.gotAge != parkWatchHitWindow {
		t.Fatalf("store call = %d %q/%q age %s; want one scoped read", store.calls, store.gotM, store.gotS, store.gotAge)
	}
}

// A park-watch hit must not promote an internal non-owner caller (Inbox twin / background supervisor).
func TestClassifyParkWatchHitSkipsInternalCaller(t *testing.T) {
	ctx := context.Background()
	h := newFakeHost(t)
	h.inbox["twin-chat"] = true
	store := newParkHitStore(true)
	h.SetStore(store)
	g := h.gate()

	if d := g.Classify(ctx, "box", "twin-chat", "", "", "notify_user", time.Now()); d.GateClass != assistantwire.PushGateSilent {
		t.Fatalf("inbox twin: Classify = %s, want silent", d.GateClass)
	}
	if store.calls != 0 {
		t.Fatalf("internal caller must not query park-watch authority, got %d calls", store.calls)
	}
}

func TestClassifyParkWatchMissStaysSilent(t *testing.T) {
	ctx := context.Background()
	h := newFakeHost(t)
	h.SetStore(newParkHitStore(false))
	g := h.gate()

	d := g.Classify(ctx, "box", "ordinary-chat", "", "", "notify_user", time.Now())
	if d.GateClass != assistantwire.PushGateSilent || d.HeldReason != assistantwire.PushHeldDecisionGate {
		t.Fatalf("miss: Classify = %+v, want silent decision gate", d)
	}
}

// A store outage fails closed: never promote an unverified notice, but do not crash the tool.
func TestClassifyParkWatchStoreErrorFailsClosed(t *testing.T) {
	ctx := context.Background()
	h := newFakeHost(t)
	h.SetStore(&parkHitStore{MemStore: &platformtest.MemStore{}, err: errors.New("db down")})
	g := h.gate()

	d := g.Classify(ctx, "box", "chat", "", "", "notify_user", time.Now())
	if d.GateClass != assistantwire.PushGateSilent {
		t.Fatalf("store error: Classify = %s, want silent", d.GateClass)
	}
}

// Without a park-watch store (unit tests on a bare Service) the gate keeps its old behavior.
func TestClassifyParkWatchWithoutStore(t *testing.T) {
	ctx := context.Background()
	h := newFakeHost(t) // NewBase installs an in-memory platform.Store that does not implement the port.
	g := h.gate()

	d := g.Classify(ctx, "box", "chat", "", "", "notify_user", time.Now())
	if d.GateClass != assistantwire.PushGateSilent {
		t.Fatalf("no port: Classify = %s, want silent", d.GateClass)
	}
}
