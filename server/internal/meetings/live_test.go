package meetings

import (
	"errors"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/meetingwire"
)

// Nothing of another generation is acted on or decided on, looked at the moment it would be (gate, scoped), and a
// sweep whose write fails stops there.

// A hold of a revoked generation left over in the state (its revocation's write failed and the hub restarted before a
// sweep revoked it again) is out of sight: the calendar shows no join of it, and a series booked under the new
// generation does not take that meeting for handed over (it would never join it, and nobody would be told).
func TestALeftOverHoldOfARevokedGenerationIsNeitherShownNorTakenOver(t *testing.T) {
	r := newRig(t)
	s1 := base.Add(time.Hour)
	s2 := s1.Add(24 * time.Hour)
	r.p.set(func(p *fakeProvider) { p.joinState = meetingwire.MeetingJoinStateWaiting })
	r.setCalendar(occ("s1", "s", "Standup", s1, time.Hour, "111111111"), occ("s2", "s", "Standup", s2, time.Hour, "111111111"))
	r.book(t, meetingwire.MeetingBookingRequest{Provider: "fake", EventID: "s1"})
	r.at(s1.Add(-4 * time.Minute))
	first := r.p.joined()[0].JoinID
	r.p.set(func(p *fakeProvider) { p.state, p.holds[first] = meetingwire.BindingOff, meetingwire.HoldNone })
	r.p.set(func(p *fakeProvider) { p.state = meetingwire.BindingReady })
	r.host.fail(true, false)
	if err := r.svc.Revoke(t.Context(), "fake"); err == nil {
		t.Fatal("the revocation was kept while writes fail")
	}
	r.host.fail(false, false)
	r.svc = r.restart() // the revocation pending is lost with the restart; the old hold is still kept

	up, err := r.svc.Upcoming(t.Context(), time.Time{}, 14)
	if err != nil {
		t.Fatal(err)
	}
	for _, ev := range up.Events {
		if ev.EventID == "s1" && ev.JoinState != "" {
			t.Fatalf("the calendar shows a revoked hold's join under the new generation: %q", ev.JoinState)
		}
	}
	r.book(t, series(meetingwire.MeetingBookingRequest{Provider: "fake", EventID: "s1"}))
	for _, at := range []time.Duration{-3, -2, 1, 70} {
		r.at(s1.Add(at * time.Minute))
	}
	again := false
	for _, j := range r.p.joined()[1:] {
		again = again || j.Event == "s1"
	}
	if !again {
		t.Fatalf("the new generation's series never joined the meeting a revoked hold had: joins=%+v notices=%q", r.p.joined(), r.p.notices())
	}
}

// A hold whose release cannot be kept (one failed write) stops the sweep: nothing is handed over, skipped or told as
// if it still held the assistant, at its provider or another; the next sweep lets it go and goes on.
func TestAHoldThatCouldNotBeLetGoStopsTheSweep(t *testing.T) {
	t.Run("its meeting ended", func(t *testing.T) {
		r := newRig(t)
		a, b := base.Add(time.Hour), base.Add(90*time.Minute)
		r.setCalendar(occ("a", "", "MeetingA", a, time.Hour, "111111111"), occ("b", "", "MeetingB", b, time.Hour, "222222222"))
		r.book(t, meetingwire.MeetingBookingRequest{Provider: "fake", EventID: "a"})
		r.book(t, meetingwire.MeetingBookingRequest{Provider: "fake", EventID: "b"})
		r.at(a.Add(-4 * time.Minute))
		first := r.p.joined()[0].JoinID
		r.p.set(func(p *fakeProvider) { p.holds[first] = meetingwire.HoldNone }) // A ended early
		r.host.mu.Lock()
		r.host.failPuts = 1
		r.host.mu.Unlock()
		r.at(b.Add(-4 * time.Minute))
		r.at(b.Add(-3 * time.Minute))
		if j := r.p.joined(); len(j) != 2 || j[1].Event != "b" || len(r.p.notices()) != 0 {
			t.Fatalf("B was skipped behind a hold that had let go: joins=%+v notices=%q", j, r.p.notices())
		}
	})
	t.Run("revoked at another provider", func(t *testing.T) {
		r := newRig(t)
		other := newFakeProvider()
		other.id = "other"
		r.host.mu.Lock()
		r.host.providers = append(r.host.providers, other)
		r.host.mu.Unlock()
		a, b := base.Add(time.Hour), base.Add(90*time.Minute)
		r.setCalendar(occ("a", "", "MeetingA", a, time.Hour, "111111111"))
		other.set(func(p *fakeProvider) {
			p.calendar = []meetingwire.Occurrence{occ("b", "", "MeetingB", b, time.Hour, "222222222")}
		})
		r.book(t, meetingwire.MeetingBookingRequest{Provider: "fake", EventID: "a"})
		r.book(t, meetingwire.MeetingBookingRequest{Provider: "other", EventID: "b"})
		r.at(a.Add(-4 * time.Minute))
		r.p.set(func(p *fakeProvider) { p.state = meetingwire.BindingOff })
		r.host.mu.Lock()
		r.host.failPuts = 2 // the revocation and the hold's release
		r.host.mu.Unlock()
		r.at(b.Add(-4 * time.Minute))
		r.at(b.Add(-3 * time.Minute))
		if j := other.joined(); len(j) != 1 || j[0].Event != "b" || len(other.notices()) != 0 {
			t.Fatalf("B was skipped behind a revoked hold: joins=%+v notices=%q", j, other.notices())
		}
	})
}

