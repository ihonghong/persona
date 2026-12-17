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

// While a revocation that could not be kept is pending, only it drops what it revokes, paced (loadBackoff): no sweep
// lets the revoked hold go itself or drops a notice of the revoked generation, so settings that cannot be written are
// tried once a retry, not once a sweep, and nobody is told. Once they can be written, the revocation drops both.
func TestAPendingRevocationAloneDropsWhatItRevokes(t *testing.T) {
	for _, tc := range []struct {
		name   string
		notice bool
	}{
		{"a revoked hold", false},
		{"a revoked hold and a notice", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newRig(t)
			host := &countingHost{fakeHost: r.host}
			svc := r.over(host)
			a := base.Add(time.Hour)
			b := a.Add(10 * time.Minute)
			r.setCalendar(occ("a", "", "Alpha", a, time.Hour, "111111111"), occ("b", "", "Beta", b, time.Hour, "222222222"))
			r.book(t, meetingwire.MeetingBookingRequest{Provider: "fake", EventID: "a"})
			r.at(a.Add(-4 * time.Minute)) // Alpha handed over: the assistant is in it
			if tc.notice {
				tp := &tellRefused{fakeProvider: r.p}
				tp.refuse.Store(true)
				r.host.mu.Lock()
				r.host.providers = []meetingwire.Provider{tp}
				r.host.mu.Unlock()
				r.book(t, meetingwire.MeetingBookingRequest{Provider: "fake", EventID: "b"})
				r.at(b.Add(-4 * time.Minute)) // Beta is skipped behind Alpha: the owner is to be told, which fails now
				tp.refuse.Store(false)
				if n := len(svc.kept().outbox); n != 1 {
					t.Fatalf("%d notices kept, want the one that could not be told", n)
				}
			}
			if svc.kept().holder == nil {
				t.Fatal("no hold to revoke")
			}

			r.p.set(func(p *fakeProvider) { p.state = meetingwire.BindingOff })
			r.p.set(func(p *fakeProvider) { p.state = meetingwire.BindingReady }) // on again: what was made before is revoked
			host.set(func(h *countingHost) { h.failAll = true })
			t0 := b.Add(-3 * time.Minute)
			r.clock.set(t0)
			if err := svc.revoke(context.Background(), "fake"); err == nil {
				t.Fatal("the revocation was kept with the settings unwritable")
			}
			writes := host.count()
			for step := 5 * time.Second; step <= 90*time.Second; step += 5 * time.Second {
				r.at(t0.Add(step))
			}
			if n := host.count() - writes; n != 3 {
				t.Fatalf("%d writes over 90s of sweeps with the revocation pending, want 3 (one each 30s retry)", n)
			}
			if h := svc.kept().holder; h == nil {
				t.Fatal("the revoked hold was let go while its revocation could not be kept")
			}

			host.set(func(h *countingHost) { h.failAll = false })
			r.at(t0.Add(120 * time.Second))
			st := svc.kept()
			if st.holder != nil || len(st.outbox) != 0 || len(st.bookings) != 0 {
				t.Fatalf("after the revocation was kept: hold %+v, %d notices, %d bookings", st.holder, len(st.outbox), len(st.bookings))
			}
			if told := r.p.notices(); len(told) != 0 {
				t.Fatalf("the owner was told %q", told)
			}
		})
	}
}

// tellRefused is the fake provider whose word to the owner fails while refuse is set.
type tellRefused struct {
	*fakeProvider
	refuse atomic.Bool
}

func (p *tellRefused) TellOwner(ctx context.Context, account, text, key string) error {
	if p.refuse.Load() {
		return errors.New("the owner cannot be told now")
	}
	return p.fakeProvider.TellOwner(ctx, account, text, key)
}

