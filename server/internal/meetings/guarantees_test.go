package meetings

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/meetingwire"
)

// The layer's guarantees when something goes wrong: each test here is a failure it must never show (an account's
// meeting joined for another, a change answered but not kept, a booking lost by a write, a wait nobody can stop, two
// meetings at once, a moved meeting missed, a private title told, a provider asked every second).

// ---- the account a booking is for ----

func TestAnotherAccountsCalendarIsNeverJoined(t *testing.T) {
	r := newRig(t)
	r.setCalendar(occ("x", "", "A", base.Add(time.Hour), time.Hour, "111111111"))
	if _, err := r.svc.Upcoming(t.Context(), time.Time{}, 14); err != nil {
		t.Fatal(err)
	}
	r.p.set(func(p *fakeProvider) { p.owner, p.calendar = "acct-2", nil })
	if _, err := r.svc.Join(t.Context(), meetingwire.MeetingJoinRequest{Provider: "fake", EventID: "x"}); err == nil {
		t.Fatal("joined a meeting read for the account before")
	}
	if j := r.p.joined(); len(j) != 0 {
		t.Fatalf("joins = %+v", j)
	}
}

func TestAHandOverIsForTheAccountThatBooked(t *testing.T) {
	r := newRig(t)
	start := base.Add(time.Hour)
	r.setCalendar(occ("x", "", "A", start, time.Hour, "111111111"))
	r.book(t, meetingwire.MeetingBookingRequest{Provider: "fake", EventID: "x", Passcode: "2468"})
	// The account changes in the middle of the sweep, after the sweep looked at it.
	r.p.set(func(p *fakeProvider) {
		p.onCalendar = func(p *fakeProvider) { p.owner = "acct-2" }
		p.calendarErr = nil
	})
	r.clock.set(start.Add(-time.Minute))
	r.svc.Sweep(t.Context())
	r.svc.Sweep(t.Context())
	if j := r.p.joined(); len(j) != 0 {
		t.Fatalf("handed account 1's meeting (and passcode) over for account 2: %+v", j)
	}
	if strings.Contains(r.host.stored(), `"id"`) && strings.Contains(r.host.stored(), "111111111") {
		t.Fatalf("account 1's booking outlived the change: %s", r.host.stored())
	}
}

func TestAnAccountNotKnownYetPausesEverything(t *testing.T) {
	r := newRig(t)
	start := base.Add(time.Hour)
	r.book(t, meetingwire.MeetingBookingRequest{Input: "111111111", Start: start})
	r.p.set(func(p *fakeProvider) { p.state = meetingwire.BindingUnknown })
	r.at(start.Add(-2 * time.Minute))
	if len(r.p.joined()) != 0 || !strings.Contains(r.host.stored(), "111111111") {
		t.Fatalf("decided while the provider could not tell: joins=%+v stored=%s", r.p.joined(), r.host.stored())
	}
	r.p.set(func(p *fakeProvider) { p.state = meetingwire.BindingReady })
	r.at(start.Add(-time.Minute))
	if len(r.p.joined()) != 1 {
		t.Fatal("not handed over once the provider could tell")
	}
}

func TestTheSameMeetingOfAnotherAccountIsAnotherBooking(t *testing.T) {
	st := newState()
	start := base.Add(time.Hour)
	st.bookings["a"] = &booking{ID: "a", Provider: "fake", Repeat: meetingwire.MeetingBookingRepeatOnce, Owner: "acct-1",
		Typed: &typedKey{Meeting: "111111111", Start: start}}
	b := &booking{ID: "b", Provider: "fake", Repeat: meetingwire.MeetingBookingRepeatOnce, Owner: "acct-2",
		Typed: &typedKey{Meeting: "111111111", Start: start}}
	if same := sameIn(st, b); same != nil {
		t.Fatalf("another account's booking was taken as the same: %+v", same)
	}
	b.Owner = "acct-1"
	if same := sameIn(st, b); same == nil || same.ID != "a" {
		t.Fatal("the same account's booking was not found")
	}
}

// ---- nothing changes until it is kept ----

func TestACancelThatCannotBeKeptIsRefused(t *testing.T) {
	r := newRig(t)
	start := base.Add(time.Hour)
	b := r.book(t, meetingwire.MeetingBookingRequest{Input: "111111111", Start: start})
	r.host.fail(true, false)
	if _, err := r.svc.Cancel(t.Context(), b.ID, meetingwire.MeetingBookingRepeatOnce); !errors.Is(err, meetingwire.ErrNotReady) {
		t.Fatalf("a cancel that could not be kept answered %v", err)
	}
	if list := r.bookings(t); len(list) != 1 {
		t.Fatalf("the booking is not as it was kept: %+v", list)
	}
	r.host.fail(false, false)
	if _, err := r.svc.Cancel(t.Context(), b.ID, meetingwire.MeetingBookingRepeatOnce); err != nil {
		t.Fatal(err)
	}
	r.svc = r.restart()
	r.at(start.Add(-time.Minute))
	if j := r.p.joined(); len(j) != 0 {
		t.Fatalf("a cancelled booking was joined after a restart: %+v", j)
	}
}

func TestASealThatFailsWritesNothing(t *testing.T) {
	r := newRig(t)
	r.book(t, meetingwire.MeetingBookingRequest{Input: "111111111", Start: base.Add(3 * time.Hour), Passcode: "secret"})
	before := r.host.stored()
	r.host.fail(false, true)
	if _, err := r.svc.Book(t.Context(), OwnerBooking(meetingwire.MeetingBookingRequest{Input: "222222222", Start: base.Add(4 * time.Hour)})); err == nil {
		t.Fatal("a booking that could not be kept answered success")
	}
	r.host.fail(false, false)
	if after := r.host.stored(); after != before {
		t.Fatalf("a failed seal wrote:\nbefore %s\nafter  %s", before, after)
	}
	r.svc = r.restart()
	if list := r.bookings(t); len(list) != 1 || list[0].MeetingDisplay != "111 111 111" {
		t.Fatalf("after a restart: %+v", list)
	}
}

func TestNothingChangesBeforeTheFirstReadSucceeds(t *testing.T) {
	r := newRig(t)
	r.book(t, meetingwire.MeetingBookingRequest{Input: "111111111", Start: base.Add(3 * time.Hour)})
	r.host.mu.Lock()
	r.host.failReads = 1
	r.host.mu.Unlock()
	r.svc = r.restart()
	if _, err := r.svc.Book(t.Context(), OwnerBooking(meetingwire.MeetingBookingRequest{Input: "222222222", Start: base.Add(4 * time.Hour)})); !errors.Is(err, meetingwire.ErrNotReady) {
		t.Fatalf("a change before the bookings were read answered %v", err)
	}
	if _, err := r.svc.Bookings(t.Context()); !errors.Is(err, meetingwire.ErrNotReady) {
		t.Fatalf("the list before the bookings were read answered %v (never an empty list)", err)
	}
	r.clock.set(base.Add(loadBackoff))
	r.book(t, meetingwire.MeetingBookingRequest{Input: "222222222", Start: base.Add(4 * time.Hour)})
	if stored := r.host.stored(); !strings.Contains(stored, "111111111") || !strings.Contains(stored, "222222222") {
		t.Fatalf("what was kept was written over: %s", stored)
	}
}

func TestAChangeWaitsForTheFirstRead(t *testing.T) {
	r := newRig(t)
	r.book(t, meetingwire.MeetingBookingRequest{Input: "111111111", Start: base.Add(3 * time.Hour)})
	gate := make(chan struct{})
	r.host.mu.Lock()
	r.host.readGate = gate
	r.host.mu.Unlock()
	svc := New(r.host)
	svc.noLoop = true
	svc.SetClock(r.clock.Now)
	go svc.Start(context.Background())
	done := make(chan error, 1)
	go func() {
		_, err := svc.Book(context.Background(), OwnerBooking(meetingwire.MeetingBookingRequest{Input: "222222222", Start: base.Add(4 * time.Hour)}))
		done <- err
	}()
	select {
	case err := <-done:
		t.Fatalf("a booking was answered (%v) before the kept ones were read", err)
	case <-time.After(50 * time.Millisecond):
	}
	r.host.mu.Lock()
	r.host.readGate = nil
	r.host.mu.Unlock()
	close(gate)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if stored := r.host.stored(); !strings.Contains(stored, "111111111") || !strings.Contains(stored, "222222222") {
		t.Fatalf("the first read was lost: %s", stored)
	}
}

func TestACancelledWaitIsStoppedAcrossARestart(t *testing.T) {
	r := newRig(t)
	start := base.Add(time.Hour)
	r.p.set(func(p *fakeProvider) { p.joinState = meetingwire.MeetingJoinStateWaiting })
	b := r.book(t, meetingwire.MeetingBookingRequest{Input: "111111111", Start: start})
	r.at(start.Add(-4 * time.Minute))
	join := r.p.joined()[0].JoinID
	// The provider cannot tell for now (it restores): the cancel is kept, the stop waits.
	r.p.set(func(p *fakeProvider) { p.restoring = true; p.state = meetingwire.BindingUnknown })
	if _, err := r.svc.Cancel(t.Context(), b.ID, meetingwire.MeetingBookingRepeatOnce); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(r.host.stored(), `"kind":"stop"`) {
		t.Fatalf("the wait to stop is not kept: %s", r.host.stored())
	}
	r.svc = r.restart()
	r.p.set(func(p *fakeProvider) { p.restoring = false; p.state = meetingwire.BindingReady })
	r.at(start.Add(-3 * time.Minute))
	if !slices.Contains(r.p.stops(), join) || strings.Contains(r.host.stored(), `"kind":"stop"`) {
		t.Fatalf("the wait was not stopped after the restart: stopped=%v stored=%s", r.p.stops(), r.host.stored())
	}
}

func TestAHandOverCutOffIsAskedAgainWithTheSameID(t *testing.T) {
	r := newRig(t)
	start := base.Add(time.Hour)
	// The provider takes the join, but its answer never comes back (as a crash before it was kept would lose it).
	r.p.set(func(p *fakeProvider) {
		p.joinState = meetingwire.MeetingJoinStateWaiting
		p.joinErr, p.joinTaken = errors.New("connection reset"), true
	})
	r.book(t, meetingwire.MeetingBookingRequest{Input: "111111111", Start: start})
	r.at(start.Add(-4 * time.Minute))
	if !strings.Contains(r.host.stored(), `"state":"pending"`) {
		t.Fatalf("the hand-over is not kept pending: %s", r.host.stored())
	}
	r.svc = r.restart()
	r.p.set(func(p *fakeProvider) { p.joinErr = nil })
	r.at(start.Add(-2 * time.Minute))
	joins := r.p.joined()
	if len(joins) != 1 {
		t.Fatalf("handed over %d times: %+v", len(joins), joins)
	}
	if list := r.bookings(t); len(list) != 1 || list[0].Next == nil || list[0].Next.JoinID != joins[0].JoinID ||
		list[0].Next.JoinState != meetingwire.MeetingJoinStateWaiting {
		t.Fatalf("the booking does not hold the one join: %+v", list)
	}
}

