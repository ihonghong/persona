package meetings

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/meetingwire"
)

// A join now is never let go while it is asked, a revocation that keeps failing never spins the loop, and a sweep stops
// inside a step at a failed write.

// pausedJoin is a provider whose first join waits, once asked, until released, and that does not know that join
// meanwhile (Holds says none): as a provider that learns its join only from its own answer.
type pausedJoin struct {
	*fakeProvider
	once           sync.Once
	asked, release chan struct{}
}

func newPausedJoin(p *fakeProvider) *pausedJoin {
	return &pausedJoin{fakeProvider: p, asked: make(chan struct{}), release: make(chan struct{})}
}

func (p *pausedJoin) Join(ctx context.Context, order meetingwire.JoinOrder) (meetingwire.MeetingJoin, error) {
	first := false
	p.once.Do(func() { first = true })
	if first {
		close(p.asked)
		<-p.release
	}
	return p.fakeProvider.Join(ctx, order)
}

// joinNowAsked starts a join now at the paused provider and answers once it is being asked, with a func that releases
// it and answers what it answered.
func joinNowAsked(t *testing.T, r *rig, p *pausedJoin) func() meetingwire.MeetingJoin {
	t.Helper()
	type answer struct {
		j   meetingwire.MeetingJoin
		err error
	}
	done := make(chan answer, 1)
	go func() {
		j, err := r.svc.Join(t.Context(), meetingwire.MeetingJoinRequest{Provider: "fake", Input: "111111111"})
		done <- answer{j, err}
	}()
	<-p.asked
	return func() meetingwire.MeetingJoin {
		close(p.release)
		a := <-done
		if a.err != nil || a.j.State != meetingwire.MeetingJoinStateJoined {
			t.Fatalf("the join now: %+v %v", a.j, a.err)
		}
		return a.j
	}
}

// withOther puts a second provider beside the rig's (paused) one.
func withOther(r *rig, p meetingwire.Provider) *fakeProvider {
	other := newFakeProvider()
	other.id = "other"
	r.host.mu.Lock()
	r.host.providers = []meetingwire.Provider{p, other}
	r.host.mu.Unlock()
	return other
}

// While the owner's join now is asked (its provider does not know it before it answers), its hold is never let go:
// a second join now anywhere is told the assistant is busy, and a sweep hands nothing over; the assistant is never in
// two meetings.
func TestAJoinNowBeingAskedIsNeverLetGo(t *testing.T) {
	t.Run("a second join now is busy", func(t *testing.T) {
		r := newRig(t)
		p := newPausedJoin(r.p)
		other := withOther(r, p)
		finish := joinNowAsked(t, r, p)
		j, err := r.svc.Join(t.Context(), meetingwire.MeetingJoinRequest{Provider: "other", Input: "222222222"})
		if err != nil {
			t.Fatal(err)
		}
		first := finish()
		if j.State != meetingwire.MeetingJoinStateFailed || j.Reason != "busy" || len(other.joined()) != 0 {
			t.Fatalf("a join now went ahead while another was asked: %+v, joins elsewhere %+v", j, other.joined())
		}
		if h := r.svc.kept().holder; h == nil || h.Join != first.JoinID || h.State != holdJoined {
			t.Fatalf("the hold is not the join now that was asked: %+v", h)
		}
	})
	t.Run("a sweep hands nothing over", func(t *testing.T) {
		r := newRig(t)
		p := newPausedJoin(r.p)
		other := withOther(r, p)
		start := base.Add(time.Hour)
		r.book(t, meetingwire.MeetingBookingRequest{Provider: "other", Input: "222222222", Start: start})
		r.clock.set(start.Add(-4 * time.Minute)) // the booking at the other provider is due
		finish := joinNowAsked(t, r, p)
		r.svc.Sweep(t.Context())
		first := finish()
		if len(other.joined()) != 0 {
			t.Fatalf("a sweep handed a booking over while a join now was asked: %+v", other.joined())
		}
		if h := r.svc.kept().holder; h == nil || h.Join != first.JoinID {
			t.Fatalf("the hold is not the join now that was asked: %+v", h)
		}
	})
}

