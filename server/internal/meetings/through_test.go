package meetings

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/meetingwire"
)

// A provider's own route's join (JoinThrough: Feishu's, kept for the apps that know only it) holds the assistant as a
// join now does: asked through the gate with the provider's account and generation and the join id it must take, its
// answer kept; busy, nothing asked, while another meeting holds the assistant, either way round; let go once the
// provider holds nothing for it; never asked while the provider is not in the build, off, or its revocation pending.
func TestJoinThroughHoldsTheAssistantForAProvidersOwnJoin(t *testing.T) {
	r := newRig(t)
	other := newFakeProvider()
	other.id = "other"
	r.host.mu.Lock()
	r.host.providers = []meetingwire.Provider{r.p, other}
	r.host.mu.Unlock()
	ctx := context.Background()

	var mu sync.Mutex
	var asked []meetingwire.JoinOrder
	ask := func(_ context.Context, order meetingwire.JoinOrder) (meetingwire.MeetingJoin, error) {
		mu.Lock()
		asked = append(asked, order)
		mu.Unlock()
		r.p.set(func(p *fakeProvider) { p.holds[order.JoinID] = meetingwire.HoldWaiting })
		return meetingwire.MeetingJoin{Provider: "fake", JoinID: order.JoinID, State: meetingwire.MeetingJoinStateWaiting,
			GiveUpAt: base.Add(2 * time.Hour)}, nil
	}
	times := func() int {
		mu.Lock()
		defer mu.Unlock()
		return len(asked)
	}

	busy, err := r.svc.JoinThrough(ctx, "fake", meetingwire.JoinOrder{Meeting: "111111111", Event: "ev-1"}, ask)
	if err != nil || busy || times() != 1 {
		t.Fatalf("JoinThrough = busy %v, %v (asked %d times)", busy, err, times())
	}
	order := asked[0]
	if order.Account != "acct-1" || order.Gen != r.p.Binding().Gen || order.JoinID == "" || order.Meeting != "111111111" {
		t.Fatalf("asked %+v", order)
	}
	h := r.svc.kept().holder
	if h == nil || h.Join != order.JoinID || h.State != holdWaiting || h.Inst.Event != "ev-1" {
		t.Fatalf("the hold after the answer: %+v", h)
	}

	// Its wait holds the assistant: a join now elsewhere, and another of its own, are told it is busy.
	if j, err := r.svc.Join(ctx, meetingwire.MeetingJoinRequest{Provider: "other", Input: "222222222"}); err != nil ||
		j.State != meetingwire.MeetingJoinStateFailed || j.Reason != "busy" || len(other.joined()) != 0 {
		t.Fatalf("a join now while the provider's own join waits: %+v %v", j, err)
	}
	if busy, err := r.svc.JoinThrough(ctx, "fake", meetingwire.JoinOrder{Meeting: "333333333"}, ask); err != nil || !busy || times() != 1 {
		t.Fatalf("a second one while the first waits = busy %v, %v (asked %d times)", busy, err, times())
	}

	// The provider let the wait go: the next one is asked.
	r.p.set(func(p *fakeProvider) { p.holds[order.JoinID] = meetingwire.HoldNone })
	if busy, err := r.svc.JoinThrough(ctx, "fake", meetingwire.JoinOrder{Meeting: "333333333"}, ask); err != nil || busy || times() != 2 {
		t.Fatalf("once the first let go = busy %v, %v (asked %d times)", busy, err, times())
	}

	// The other way round: in a meeting elsewhere, the provider's own join is busy.
	r.p.set(func(p *fakeProvider) { p.holds[asked[1].JoinID] = meetingwire.HoldNone })
	if j, err := r.svc.Join(ctx, meetingwire.MeetingJoinRequest{Provider: "other", Input: "222222222"}); err != nil ||
		j.State != meetingwire.MeetingJoinStateJoined {
		t.Fatalf("a join now once free: %+v %v", j, err)
	}
	if busy, err := r.svc.JoinThrough(ctx, "fake", meetingwire.JoinOrder{Meeting: "444444444"}, ask); err != nil || !busy || times() != 2 {
		t.Fatalf("while in a meeting elsewhere = busy %v, %v (asked %d times)", busy, err, times())
	}

	// Never asked: a provider not in the build, or one whose revocation is pending.
	if _, err := r.svc.JoinThrough(ctx, "nope", meetingwire.JoinOrder{Meeting: "444444444"}, ask); !errors.Is(err, meetingwire.ErrNotFound) {
		t.Fatalf("a provider not in the build: %v", err)
	}
	r.svc.mu.Lock()
	r.svc.pending["fake"] = &revoking{retry: base.Add(time.Hour)}
	r.svc.mu.Unlock()
	other.set(func(p *fakeProvider) {
		for id := range p.holds {
			p.holds[id] = meetingwire.HoldNone
		}
	})
	if _, err := r.svc.JoinThrough(ctx, "fake", meetingwire.JoinOrder{Meeting: "444444444"}, ask); !errors.Is(err, meetingwire.ErrNotReady) || times() != 2 {
		t.Fatalf("with its revocation pending: %v (asked %d times)", err, times())
	}
}

