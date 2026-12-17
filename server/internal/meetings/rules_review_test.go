package meetings

import (
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/meetingwire"
)

// Regression tests for the auto-join rules from the first independent review of #34187: a rule's meeting is judged
// again on the calendar as it is right before and during its wait, a skipped match is told once and never rebuilt,
// editing the rules stops a wait no rule joins any more, and a rule's wait gives way to the owner's meeting before
// either starts. Fake clock only.

// TestARuleMeetingIsJudgedAgainRightBeforeItsHandover verifies that when a
// rule-booked meeting is modified right before handover (after the cached view
// is >2m old so confirm() calls Event(), but before the 15m calendar refresh),
// newly triggered exclusions or unmatched metadata MUST prevent joining.
func TestARuleMeetingIsJudgedAgainRightBeforeItsHandover(t *testing.T) {
	cases := []struct {
		name   string
		rules  meetingwire.MeetingRuleSet
		before func(start time.Time) meetingwire.Occurrence
		after  func(o meetingwire.Occurrence) (meetingwire.Occurrence, bool) // false = cancelled/deleted
	}{
		{
			name:  "becomes_private_before_handover",
			rules: rulesOn(nil, meetingwire.MeetingRuleKindOrganizer),
			before: func(start time.Time) meetingwire.Occurrence {
				return mine(occ("adv1_priv", "", "Weekly Sync", start, time.Hour, "111222333"))
			},
			after: func(o meetingwire.Occurrence) (meetingwire.Occurrence, bool) {
				o.Private = true
				return o, true
			},
		},
		{
			name: "renamed_to_excluded_keyword_before_handover",
			rules: func() meetingwire.MeetingRuleSet {
				s := rulesOn([]string{"sync"}, meetingwire.MeetingRuleKindTitle)
				s.ExcludeKeywords = []string{"confidential"}
				return s
			}(),
			before: func(start time.Time) meetingwire.Occurrence {
				return answered(occ("adv1_excl", "", "Weekly Sync", start, time.Hour, "111222334"), meetingwire.AnswerAccepted)
			},
			after: func(o meetingwire.Occurrence) (meetingwire.Occurrence, bool) {
				o.Title = "Weekly Sync - Confidential"
				return o, true
			},
		},
		{
			name:  "title_no_longer_matches_before_handover",
			rules: rulesOn([]string{"sync"}, meetingwire.MeetingRuleKindTitle),
			before: func(start time.Time) meetingwire.Occurrence {
				return answered(occ("adv1_nomatch", "", "Weekly Sync", start, time.Hour, "111222335"), meetingwire.AnswerAccepted)
			},
			after: func(o meetingwire.Occurrence) (meetingwire.Occurrence, bool) {
				o.Title = "HR Review"
				return o, true
			},
		},
		{
			name:  "rsvp_changed_from_accepted_to_tentative_before_handover",
			rules: rulesOn(nil, meetingwire.MeetingRuleKindAccepted),
			before: func(start time.Time) meetingwire.Occurrence {
				return answered(occ("adv1_ans", "", "Design Review", start, time.Hour, "111222336"), meetingwire.AnswerAccepted)
			},
			after: func(o meetingwire.Occurrence) (meetingwire.Occurrence, bool) {
				o.Answer = meetingwire.AnswerTentative
				return o, true
			},
		},
		{
			name:  "cancelled_before_handover",
			rules: rulesOn(nil, meetingwire.MeetingRuleKindOrganizer),
			before: func(start time.Time) meetingwire.Occurrence {
				return mine(occ("adv1_cancel", "", "Planning", start, time.Hour, "111222337"))
			},
			after: func(o meetingwire.Occurrence) (meetingwire.Occurrence, bool) {
				return o, false
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r := newRig(t)
			start := base.Add(10 * time.Minute)
			initial := tc.before(start)
			r.setCalendar(initial)
			r.setRules(t, tc.rules)
			r.at(base.Add(time.Minute)) // reads calendar (Read = base+1m) and creates rule booking
			if got := r.ruleBookings(t); len(got) != 1 {
				t.Fatalf("expected 1 initial rule booking, got %v", eventsOf(got))
			}

			// Mutate the calendar event before handover; time is within refresh (15m)
			// so reads() does not re-fetch view, but > fresh (2m) so handOvers() calls confirm().
			if updated, keep := tc.after(initial); keep {
				r.setCalendar(updated)
			} else {
				r.setCalendar()
			}
			r.at(start.Add(-4 * time.Minute)) // base+6m: 5m after read (> fresh 2m, < refresh 15m)

			if joins := r.p.joined(); len(joins) != 0 {
				t.Fatalf("bot joined meeting that no longer matches or was cancelled: %+v", joins)
			}
			if got := r.ruleBookings(t); len(got) != 0 {
				t.Fatalf("stale rule booking remained after confirm: %v", eventsOf(got))
			}
		})
	}
}