// ---- restoring after a start ----

func TestNothingIsDecidedWhileTheProviderRestores(t *testing.T) {
	r := newRig(t)
	start := base.Add(time.Hour)
	r.p.set(func(p *fakeProvider) { p.joinState = meetingwire.MeetingJoinStateWaiting })
	r.book(t, meetingwire.MeetingBookingRequest{Input: "111111111", Start: start})
	r.book(t, meetingwire.MeetingBookingRequest{Input: "222222222", Start: start.Add(20 * time.Minute)})
	r.at(start.Add(-4 * time.Minute))
	// After a restart the provider has not restored its wait yet.
	r.p.set(func(p *fakeProvider) { p.restoring = true })
	r.svc = r.restart()
	r.at(start.Add(16 * time.Minute))
	if list := r.bookings(t); len(list) != 2 || len(r.p.joined()) != 1 {
		t.Fatalf("decided while the provider restored: bookings=%+v joins=%+v", list, r.p.joined())
	}
	r.p.set(func(p *fakeProvider) { p.restoring = false })
	r.at(start.Add(17 * time.Minute))
	if list := r.bookings(t); len(list) != 1 || list[0].MeetingDisplay != "111 111 111" || len(r.p.joined()) != 1 {
		t.Fatalf("after it restored: bookings=%+v joins=%+v (the second overlaps the wait that holds the assistant)", list, r.p.joined())
	}
}

// ---- off is not unknown, and revoked is for good ----

func TestNotKnowingIsNotOff(t *testing.T) {
	r := newRig(t)
	r.book(t, meetingwire.MeetingBookingRequest{Input: "111111111", Start: base.Add(3 * time.Hour)})
	r.p.set(func(p *fakeProvider) { p.state = meetingwire.BindingUnknown })
	r.at(base.Add(time.Minute))
	r.p.set(func(p *fakeProvider) { p.state = meetingwire.BindingReady })
	if list := r.bookings(t); len(list) != 1 {
		t.Fatalf("a moment of not knowing dropped the bookings: %+v", list)
	}
}

func TestARevocationIsAtOnceAndForGood(t *testing.T) {
	r := newRig(t)
	start := base.Add(time.Hour)
	r.p.set(func(p *fakeProvider) { p.joinState = meetingwire.MeetingJoinStateWaiting })
	r.book(t, meetingwire.MeetingBookingRequest{Input: "111111111", Start: start})
	r.book(t, meetingwire.MeetingBookingRequest{Input: "222222222", Start: start.Add(24 * time.Hour)})
	r.at(start.Add(-4 * time.Minute))
	join := r.p.joined()[0].JoinID
	// Turned off and on again before any sweep (the provider's generation moved twice): nothing comes back.
	r.p.set(func(p *fakeProvider) { p.state = meetingwire.BindingOff })
	r.p.set(func(p *fakeProvider) { p.state = meetingwire.BindingReady })
	if err := r.svc.Revoke(t.Context(), "fake"); err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(r.p.stops(), join) {
		t.Fatalf("the revoked wait was not stopped: %v", r.p.stops())
	}
	r.svc = r.restart()
	r.at(start.Add(24*time.Hour - time.Minute))
	if list := r.bookings(t); len(list) != 0 || len(r.p.joined()) != 1 {
		t.Fatalf("a revoked booking came back: %+v joins=%+v", list, r.p.joined())
	}
}

func TestARevocationThatCannotBeKeptStaysPending(t *testing.T) {
	r := newRig(t)
	start := base.Add(time.Hour)
	r.book(t, meetingwire.MeetingBookingRequest{Input: "111111111", Start: start})
	r.p.set(func(p *fakeProvider) { p.state = meetingwire.BindingOff })
	r.p.set(func(p *fakeProvider) { p.state = meetingwire.BindingReady })
	r.host.fail(true, false)
	if err := r.svc.Revoke(t.Context(), "fake"); err == nil {
		t.Fatal("a revocation that could not be kept answered success")
	}
	r.at(start.Add(-4 * time.Minute))
	if len(r.p.joined()) != 0 {
		t.Fatal("handed over a booking whose revocation is pending")
	}
	if _, err := r.svc.Book(t.Context(), OwnerBooking(meetingwire.MeetingBookingRequest{Input: "222222222", Start: start})); err == nil {
		t.Fatal("booked while a revocation is pending")
	}
	r.host.fail(false, false)
	r.at(start.Add(-3 * time.Minute))
	if list := r.bookings(t); len(list) != 0 || len(r.p.joined()) != 0 {
		t.Fatalf("after the revocation was kept: %+v joins=%+v", list, r.p.joined())
	}
}

// ---- one meeting at a time ----

func TestAnEarlierMeetingBookedLaterTakesTheWaitOver(t *testing.T) {
	r := newRig(t)
	r.p.set(func(p *fakeProvider) { p.joinState = meetingwire.MeetingJoinStateWaiting })
	r.book(t, meetingwire.MeetingBookingRequest{Input: "111111111", Start: base.Add(4 * time.Minute)})
	r.at(base)
	first := r.p.joined()[0].JoinID
	r.book(t, meetingwire.MeetingBookingRequest{Input: "222222222", Start: base.Add(2 * time.Minute)})
	r.at(base.Add(time.Second))
	r.at(base.Add(2 * time.Second))
	joins := r.p.joined()
	if len(joins) != 2 || joins[1].Meeting != "222222222" || !slices.Contains(r.p.stops(), first) {
		t.Fatalf("joins=%+v stopped=%v: the earlier one takes over only once the first wait let go", joins, r.p.stops())
	}
	if r.p.Holds(t.Context(), first) != meetingwire.HoldNone {
		t.Fatal("two waits at once")
	}
	want := i18n.T(i18n.En, "hub-meetings.booking_skipped_overlap", i18n.Args{"meeting": meetingName(i18n.En, instance{Display: "111 111 111"}), "other": meetingName(i18n.En, instance{Display: "222 222 222"})})
	if n := r.p.notices(); len(n) != 1 || n[0] != want {
		t.Fatalf("notices = %q, want %q once", n, want)
	}
}

func TestAMeetingInProgressIsNeverTakenOver(t *testing.T) {
	r := newRig(t)
	r.book(t, meetingwire.MeetingBookingRequest{Input: "111111111", Start: base.Add(4 * time.Minute)})
	r.at(base) // joined at once: in the meeting
	r.book(t, meetingwire.MeetingBookingRequest{Input: "222222222", Start: base.Add(2 * time.Minute)})
	r.at(base.Add(time.Second))
	if joins := r.p.joined(); len(joins) != 1 || len(r.p.stops()) != 0 {
		t.Fatalf("a meeting the assistant is in was taken over: joins=%+v stopped=%v", joins, r.p.stops())
	}
	if n := r.p.notices(); len(n) != 1 {
		t.Fatalf("the skipped one was not told once: %q", n)
	}
}

func TestTheSameStartGoesToTheOneBookedFirst(t *testing.T) {
	r := newRig(t)
	for _, n := range []string{"111111111", "222222222"} { // booked at the same clock tick
		r.book(t, meetingwire.MeetingBookingRequest{Input: n, Start: base.Add(time.Hour)})
	}
	r.svc = r.restart()
	r.at(base.Add(55 * time.Minute))
	r.at(base.Add(56 * time.Minute))
	if j := r.p.joined(); len(j) != 1 || j[0].Meeting != "111111111" || len(r.p.notices()) != 1 {
		t.Fatalf("joins=%+v notices=%v", j, r.p.notices())
	}
}

func TestBackToBackWaitsForTheFirstToLetGo(t *testing.T) {
	r := newRig(t)
	r.p.set(func(p *fakeProvider) { p.joinState = meetingwire.MeetingJoinStateWaiting })
	r.book(t, meetingwire.MeetingBookingRequest{Input: "111111111", Start: base.Add(time.Hour)})
	r.book(t, meetingwire.MeetingBookingRequest{Input: "222222222", Start: base.Add(2 * time.Hour)})
	r.at(base.Add(55 * time.Minute))
	first := r.p.joined()[0].JoinID
	r.p.set(func(p *fakeProvider) { p.holds[first] = meetingwire.HoldInMeeting })
	r.at(base.Add(115 * time.Minute)) // the first still holds the assistant
	if j := r.p.joined(); len(j) != 1 || len(r.p.notices()) != 0 {
		t.Fatalf("handed over while the meeting before holds the assistant: %+v %q", j, r.p.notices())
	}
	r.p.set(func(p *fakeProvider) { p.holds[first] = meetingwire.HoldNone })
	r.at(base.Add(2*time.Hour + time.Minute)) // the first let go: the second, a little late
	if j := r.p.joined(); len(j) != 2 || j[1].Meeting != "222222222" {
		t.Fatalf("joins = %+v", j)
	}
}

func TestOneMeetingAtATimeAtAnyProvider(t *testing.T) {
	r := newRig(t)
	other := newFakeProvider()
	other.id = "other"
	r.host.mu.Lock()
	r.host.providers = append(r.host.providers, other)
	r.host.mu.Unlock()
	r.book(t, meetingwire.MeetingBookingRequest{Provider: "fake", Input: "111111111", Start: base.Add(time.Hour)})
	r.book(t, meetingwire.MeetingBookingRequest{Provider: "other", Input: "222222222", Start: base.Add(time.Hour + 10*time.Minute)})
	list := r.bookings(t)
	if len(list) != 2 || len(list[0].Overlaps) != 1 || len(list[1].Overlaps) != 1 {
		t.Fatalf("overlaps across providers are not shown: %+v", list)
	}
	r.at(base.Add(56 * time.Minute))
	r.at(base.Add(66 * time.Minute))
	if a, b := len(r.p.joined()), len(other.joined()); a+b != 1 {
		t.Fatalf("joins at two providers at once: %d + %d", a, b)
	}
}