// A join now that finds the assistant held by a revoked hold whose revocation is pending (it could not be written) leaves
// that hold to the revocation: it is told the assistant is busy and writes nothing, rather than letting the hold go
// itself on every call, around the revocation's backoff.
func TestAJoinNowLeavesAPendingRevocationsHoldToIt(t *testing.T) {
	r := newRig(t)
	other := newFakeProvider()
	other.id = "other"
	r.host.mu.Lock()
	r.host.providers = []meetingwire.Provider{r.p, other}
	r.host.mu.Unlock()

	host := &countingHost{fakeHost: r.host}
	svc := r.over(host)

	start := base.Add(time.Hour)
	r.setCalendar(occ("ev-a", "", "Alpha", start, time.Hour, "111111111"))
	r.book(t, meetingwire.MeetingBookingRequest{Provider: "fake", EventID: "ev-a"})
	r.at(start.Add(-4 * time.Minute)) // Alpha is handed over: it holds the assistant
	if svc.kept().holder == nil {
		t.Fatal("Alpha does not hold the assistant")
	}

	// Joining at the fake provider is switched off and on again (another generation), and the revocation cannot be
	// written: it stays pending.
	r.p.set(func(p *fakeProvider) { p.state = meetingwire.BindingOff })
	r.p.set(func(p *fakeProvider) { p.state = meetingwire.BindingReady })
	host.set(func(h *countingHost) { h.failAll = true })
	t0 := start.Add(-3 * time.Minute)
	r.clock.set(t0)
	if err := svc.revoke(t.Context(), "fake"); err == nil {
		t.Fatal("the revocation was written")
	}
	writesAfterRevoke := host.count()

	// Five joins now at the other provider, within the revocation's backoff.
	for i := range 5 {
		r.clock.set(t0.Add(time.Duration(i+1) * time.Second))
		j, err := svc.Join(t.Context(), meetingwire.MeetingJoinRequest{Provider: "other", Input: "999999999"})
		if err != nil || j.State != meetingwire.MeetingJoinStateFailed || j.Reason != "busy" {
			t.Fatalf("a join now while the revoked hold waits for its revocation = %+v, %v; want busy", j, err)
		}
	}
	if len(other.joined()) != 0 {
		t.Fatalf("the other provider was asked to join %d times", len(other.joined()))
	}
	extraWrites := host.count() - writesAfterRevoke
	if extraWrites > 0 {
		t.Fatalf("joins now wrote %d times while the revocation was pending, want none", extraWrites)
	}
}