// TestASkippedRuleMatchIsToldOnceAndNotRebooked simulates the real
// 1-minute sweep loop during [start-lead, start) when a rule booking overlaps an
// owner booking or an earlier rule booking.
func TestASkippedRuleMatchIsToldOnceAndNotRebooked(t *testing.T) {
	t.Run("rule_vs_owner_overlap_notice_sent_once", func(t *testing.T) {
		r := newRig(t)
		ruled := base.Add(2 * time.Hour)
		r.setCalendar(
			mine(occ("rule_0", "", "Planning", ruled, time.Hour, "111111111")),
			answered(occ("own_0", "", "Interview", ruled.Add(30*time.Minute), time.Hour, "222222222"), meetingwire.AnswerAccepted),
		)
		r.setRules(t, rulesOn(nil, meetingwire.MeetingRuleKindOrganizer))
		r.at(base.Add(time.Minute))
		r.book(t, meetingwire.MeetingBookingRequest{Provider: "fake", EventID: "own_0"})

		// Real Service.Start() sweeps every maxLoopWait (1 minute).
		for m := 5; m >= 1; m-- {
			r.at(ruled.Add(-time.Duration(m) * time.Minute))
		}
		if joins := r.p.joined(); len(joins) != 0 {
			t.Fatalf("rule meeting joined despite overlapping owner booking: %+v", joins)
		}
		want := i18n.T(i18n.En, "hub-meetings.booking_skipped_rule", i18n.Args{"meeting": "“Planning”", "other": "“Interview”"})
		if notices := r.p.notices(); len(notices) != 1 || notices[0] != want {
			t.Fatalf("expected exactly 1 booking_skipped_rule notice, got %d: %q", len(notices), notices)
		}

		// Owner's booking still wins at its handover time.
		r.at(ruled.Add(26 * time.Minute))
		if joins := r.p.joined(); len(joins) != 1 || joins[0].Event != "own_0" {
			t.Fatalf("owner booking not joined: %+v", joins)
		}
	})

	t.Run("rule_vs_rule_overlap_notice_sent_once", func(t *testing.T) {
		r := newRig(t)
		firstStart := base.Add(2 * time.Hour)
		secondStart := firstStart.Add(2 * time.Minute)
		r.setCalendar(
			mine(occ("r1_0", "", "Standup", firstStart, time.Hour, "333333333")),
			mine(occ("r2_0", "", "Retro", secondStart, time.Hour, "444444444")),
		)
		r.setRules(t, rulesOn(nil, meetingwire.MeetingRuleKindOrganizer))
		r.at(base.Add(time.Minute))

		// Sweep every minute from firstStart-5m through secondStart-1m.
		for dt := -5; dt <= 1; dt++ {
			r.at(firstStart.Add(time.Duration(dt) * time.Minute))
		}
		if joins := r.p.joined(); len(joins) != 1 || joins[0].Event != "r1_0" {
			t.Fatalf("expected only r1_0 joined, got %+v", joins)
		}
		want := i18n.T(i18n.En, "hub-meetings.booking_skipped_overlap", i18n.Args{"meeting": "“Retro”", "other": "“Standup”"})
		if notices := r.p.notices(); len(notices) != 1 || notices[0] != want {
			t.Fatalf("expected exactly 1 booking_skipped_overlap notice, got %d: %q", len(notices), notices)
		}
	})
}