func TestTheHoldLastsAsLongAsTheJoin(t *testing.T) {
	r := newRig(t)
	r.p.set(func(p *fakeProvider) { p.joinState = meetingwire.MeetingJoinStateWaiting })
	r.book(t, meetingwire.MeetingBookingRequest{Input: "111111111", Start: base.Add(time.Hour)}) // typed: no end known
	r.at(base.Add(56 * time.Minute))
	r.at(base.Add(3 * time.Hour)) // well past the hour a typed meeting is taken to last: the wait goes on
	if list := r.bookings(t); len(list) != 1 || list[0].Next == nil || list[0].Next.JoinID == "" {
		t.Fatalf("the booking was let go while its wait goes on: %+v", list)
	}
	r.p.set(func(p *fakeProvider) { p.holds[p.joins[0].JoinID] = meetingwire.HoldNone })
	r.at(base.Add(3*time.Hour + time.Minute))
	if list := r.bookings(t); len(list) != 0 {
		t.Fatalf("not let go once the join held nothing: %+v", list)
	}
}

// ---- moved, ended and declined meetings ----

func TestAOnceMeetingMovedWhileDownIsJoinedAtItsNewTime(t *testing.T) {
	r := newRig(t)
	r.setCalendar(occ("x", "", "A", base.Add(time.Hour), time.Hour, "111111111"))
	r.book(t, meetingwire.MeetingBookingRequest{Provider: "fake", EventID: "x"})
	r.setCalendar(occ("x", "", "B", base.Add(24*time.Hour), time.Hour, "222222222"))
	r.svc = r.restart()
	r.at(base.Add(time.Hour - 2*time.Minute)) // its old time: asked about, moved
	r.at(base.Add(24*time.Hour - time.Minute))
	if j := r.p.joined(); len(j) != 1 || j[0].Meeting != "222222222" {
		t.Fatalf("joins = %+v, want the moved meeting with its new number", j)
	}
}

func TestAOnceMeetingMovedIntoThePastIsNotJoined(t *testing.T) {
	r := newRig(t)
	r.setCalendar(occ("x", "", "A", base.Add(time.Hour), time.Hour, "111111111"))
	r.book(t, meetingwire.MeetingBookingRequest{Provider: "fake", EventID: "x"})
	r.setCalendar(occ("x", "", "A", base.Add(time.Minute), 10*time.Minute, "999999999")) // 08:01 – 08:11
	r.at(base.Add(55 * time.Minute))
	if j := r.p.joined(); len(j) != 0 {
		t.Fatalf("joined a meeting that moved into the past (by its old number): %+v", j)
	}
	if list := r.bookings(t); len(list) != 0 {
		t.Fatalf("bookings = %+v", list)
	}
}

func TestAMeetingMovedOutOfTheViewIsFollowed(t *testing.T) {
	r := newRig(t)
	r.setCalendar(occ("x", "", "A", base.Add(2*24*time.Hour), time.Hour, "111111111"))
	r.book(t, meetingwire.MeetingBookingRequest{Provider: "fake", EventID: "x"})
	far := base.Add(40 * 24 * time.Hour)
	r.p.set(func(p *fakeProvider) {
		p.calendar = nil
		p.series = []meetingwire.Occurrence{occ("x", "", "A", far, time.Hour, "111111111")}
	})
	r.at(base.Add(refresh))
	list := r.bookings(t)
	if len(list) != 1 || list[0].Next == nil || !list[0].Next.Start.Equal(far) || len(r.p.notices()) != 0 {
		t.Fatalf("a meeting moved beyond the view: %+v notices=%v", list, r.p.notices())
	}
}

func TestADeclineJustBeforeItIsHonoured(t *testing.T) {
	r := newRig(t)
	start := base.Add(time.Hour)
	r.setCalendar(occ("x", "", "A", start, time.Hour, "111111111"))
	r.book(t, meetingwire.MeetingBookingRequest{Provider: "fake", EventID: "x"})
	r.at(start.Add(-10 * time.Minute)) // read just now
	r.p.set(func(p *fakeProvider) { p.calendar[0].Declined = true })
	r.at(start.Add(-4 * time.Minute)) // what was read 6 minutes ago is not taken as now
	if j := r.p.joined(); len(j) != 0 {
		t.Fatalf("joined a meeting the owner declined since it was read: %+v", j)
	}
}

func TestAWaitForAnOccurrenceThatMovesIsStoppedAndJoinedAtItsNewTime(t *testing.T) {
	r := newRig(t)
	r.p.set(func(p *fakeProvider) { p.joinState = meetingwire.MeetingJoinStateWaiting })
	start := base.Add(time.Hour)
	r.setCalendar(occ("s_1", "s_0", "Sync", start, time.Hour, "111111111"), occ("s_2", "s_0", "Sync", start.Add(7*24*time.Hour), time.Hour, "111111111"))
	r.book(t, series(meetingwire.MeetingBookingRequest{Provider: "fake", EventID: "s_1"}))
	r.at(start.Add(-5 * time.Minute))
	first := r.p.joined()[0].JoinID
	moved := start.Add(24 * time.Hour)
	r.p.set(func(p *fakeProvider) { p.calendar[0] = occ("s_1", "s_0", "Sync", moved, time.Hour, "999999999") })
	r.at(start.Add(11 * time.Minute))
	if !slices.Contains(r.p.stops(), first) {
		t.Fatalf("the wait for the moved occurrence goes on: stopped=%v", r.p.stops())
	}
	r.svc = r.restart()
	r.at(moved.Add(-time.Minute))
	if j := r.p.joined(); len(j) != 2 || j[1].Meeting != "999999999" || !j[1].GiveUp.Equal(moved.Add(time.Hour)) {
		t.Fatalf("joins = %+v: the moved occurrence at its new time, with its new number", j)
	}
}

func TestSkippedOccurrencesAreNeverForgotten(t *testing.T) {
	r := newRig(t)
	var cal []meetingwire.Occurrence
	for i := range maxSkipped + 2 {
		cal = append(cal, occ(fmt.Sprintf("e_%03d", i), "e_0", "Daily", base.Add(time.Duration(i+1)*6*time.Hour), time.Hour, "111111111"))
	}
	r.setCalendar(cal...)
	b := r.book(t, series(meetingwire.MeetingBookingRequest{Provider: "fake", EventID: cal[0].Event}))
	for i := range maxSkipped {
		if _, err := r.svc.Skip(t.Context(), b.ID, cal[i].Event); err != nil {
			t.Fatalf("skip %d: %v", i, err)
		}
	}
	if _, err := r.svc.Skip(t.Context(), b.ID, cal[maxSkipped].Event); !errors.Is(err, meetingwire.ErrLimit) {
		t.Fatalf("one skip too many answered %v, want ErrLimit", err)
	}
	r.svc = r.restart()
	r.at(cal[0].Start.Add(-time.Minute))
	r.at(cal[100].Start.Add(-time.Minute))
	if j := r.p.joined(); len(j) != 0 {
		t.Fatalf("joined a skipped occurrence: %+v", j)
	}
}

// ---- private titles ----

func TestAPrivateTitleNeverReachesANotice(t *testing.T) {
	r := newRig(t)
	start := base.Add(time.Hour)
	a := occ("a", "", "PRIVATE-MARKER", start, time.Hour, "111111111")
	a.Private = true
	b := occ("b", "", "Public", start.Add(30*time.Minute), time.Hour, "222222222")
	r.setCalendar(a, b)
	r.book(t, meetingwire.MeetingBookingRequest{Provider: "fake", EventID: "b"})
	r.book(t, meetingwire.MeetingBookingRequest{Provider: "fake", EventID: "a"})
	r.at(start.Add(-time.Minute))
	r.at(start.Add(26 * time.Minute))
	j := r.p.joined()
	if len(j) != 1 || !j[0].Private {
		t.Fatalf("the hand-over of a private meeting does not say it is private: %+v", j)
	}
	for _, n := range r.p.notices() {
		if strings.Contains(n, "PRIVATE-MARKER") {
			t.Fatalf("a notice carries a private title: %q", n)
		}
	}
	if n := r.p.notices(); len(n) != 1 || !strings.Contains(n[0], "111111111") {
		t.Fatalf("notices = %q, want the private one named by its number", n)
	}
}

// ---- pace ----

func TestAFailingCalendarIsAskedLessAndLess(t *testing.T) {
	r := newRig(t)
	r.setCalendar(occ("x", "", "A", base.Add(3*time.Hour), time.Hour, "111111111"))
	r.book(t, meetingwire.MeetingBookingRequest{Provider: "fake", EventID: "x"})
	r.p.set(func(p *fakeProvider) { p.calendarErr = errors.New("unreachable"); p.calendarAsk = 0 })
	var wakes []time.Time
	for i := range 6 {
		wakes = append(wakes, r.at(base.Add(refresh+time.Duration(i)*time.Second)))
	}
	if r.p.calendarAsk > 1 {
		t.Fatalf("a failing calendar was read %d times in 6 seconds", r.p.calendarAsk)
	}
	for _, w := range wakes {
		if w.Before(base.Add(refresh + 5*time.Second)) {
			t.Fatalf("the loop wants to run at %v, in the past", w)
		}
	}
	r.at(base.Add(refresh + minBackoff + time.Second))
	r.at(base.Add(refresh + minBackoff + 2*time.Second))
	if r.p.calendarAsk != 2 {
		t.Fatalf("read %d times by %v; want once more after a minute", r.p.calendarAsk, minBackoff)
	}
}

func TestOneSweepAsksABoundedNumberOfTimes(t *testing.T) {
	r := newRig(t)
	var cal []meetingwire.Occurrence
	for i := range 30 {
		cal = append(cal, occ(fmt.Sprintf("s%02d_1", i), fmt.Sprintf("s%02d_0", i), "S", base.Add(48*time.Hour), time.Hour, "111111111"))
	}
	r.setCalendar(cal...)
	for _, o := range cal {
		r.book(t, series(meetingwire.MeetingBookingRequest{Provider: "fake", EventID: o.Event}))
	}
	r.setCalendar() // every series vanished from the view
	r.p.set(func(p *fakeProvider) { p.calendarAsk, p.seriesAsk, p.eventAsk = 0, 0, 0 })
	r.at(base.Add(refresh))
	if n := r.p.calendarAsk + r.p.seriesAsk + r.p.eventAsk; n > sweepCalls {
		t.Fatalf("one sweep asked the provider %d times", n)
	}
}