// A revocation that cannot be written stays pending, and until its backoff is over neither a provider's own join, a
// join now nor a sweep writes anything or asks a provider: every join is answered busy. Once the settings can be
// written and the backoff is over, the revoked hold goes, and joins at either provider racing a booking that falls due
// and a sweep get the assistant into one meeting.
func TestJoinsAndSweepsDuringAPendingRevocationWriteNothingThenJoinOneMeeting(t *testing.T) {
	r := newRig(t)
	other := newFakeProvider()
	other.id = "other"
	r.host.mu.Lock()
	r.host.providers = []meetingwire.Provider{r.p, other}
	r.host.mu.Unlock()

	host := &countingHost{fakeHost: r.host}
	svc := r.over(host)

	start := base.Add(time.Hour)
	r.setCalendar(
		occ("ev-ser-1", "ser-1", "Daily Standup", start, 30*time.Minute, "111111111"),
		occ("ev-ser-2", "ser-1", "Daily Standup", start.Add(24*time.Hour), 30*time.Minute, "111111111"),
	)
	r.book(t, meetingwire.MeetingBookingRequest{
		Provider: "fake",
		EventID:  "ev-ser-1",
		Repeat:   meetingwire.MeetingBookingRepeatSeries,
	})

	// The series' first occurrence is handed over on "fake".
	r.at(start.Add(-4 * time.Minute))
	if svc.kept().holder == nil || svc.kept().holder.Provider != "fake" {
		t.Fatalf("expected active series hold on fake, got %+v", svc.kept().holder)
	}

	// "fake" is switched off and on again (a new generation) while the settings cannot be written: the revocation
	// stays pending.
	r.p.set(func(p *fakeProvider) { p.state = meetingwire.BindingOff })
	r.p.set(func(p *fakeProvider) { p.state = meetingwire.BindingReady })
	host.set(func(h *countingHost) { h.failAll = true })
	t0 := start.Add(-3 * time.Minute)
	r.clock.set(t0)
	if err := svc.revoke(t.Context(), "fake"); err == nil {
		t.Fatal("expected revoke write to fail")
	}
	writesAfterRevoke := host.count()

	// Within the revocation's backoff, a provider's own join, a join now and a sweep at once.
	r.clock.set(t0.Add(10 * time.Second))
	gate1 := make(chan struct{})
	var wg1 sync.WaitGroup
	var askedDuringBackoff atomic.Int32

	wg1.Add(3)
	go func() {
		defer wg1.Done()
		<-gate1
		busy, err := svc.JoinThrough(t.Context(), "other", meetingwire.JoinOrder{Meeting: "333333333"},
			func(_ context.Context, order meetingwire.JoinOrder) (meetingwire.MeetingJoin, error) {
				askedDuringBackoff.Add(1)
				return meetingwire.MeetingJoin{Provider: "other", JoinID: order.JoinID, State: meetingwire.MeetingJoinStateJoined}, nil
			})
		if err != nil || !busy {
			t.Errorf("JoinThrough during pending revocation backoff = busy:%v err:%v, want busy=true err=nil", busy, err)
		}
	}()
	go func() {
		defer wg1.Done()
		<-gate1
		j, err := svc.Join(t.Context(), meetingwire.MeetingJoinRequest{Provider: "other", Input: "444444444"})
		if err != nil || j.State != meetingwire.MeetingJoinStateFailed || j.Reason != "busy" {
			t.Errorf("Join during pending revocation backoff = %+v %v, want busy", j, err)
		}
	}()
	go func() {
		defer wg1.Done()
		<-gate1
		svc.Sweep(t.Context())
	}()
	close(gate1)
	wg1.Wait()

	if got := host.count() - writesAfterRevoke; got != 0 {
		t.Fatalf("extra PutSetting writes during 30s pending revocation backoff = %d, want 0", got)
	}
	if askedDuringBackoff.Load() != 0 || len(other.joined()) != 0 {
		t.Fatalf("provider was asked during pending revocation: through=%d join=%d", askedDuringBackoff.Load(), len(other.joined()))
	}

	// The settings can be written again and the backoff is over: the next sweep finishes the revocation.
	host.set(func(h *countingHost) { h.failAll = false })
	t1 := t0.Add(35 * time.Second)
	r.clock.set(t1)
	svc.Sweep(t.Context())
	if svc.kept().holder != nil {
		t.Fatalf("expected revoked hold to be released once backoff elapsed and store recovered, got %+v", svc.kept().holder)
	}

	// A meeting booked on "other" falls due while a provider's own join and joins now at both providers race a sweep.
	otherStart := t1.Add(3 * time.Minute)
	if _, err := svc.Book(t.Context(), OwnerBooking(meetingwire.MeetingBookingRequest{
		Provider: "other",
		Input:    "555555555",
		Start:    otherStart,
	})); err != nil {
		t.Fatalf("book on other: %v", err)
	}

	var (
		activeNow atomic.Int32
		maxActive atomic.Int32
		wins      atomic.Int32
		wg2       sync.WaitGroup
		gate2     = make(chan struct{})
	)
	track := func() func() {
		cur := activeNow.Add(1)
		for {
			prev := maxActive.Load()
			if cur <= prev || maxActive.CompareAndSwap(prev, cur) {
				break
			}
		}
		return func() { activeNow.Add(-1) }
	}

	wg2.Add(4)
	go func() {
		defer wg2.Done()
		<-gate2
		svc.Sweep(t.Context())
	}()
	go func() {
		defer wg2.Done()
		<-gate2
		busy, err := svc.JoinThrough(t.Context(), "other", meetingwire.JoinOrder{Meeting: "666666666"},
			func(_ context.Context, order meetingwire.JoinOrder) (meetingwire.MeetingJoin, error) {
				done := track()
				defer done()
				other.set(func(p *fakeProvider) { p.holds[order.JoinID] = meetingwire.HoldInMeeting })
				return meetingwire.MeetingJoin{Provider: "other", JoinID: order.JoinID, State: meetingwire.MeetingJoinStateJoined}, nil
			})
		if err == nil && !busy {
			wins.Add(1)
		}
	}()
	go func() {
		defer wg2.Done()
		<-gate2
		j, err := svc.Join(t.Context(), meetingwire.MeetingJoinRequest{Provider: "fake", Input: "777777777"})
		if err == nil && (j.State == meetingwire.MeetingJoinStateJoined || j.State == meetingwire.MeetingJoinStateWaiting) {
			wins.Add(1)
		}
	}()
	go func() {
		defer wg2.Done()
		<-gate2
		j, err := svc.Join(t.Context(), meetingwire.MeetingJoinRequest{Provider: "other", Input: "888888888"})
		if err == nil && (j.State == meetingwire.MeetingJoinStateJoined || j.State == meetingwire.MeetingJoinStateWaiting) {
			wins.Add(1)
		}
	}()
	close(gate2)
	wg2.Wait()

	if maxActive.Load() > 1 {
		t.Fatalf("concurrent active joins exceeded 1: maxActive=%d", maxActive.Load())
	}
	// "fake" joined the series' first occurrence before; a provider's own join is not a provider.Join.
	newFakeJoins := len(r.p.joined()) - 1
	otherJoins := len(other.joined())
	if newFakeJoins+otherJoins > 1 {
		t.Fatalf("multiple provider.Join calls after recovery: newFakeJoins=%d otherJoins=%d", newFakeJoins, otherJoins)
	}
	if svc.kept().holder == nil {
		t.Fatal("expected exactly one active holder after concurrent race")
	}
}