// TestEditingTheRulesStopsAWaitNoRuleJoinsAnyMore verifies that editing
// exclusions or title keywords in SetRules while a rule booking is still in
// holdWaiting (before the meeting starts) stops the wait immediately.
func TestEditingTheRulesStopsAWaitNoRuleJoinsAnyMore(t *testing.T) {
	cases := []struct {
		name    string
		initial meetingwire.MeetingRuleSet
		event   func(start time.Time) meetingwire.Occurrence
		updated meetingwire.MeetingRuleSet
	}{
		{
			name:    "add_exclude_keyword_while_waiting",
			initial: rulesOn([]string{"sync"}, meetingwire.MeetingRuleKindTitle),
			event: func(start time.Time) meetingwire.Occurrence {
				return answered(occ("w_excl", "", "Weekly Sync", start, time.Hour, "111111111"), meetingwire.AnswerAccepted)
			},
			updated: func() meetingwire.MeetingRuleSet {
				s := rulesOn([]string{"sync"}, meetingwire.MeetingRuleKindTitle)
				s.ExcludeKeywords = []string{"weekly"}
				return s
			}(),
		},
		{
			name:    "remove_matching_keyword_while_title_rule_stays_on",
			initial: rulesOn([]string{"sync", "design"}, meetingwire.MeetingRuleKindTitle),
			event: func(start time.Time) meetingwire.Occurrence {
				return answered(occ("w_kw", "", "Weekly Sync", start, time.Hour, "222222222"), meetingwire.AnswerAccepted)
			},
			updated: rulesOn([]string{"design"}, meetingwire.MeetingRuleKindTitle),
		},
		{
			name: "reenable_skip_private_while_waiting",
			initial: func() meetingwire.MeetingRuleSet {
				s := rulesOn(nil, meetingwire.MeetingRuleKindOrganizer)
				s.IncludePrivate = true
				return s
			}(),
			event: func(start time.Time) meetingwire.Occurrence {
				o := mine(occ("w_priv", "", "Private 1:1", start, time.Hour, "333333333"))
				o.Private = true
				return o
			},
			updated: rulesOn(nil, meetingwire.MeetingRuleKindOrganizer), // IncludePrivate=false
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r := newRig(t)
			soon := base.Add(time.Hour)
			r.setCalendar(tc.event(soon))
			r.p.set(func(p *fakeProvider) { p.joinState = meetingwire.MeetingJoinStateWaiting })
			r.setRules(t, tc.initial)
			r.at(soon.Add(-4 * time.Minute))

			joins := r.p.joined()
			if len(joins) != 1 {
				t.Fatalf("expected 1 waiting join, got %+v", joins)
			}

			// Owner updates rules 3 minutes BEFORE meeting starts while bot is still waiting.
			r.clock.set(soon.Add(-3 * time.Minute))
			r.setRules(t, tc.updated)
			r.at(soon.Add(-2 * time.Minute))

			if !slices.Contains(r.p.stops(), joins[0].JoinID) {
				t.Fatalf("active wait %s was NOT stopped after SetRules excluded the meeting (stops=%v)", joins[0].JoinID, r.p.stops())
			}
		})
	}
}

// TestARuleWaitGivesWayToALaterOwnerMeetingBeforeItStarts verifies
// that when a rule booking is in holdWaiting (meeting not started yet) and the
// owner books a later overlapping meeting before the rule's meeting starts, the
// rule's wait gives way BEFORE the rule meeting begins so the owner's booking is
// not lost.
func TestARuleWaitGivesWayToALaterOwnerMeetingBeforeItStarts(t *testing.T) {
	r := newRig(t)
	ruled := base.Add(2 * time.Hour)
	r.setCalendar(
		mine(occ("rule_0", "", "Planning", ruled, time.Hour, "111111111")),
		answered(occ("own_0", "", "Interview", ruled.Add(10*time.Minute), time.Hour, "222222222"), meetingwire.AnswerAccepted),
	)
	r.p.set(func(p *fakeProvider) { p.joinState = meetingwire.MeetingJoinStateWaiting })
	r.setRules(t, rulesOn(nil, meetingwire.MeetingRuleKindOrganizer))

	// At ruled-4m, rule_0 enters HoldWaiting.
	r.at(ruled.Add(-4 * time.Minute))
	joins := r.p.joined()
	if len(joins) != 1 || joins[0].Event != "rule_0" {
		t.Fatalf("expected rule_0 waiting, got %+v", joins)
	}
	ruleJoinID := joins[0].JoinID

	// At ruled-3m (BEFORE rule_0 starts!), owner books own_0 (10:10-11:10), overlapping rule_0 (10:00-11:00).
	r.clock.set(ruled.Add(-3 * time.Minute))
	r.book(t, meetingwire.MeetingBookingRequest{Provider: "fake", EventID: "own_0"})
	r.at(ruled.Add(-3 * time.Minute))
	r.at(ruled.Add(-2 * time.Minute))
	r.at(ruled.Add(-1 * time.Minute))

	// At ruled (10:00), the real meeting starts: any still-waiting join enters HoldInMeeting.
	r.p.set(func(p *fakeProvider) {
		if p.holds[ruleJoinID] == meetingwire.HoldWaiting {
			p.holds[ruleJoinID] = meetingwire.HoldInMeeting
		}
	})
	r.at(ruled.Add(time.Minute))
	r.at(ruled.Add(6 * time.Minute)) // own_0 handover time (10:06, 4m before 10:10)

	if !slices.Contains(r.p.stops(), ruleJoinID) {
		t.Fatalf("rule_0 wait %s was never stopped before start; owner's booking lost (joins=%+v, notices=%q)",
			ruleJoinID, r.p.joined(), r.p.notices())
	}
	allJoins := r.p.joined()
	if len(allJoins) != 2 || allJoins[1].Event != "own_0" {
		t.Fatalf("expected own_0 to be joined, got joins=%+v, notices=%q", allJoins, r.p.notices())
	}
}