// A join now whose ask ended without its answer kept (its write failed, then a restart) is asked where it is at once:
// nothing is asking it any more, whenever it began (a guess by its age would keep it, and the assistant, waiting).
func TestAJoinNowWhoseAnswerWasNeverKeptIsAskedWhereItIsAtOnce(t *testing.T) {
	r := newRig(t)
	other := withOther(r, r.p)
	host := &countingHost{fakeHost: r.host}
	r.over(host)
	host.set(func(h *countingHost) { h.failAt = h.puts + 2 }) // the hold is kept, its answer is not
	j, err := r.svc.Join(t.Context(), meetingwire.MeetingJoinRequest{Provider: "fake", Input: "111111111"})
	if err != nil || j.State != meetingwire.MeetingJoinStateJoined {
		t.Fatalf("the join now: %+v %v", j, err)
	}
	r.over(host)
	if h := r.svc.kept().holder; h == nil || h.State != holdPending || h.Tries != 0 {
		t.Fatalf("the join now's answer was kept after all: %+v", h)
	}
	elsewhere := meetingwire.MeetingJoinRequest{Provider: "other", Input: "222222222"}
	if j2, _ := r.svc.Join(t.Context(), elsewhere); j2.Reason != "busy" {
		t.Fatalf("a join now went ahead while the assistant is in a meeting: %+v", j2)
	}
	r.p.set(func(p *fakeProvider) { p.holds[j.JoinID] = meetingwire.HoldNone }) // that meeting ended
	if j2, err := r.svc.Join(t.Context(), elsewhere); err != nil || j2.State != meetingwire.MeetingJoinStateJoined ||
		len(other.joined()) != 1 {
		t.Fatalf("a join now after the last one let go: %+v %v", j2, err)
	}
}

// countingHost counts the writes, and fails the one numbered failAt (from 1), or every one while failAll.
type countingHost struct {
	*fakeHost
	mu      sync.Mutex
	puts    int
	failAt  int
	failAll bool
}

func (h *countingHost) PutSetting(ctx context.Context, key string, v any) error {
	h.mu.Lock()
	h.puts++
	fail := h.failAll || h.puts == h.failAt
	h.mu.Unlock()
	if fail {
		return errors.New("the settings cannot be written")
	}
	return h.fakeHost.PutSetting(ctx, key, v)
}

func (h *countingHost) count() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.puts
}

func (h *countingHost) set(fn func(h *countingHost)) {
	h.mu.Lock()
	fn(h)
	h.mu.Unlock()
}

// over makes r's service one over host (the same settings, providers and clock), as after a restart.
func (r *rig) over(host Host) *Service {
	svc := New(host)
	svc.noLoop = true
	svc.SetClock(r.clock.Now)
	svc.Start(context.Background())
	r.svc = svc
	return svc
}

// A revocation whose write keeps failing stays pending (its provider blocked), and the sweep tries it again only after
// loadBackoff: it never wakes the loop itself, so a store that is down is not written to in a tight loop. The owner's
// own Revoke wakes the loop once to plan for it. Once a write goes through, it is kept and the provider unblocked.
func TestARevocationThatKeepsFailingNeverSpinsTheLoop(t *testing.T) {
	r := newRig(t)
	host := &countingHost{fakeHost: r.host}
	svc := r.over(host)
	r.book(t, meetingwire.MeetingBookingRequest{Input: "111111111", Start: base.Add(time.Hour)})
	r.p.set(func(p *fakeProvider) { p.state = meetingwire.BindingOff })
	r.p.set(func(p *fakeProvider) { p.state = meetingwire.BindingReady })
	host.set(func(h *countingHost) { h.failAll = true })
	if err := svc.Revoke(t.Context(), "fake"); err == nil {
		t.Fatal("the revocation was kept while writes fail")
	}
	select {
	case <-svc.kick:
	default:
		t.Fatal("a revocation the owner's change could not keep did not wake the loop to plan for it")
	}

	before := host.count()
	wake := svc.Sweep(t.Context())
	if len(svc.kick) != 0 {
		t.Fatal("a sweep whose revocation failed woke the loop again at once")
	}
	if host.count() != before {
		t.Fatalf("a sweep tried a revocation that failed a moment ago again (%d writes)", host.count()-before)
	}
	if !wake.After(base) || wake.After(base.Add(loadBackoff)) {
		t.Fatalf("the loop wants to run next at %v, not when the revocation is tried again", wake)
	}
	if _, err := svc.Book(t.Context(), OwnerBooking(meetingwire.MeetingBookingRequest{Input: "222222222",
		Start: base.Add(2 * time.Hour)})); !errors.Is(err, meetingwire.ErrNotReady) {
		t.Fatalf("booking while the revocation is pending: %v", err)
	}

	r.clock.set(base.Add(loadBackoff))
	svc.Sweep(t.Context())
	if host.count() == before {
		t.Fatal("the revocation was not tried again once its time came")
	}
	if len(svc.kick) != 0 {
		t.Fatal("a sweep whose revocation failed again woke the loop at once")
	}
	host.set(func(h *countingHost) { h.failAll = false })
	r.clock.set(base.Add(2 * loadBackoff))
	svc.Sweep(t.Context())
	if _, err := svc.Book(t.Context(), OwnerBooking(meetingwire.MeetingBookingRequest{Input: "222222222",
		Start: base.Add(2 * time.Hour)})); err != nil {
		t.Fatalf("booking once the revocation was kept: %v", err)
	}
	if list := r.bookings(t); len(list) != 1 || list[0].Next == nil || !list[0].Next.Start.Equal(base.Add(2*time.Hour)) {
		t.Fatalf("the bookings after the revocation was kept: %+v", list)
	}
}