func TestCancelDoesNotWaitForASweep(t *testing.T) {
	r := newRig(t)
	r.setCalendar(occ("x", "", "A", base.Add(3*time.Hour), time.Hour, "111111111"))
	b := r.book(t, meetingwire.MeetingBookingRequest{Provider: "fake", EventID: "x"})
	block, inside := make(chan struct{}), make(chan struct{})
	r.p.set(func(p *fakeProvider) { p.blockCal, p.inCal = block, inside })
	r.clock.set(base.Add(refresh))
	go r.svc.Sweep(context.Background()) // stuck in a slow calendar read
	<-inside
	done := make(chan error, 1)
	go func() {
		_, err := r.svc.Cancel(context.Background(), b.ID, meetingwire.MeetingBookingRepeatOnce)
		done <- err
	}()
	if err := <-done; err != nil { // the sweep is still stuck: a cancel that waited for it never answers
		t.Fatal(err)
	}
	r.p.set(func(p *fakeProvider) { p.blockCal = nil })
	close(block)
}

func TestTheLoopLooksAtTheClockEveryMinute(t *testing.T) {
	r := newRig(t)
	r.book(t, meetingwire.MeetingBookingRequest{Input: "111111111", Start: base.Add(10 * 24 * time.Hour)})
	if wake := r.at(base); wake.After(base.Add(maxLoopWait)) {
		t.Fatalf("the loop sleeps until %v", wake)
	}
}

// ---- what a cancel covers ----

func TestACancelRefusesAnotherScope(t *testing.T) {
	r := newRig(t)
	r.setCalendar(occ("s_1", "s_0", "Sync", base.Add(time.Hour), time.Hour, "111111111"))
	b := r.book(t, series(meetingwire.MeetingBookingRequest{Provider: "fake", EventID: "s_1"}))
	if _, err := r.svc.Cancel(t.Context(), b.ID, meetingwire.MeetingBookingRepeatOnce); !errors.Is(err, meetingwire.ErrChanged) {
		t.Fatalf("a series cancelled as one meeting: %v", err)
	}
	if list := r.bookings(t); len(list) != 1 {
		t.Fatalf("bookings = %+v", list)
	}
	if _, err := r.svc.Cancel(t.Context(), b.ID, ""); !errors.Is(err, meetingwire.ErrBadInput) {
		t.Fatalf("a cancel that does not say what it expects: %v", err)
	}
}

// ---- what a booking shows ----

func TestAHeldOccurrenceShowsItsOwnDetails(t *testing.T) {
	r := newRig(t)
	r.p.set(func(p *fakeProvider) { p.joinState = meetingwire.MeetingJoinStateWaiting })
	start := base.Add(time.Hour)
	r.setCalendar(occ("s_1", "s_0", "A", start, time.Hour, "111111111"), occ("s_2", "s_0", "B", start.Add(24*time.Hour), time.Hour, "222222222"))
	r.p.calendar[1].Private = true
	r.book(t, series(meetingwire.MeetingBookingRequest{Provider: "fake", EventID: "s_1"}))
	r.at(start.Add(-time.Minute))
	r.at(start.Add(time.Minute))
	list := r.bookings(t)
	if len(list) != 1 || list[0].Next == nil || list[0].Next.EventID != "s_1" || list[0].Title != "A" ||
		list[0].MeetingDisplay != "111111111" || list[0].Private {
		t.Fatalf("the held occurrence shows another's details: %+v next=%+v", list, list[0].Next)
	}
}

func TestBookingATypedMeetingAgainFindsIt(t *testing.T) {
	r := newRig(t)
	r.p.set(func(p *fakeProvider) { p.joinState = meetingwire.MeetingJoinStateWaiting })
	start := base.Add(time.Hour)
	a := r.book(t, meetingwire.MeetingBookingRequest{Input: "111111111", Start: start})
	r.at(start.Add(-time.Minute))
	b := r.book(t, meetingwire.MeetingBookingRequest{Input: "111111111", Start: start})
	if a.ID != b.ID {
		t.Fatalf("booking the same typed meeting again made another booking: %s vs %s", a.ID, b.ID)
	}
	r.at(start)
	if n := r.p.notices(); len(n) != 0 || len(r.p.joined()) != 1 {
		t.Fatalf("notices=%q joins=%d", n, len(r.p.joined()))
	}
}

func TestAnUnreadablePasscodeIsShownAndNeverJoinedWithout(t *testing.T) {
	r := newRig(t)
	start := base.Add(time.Hour)
	r.book(t, meetingwire.MeetingBookingRequest{Input: "111111111", Start: start, Passcode: "2468"})
	// The key that sealed it is gone (an older build rotated it during a rollback).
	r.host.mu.Lock()
	r.host.settings[bookingsKey] = []byte(strings.ReplaceAll(string(r.host.settings[bookingsKey]), "sealed:2468", "old-key:2468"))
	r.host.mu.Unlock()
	r.svc = r.restart()
	list := r.bookings(t)
	if len(list) != 1 || !list[0].PasscodeUnreadable {
		t.Fatalf("an unreadable passcode is not shown: %+v", list)
	}
	r.at(start.Add(-time.Minute))
	if j := r.p.joined(); len(j) != 0 {
		t.Fatalf("joined without the passcode it needs: %+v", j)
	}
	want := i18n.T(i18n.En, "hub-meetings.booking_passcode_unreadable", i18n.Args{"meeting": meetingName(i18n.En, instance{Display: "111 111 111"})})
	if n := r.p.notices(); len(n) != 1 || n[0] != want {
		t.Fatalf("notices = %q, want %q", n, want)
	}
	// Booked again with its passcode: mended.
	r2 := newRig(t)
	r2.book(t, meetingwire.MeetingBookingRequest{Input: "111111111", Start: start, Passcode: "2468"})
	r2.host.mu.Lock()
	r2.host.settings[bookingsKey] = []byte(strings.ReplaceAll(string(r2.host.settings[bookingsKey]), "sealed:2468", "old-key:2468"))
	r2.host.mu.Unlock()
	r2.svc = r2.restart()
	if b := r2.book(t, meetingwire.MeetingBookingRequest{Input: "111111111", Start: start, Passcode: "2468"}); b.PasscodeUnreadable {
		t.Fatalf("booked again with its passcode, still unreadable: %+v", b)
	}
	r2.at(start.Add(-time.Minute))
	if j := r2.p.joined(); len(j) != 1 || j[0].Passcode != "2468" {
		t.Fatalf("joins = %+v", j)
	}
}

// ---- what a newer version kept ----

func TestWhatANewerVersionKeptIsKept(t *testing.T) {
	r := newRig(t)
	r.book(t, meetingwire.MeetingBookingRequest{Input: "111111111", Start: base.Add(3 * time.Hour)})
	var recs []map[string]any
	if err := json.Unmarshal([]byte(r.host.stored()), &recs); err != nil {
		t.Fatal(err)
	}
	for _, rec := range recs {
		if rec["kind"] == kindBooking {
			rec["future_field"] = map[string]any{"x": 1}
		}
	}
	recs = append(recs, map[string]any{"kind": "future_kind", "v": 2})
	raw, _ := json.Marshal(recs)
	r.host.mu.Lock()
	r.host.settings[bookingsKey] = raw
	r.host.mu.Unlock()
	r.svc = r.restart()
	r.book(t, meetingwire.MeetingBookingRequest{Input: "222222222", Start: base.Add(4 * time.Hour)})
	if s := r.host.stored(); !strings.Contains(s, `"future_field":{"x":1}`) || !strings.Contains(s, `"kind":"future_kind"`) {
		t.Fatalf("a field or record of a newer version was dropped: %s", s)
	}

	// A list written by a newer format is never written over.
	var newer []map[string]any
	_ = json.Unmarshal([]byte(r.host.stored()), &newer)
	newer[0]["schema"] = storeSchema + 1
	raw, _ = json.Marshal(newer)
	r.host.mu.Lock()
	r.host.settings[bookingsKey] = raw
	r.host.mu.Unlock()
	r.svc = r.restart()
	before := r.host.stored()
	if _, err := r.svc.Book(t.Context(), OwnerBooking(meetingwire.MeetingBookingRequest{Input: "333333333", Start: base.Add(5 * time.Hour)})); !errors.Is(err, meetingwire.ErrNotReady) {
		t.Fatalf("a change over a newer format answered %v", err)
	}
	if r.host.stored() != before {
		t.Fatal("a newer format was written over")
	}
}

// ---- the store stays one list ----

func TestTheBookingsAreOneListWithSealedPasscodes(t *testing.T) {
	r := newRig(t)
	r.book(t, meetingwire.MeetingBookingRequest{Input: "111111111", Start: base.Add(time.Hour), Passcode: "2468"})
	var recs []map[string]json.RawMessage
	if err := json.Unmarshal([]byte(r.host.stored()), &recs); err != nil {
		t.Fatalf("the bookings are not one list (the key rotation re-seals list items' fields): %v", err)
	}
	found := false
	for _, rec := range recs {
		if string(rec["kind"]) == `"booking"` && string(rec["passcode_enc"]) == `"sealed:2468"` {
			found = true
		}
	}
	if !found {
		t.Fatalf("no booking record with its sealed passcode: %s", r.host.stored())
	}
}

// keep the race detector's goroutines honest: a booking and a sweep at once.
func TestABookingAndASweepAtOnce(t *testing.T) {
	r := newRig(t)
	var wg sync.WaitGroup
	for i := range 10 {
		wg.Add(2)
		go func() {
			defer wg.Done()
			_, _ = r.svc.Book(context.Background(), OwnerBooking(meetingwire.MeetingBookingRequest{Input: fmt.Sprintf("%09d", 100000000+i), Start: base.Add(time.Duration(i+1) * time.Hour)}))
		}()
		go func() {
			defer wg.Done()
			r.svc.Sweep(context.Background())
		}()
	}
	wg.Wait()
	if list := r.bookings(t); len(list) != 10 {
		t.Fatalf("bookings = %d, want 10", len(list))
	}
}