// ---- from the second review: the view, a moved wait, a hand-over not answered yet, and series ----

// lookups is how many occurrences were asked for by id.
func (p *fakeProvider) lookups() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.eventAsk
}

// TestADroppedRuleMeetingIsNotBookedAgainFromTheView verifies that once a rule booking is dropped right before its
// hand-over (made private, an excluded word, cancelled), the 1-minute sweeps before the next calendar read neither
// book it again from the view read before, nor ask the calendar about it again, nor write anything, and that a lookup
// failing afterwards never brings it back.
func TestADroppedRuleMeetingIsNotBookedAgainFromTheView(t *testing.T) {
	cases := []struct {
		name   string
		mutate func(o meetingwire.Occurrence) (meetingwire.Occurrence, bool) // false = cancelled
	}{
		{"made_private", func(o meetingwire.Occurrence) (meetingwire.Occurrence, bool) { o.Private = true; return o, true }},
		{"excluded_word", func(o meetingwire.Occurrence) (meetingwire.Occurrence, bool) {
			o.Title = "Weekly Sync - Confidential"
			return o, true
		}},
		{"cancelled", func(o meetingwire.Occurrence) (meetingwire.Occurrence, bool) { return o, false }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r := newRig(t)
			start := base.Add(14 * time.Minute) // the next calendar read (15 minutes after the first) is after it starts
			first := mine(occ("ev_drop", "", "Weekly Sync", start, time.Hour, "111222333"))
			r.setCalendar(first)
			set := rulesOn(nil, meetingwire.MeetingRuleKindOrganizer)
			set.ExcludeKeywords = []string{"confidential"}
			r.setRules(t, set)
			r.at(base.Add(time.Minute))
			if got := r.ruleBookings(t); len(got) != 1 {
				t.Fatalf("rule bookings = %v, want ev_drop", eventsOf(got))
			}
			if o, keep := tc.mutate(first); keep {
				r.setCalendar(o)
			} else {
				r.setCalendar()
			}
			r.at(start.Add(-5 * time.Minute)) // asked about again: 8 minutes after the view was read
			if joins := r.p.joined(); len(joins) != 0 {
				t.Fatalf("joined a meeting no rule joins any more: %+v", joins)
			}
			if got := r.ruleBookings(t); len(got) != 0 {
				t.Fatalf("not dropped right before its hand-over: %v", eventsOf(got))
			}
			lookups, writes := r.p.lookups(), r.host.writes()
			if lookups != 1 {
				t.Fatalf("lookups = %d, want 1", lookups)
			}
			for m := 4; m >= 1; m-- {
				r.at(start.Add(-time.Duration(m) * time.Minute))
			}
			if joins := r.p.joined(); len(joins) != 0 {
				t.Fatalf("joined across the minute sweeps: %+v", joins)
			}
			if got := r.p.lookups(); got != lookups {
				t.Fatalf("lookups = %d after 4 more sweeps, want %d: booked again from the view and asked about again", got, lookups)
			}
			if got := r.host.writes(); got != writes {
				t.Fatalf("%d more writes after 4 more sweeps, want none", got-writes)
			}
		})
	}

	t.Run("a_lookup_failing_after_the_drop", func(t *testing.T) {
		r := newRig(t)
		start := base.Add(14 * time.Minute)
		first := mine(occ("ev_ghost", "", "Weekly Sync", start, time.Hour, "111222334"))
		r.setCalendar(first)
		r.setRules(t, rulesOn(nil, meetingwire.MeetingRuleKindOrganizer))
		r.at(base.Add(time.Minute))
		private := first
		private.Private = true
		r.setCalendar(private)
		r.at(start.Add(-5 * time.Minute))
		if got := r.ruleBookings(t); len(got) != 0 {
			t.Fatalf("not dropped: %v", eventsOf(got))
		}
		r.p.set(func(p *fakeProvider) { p.eventErr = errors.New("the calendar does not answer") })
		r.at(start.Add(-4 * time.Minute))
		if got := r.ruleBookings(t); len(got) != 0 {
			t.Fatalf("a dropped private meeting is booked again: %v", eventsOf(got))
		}
	})
}