// A notice kept under a generation that moves while the sweep runs (joining turned off and on again) is never told:
// the generation is read when it would be told, not when the sweep began.
func TestANoticeIsNeverToldOnceItsGenerationMovedDuringTheSweep(t *testing.T) {
	r := newRig(t)
	a, b := base.Add(time.Hour), base.Add(70*time.Minute)
	r.setCalendar(occ("a", "", "A", a, time.Hour, "111111111"), occ("b", "", "B", b, time.Hour, "222222222"))
	r.book(t, meetingwire.MeetingBookingRequest{Provider: "fake", EventID: "a"})
	r.book(t, meetingwire.MeetingBookingRequest{Provider: "fake", EventID: "b"})
	r.at(a.Add(-4 * time.Minute))
	r.p.set(func(p *fakeProvider) {
		p.onCalendar = func(p *fakeProvider) { // off and on again while the calendar is read
			p.gen += 2
			p.onCalendar = nil
		}
	})
	r.at(a.Add(12 * time.Minute))
	if n := r.p.notices(); len(n) != 0 {
		t.Fatalf("told under a generation that moved during the sweep: %q", n)
	}
}

// A join now whose provider failed for a moment is asked where it is at once: the owner's retry joins, never refused
// as busy behind a join that holds nothing.
func TestAJoinNowThatFailedIsAskedWhereItIsAtOnce(t *testing.T) {
	r := newRig(t)
	r.p.set(func(p *fakeProvider) { p.joinErr = errors.New("unavailable for a moment") })
	if _, err := r.svc.Join(t.Context(), meetingwire.MeetingJoinRequest{Provider: "fake", Input: "111111111"}); err == nil {
		t.Fatal("the first join did not fail")
	}
	r.p.set(func(p *fakeProvider) { p.joinErr = nil })
	j, err := r.svc.Join(t.Context(), meetingwire.MeetingJoinRequest{Provider: "fake", Input: "111111111"})
	if err != nil || j.State != meetingwire.MeetingJoinStateJoined {
		t.Fatalf("the owner's retry = %+v, %v; want joined", j, err)
	}

	// And the sweep asks too, without waiting a minute.
	r2 := newRig(t)
	r2.p.set(func(p *fakeProvider) { p.joinErr = errors.New("unavailable for a moment") })
	if _, err := r2.svc.Join(t.Context(), meetingwire.MeetingJoinRequest{Provider: "fake", Input: "111111111"}); err == nil {
		t.Fatal("the first join did not fail")
	}
	r2.p.set(func(p *fakeProvider) { p.joinErr = nil })
	r2.at(base.Add(5 * time.Second))
	if h := r2.svc.kept().holder; h != nil {
		t.Fatalf("a join now that holds nothing still holds the assistant after a sweep: %+v", h)
	}
}