// A sweep stops at a failed write inside a step too: the reads its calendar views left (two once meetings gone from
// the view) stop at the first whose write failed, and the next sweep makes them.
func TestFollowUpsStopAtAFailedWrite(t *testing.T) {
	r := newRig(t)
	host := &countingHost{fakeHost: r.host}
	r.over(host)
	r.setCalendar(occ("e1", "", "One", base.Add(2*time.Hour), time.Hour, "111111111"),
		occ("e2", "", "Two", base.Add(3*time.Hour), time.Hour, "222222222"))
	r.book(t, meetingwire.MeetingBookingRequest{Provider: "fake", EventID: "e1"})
	r.book(t, meetingwire.MeetingBookingRequest{Provider: "fake", EventID: "e2"})
	r.setCalendar() // both gone from the view: each is looked up by its id
	before := host.count()
	host.set(func(h *countingHost) { h.failAt = before + 2 }) // the view's write goes through, the first lookup's fails
	r.at(base.Add(20 * time.Minute))
	if n := host.count() - before; n != 2 {
		t.Fatalf("the sweep made %d writes; it stops at the failed one (the second)", n)
	}
	if list := r.bookings(t); len(list) != 2 {
		t.Fatalf("a booking ended in the sweep that stopped: %+v", list)
	}
	r.at(base.Add(36 * time.Minute)) // the calendar read again: the lookups are made again
	if list := r.bookings(t); len(list) != 0 {
		t.Fatalf("the next sweep did not end the bookings whose meetings are gone: %+v", list)
	}
}

// pausedPut is a host whose next write waits, once begun, until released; the writes after it fail while failRest.
type pausedPut struct {
	*fakeHost
	mu       sync.Mutex
	paused   bool
	inPut    chan struct{}
	release  chan struct{}
	failRest bool
}

func (h *pausedPut) PutSetting(ctx context.Context, key string, v any) error {
	h.mu.Lock()
	pause, fail := h.paused, h.failRest && !h.paused
	h.paused = false
	h.mu.Unlock()
	if pause {
		close(h.inPut)
		<-h.release
	}
	if fail {
		return errors.New("the settings cannot be written")
	}
	return h.fakeHost.PutSetting(ctx, key, v)
}

// Of two revocations of a provider at once, only the last begun clears its pending: the first, kept after the second
// began, never unblocks the provider when the second could not be kept.
func TestOnlyTheLastRevocationBegunClearsItsPending(t *testing.T) {
	r := newRig(t)
	host := &pausedPut{fakeHost: r.host, inPut: make(chan struct{}), release: make(chan struct{})}
	svc := r.over(host)
	r.p.set(func(p *fakeProvider) { p.state = meetingwire.BindingOff })
	r.p.set(func(p *fakeProvider) { p.state = meetingwire.BindingReady })

	host.mu.Lock()
	host.paused, host.failRest = true, true
	host.mu.Unlock()
	first := make(chan error, 1)
	go func() { first <- svc.Revoke(t.Context(), "fake") }()
	<-host.inPut // the first one's write is under way

	began := make(chan struct{})
	var once sync.Once
	svc.SetClock(func() time.Time {
		once.Do(func() { close(began) }) // the second one has begun (its pending is set)
		return r.clock.Now()
	})
	second := make(chan error, 1)
	go func() { second <- svc.Revoke(t.Context(), "fake") }()
	<-began
	close(host.release)
	if err := <-first; err != nil {
		t.Fatalf("the first revocation: %v", err)
	}
	if err := <-second; err == nil {
		t.Fatal("the second revocation was kept while writes fail")
	}
	svc.SetClock(r.clock.Now)
	host.mu.Lock()
	host.failRest = false // writes go through again: only the pending revocation refuses
	host.mu.Unlock()
	if _, err := svc.Book(t.Context(), OwnerBooking(meetingwire.MeetingBookingRequest{Input: "222222222",
		Start: base.Add(2 * time.Hour)})); !errors.Is(err, meetingwire.ErrNotReady) {
		t.Fatalf("booking while the last revocation is not kept: %v", err)
	}
	if len(r.bookings(t)) != 0 {
		t.Fatalf("a booking was kept while the last revocation is not: %+v", r.bookings(t))
	}
}