// TestARuleWaitMovedOrRenumberedIsJudgedAgainBeforeItIsJoined verifies that a rule's waiting meeting that is moved or
// renumbered and at the same time made private or given an excluded word, as read by its id while the calendar view
// cannot be read, has its wait stopped and its booking dropped, never joined at its new time or number.
func TestARuleWaitMovedOrRenumberedIsJudgedAgainBeforeItIsJoined(t *testing.T) {
	cases := []struct {
		name   string
		mutate func(o meetingwire.Occurrence) meetingwire.Occurrence
	}{
		{"moved_and_made_private", func(o meetingwire.Occurrence) meetingwire.Occurrence {
			o.Start, o.End = o.Start.Add(12*time.Minute), o.End.Add(12*time.Minute) // due at once when read
			o.Private = true
			return o
		}},
		{"renumbered_and_excluded_word", func(o meetingwire.Occurrence) meetingwire.Occurrence {
			o.Meeting, o.Display = "999888777", "999888777"
			o.Title = "Weekly Sync - Confidential"
			return o
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r := newRig(t)
			start := base.Add(time.Hour)
			first := mine(occ("ev_wait", "", "Weekly Sync", start, time.Hour, "111222333"))
			r.setCalendar(first)
			r.p.set(func(p *fakeProvider) { p.joinState = meetingwire.MeetingJoinStateWaiting })
			set := rulesOn(nil, meetingwire.MeetingRuleKindOrganizer)
			set.ExcludeKeywords = []string{"confidential"}
			r.setRules(t, set)
			r.at(base.Add(40 * time.Minute))
			r.at(start.Add(-5 * time.Minute))
			joins := r.p.joined()
			if len(joins) != 1 || joins[0].Event != "ev_wait" {
				t.Fatalf("joins = %+v, want the wait for ev_wait", joins)
			}
			r.setCalendar(tc.mutate(first))
			r.p.set(func(p *fakeProvider) { p.viewErr = errors.New("the calendar view cannot be read") })
			r.at(start.Add(10 * time.Minute)) // the wait is asked about by its id
			r.at(start.Add(11 * time.Minute))
			if !slices.Contains(r.p.stops(), joins[0].JoinID) {
				t.Fatalf("the wait %s was not stopped", joins[0].JoinID)
			}
			if all := r.p.joined(); len(all) != 1 {
				t.Fatalf("joined again a meeting no rule joins any more: %+v", all)
			}
			if got := r.ruleBookings(t); len(got) != 0 {
				t.Fatalf("the booking no rule joins any more stays: %v", eventsOf(got))
			}
			if n := r.p.notices(); len(n) != 0 {
				t.Fatalf("the owner was told %q; a rule's booking goes quietly", n)
			}
		})
	}
}