func TestAMeetingThatIsDueComesFirstInTheSweepsReads(t *testing.T) {
	r := newRig(t)
	start := base.Add(time.Hour)
	due := occ("due", "", "Due", start, time.Hour, "111111111")
	cal := []meetingwire.Occurrence{due}
	for i := range 40 {
		cal = append(cal, occ(fmt.Sprintf("far_%02d", i), "", "Far", base.Add(time.Duration(48+i)*time.Hour), time.Hour, "222222222"))
	}
	r.setCalendar(cal...)
	for _, o := range cal {
		r.book(t, meetingwire.MeetingBookingRequest{Provider: "fake", EventID: o.Event})
	}
	// Every one leaves the view, so each needs a read by its id (they are still there, wherever they went): more reads
	// than one sweep makes. The due one must be among them.
	r.p.set(func(p *fakeProvider) { p.series, p.calendar = cal, nil })
	r.at(start.Add(-4 * time.Minute))
	if j := r.p.joined(); len(j) != 1 || j[0].Event != "due" {
		t.Fatalf("the due meeting waited behind the other reads: %+v", j)
	}
}

// ---- a provider turned off, another account, overruns and changes while waiting ----

func TestARevokedWaitIsStoppedEvenWithJoiningOff(t *testing.T) {
	r := newRig(t)
	start := base.Add(time.Hour)
	r.p.set(func(p *fakeProvider) { p.joinState = meetingwire.MeetingJoinStateWaiting })
	r.book(t, meetingwire.MeetingBookingRequest{Input: "111111111", Start: start})
	r.at(start.Add(-4 * time.Minute))
	join := r.p.joined()[0].JoinID
	r.p.set(func(p *fakeProvider) { p.state = meetingwire.BindingOff })
	if err := r.svc.Revoke(t.Context(), "fake"); err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(r.p.stops(), join) {
		t.Fatalf("a wait of a provider turned off was dropped without being stopped: stopped=%v", r.p.stops())
	}
}

func TestAnotherAccountsBookingsAreNotShown(t *testing.T) {
	r := newRig(t)
	start := base.Add(time.Hour)
	r.setCalendar(occ("x", "", "Board secret", start.Add(24*time.Hour), time.Hour, "222222222"))
	r.p.set(func(p *fakeProvider) { p.joinState = meetingwire.MeetingJoinStateWaiting })
	r.book(t, meetingwire.MeetingBookingRequest{Provider: "fake", EventID: "x"})
	r.book(t, meetingwire.MeetingBookingRequest{Input: "111111111", Start: start})
	r.at(start.Add(-4 * time.Minute)) // the typed one waits: it holds the assistant for account 1
	// The account changes; nothing has swept since.
	r.p.set(func(p *fakeProvider) { p.owner, p.joinState = "acct-2", meetingwire.MeetingJoinStateJoined })
	if list := r.bookings(t); len(list) != 0 {
		t.Fatalf("account 2 sees account 1's bookings: %+v", list)
	}
	j, err := r.svc.Join(t.Context(), meetingwire.MeetingJoinRequest{Input: "333333333"})
	if err != nil || j.State != meetingwire.MeetingJoinStateJoined {
		t.Fatalf("account 2's join now was refused as busy by account 1's hold: %+v, %v", j, err)
	}
}

func TestAMeetingMissedBehindAnOverrunIsTold(t *testing.T) {
	t.Run("booked", func(t *testing.T) {
		r := newRig(t)
		a := base.Add(time.Hour)
		r.p.set(func(p *fakeProvider) { p.joinState = meetingwire.MeetingJoinStateWaiting })
		r.setCalendar(occ("a", "", "A", a, time.Hour, "111111111"), occ("b", "", "B", a.Add(time.Hour), 30*time.Minute, "222222222"))
		r.book(t, meetingwire.MeetingBookingRequest{Provider: "fake", EventID: "a"})
		r.book(t, meetingwire.MeetingBookingRequest{Provider: "fake", EventID: "b"})
		r.at(a.Add(-4 * time.Minute))
		first := r.p.joined()[0].JoinID
		r.p.set(func(p *fakeProvider) { p.holds[first] = meetingwire.HoldInMeeting })
		r.at(a.Add(55 * time.Minute))           // b's turn: a still holds the assistant, b waits
		r.at(a.Add(time.Hour + 31*time.Minute)) // a overran past b's end
		want := i18n.T(i18n.En, "hub-meetings.booking_skipped_busy", i18n.Args{"meeting": "“B”", "other": "“A”"})
		if n := r.p.notices(); len(n) != 1 || n[0] != want {
			t.Fatalf("a meeting missed behind one that overran: notices=%q, want %q", n, want)
		}
	})
	t.Run("noticed after the one before let go", func(t *testing.T) {
		r := newRig(t)
		a := base.Add(time.Hour)
		r.p.set(func(p *fakeProvider) { p.joinState = meetingwire.MeetingJoinStateWaiting })
		r.setCalendar(occ("a", "", "A", a, time.Hour, "111111111"), occ("b", "", "B", a.Add(time.Hour), 30*time.Minute, "222222222"))
		r.book(t, meetingwire.MeetingBookingRequest{Provider: "fake", EventID: "a"})
		r.book(t, meetingwire.MeetingBookingRequest{Provider: "fake", EventID: "b"})
		r.at(a.Add(-4 * time.Minute))
		first := r.p.joined()[0].JoinID
		r.p.set(func(p *fakeProvider) { p.holds[first] = meetingwire.HoldInMeeting })
		r.at(a.Add(55 * time.Minute)) // b's turn: it waits behind a
		// The hub is away while a overruns b; a has let go by the time it is back.
		r.p.set(func(p *fakeProvider) { p.holds[first] = meetingwire.HoldNone })
		r.svc = r.restart()
		r.at(a.Add(time.Hour + 31*time.Minute))
		want := i18n.T(i18n.En, "hub-meetings.booking_skipped_busy", i18n.Args{"meeting": "“B”", "other": "“A”"})
		if n := r.p.notices(); len(n) != 1 || n[0] != want {
			t.Fatalf("a meeting missed behind one that let go meanwhile: notices=%q, want %q", n, want)
		}
		if j := r.p.joined(); len(j) != 1 {
			t.Fatalf("the missed meeting was joined after it ended: %+v", j)
		}
	})
	t.Run("join now", func(t *testing.T) {
		r := newRig(t)
		if _, err := r.svc.Join(t.Context(), meetingwire.MeetingJoinRequest{Input: "111111111"}); err != nil {
			t.Fatal(err)
		}
		r.book(t, meetingwire.MeetingBookingRequest{Input: "222222222", Start: base.Add(70 * time.Minute)})
		r.at(base.Add(66 * time.Minute))
		r.at(base.Add(2*time.Hour + 11*time.Minute)) // the meeting joined now still goes on past the booked one's hour
		if n := r.p.notices(); len(n) != 1 {
			t.Fatalf("a meeting missed behind a join now that overran was not told: %q", n)
		}
	})
}

func TestAnEarlierMeetingThatDoesNotOverlapLetsTheLaterOneWait(t *testing.T) {
	r := newRig(t)
	h := base.Add(2 * time.Hour) // 10:00 – 11:00
	r.p.set(func(p *fakeProvider) { p.joinState = meetingwire.MeetingJoinStateWaiting })
	r.setCalendar(occ("h", "", "Later", h, time.Hour, "111111111"), occ("c", "", "Earlier", h.Add(-30*time.Minute), 30*time.Minute, "222222222"))
	r.book(t, meetingwire.MeetingBookingRequest{Provider: "fake", EventID: "h"})
	r.at(h.Add(-5 * time.Minute)) // 09:55: h waits
	first := r.p.joined()[0].JoinID
	r.book(t, meetingwire.MeetingBookingRequest{Provider: "fake", EventID: "c"}) // 09:30 – 10:00, going on
	r.at(h.Add(-4 * time.Minute))
	if n := r.p.notices(); len(n) != 0 {
		t.Fatalf("a meeting that does not overlap was told as skipped: %q", n)
	}
	if list := r.bookings(t); len(list) != 2 {
		t.Fatalf("the later booking was dropped for one that does not overlap it: %+v", list)
	}
	joins := r.p.joined()
	if len(joins) != 2 || joins[1].Event != "c" || !slices.Contains(r.p.stops(), first) {
		t.Fatalf("joins=%+v stopped=%v: the earlier one is joined once the later one's early wait let go", joins, r.p.stops())
	}
	r.p.set(func(p *fakeProvider) { p.holds[joins[1].JoinID] = meetingwire.HoldNone }) // the earlier one ended at 10:00
	r.at(h.Add(time.Minute))
	if joins = r.p.joined(); len(joins) != 3 || joins[2].Event != "h" {
		t.Fatalf("the later meeting was not joined after the earlier one let go: %+v", joins)
	}
}

func TestAWaitLetsGoBeforeItsChangedMeetingIsHandedOver(t *testing.T) {
	r := newRig(t)
	start := base.Add(time.Hour)
	r.p.set(func(p *fakeProvider) { p.joinState = meetingwire.MeetingJoinStateWaiting })
	r.setCalendar(occ("x", "", "A", start, time.Hour, "111111111"))
	r.book(t, meetingwire.MeetingBookingRequest{Provider: "fake", EventID: "x"})
	r.at(start.Add(-5 * time.Minute))
	// The same meeting gets another number, starting just as before: its wait must let go before the new one is asked.
	r.p.set(func(p *fakeProvider) { p.calendar[0] = occ("x", "", "A", start, time.Hour, "222222222") })
	r.at(start.Add(11 * time.Minute))
	if r.p.overlapped {
		t.Fatalf("a second join was asked while the first still waited: joins=%+v stopped=%v", r.p.joined(), r.p.stops())
	}
	if j := r.p.joined(); len(j) != 2 || j[1].Meeting != "222222222" {
		t.Fatalf("joins = %+v, want the meeting again with its new number", j)
	}
}

// A wait that takes a while to let go keeps the moved meeting: it is joined at its new time once the wait ended.
func TestAWaitSlowToLetGoStillJoinsItsMovedMeeting(t *testing.T) {
	r := newRig(t)
	start := base.Add(time.Hour)
	r.p.set(func(p *fakeProvider) { p.joinState = meetingwire.MeetingJoinStateWaiting })
	r.setCalendar(occ("x", "", "A", start, time.Hour, "111111111"))
	r.book(t, meetingwire.MeetingBookingRequest{Provider: "fake", EventID: "x"})
	r.at(start.Add(-5 * time.Minute))
	moved := start.Add(2 * time.Hour)
	r.p.set(func(p *fakeProvider) {
		p.calendar[0] = occ("x", "", "A", moved, time.Hour, "111111111")
		p.slowStops = 1
	})
	r.at(start.Add(11 * time.Minute)) // asked to stop: the wait has not let go yet
	if j := r.p.joined(); len(j) != 1 {
		t.Fatalf("joins = %+v: nothing else is asked while the wait has not let go", j)
	}
	r.at(start.Add(12 * time.Minute)) // it let go
	if list := r.bookings(t); len(list) != 1 || list[0].Next == nil || !list[0].Next.Start.Equal(moved) {
		t.Fatalf("bookings = %+v, want the booking kept for its moved meeting", list)
	}
	r.at(moved.Add(-4 * time.Minute))
	if j := r.p.joined(); len(j) != 2 || r.p.overlapped {
		t.Fatalf("joins = %+v (two at once: %v), want the moved meeting joined at its new time", j, r.p.overlapped)
	}
}