// The ask's own error is the answer, and the hold it took goes once the provider says it holds nothing.
func TestJoinThroughLetsTheHoldGoAfterAFailedAsk(t *testing.T) {
	r := newRig(t)
	ctx := context.Background()
	bad := errors.New("the number is not one")
	_, err := r.svc.JoinThrough(ctx, "fake", meetingwire.JoinOrder{Meeting: "111111111"},
		func(context.Context, meetingwire.JoinOrder) (meetingwire.MeetingJoin, error) {
			return meetingwire.MeetingJoin{}, bad
		})
	if !errors.Is(err, bad) {
		t.Fatalf("JoinThrough = %v, want the ask's error", err)
	}
	r.at(base)
	if h := r.svc.kept().holder; h != nil {
		t.Fatalf("the hold after a failed ask and a sweep: %+v", h)
	}
	if j, err := r.svc.Join(ctx, meetingwire.MeetingJoinRequest{Provider: "fake", Input: "222222222"}); err != nil ||
		j.State != meetingwire.MeetingJoinStateJoined {
		t.Fatalf("a join now after it: %+v %v", j, err)
	}
}

// Joins now through a provider's own route (JoinThrough), joins now at two providers and a sweep handing over a due
// booking and a due occurrence of a series, all at once, hold one meeting: one provider join is asked, never two at a
// time, and one hold is kept.
func TestJoinsAndASweepAtOnceHoldOneMeeting(t *testing.T) {
	r := newRig(t)
	other := newFakeProvider()
	other.id = "other"
	r.host.mu.Lock()
	r.host.providers = []meetingwire.Provider{r.p, other}
	r.host.mu.Unlock()

	t0 := base.Add(time.Hour)
	r.setCalendar(
		occ("ev-once", "", "Once Sync", t0, time.Hour, "111111111"),
		occ("ev-ser-1", "ser-1", "Daily Standup", t0.Add(time.Minute), 30*time.Minute, "222222222"),
	)
	r.book(t, meetingwire.MeetingBookingRequest{Provider: "fake", EventID: "ev-once", Repeat: meetingwire.MeetingBookingRepeatOnce})
	r.book(t, meetingwire.MeetingBookingRequest{Provider: "fake", EventID: "ev-ser-1", Repeat: meetingwire.MeetingBookingRepeatSeries})

	// Both bookings are due.
	r.clock.set(t0.Add(-4 * time.Minute))

	var (
		activeJoins atomic.Int32
		maxActive   atomic.Int32
		throughWins atomic.Int32
		newWins     atomic.Int32
		wg          sync.WaitGroup
		startGate   = make(chan struct{})
	)
	recordConcurrency := func() func() {
		cur := activeJoins.Add(1)
		for {
			prev := maxActive.Load()
			if cur <= prev || maxActive.CompareAndSwap(prev, cur) {
				break
			}
		}
		return func() { activeJoins.Add(-1) }
	}

	wg.Add(1)
	go func() {
		defer wg.Done()
		<-startGate
		r.svc.Sweep(t.Context())
	}()

	// Two joins through a provider's own route (the Feishu-only route's).
	for _, m := range []string{"333333333", "444444444"} {
		wg.Add(1)
		go func(no string) {
			defer wg.Done()
			<-startGate
			busy, err := r.svc.JoinThrough(t.Context(), "fake", meetingwire.JoinOrder{Meeting: no},
				func(_ context.Context, order meetingwire.JoinOrder) (meetingwire.MeetingJoin, error) {
					done := recordConcurrency()
					defer done()
					r.p.set(func(p *fakeProvider) { p.holds[order.JoinID] = meetingwire.HoldInMeeting })
					return meetingwire.MeetingJoin{Provider: "fake", JoinID: order.JoinID, State: meetingwire.MeetingJoinStateJoined}, nil
				})
			if err == nil && !busy {
				throughWins.Add(1)
			}
		}(m)
	}

	// Two joins now, one at each provider.
	for _, req := range []meetingwire.MeetingJoinRequest{
		{Provider: "fake", Input: "555555555"},
		{Provider: "other", Input: "666666666"},
	} {
		wg.Add(1)
		go func(req meetingwire.MeetingJoinRequest) {
			defer wg.Done()
			<-startGate
			j, err := r.svc.Join(t.Context(), req)
			if err == nil && (j.State == meetingwire.MeetingJoinStateJoined || j.State == meetingwire.MeetingJoinStateWaiting) {
				newWins.Add(1)
			}
		}(req)
	}

	close(startGate)
	wg.Wait()

	if maxActive.Load() > 1 {
		t.Fatalf("%d joins were asked at a time", maxActive.Load())
	}
	fakeJoins := len(r.p.joined())
	otherJoins := len(other.joined())
	totalWins := int(throughWins.Load()) + fakeJoins + otherJoins
	if totalWins != 1 {
		t.Fatalf("one meeting at a time: through %d, fake joins %d, other joins %d, joins now %d; want one in all",
			throughWins.Load(), fakeJoins, otherJoins, newWins.Load())
	}
	if r.svc.kept().holder == nil {
		t.Fatal("nothing holds the assistant")
	}
}