// TestARuleHandOverNotAnsweredYetGivesWayToTheOwnersMeeting verifies that a rule's hand-over the provider did not
// answer (asked again later) gives way to an overlapping meeting the owner books meanwhile: the rule's meeting is
// never joined once the provider recovers, the owner's is, and the owner is told once.
func TestARuleHandOverNotAnsweredYetGivesWayToTheOwnersMeeting(t *testing.T) {
	r := newRig(t)
	ruled := base.Add(time.Hour)
	r.setCalendar(
		mine(occ("rule_p", "", "Planning", ruled, time.Hour, "111111111")),
		answered(occ("own_p", "", "Interview", ruled.Add(10*time.Minute), time.Hour, "222222222"), meetingwire.AnswerAccepted),
	)
	r.setRules(t, rulesOn(nil, meetingwire.MeetingRuleKindOrganizer))
	r.at(base.Add(time.Minute))
	r.p.set(func(p *fakeProvider) {
		p.joinState = meetingwire.MeetingJoinStateWaiting
		p.joinErr = errors.New("the provider does not answer")
	})
	r.at(ruled.Add(-5 * time.Minute)) // not answered: asked again later
	if joins := r.p.joined(); len(joins) != 0 {
		t.Fatalf("joins = %+v, want none while the provider does not answer", joins)
	}
	r.clock.set(ruled.Add(-4*time.Minute - 30*time.Second))
	r.book(t, meetingwire.MeetingBookingRequest{Provider: "fake", EventID: "own_p"})
	r.at(ruled.Add(-4*time.Minute - 30*time.Second))
	r.at(ruled.Add(-4 * time.Minute))
	r.at(ruled.Add(-2 * time.Minute))
	r.p.set(func(p *fakeProvider) {
		p.joinErr = nil
		p.joinState = meetingwire.MeetingJoinStateJoined
	})
	r.at(ruled.Add(2 * time.Minute))
	r.at(ruled.Add(6 * time.Minute)) // the owner's is due
	if joins := r.p.joined(); len(joins) != 1 || joins[0].Event != "own_p" {
		t.Fatalf("joins = %+v, want only the owner's own_p (notices %q)", joins, r.p.notices())
	}
	want := i18n.T(i18n.En, "hub-meetings.booking_skipped_rule", i18n.Args{"meeting": "“Planning”", "other": "“Interview”"})
	if n := r.p.notices(); len(n) != 1 || n[0] != want {
		t.Fatalf("notices = %q, want once %q", n, want)
	}
}