// A wait at a provider switched off is asked to stop, and its stop is kept until the provider says it let go: turned on
// again, the wait is stopped then, never left waiting with nothing of it kept.
func TestAStopAtAProviderSwitchedOffIsKeptUntilTheWaitLetsGo(t *testing.T) {
	r := newRig(t)
	start := base.Add(time.Hour)
	r.p.set(func(p *fakeProvider) { p.joinState = meetingwire.MeetingJoinStateWaiting })
	r.book(t, meetingwire.MeetingBookingRequest{Input: "111111111", Start: start})
	r.at(start.Add(-5 * time.Minute))
	join := r.p.joined()[0].JoinID
	r.p.set(func(p *fakeProvider) { p.state, p.slowStops = meetingwire.BindingOff, 1 })
	r.at(start.Add(-4 * time.Minute)) // revoked: asked to stop once, and it has not let go yet
	r.p.set(func(p *fakeProvider) { p.state = meetingwire.BindingReady })
	r.at(start.Add(10 * time.Minute))
	r.p.mu.Lock()
	held := r.p.holds[join]
	r.p.mu.Unlock()
	if held != meetingwire.HoldNone {
		t.Fatalf("the wait still holds after joining was turned on again (stopped %v): %s", r.p.stops(), held)
	}
}

// Every meeting queued behind one that overruns is told when it is missed, not only the first of them.
func TestEveryMeetingQueuedBehindAnOverrunIsTold(t *testing.T) {
	r := newRig(t)
	a := base.Add(time.Hour) // 09:00 – 10:00, overruns to 10:25
	r.setCalendar(occ("a", "", "A", a, time.Hour, "111111111"), occ("b", "", "B", a.Add(time.Hour), 30*time.Minute, "222222222"),
		occ("c", "", "C", a.Add(65*time.Minute), 15*time.Minute, "333333333"))
	for _, id := range []meetingwire.MeetingEventID{"a", "b", "c"} {
		r.book(t, meetingwire.MeetingBookingRequest{Provider: "fake", EventID: id})
	}
	r.at(a.Add(-4 * time.Minute))
	first := r.p.joined()[0].JoinID
	r.at(a.Add(56 * time.Minute)) // b's turn: it waits behind a
	r.at(a.Add(62 * time.Minute)) // c's turn: it waits too
	r.p.set(func(p *fakeProvider) { p.holds[first] = meetingwire.HoldNone })
	r.at(a.Add(86 * time.Minute)) // a let go at 10:25: b is joined late; c ended at 10:20
	want := i18n.T(i18n.En, "hub-meetings.booking_skipped_busy", i18n.Args{"meeting": "“C”", "other": "“A”"})
	if n := r.p.notices(); len(n) != 1 || n[0] != want {
		t.Fatalf("notices = %q, want %q", n, want)
	}
	if j := r.p.joined(); len(j) != 2 || j[1].Event != "b" {
		t.Fatalf("joins = %+v, want b joined late", j)
	}
}

// A meeting whose turn came while the hold's provider could not tell where it was (after a restart) is told when it
// was missed, once that provider can tell again.
func TestAMeetingMissedWhileTheHoldCouldNotBeToldIsTold(t *testing.T) {
	r := newRig(t)
	other := newFakeProvider()
	other.id = "other"
	r.host.mu.Lock()
	r.host.providers = append(r.host.providers, other)
	r.host.mu.Unlock()
	a := base.Add(time.Hour) // 09:00 – 10:00 at fake, overrunning
	r.setCalendar(occ("a", "", "A", a, time.Hour, "111111111"))
	r.book(t, meetingwire.MeetingBookingRequest{Provider: "fake", EventID: "a"})
	r.book(t, meetingwire.MeetingBookingRequest{Provider: "other", Input: "222222222", Start: a.Add(time.Hour)}) // 10:00
	r.at(a.Add(-4 * time.Minute))
	first := r.p.joined()[0].JoinID
	r.p.set(func(p *fakeProvider) { p.state = meetingwire.BindingUnknown })
	r.svc = r.restart()
	r.at(a.Add(56 * time.Minute)) // other's turn, while fake cannot tell
	r.at(a.Add(2*time.Hour + 5*time.Minute))
	r.p.set(func(p *fakeProvider) { p.state, p.holds[first] = meetingwire.BindingReady, meetingwire.HoldNone })
	r.at(a.Add(2*time.Hour + 10*time.Minute))
	if n := other.notices(); len(n) != 1 || !strings.Contains(n[0], "“A”") {
		t.Fatalf("the meeting missed behind a hold that could not be told was not told: %q", n)
	}
	if len(other.joined()) != 0 {
		t.Fatalf("joined after it ended: %+v", other.joined())
	}
}

// A wait that never lets go keeps the hold; a meeting missed behind it meanwhile is told once it does, and the
// stopped meeting itself is never told as missed behind its own wait.
func TestAMeetingMissedBehindAWaitThatWouldNotStopIsTold(t *testing.T) {
	r := newRig(t)
	x := base.Add(time.Hour) // 09:00 – 10:00
	r.p.set(func(p *fakeProvider) { p.joinState = meetingwire.MeetingJoinStateWaiting })
	r.setCalendar(occ("x", "", "Stuck", x, time.Hour, "111111111"), occ("y", "", "Y", x.Add(time.Hour), 30*time.Minute, "222222222"))
	r.book(t, meetingwire.MeetingBookingRequest{Provider: "fake", EventID: "x"})
	r.book(t, meetingwire.MeetingBookingRequest{Provider: "fake", EventID: "y"})
	r.at(x.Add(-5 * time.Minute))
	r.p.set(func(p *fakeProvider) {
		p.calendar[0] = occ("x", "", "Stuck", x, time.Hour, "999999999")
		p.slowStops = 1 << 20
	})
	for _, m := range []time.Duration{-4, 12, 30, 56, 62, 75, 91} {
		r.at(x.Add(m * time.Minute))
	}
	r.p.set(func(p *fakeProvider) { p.slowStops = 0 })
	r.at(x.Add(92 * time.Minute))
	r.at(x.Add(93 * time.Minute))
	want := i18n.T(i18n.En, "hub-meetings.booking_skipped_busy", i18n.Args{"meeting": "“Y”", "other": "“Stuck”"})
	if n := r.p.notices(); len(n) != 1 || n[0] != want {
		t.Fatalf("notices = %q, want only %q", n, want)
	}
}

// A series occurrence whose turn came behind another meeting, and that the calendar says ended when it is asked
// about again, is told as missed.
func TestASeriesOccurrenceThatEndedBehindAnotherMeetingIsTold(t *testing.T) {
	r := newRig(t)
	a := base.Add(time.Hour) // 09:00 – 10:00, overrunning
	s1 := a.Add(time.Hour)   // 10:00 – 11:00, shortened to 10:00 – 10:03
	r.setCalendar(occ("a", "", "A", a, time.Hour, "111111111"), occ("s1", "s", "Standup", s1, time.Hour, "222222222"),
		occ("s2", "s", "Standup", s1.Add(24*time.Hour), time.Hour, "222222222"))
	r.book(t, meetingwire.MeetingBookingRequest{Provider: "fake", EventID: "a"})
	r.book(t, series(meetingwire.MeetingBookingRequest{Provider: "fake", EventID: "s1"}))
	r.at(a.Add(-4 * time.Minute))
	r.at(a.Add(50 * time.Minute))
	r.at(a.Add(56 * time.Minute)) // s1's turn: it waits behind a
	r.p.set(func(p *fakeProvider) { p.calendar[1].End = s1.Add(3 * time.Minute) })
	r.at(a.Add(64 * time.Minute)) // asked again before its hand-over: it is over
	want := i18n.T(i18n.En, "hub-meetings.booking_skipped_busy", i18n.Args{"meeting": "“Standup”", "other": "“A”"})
	if n := r.p.notices(); len(n) != 1 || n[0] != want {
		t.Fatalf("notices = %q, want %q", n, want)
	}
}

// A series' renumbered occurrence stays its next while its old wait is being stopped, even when the calendar is read
// meanwhile, and is joined with its new number once the wait let go.
func TestAStoppingWaitKeepsItsSeriesOccurrenceNext(t *testing.T) {
	r := newRig(t)
	s1 := base.Add(time.Hour)
	r.p.set(func(p *fakeProvider) { p.joinState = meetingwire.MeetingJoinStateWaiting })
	r.setCalendar(occ("s1", "s", "Standup", s1, time.Hour, "111111111"), occ("s2", "s", "Standup", s1.Add(24*time.Hour), time.Hour, "999999999"))
	r.book(t, series(meetingwire.MeetingBookingRequest{Provider: "fake", EventID: "s1"}))
	r.at(s1.Add(-5 * time.Minute))
	r.p.set(func(p *fakeProvider) {
		p.calendar[0] = occ("s1", "s", "Standup", s1, time.Hour, "222222222")
		p.slowStops = 1 << 20
	})
	r.at(s1.Add(10 * time.Minute)) // the calendar read says it was renumbered: its wait is stopping
	r.at(s1.Add(25 * time.Minute)) // the calendar is read again while it is still stopping
	r.p.set(func(p *fakeProvider) { p.slowStops = 0 })
	r.at(s1.Add(26 * time.Minute))
	r.at(s1.Add(27 * time.Minute))
	if j := r.p.joined(); len(j) != 2 || j[1].Event != "s1" || j[1].Meeting != "222222222" {
		t.Fatalf("joins = %+v, want s1 again with its new number", j)
	}
}