// TestRuleBookingsAcrossRestartsSkipsAndReads checks, end to end, what the second review confirmed: editing the rules
// right after a restart stops a wait no rule joins any more; a passed match never comes back (a restart, every rule on,
// moved, the owner's booking cancelled); the owner's meeting at the same time takes over a rule's wait; healthy rule
// bookings read the calendar no more than the bookings do; a lookup failing at the hand-over never joins; and a rule's
// waiting occurrence cancelled goes quietly while the next one stays.
func TestRuleBookingsAcrossRestartsSkipsAndReads(t *testing.T) {
	t.Run("edited_right_after_a_restart", func(t *testing.T) {
		r := newRig(t)
		start := base.Add(2 * time.Hour)
		r.setCalendar(mine(occ("w_stale", "", "Weekly Sync", start, time.Hour, "111111111")))
		r.p.set(func(p *fakeProvider) { p.joinState = meetingwire.MeetingJoinStateWaiting })
		r.setRules(t, rulesOn(nil, meetingwire.MeetingRuleKindOrganizer))
		r.at(start.Add(-4 * time.Minute))
		joins := r.p.joined()
		if len(joins) != 1 {
			t.Fatalf("joins = %+v, want one wait", joins)
		}
		r.svc = r.restart()
		r.clock.set(start.Add(-3 * time.Minute))
		edited := rulesOn(nil, meetingwire.MeetingRuleKindOrganizer)
		edited.ExcludeKeywords = []string{"weekly"}
		r.setRules(t, edited)
		if !slices.Contains(r.p.stops(), joins[0].JoinID) {
			t.Fatalf("the wait %s was not stopped", joins[0].JoinID)
		}
		if got := r.ruleBookings(t); len(got) != 0 {
			t.Fatalf("rule bookings = %v, want none", eventsOf(got))
		}
		r.svc = r.restart()
		r.at(start.Add(-2 * time.Minute))
		if got := r.ruleBookings(t); len(got) != 0 {
			t.Fatalf("back after a restart: %v", eventsOf(got))
		}
	})

	t.Run("a_passed_match_never_comes_back", func(t *testing.T) {
		r := newRig(t)
		ruled := base.Add(2 * time.Hour)
		rule := mine(occ("r_pass", "", "Weekly Sync", ruled, time.Hour, "111111111"))
		r.setCalendar(rule, answered(occ("o_over", "", "Interview", ruled.Add(15*time.Minute), time.Hour, "222222222"), meetingwire.AnswerAccepted))
		r.setRules(t, rulesOn(nil, meetingwire.MeetingRuleKindOrganizer))
		r.at(base.Add(time.Minute))
		own := r.book(t, meetingwire.MeetingBookingRequest{Provider: "fake", EventID: "o_over"})
		r.at(ruled.Add(-5 * time.Minute))
		if n := r.p.notices(); len(n) != 1 {
			t.Fatalf("notices = %q, want one", n)
		}
		if _, err := r.svc.Cancel(t.Context(), own.ID, meetingwire.MeetingBookingRepeatOnce); err != nil {
			t.Fatal(err)
		}
		r.svc = r.restart()
		moved := rule
		moved.Start, moved.End = ruled.Add(2*time.Hour), ruled.Add(3*time.Hour)
		r.setCalendar(moved)
		r.setRules(t, rulesOn([]string{"weekly"}, meetingwire.MeetingRuleKindOrganizer, meetingwire.MeetingRuleKindTitle, meetingwire.MeetingRuleKindAccepted))
		r.at(ruled.Add(-3 * time.Minute))
		r.at(moved.Start.Add(-5 * time.Minute))
		r.at(moved.Start.Add(-time.Minute))
		if got := r.ruleBookings(t); len(got) != 0 || len(r.p.joined()) != 0 {
			t.Fatalf("a passed match came back: bookings %v, joins %+v", eventsOf(got), r.p.joined())
		}
		if n := r.p.notices(); len(n) != 1 {
			t.Fatalf("notices = %q, want still one", n)
		}
	})

	t.Run("the_owners_meeting_at_the_same_time", func(t *testing.T) {
		r := newRig(t)
		t0 := base.Add(2 * time.Hour)
		r.setCalendar(
			mine(occ("r_same", "", "Rule Same", t0, time.Hour, "111111111")),
			answered(occ("o_same", "", "Owner Same", t0, time.Hour, "222222222"), meetingwire.AnswerAccepted),
		)
		r.p.set(func(p *fakeProvider) { p.joinState = meetingwire.MeetingJoinStateWaiting })
		r.setRules(t, rulesOn(nil, meetingwire.MeetingRuleKindOrganizer))
		r.at(t0.Add(-4 * time.Minute))
		wait := r.p.joined()[0].JoinID
		r.clock.set(t0.Add(-3 * time.Minute))
		r.book(t, meetingwire.MeetingBookingRequest{Provider: "fake", EventID: "o_same"})
		r.at(t0.Add(-3 * time.Minute))
		if !slices.Contains(r.p.stops(), wait) {
			t.Fatalf("the rule's wait was not stopped for the owner's meeting at the same time")
		}
		if joins := r.p.joined(); len(joins) != 2 || joins[1].Event != "o_same" {
			t.Fatalf("joins = %+v, want o_same joined", joins)
		}
		if n := r.p.notices(); len(n) != 1 {
			t.Fatalf("notices = %q, want one", n)
		}
	})

	t.Run("healthy_rule_bookings_read_no_more", func(t *testing.T) {
		r := newRig(t)
		t0 := base.Add(2 * time.Hour)
		r.setCalendar(
			mine(occ("h_1", "", "One", t0, 30*time.Minute, "111111111")),
			mine(occ("h_2", "", "Two", t0.Add(time.Hour), 30*time.Minute, "222222222")),
			mine(occ("h_3", "", "Three", t0.Add(2*time.Hour), 30*time.Minute, "333333333")),
		)
		r.setRules(t, rulesOn(nil, meetingwire.MeetingRuleKindOrganizer))
		for m := range 60 {
			r.at(base.Add(time.Duration(m) * time.Minute))
		}
		r.p.mu.Lock()
		cal, ev, ser := r.p.calendarAsk, r.p.eventAsk, r.p.seriesAsk
		r.p.mu.Unlock()
		if cal != 4 || ev != 0 || ser != 0 {
			t.Fatalf("over an hour: %d view reads, %d lookups, %d series reads; want 4, 0, 0", cal, ev, ser)
		}
	})

	t.Run("a_lookup_failing_at_the_hand_over", func(t *testing.T) {
		r := newRig(t)
		start := base.Add(14 * time.Minute)
		o := mine(occ("f_1", "", "Planning", start, time.Hour, "111111111"))
		r.setCalendar(o)
		r.setRules(t, rulesOn(nil, meetingwire.MeetingRuleKindOrganizer))
		r.at(base.Add(time.Minute))
		o.Private = true
		r.setCalendar(o)
		r.p.set(func(p *fakeProvider) { p.eventErr = errors.New("the calendar does not answer") })
		r.at(start.Add(-4 * time.Minute))
		if joins := r.p.joined(); len(joins) != 0 {
			t.Fatalf("joined on what was read before: %+v", joins)
		}
	})

	t.Run("a_waiting_occurrence_cancelled_goes_quietly", func(t *testing.T) {
		r := newRig(t)
		start := base.Add(time.Hour)
		s1 := mine(occ("ser_1", "ser_root", "Weekly", start, time.Hour, "111111111"))
		s2 := mine(occ("ser_2", "ser_root", "Weekly", start.Add(24*time.Hour), time.Hour, "222222222"))
		r.setCalendar(s1, s2)
		r.p.set(func(p *fakeProvider) { p.joinState = meetingwire.MeetingJoinStateWaiting })
		r.setRules(t, rulesOn(nil, meetingwire.MeetingRuleKindOrganizer))
		r.at(start.Add(-4 * time.Minute))
		joins := r.p.joined()
		if len(joins) != 1 || joins[0].Event != "ser_1" {
			t.Fatalf("joins = %+v, want the wait for ser_1", joins)
		}
		r.setCalendar(s2)
		r.at(start.Add(11 * time.Minute))
		if n := r.p.notices(); len(n) != 0 {
			t.Fatalf("notices = %q; a rule's wait ends quietly", n)
		}
		if !slices.Contains(r.p.stops(), joins[0].JoinID) {
			t.Fatalf("the cancelled occurrence's wait was not stopped")
		}
		if got := r.ruleBookings(t); len(got) != 1 || got["ser_2"].ID == "" {
			t.Fatalf("rule bookings = %v, want ser_2 still booked", eventsOf(got))
		}
	})
}