// An old wait that gets into its meeting while it is being stopped stays in it: nothing is told as an overlap with
// itself, and the booking is kept.
func TestAStoppingWaitThatGotInIsNotAnOverlapWithItself(t *testing.T) {
	r := newRig(t)
	start := base.Add(time.Hour)
	r.p.set(func(p *fakeProvider) { p.joinState = meetingwire.MeetingJoinStateWaiting })
	r.setCalendar(occ("x", "", "Standup", start, time.Hour, "111111111"))
	r.book(t, meetingwire.MeetingBookingRequest{Provider: "fake", EventID: "x"})
	r.at(start.Add(-16 * time.Minute))
	r.at(start.Add(-5 * time.Minute))
	join := r.p.joined()[0].JoinID
	r.p.set(func(p *fakeProvider) {
		p.calendar[0] = occ("x", "", "Standup", start, time.Hour, "222222222")
		p.slowStops = 1 << 20
	})
	r.at(start.Add(-time.Minute)) // the calendar read says it was renumbered: its wait is stopping
	r.p.set(func(p *fakeProvider) { p.holds[join] = meetingwire.HoldInMeeting })
	r.at(start.Add(time.Minute))
	if n := r.p.notices(); len(n) != 0 {
		t.Fatalf("told an overlap with itself: %q", n)
	}
	if list := r.bookings(t); len(list) != 1 || list[0].Next == nil || list[0].Next.JoinState != meetingwire.MeetingJoinStateJoined {
		t.Fatalf("bookings = %+v, want the booking kept, in its meeting", list)
	}
	if j := r.p.joined(); len(j) != 1 {
		t.Fatalf("joins = %+v, want none asked again", j)
	}
}

// A booked meeting that cannot be joined is told: its number is not one the provider can join, or the provider never
// answered before it ended.
func TestABookedMeetingThatCouldNotBeJoinedIsTold(t *testing.T) {
	t.Run("not joinable", func(t *testing.T) {
		r := newRig(t)
		r.p.set(func(p *fakeProvider) { p.joinErr = meetingwire.ErrBadInput })
		r.setCalendar(occ("x", "", "A", base.Add(time.Hour), time.Hour, "111111111"))
		r.book(t, meetingwire.MeetingBookingRequest{Provider: "fake", EventID: "x"})
		r.at(base.Add(56 * time.Minute))
		want := i18n.T(i18n.En, "hub-meetings.booking_not_joinable", i18n.Args{"meeting": "“A”"})
		if n := r.p.notices(); len(n) != 1 || n[0] != want {
			t.Fatalf("notices = %q, want %q", n, want)
		}
	})
	t.Run("no answer", func(t *testing.T) {
		r := newRig(t)
		r.p.set(func(p *fakeProvider) { p.joinErr = errors.New("connection reset") })
		r.setCalendar(occ("x", "", "A", base.Add(time.Hour), time.Hour, "111111111"))
		r.book(t, meetingwire.MeetingBookingRequest{Provider: "fake", EventID: "x"})
		for m := 56; m <= 125; m += 3 {
			r.at(base.Add(time.Duration(m) * time.Minute))
		}
		want := i18n.T(i18n.En, "hub-meetings.booking_no_answer", i18n.Args{"meeting": "“A”"})
		if n := r.p.notices(); len(n) != 1 || n[0] != want {
			t.Fatalf("notices = %q, want %q", n, want)
		}
		if list := r.bookings(t); len(list) != 0 {
			t.Fatalf("bookings = %+v", list)
		}
	})
}

// A hold at a provider switched off does not keep another provider's join now out.
func TestAHoldAtAProviderSwitchedOffDoesNotBlockJoinNow(t *testing.T) {
	r := newRig(t)
	other := newFakeProvider()
	other.id = "other"
	r.host.mu.Lock()
	r.host.providers = append(r.host.providers, other)
	r.host.mu.Unlock()
	r.p.set(func(p *fakeProvider) { p.joinState = meetingwire.MeetingJoinStateWaiting })
	r.book(t, meetingwire.MeetingBookingRequest{Provider: "fake", Input: "111111111", Start: base.Add(time.Hour)})
	r.at(base.Add(56 * time.Minute))
	r.p.set(func(p *fakeProvider) { p.state = meetingwire.BindingOff })
	j, err := r.svc.Join(t.Context(), meetingwire.MeetingJoinRequest{Provider: "other", Input: "222222222"})
	if err != nil || j.State != meetingwire.MeetingJoinStateJoined {
		t.Fatalf("join now at another provider: %+v, %v", j, err)
	}
}

func TestAHandOverAskedAgainNeverJoinsWithoutItsUnreadablePasscode(t *testing.T) {
	r := newRig(t)
	start := base.Add(time.Hour)
	r.p.set(func(p *fakeProvider) { p.joinErr, p.joinTaken = errors.New("connection reset"), false })
	r.book(t, meetingwire.MeetingBookingRequest{Input: "111111111", Start: start, Passcode: "2468"})
	r.at(start.Add(-4 * time.Minute)) // asked, never answered: pending
	r.host.mu.Lock()
	r.host.settings[bookingsKey] = []byte(strings.ReplaceAll(string(r.host.settings[bookingsKey]), "sealed:2468", "old-key:2468"))
	r.host.mu.Unlock()
	r.svc = r.restart()
	r.p.set(func(p *fakeProvider) { p.joinErr = nil })
	r.at(start.Add(-2 * time.Minute))
	if j := r.p.joined(); len(j) != 0 {
		t.Fatalf("a pending hand-over was asked again without the passcode it needs: %+v", j)
	}
	if n := r.p.notices(); len(n) != 1 || !strings.Contains(n[0], "111") {
		t.Fatalf("notices = %q", n)
	}
}

func TestBookingsOfTheFirstFormatAreRankedByWhenTheyWereMade(t *testing.T) {
	r := newRig(t)
	start := base.Add(time.Hour)
	old := func(id, no string, made time.Time) map[string]any {
		return map[string]any{"id": id, "provider": "fake", "repeat": "once", "source": "owner", "owner": "acct-1",
			"created": made, "typed": map[string]any{"meeting": no, "start": start},
			"first": map[string]any{"start": start, "meeting": no, "display": no}, "next": map[string]any{"start": start, "meeting": no, "display": no}}
	}
	raw, _ := json.Marshal([]any{old("bk-later", "222222222", base.Add(time.Minute)), old("bk-first", "111111111", base)})
	r.host.mu.Lock()
	r.host.settings[bookingsKey] = raw
	r.host.mu.Unlock()
	r.svc = r.restart()
	list := r.bookings(t)
	firsts := 0
	for _, b := range list {
		if b.OverlapFirst {
			firsts++
		}
	}
	if len(list) != 2 || firsts != 1 {
		t.Fatalf("two bookings at the same start: exactly one is first, got %d of %+v", firsts, list)
	}
	r.at(start.Add(-4 * time.Minute))
	if j := r.p.joined(); len(j) != 1 || j[0].Meeting != "111111111" {
		t.Fatalf("joins = %+v, want the one made first", j)
	}
}

// ---- meetings moved, held twice, never answered or got into while stopping ----

// A meeting waiting behind another that its organizer moved earlier, and that is over by the time the calendar says
// so, was missed behind that other meeting: the owner is told, a once booking and a series occurrence alike.
func TestAMeetingMovedEarlierThatEndedBehindAnotherIsTold(t *testing.T) {
	t.Run("once", func(t *testing.T) {
		r := newRig(t)
		a := base.Add(time.Hour)
		r.setCalendar(
			occ("a", "", "A", a, time.Hour, "111111111"),
			occ("b", "", "B", a.Add(time.Hour), time.Hour, "222222222"),
		)
		r.book(t, meetingwire.MeetingBookingRequest{Provider: "fake", EventID: "a"})
		r.book(t, meetingwire.MeetingBookingRequest{Provider: "fake", EventID: "b"})
		r.at(a.Add(-4 * time.Minute)) // A joined
		r.at(a.Add(56 * time.Minute)) // B's turn came behind A, which overruns
		r.p.set(func(p *fakeProvider) {
			p.calendar[1] = occ("b", "", "B", a.Add(45*time.Minute), 13*time.Minute, "222222222")
		})
		r.at(a.Add(72 * time.Minute)) // read again: B was at 09:45-09:58, over
		if list := r.bookings(t); len(list) != 1 || list[0].Title != "A" {
			t.Fatalf("bookings = %+v, want B gone", list)
		}
		if n := r.p.notices(); len(n) != 1 || !strings.Contains(n[0], "“B”") || !strings.Contains(n[0], "“A”") {
			t.Fatalf("B, moved earlier and missed behind A, was not told: %q", n)
		}
	})
	t.Run("series", func(t *testing.T) {
		r := newRig(t)
		a := base.Add(time.Hour)
		s1 := a.Add(time.Hour)
		r.setCalendar(
			occ("a", "", "A", a, time.Hour, "111111111"),
			occ("s1", "s", "Standup", s1, time.Hour, "222222222"),
			occ("s2", "s", "Standup", s1.Add(24*time.Hour), time.Hour, "222222222"),
		)
		r.book(t, meetingwire.MeetingBookingRequest{Provider: "fake", EventID: "a"})
		r.book(t, series(meetingwire.MeetingBookingRequest{Provider: "fake", EventID: "s1"}))
		r.at(a.Add(-4 * time.Minute))
		r.at(a.Add(50 * time.Minute))
		r.at(a.Add(56 * time.Minute)) // s1's turn came behind A
		r.p.set(func(p *fakeProvider) {
			p.calendar[1] = occ("s1", "s", "Standup", a.Add(50*time.Minute), 12*time.Minute, "222222222")
		})
		r.at(a.Add(64 * time.Minute)) // asked right before its hand-over: at 09:50-10:02, over
		if n := r.p.notices(); len(n) != 1 || !strings.Contains(n[0], "“Standup”") || !strings.Contains(n[0], "“A”") {
			t.Fatalf("the occurrence moved earlier and missed behind A was not told: %q", n)
		}
	})
}

// Booking the whole series while a once booking of one of its meetings holds the assistant goes on from the meeting
// after that one: the two are never an overlap of the assistant with itself, and nothing is told.
func TestASeriesBookedWhileOneOfItsMeetingsIsHeldGoesOnFromTheNext(t *testing.T) {
	r := newRig(t)
	s1 := base.Add(time.Hour)
	s2 := s1.Add(24 * time.Hour)
	r.setCalendar(
		occ("s1", "s", "Standup", s1, time.Hour, "111111111"),
		occ("s2", "s", "Standup", s2, time.Hour, "111111111"),
	)
	r.book(t, meetingwire.MeetingBookingRequest{Provider: "fake", EventID: "s1"})
	r.at(s1.Add(-4 * time.Minute))
	if len(r.p.joined()) != 1 {
		t.Fatalf("s1 was not handed over: %+v", r.p.joined())
	}
	sb := r.book(t, series(meetingwire.MeetingBookingRequest{Provider: "fake", EventID: "s1"}))
	if sb.Next == nil || sb.Next.EventID != "s2" {
		t.Fatalf("the series goes on from %+v, want s2", sb.Next)
	}
	for _, b := range r.bookings(t) {
		if len(b.Overlaps) > 0 {
			t.Fatalf("booking %s (%s) overlaps %v: the same meeting is no overlap", b.ID, b.Repeat, b.Overlaps)
		}
	}
	r.at(s1.Add(-3 * time.Minute))
	if n := r.p.notices(); len(n) != 0 || len(r.p.joined()) != 1 {
		t.Fatalf("notices=%q joins=%+v: s1 is joined once and nothing is told", n, r.p.joined())
	}
}

// A booked meeting the provider never answered for is given up when it ends, not when its next try would have come:
// the meeting right after it is joined, and the owner is told only that the first got no answer.
func TestAMeetingThatNeverAnsweredDoesNotHoldTheNextPastItsEnd(t *testing.T) {
	r := newRig(t)
	a := base.Add(time.Hour)     // 09:00-09:15
	b := a.Add(15 * time.Minute) // 09:15-09:24
	r.setCalendar(
		occ("a", "", "FlakyA", a, 15*time.Minute, "111111111"),
		occ("b", "", "ImportantB", b, 9*time.Minute, "222222222"),
	)
	r.book(t, meetingwire.MeetingBookingRequest{Provider: "fake", EventID: "a"})
	r.book(t, meetingwire.MeetingBookingRequest{Provider: "fake", EventID: "b"})
	r.p.set(func(p *fakeProvider) { p.joinErr = errors.New("temporary 503") })
	for _, m := range []time.Duration{-5, -4, -2, 2, 10} { // the try at 09:10 would wait until 09:25
		r.at(a.Add(m * time.Minute))
	}
	r.p.set(func(p *fakeProvider) { p.joinErr = nil })
	if wake := r.at(a.Add(14 * time.Minute)); wake.After(a.Add(15 * time.Minute)) {
		t.Fatalf("the loop sleeps past A's end: wakes at %v", wake)
	}
	r.at(a.Add(15 * time.Minute))
	if j := r.p.joined(); len(j) != 1 || j[0].Event != "b" {
		t.Fatalf("joins = %+v, want B joined at its start", j)
	}
	want := i18n.T(i18n.En, "hub-meetings.booking_no_answer", i18n.Args{"meeting": "“FlakyA”"})
	if n := r.p.notices(); len(n) != 1 || n[0] != want {
		t.Fatalf("notices = %q, want only %q", n, want)
	}
}

// A stopping wait that gets into its meeting after its series moved on to a later occurrence (the moved one was
// postponed past it) is that occurrence handed over all the same: it is never joined again at its old time.
func TestAStoppingWaitThatGotInAfterItsSeriesMovedOnIsHandedOver(t *testing.T) {
	r := newRig(t)
	s1 := base.Add(time.Hour)
	s2 := s1.Add(2 * time.Hour)
	r.p.set(func(p *fakeProvider) { p.joinState = meetingwire.MeetingJoinStateWaiting })
	r.setCalendar(
		occ("s1", "s", "Standup", s1, time.Hour, "111111111"),
		occ("s2", "s", "Standup", s2, time.Hour, "222222222"),
	)
	r.book(t, series(meetingwire.MeetingBookingRequest{Provider: "fake", EventID: "s1"}))
	r.at(s1.Add(-16 * time.Minute))
	r.at(s1.Add(-5 * time.Minute))
	first := r.p.joined()[0].JoinID
	r.p.set(func(p *fakeProvider) {
		p.calendar[0] = occ("s1", "s", "Standup", s1.Add(4*time.Hour), time.Hour, "333333333") // after s2
		p.slowStops = 1 << 20
	})
	r.at(s1.Add(-time.Minute)) // read again: the wait is stopping, the series' next stays s2
	r.p.set(func(p *fakeProvider) { p.holds[first] = meetingwire.HoldInMeeting })
	r.at(s1.Add(time.Minute))
	var b *booking
	for _, bk := range r.svc.snapshot().bookings {
		b = bk
	}
	if b == nil || !b.done(instance{Event: "s1", Start: s1}) {
		t.Fatalf("the occurrence got into is not handed over: %+v", b)
	}
}

// Nothing is told of a meeting the owner cancelled or skipped while it waited behind another, and a meeting missed
// that way is told once however many sweeps saw it.
func TestAMeetingWaitingBehindAnotherIsToldOnceAndOnlyWhileBooked(t *testing.T) {
	t.Run("cancelled", func(t *testing.T) {
		r := newRig(t)
		a := base.Add(time.Hour)
		r.setCalendar(occ("a", "", "A", a, time.Hour, "111111111"), occ("b", "", "B", a.Add(time.Hour), 30*time.Minute, "222222222"))
		r.book(t, meetingwire.MeetingBookingRequest{Provider: "fake", EventID: "a"})
		bb := r.book(t, meetingwire.MeetingBookingRequest{Provider: "fake", EventID: "b"})
		r.at(a.Add(-4 * time.Minute))
		first := r.p.joined()[0].JoinID
		r.at(a.Add(56 * time.Minute))
		if _, err := r.svc.Cancel(t.Context(), bb.ID, meetingwire.MeetingBookingRepeatOnce); err != nil {
			t.Fatal(err)
		}
		r.p.set(func(p *fakeProvider) { p.holds[first] = meetingwire.HoldNone })
		r.at(a.Add(95 * time.Minute))
		if n := r.p.notices(); len(n) != 0 {
			t.Fatalf("a cancelled booking was told: %q", n)
		}
	})
	t.Run("skipped", func(t *testing.T) {
		r := newRig(t)
		a := base.Add(time.Hour)
		s1 := a.Add(time.Hour)
		r.setCalendar(occ("a", "", "A", a, time.Hour, "111111111"), occ("s1", "s", "Standup", s1, 30*time.Minute, "222222222"),
			occ("s2", "s", "Standup", s1.Add(24*time.Hour), 30*time.Minute, "222222222"))
		r.book(t, meetingwire.MeetingBookingRequest{Provider: "fake", EventID: "a"})
		sb := r.book(t, series(meetingwire.MeetingBookingRequest{Provider: "fake", EventID: "s1"}))
		r.at(a.Add(-4 * time.Minute))
		first := r.p.joined()[0].JoinID
		r.at(a.Add(56 * time.Minute))
		if _, err := r.svc.Skip(t.Context(), sb.ID, "s1"); err != nil {
			t.Fatal(err)
		}
		r.p.set(func(p *fakeProvider) { p.holds[first] = meetingwire.HoldNone })
		r.at(a.Add(95 * time.Minute))
		if n := r.p.notices(); len(n) != 0 {
			t.Fatalf("a skipped occurrence was told: %q", n)
		}
	})
	t.Run("once", func(t *testing.T) {
		r := newRig(t)
		a := base.Add(time.Hour)
		r.setCalendar(occ("a", "", "A", a, time.Hour, "111111111"), occ("b", "", "B", a.Add(time.Hour), 20*time.Minute, "222222222"))
		r.book(t, meetingwire.MeetingBookingRequest{Provider: "fake", EventID: "a"})
		r.book(t, meetingwire.MeetingBookingRequest{Provider: "fake", EventID: "b"})
		r.at(a.Add(-4 * time.Minute))
		for m := 55; m <= 95; m += 5 {
			r.at(a.Add(time.Duration(m) * time.Minute))
		}
		if n := r.p.notices(); len(n) != 1 {
			t.Fatalf("told %d times: %q", len(n), n)
		}
	})
}

// A booking of a provider left out of the build is kept untouched: never marked as waiting behind another meeting.
func TestABookingOfAProviderLeftOutIsNeverMarkedBehind(t *testing.T) {
	r := newRig(t)
	other := newFakeProvider()
	other.id = "other"
	r.host.mu.Lock()
	r.host.providers = append(r.host.providers, other)
	r.host.mu.Unlock()
	a := base.Add(time.Hour)
	r.setCalendar(occ("a", "", "A", a, 2*time.Hour, "111111111"))
	r.book(t, meetingwire.MeetingBookingRequest{Provider: "fake", EventID: "a"})
	ob := r.book(t, meetingwire.MeetingBookingRequest{Provider: "other", Input: "222222222", Start: a.Add(30 * time.Minute)})
	r.host.mu.Lock()
	r.host.providers = r.host.providers[:1] // "other" leaves the build
	r.host.mu.Unlock()
	r.at(a.Add(-4 * time.Minute))
	r.at(a.Add(28 * time.Minute))
	if b := r.svc.kept().bookings[ob.ID]; b == nil || b.Behind != nil {
		t.Fatalf("the left-out provider's booking was changed: %+v", b)
	}
}

// A wait that gets into its meeting while the calendar is read at the same time is joined once and told nothing.
func TestAStoppingWaitThatGotInWhileTheCalendarIsReadIsJoinedOnce(t *testing.T) {
	r := newRig(t)
	s1 := base.Add(time.Hour)
	r.p.set(func(p *fakeProvider) { p.joinState = meetingwire.MeetingJoinStateWaiting })
	r.setCalendar(occ("s1", "s", "Standup", s1, time.Hour, "111111111"), occ("s2", "s", "Standup", s1.Add(24*time.Hour), time.Hour, "999999999"))
	r.book(t, series(meetingwire.MeetingBookingRequest{Provider: "fake", EventID: "s1"}))
	r.at(s1.Add(-5 * time.Minute))
	first := r.p.joined()[0].JoinID
	r.p.set(func(p *fakeProvider) {
		p.calendar[0] = occ("s1", "s", "Standup", s1, time.Hour, "222222222")
		p.slowStops = 1 << 20
	})
	r.at(s1.Add(-time.Minute))
	r.p.set(func(p *fakeProvider) { p.holds[first] = meetingwire.HoldInMeeting })
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		r.at(s1.Add(time.Minute))
	}()
	go func() {
		defer wg.Done()
		_, _ = r.svc.Upcoming(context.Background(), time.Time{}, 14)
	}()
	wg.Wait()
	if n := r.p.notices(); len(n) != 0 || len(r.p.joined()) != 1 {
		t.Fatalf("notices=%q joins=%+v", n, r.p.joined())
	}
}