// TestTheOwnerBookingASeriesTakesOverItsWaitingRuleOccurrence verifies that when the owner books a whole series while a
// rule's wait holds one of its occurrences, that occurrence is the owner's from then on: a later overlapping meeting
// the owner books never stops it as a rule's.
func TestTheOwnerBookingASeriesTakesOverItsWaitingRuleOccurrence(t *testing.T) {
	r := newRig(t)
	t0 := base.Add(time.Hour)
	r.setCalendar(
		mine(occ("ser_1", "ser_root", "Weekly", t0, time.Hour, "111111111")),
		mine(occ("ser_2", "ser_root", "Weekly", t0.Add(7*24*time.Hour), time.Hour, "111111111")),
		answered(occ("own_later", "", "Later Sync", t0.Add(15*time.Minute), time.Hour, "222222222"), meetingwire.AnswerAccepted),
	)
	r.p.set(func(p *fakeProvider) { p.joinState = meetingwire.MeetingJoinStateWaiting })
	r.setRules(t, rulesOn(nil, meetingwire.MeetingRuleKindOrganizer))
	r.at(t0.Add(-4 * time.Minute))
	first := r.p.joined()
	if len(first) != 1 || first[0].Event != "ser_1" {
		t.Fatalf("joins = %+v, want the wait for ser_1", first)
	}
	r.clock.set(t0.Add(-3 * time.Minute))
	r.book(t, series(meetingwire.MeetingBookingRequest{Provider: "fake", EventID: "ser_1"}))
	r.book(t, meetingwire.MeetingBookingRequest{Provider: "fake", EventID: "own_later"})
	r.at(t0.Add(-2 * time.Minute))
	if slices.Contains(r.p.stops(), first[0].JoinID) {
		t.Fatalf("the owner's series occurrence was stopped as a rule's wait for a later meeting: stops %v, notices %q",
			r.p.stops(), r.p.notices())
	}
}
