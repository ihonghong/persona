// Package meetings is the assistant's online meetings at any provider (docs/protocol/protocol.md "Meetings: joining
// and booking ahead"): the owner's upcoming meetings from every provider's calendar, joining one now, and booking one
// ahead (one meeting, or every occurrence of a repeating one) that is joined when its time comes. It knows providers
// only through meetingwire.Provider; a build without a provider module lists none.
//
//   - A join only happens because the owner asked for it or booked it, or one of the owner's auto-join rules matched it
//     (rules.go): never because the owner is in a meeting.
//   - Everything is for one account of a provider, under one joining generation: a booking, the calendar read for it,
//     its hand-over and its notices carry the account and generation they are for, and the provider refuses one meant
//     for another. A provider whose joining is turned off (or off and on again), or whose account leaves or changes,
//     moves its generation in the same write: that revokes its bookings, its hold and its notices (Revoke at once, and
//     every sweep after whatever that could not keep), so turning it on again revives nothing, across a restart or a
//     failed write. One that cannot tell (its settings unread, restoring after a start) pauses: nothing of it is decided,
//     dropped or handed over until it can. A provider absent from the build keeps its bookings untouched.
//   - Nothing of another generation is ever acted on or decided on, checked at the moment it would be: every ask to join,
//     word to the owner and stop of the hold's wait passes gate, which reads the provider's binding then; every change
//     and every view sees only what the bindings cover at that moment (store.go, scoped). Only a revocation, and the
//     bookkeeping of what was let go or told, see the rest. A sweep whose write fails stops there.
//   - Every release of the hold keeps its join to stop (state.letGo) until the provider says it let go.
//   - Bookings are kept in the manager's settings (store.go); nothing changes until it is kept, and nothing is decided
//     before they were read.
//   - Nothing happens until lead before a meeting starts. Then the calendar is asked about that meeting again (a moved,
//     cancelled or declined one is followed), and it is handed to the provider's join with an id chosen and kept first,
//     so a restart asks again for the same join instead of another.
//   - The assistant is in one meeting at a time, at any provider: one hold, never let go while its join is still asked
//     (asking: the provider may not know it before it answers). Of overlapping booked meetings the one that starts
//     first is joined (at the same start, the one booked first): a later one whose turn comes is skipped; an earlier one
//     booked later takes over a wait that has not started, never a meeting the assistant is in. A meeting right after
//     another waits until the first lets the assistant go. The hold lasts while the provider says the join waits or is
//     in its meeting. The owner is told once of each meeting skipped.
//   - A series booking joins every occurrence not handed over or skipped; an occurrence that moves or is cancelled while
//     its wait goes on stops that wait (and is joined at its new time). Skipped occurrences ahead are never forgotten.
//   - A provider that fails is asked again later and later, and one sweep asks each provider a bounded number of times.
//
// The logs name a booking by its id and never carry a title, a meeting reference, a link or a passcode.
//
//persona:layer application
package meetings

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/meetingwire"
)

const (
	defaultLead      = 5 * time.Minute      // a booked meeting is handed to the join this long before it starts
	refresh          = 15 * time.Minute     // the calendar is read again at least this often for calendar bookings
	fresh            = 2 * time.Minute      // a meeting is handed over only as the calendar said it this recently
	calendarBack     = 12 * time.Hour       // a meeting going on now started before now
	bookingWindow    = 38 * 24 * time.Hour  // the calendar view the bookings read (under 40 days with calendarBack)
	seriesHorizon    = 729 * 24 * time.Hour // how far ahead a series' own occurrences are asked (under 2 years)
	seriesCheckEvery = 6 * time.Hour        // a series whose next is beyond the view asks again this often
	typedLength      = time.Hour            // a typed meeting is taken to last this long, for overlaps
	maxAhead         = 366 * 24 * time.Hour // the latest a booking or a calendar page may start
	maxBookings      = 100                  // the most bookings the owner keeps
	maxDone          = 100                  // the most handed-over occurrences a series remembers
	maxSkipped       = 200                  // the most skipped occurrences ahead one series keeps (more are refused)
	maxTold          = 200                  // the most notice keys one booking remembers
	doneKeep         = 48 * time.Hour       // a handed-over or skipped occurrence is remembered this long past its start
	defaultDays      = 14                   // the calendar page's default length
	maxDays          = 38                   // and its longest
	maxListed        = 300                  // the most meetings one page lists
	maxCached        = 1000                 // the most calendar occurrences kept per account
	callTimeout      = 20 * time.Second     // one provider call
	saveTimeout      = 10 * time.Second     // one read or write of the bookings
	sweepCalls       = 8                    // the most calendar, event and series reads one sweep makes
	maxLoopWait      = time.Minute          // the loop looks at the clock at least this often
	minLoopWait      = time.Second
	loadBackoff      = 30 * time.Second // a failed first read of the bookings is tried again after this
	minBackoff       = time.Minute      // a provider that failed is asked again after this, doubling
	maxBackoff       = 15 * time.Minute // up to this
	grantBackoff     = 15 * time.Minute // a calendar the owner has not allowed is asked again after this
	maxTries         = 6                // a notice tried this many times without an answer is given up
	stopGrace        = time.Hour        // a wait to stop its provider cannot tell of is given up this long past its own give-up
	stopKeep         = 24 * time.Hour   // or, its give-up not known, this long after it was kept to stop
	bookingsKey      = meetingwire.SettingBookings
)

// Host is what the meetings layer asks of its manager (extmgr): the providers of this build, the settings store and its
// sealing, the owner's language and the log.
type Host interface {
	Providers() []meetingwire.Provider
	Setting(ctx context.Context, key string, out any) (bool, error)
	PutSetting(ctx context.Context, key string, v any) error
	SealSecret(plain string) (string, error)
	OpenSecret(sealed string) (string, error)
	UserLang() i18n.Lang
	Logf(format string, args ...any)
}

// Service is the meetings layer of one manager.
type Service struct {
	host Host

	clockMu sync.Mutex // the clock and the lead, apart from mu so a caller that holds mu reads them
	now     func() time.Time
	lead    time.Duration

	loadMu    sync.Mutex // the first read of the bookings, one at a time
	loaded    bool
	loadErr   error
	loadRetry time.Time

	commitMu sync.Mutex // one commit at a time (store.go)
	mu       sync.Mutex // st and the caches below
	st       *state
	// cals are the calendars read, by provider and account: an account's are never another's.
	cals map[calKey]*calCache
	// pending are the revocations under way or not kept yet, by provider: nothing of those providers is booked, handed
	// over, joined or told meanwhile (gate).
	pending map[meetingwire.MeetingProviderID]*revoking
	revokes uint64 // numbers each revocation begun, so only the last one begun clears its provider's pending
	// asking are the joins now being asked of a provider in this process, by hold key (Join): such a hold is never let
	// go while it is asked, whatever the provider says of it meanwhile (it may not know the join before it answers).
	asking map[string]bool
	// backoff paces the reads and hand-overs of one booking that failed, by booking.
	backoff map[meetingwire.MeetingBookingID]*pace

	sweepMu sync.Mutex // one sweep at a time (the owner's changes never wait for one)
	kick    chan struct{}
	noLoop  bool // tests drive the sweeps
	wg      sync.WaitGroup
}

type calKey struct {
	provider meetingwire.MeetingProviderID
	account  string
}

// calCache is one account's calendar as read: each occurrence with when it was read, and the pace of the reads.
type calCache struct {
	events map[meetingwire.MeetingEventID]seen
	read   time.Time // the last view read that succeeded
	pace   pace
	// view is the last whole view read (calendarBack before to bookingWindow after, at viewRead): what the rules decide
	// on (a page the owner looked at never replaces it).
	view     []meetingwire.Occurrence
	viewRead time.Time
}

type seen struct {
	o  meetingwire.Occurrence
	at time.Time
}

// revoking is a provider's revocation under way or not kept yet.
type revoking struct {
	seq   uint64    // the last revocation of the provider begun: only its success clears this
	retry time.Time // one that failed is tried again by the sweep from then (revocations)
}

// pace is how often something that failed is tried again.
type pace struct {
	fails int
	next  time.Time
}

func (p *pace) failed(now time.Time, at time.Duration) {
	p.fails++
	if at <= 0 {
		at = min(minBackoff<<min(p.fails-1, 5), maxBackoff)
	}
	p.next = now.Add(at)
}

func (p *pace) ok()                    { p.fails, p.next = 0, time.Time{} }
func (p *pace) due(now time.Time) bool { return !now.Before(p.next) }

// New is the meetings layer over host.
func New(host Host) *Service {
	return &Service{host: host, now: time.Now, kick: make(chan struct{}, 1), cals: map[calKey]*calCache{},
		pending: map[meetingwire.MeetingProviderID]*revoking{}, backoff: map[meetingwire.MeetingBookingID]*pace{},
		asking: map[string]bool{}}
}

// SetClock replaces the clock (tests).
func (s *Service) SetClock(now func() time.Time) {
	s.clockMu.Lock()
	s.now = now
	s.clockMu.Unlock()
}

// SetLead replaces how long before its start a booked meeting is handed to the join (tests).
func (s *Service) SetLead(d time.Duration) {
	s.clockMu.Lock()
	s.lead = d
	s.clockMu.Unlock()
}

func (s *Service) clock() time.Time {
	s.clockMu.Lock()
	now := s.now
	s.clockMu.Unlock()
	return now().UTC()
}

func (s *Service) leadTime() time.Duration {
	s.clockMu.Lock()
	defer s.clockMu.Unlock()
	if s.lead > 0 {
		return s.lead
	}
	return defaultLead
}

func (s *Service) logf(format string, args ...any) { s.host.Logf("meetings: "+format, args...) }

// providers are the providers of this build, by id.
func (s *Service) providers() []meetingwire.Provider {
	var out []meetingwire.Provider
	for _, p := range s.host.Providers() {
		if p != nil {
			out = append(out, p)
		}
	}
	slices.SortFunc(out, func(a, b meetingwire.Provider) int { return strings.Compare(string(a.ID()), string(b.ID())) })
	return out
}

// bound is a provider with its binding as read now.
type bound struct {
	p meetingwire.Provider
	b meetingwire.Binding
}

// bindings are this build's providers and their bindings now; a provider seen with another account than before
// forgets what was read for the one before.
func (s *Service) bindings() map[meetingwire.MeetingProviderID]bound {
	out := map[meetingwire.MeetingProviderID]bound{}
	for _, p := range s.providers() {
		b := p.Binding()
		out[p.ID()] = bound{p, b}
		if b.State == meetingwire.BindingReady {
			s.forget(p.ID(), b.Account)
		} else if b.State == meetingwire.BindingOff {
			s.forget(p.ID(), "")
		}
	}
	return out
}

// forget drops what was read of provider for any account but account.
func (s *Service) forget(provider meetingwire.MeetingProviderID, account string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for k := range s.cals {
		if k.provider == provider && k.account != account {
			delete(s.cals, k)
		}
	}
}

// live is provider id's binding, read now; false when it is not in the build.
func (s *Service) live(id meetingwire.MeetingProviderID) (bound, bool) {
	for _, p := range s.providers() {
		if p.ID() == id {
			return bound{p, p.Binding()}, true
		}
	}
	return bound{}, false
}

// gate is the one check every action of the meetings layer on a provider passes, at the moment it acts (askJoin,
// tellOwner, stopHeld): no revocation of that provider is waiting to be kept, and provider id's binding, read then,
// covers what the action is for (account, under generation gen). Otherwise nothing is done: ErrNotReady (its
// revocation is pending, whatever the action is for: what it revokes, the revocation drops when it is kept, nothing
// else does meanwhile; or the provider cannot tell yet), meetingwire.ErrOff (joining there is off), ErrAccountChanged
// (another account or generation: it is revoked), ErrNotFound (not in the build).
func (s *Service) gate(id meetingwire.MeetingProviderID, account string, gen uint64) (bound, error) {
	bd, ok := s.live(id)
	switch {
	case !ok:
		return bound{}, meetingwire.ErrNotFound
	case bd.b.State == meetingwire.BindingUnknown, s.revoking(id):
		return bound{}, meetingwire.ErrNotReady
	case bd.b.State != meetingwire.BindingReady || bd.b.Account == "":
		return bound{}, meetingwire.ErrOff
	case bd.b.Account != account || bd.b.Gen != gen:
		return bound{}, meetingwire.ErrAccountChanged
	}
	return bd, nil
}

// revoking reports whether a revocation of provider id is under way or not kept yet.
func (s *Service) revoking(id meetingwire.MeetingProviderID) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.pending[id] != nil
}

// asked reports whether the join now that hold key names is being asked of its provider in this process.
func (s *Service) asked(key string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.asking[key]
}

// askJoin asks provider to join order (its Join, or ask: the provider's own route's join, JoinThrough), through gate at
// that moment (the provider looks at order's account and generation again itself).
func (s *Service) askJoin(ctx context.Context, provider meetingwire.MeetingProviderID, order meetingwire.JoinOrder, ask JoinAsker) (meetingwire.MeetingJoin, error) {
	bd, err := s.gate(provider, order.Account, order.Gen)
	if err != nil {
		return meetingwire.MeetingJoin{}, err
	}
	callCtx, cancel := context.WithTimeout(ctx, callTimeout)
	defer cancel()
	if ask != nil {
		return ask(callCtx, order) // the provider's own route's join, in its words
	}
	return bd.p.Join(callCtx, order)
}

// tellOwner tells notice n to its account on its provider's channel, through gate at that moment: one revoked since it
// was kept is never told (ErrOff, ErrAccountChanged), one whose provider cannot tell waits (ErrNotReady).
func (s *Service) tellOwner(ctx context.Context, n notice) error {
	bd, err := s.gate(n.Provider, n.Account, n.Gen)
	if err != nil {
		return err
	}
	return bd.p.TellOwner(ctx, n.Account, n.Text, n.Key)
}

// stopHeld asks the provider to stop hold h's wait, through gate at that moment, and answers where the provider says
// h's join is then. HoldUnknown, nothing asked, when gate refuses: h is revoked (its revocation lets it go and keeps its
// join to stop) or its provider cannot tell yet.
func (s *Service) stopHeld(ctx context.Context, h hold) meetingwire.HoldState {
	bd, err := s.gate(h.Provider, h.Account, h.Gen)
	if err != nil {
		return meetingwire.HoldUnknown
	}
	bd.p.StopJoin(ctx, h.Join)
	return bd.p.Holds(ctx, h.Join)
}

// ready providers: those that can join meetings now, with their account.
func readyOf(bs map[meetingwire.MeetingProviderID]bound) []bound {
	var out []bound
	for _, b := range bs {
		if b.b.State == meetingwire.BindingReady && b.b.Account != "" {
			out = append(out, b)
		}
	}
	slices.SortFunc(out, func(a, b bound) int { return strings.Compare(string(a.p.ID()), string(b.p.ID())) })
	return out
}

// On reports whether some provider can join meetings here, now or once it can tell (the hello's meetings_join).
func (s *Service) On() bool {
	if s == nil {
		return false
	}
	for _, b := range s.bindings() {
		if b.b.State != meetingwire.BindingOff {
			return true
		}
	}
	return false
}

// readyProvider is the provider id names while it can join meetings, with its account; ErrOff when no provider can,
// ErrNotReady when it cannot tell yet, ErrNotFound when it is not one of this build's.
func (s *Service) readyProvider(id meetingwire.MeetingProviderID) (bound, error) {
	bs := s.bindings()
	b, ok := bs[id]
	switch {
	case !ok && len(readyOf(bs)) == 0:
		return bound{}, meetingwire.ErrOff
	case !ok:
		return bound{}, meetingwire.ErrNotFound
	case b.b.State == meetingwire.BindingUnknown:
		return bound{}, meetingwire.ErrNotReady
	case b.b.State != meetingwire.BindingReady || b.b.Account == "":
		return bound{}, meetingwire.ErrOff
	}
	return b, nil
}

// Start reads the kept bookings and starts the loop that hands them over when their time comes, until ctx ends.
func (s *Service) Start(ctx context.Context) {
	_ = s.ready(ctx) // a read that fails is tried again by the loop
	if s.noLoop {
		return
	}
	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		for {
			wake := s.Sweep(ctx)
			now := s.clock()
			// The clock is looked at every minute at least, so a jump of the system clock is caught; nothing is asked
			// of a provider unless it is due.
			wait := min(max(wake.Sub(now), minLoopWait), maxLoopWait)
			timer := time.NewTimer(wait)
			select {
			case <-ctx.Done():
				timer.Stop()
				return
			case <-timer.C:
			case <-s.kick:
				timer.Stop()
			}
		}
	}()
}

// Wait waits for the loop to end (after Start's ctx ended) or ctx.
func (s *Service) Wait(ctx context.Context) error {
	done := make(chan struct{})
	go func() {
		s.wg.Wait()
		close(done)
	}()
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// Kick wakes the loop: a booking changed, or a provider's owner or switch did.
func (s *Service) Kick() {
	select {
	case s.kick <- struct{}{}:
	default:
	}
}

// ---- the calendar ----

// Upcoming is the owner's online meetings at every provider whose calendar is ready that overlap from..from+days
// (GET /api/v1/meetings/upcoming), with each one's bookings and the assistant's join of it. meetingwire.ErrOff: no
// provider can join meetings here; ErrNotReady: none can tell yet, or the bookings cannot be read.
func (s *Service) Upcoming(ctx context.Context, from time.Time, days int) (meetingwire.MeetingsUpcoming, error) {
	out := meetingwire.MeetingsUpcoming{Providers: []meetingwire.MeetingProviderStatus{}, Events: []meetingwire.MeetingOccurrence{}}
	bs := s.bindings()
	ready := readyOf(bs)
	if len(ready) == 0 {
		for _, b := range bs {
			if b.b.State == meetingwire.BindingUnknown {
				return out, meetingwire.ErrNotReady
			}
		}
		return out, meetingwire.ErrOff
	}
	if err := s.ready(ctx); err != nil {
		return out, err
	}
	if days <= 0 {
		days = defaultDays
	}
	days = min(days, maxDays)
	now := s.clock()
	first := from.IsZero() || !from.After(now)
	start := now
	if !first {
		start = from.UTC()
		if latest := now.Add(maxAhead); start.After(latest) {
			start = latest
		}
	}
	horizon := start.Add(time.Duration(days) * 24 * time.Hour)
	readFrom := start
	if first {
		readFrom = now.Add(-calendarBack)
	}
	out.Until = horizon
	var listed []meetingwire.Occurrence
	var providerOf []meetingwire.MeetingProviderID
	var failed error
	for _, b := range ready {
		p := b.p
		cal, err := p.Calendar(ctx, b.b.Account, readFrom, horizon)
		if errors.Is(err, meetingwire.ErrOff) || errors.Is(err, meetingwire.ErrAccountChanged) {
			continue
		}
		if err != nil {
			failed = err
			s.logf("reading the %s calendar: %v", p.ID(), err)
			continue
		}
		out.Providers = append(out.Providers, meetingwire.MeetingProviderStatus{Provider: p.ID(), Calendar: cal.Access,
			GrantPending: cal.GrantPending, GrantLink: cal.GrantLink})
		if cal.Access != meetingwire.MeetingCalendarAccessReady {
			continue
		}
		s.cache(calKey{p.ID(), b.b.Account}, cal.Occurrences, s.clock(), !first)
		for _, o := range cal.Occurrences {
			if !o.End.After(start) || !o.Start.Before(horizon) {
				continue
			}
			listed = append(listed, o)
			providerOf = append(providerOf, p.ID())
		}
	}
	if len(out.Providers) == 0 && failed != nil {
		return out, fmt.Errorf("%w: %w", errCalendar, failed)
	}
	for i, o := range listed {
		out.Events = append(out.Events, meetingwire.MeetingOccurrence{Provider: providerOf[i], EventID: o.Event, Title: o.Title,
			Start: o.Start, End: o.End, MeetingDisplay: o.Display, IsOrganizer: o.IsOrganizer, OrganizerName: o.OrganizerName,
			InProgress: !o.Start.After(now), Private: o.Private, Repeating: o.Series != ""})
	}
	s.markBooked(out.Events, listed, now)
	slices.SortStableFunc(out.Events, func(a, b meetingwire.MeetingOccurrence) int {
		if c := a.Start.Compare(b.Start); c != 0 {
			return c
		}
		return strings.Compare(string(a.EventID), string(b.EventID))
	})
	out.Events = out.Events[:min(len(out.Events), maxListed)]
	return out, nil
}

// errCalendar: no provider's calendar could be read; 502 calendar_failed.
var errCalendar = errors.New("the calendar could not be read")

// ErrCalendar reports whether err is a calendar that could not be read (502 calendar_failed).
func ErrCalendar(err error) bool { return errors.Is(err, errCalendar) }

// cache keeps occurrences of one account's calendar read at read (a later page adds to what the first read).
func (s *Service) cache(k calKey, occurrences []meetingwire.Occurrence, read time.Time, add bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	c := s.cals[k]
	if c == nil {
		c = &calCache{}
		s.cals[k] = c
	}
	if !add || c.events == nil || len(c.events)+len(occurrences) > maxCached {
		c.events = map[meetingwire.MeetingEventID]seen{}
	}
	for _, o := range occurrences {
		if len(c.events) >= maxCached {
			break
		}
		c.events[o.Event] = seen{o, read}
	}
}

// cached is one occurrence of k's calendar as last read, with when.
func (s *Service) cached(k calKey, id meetingwire.MeetingEventID) (seen, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	c := s.cals[k]
	if c == nil {
		return seen{}, false
	}
	o, ok := c.events[id]
	return o, ok
}

// occurrence is the calendar occurrence id of b's account, as last read or read now when it is not there.
func (s *Service) occurrence(ctx context.Context, b bound, id meetingwire.MeetingEventID) (seen, error) {
	k := calKey{b.p.ID(), b.b.Account}
	if o, ok := s.cached(k, id); ok {
		return o, nil
	}
	callCtx, cancel := context.WithTimeout(ctx, callTimeout)
	o, st, err := b.p.Event(callCtx, b.b.Account, id)
	cancel()
	if err != nil {
		return seen{}, err
	}
	if st != meetingwire.EventFound {
		return seen{}, meetingwire.ErrNotFound
	}
	now := s.clock()
	s.remember(k, o, now)
	return seen{o, now}, nil
}

// AskCalendarGrant starts the owner's one-tap calendar authorization at provider (POST
// /api/v1/meetings/calendar-grant).
func (s *Service) AskCalendarGrant(ctx context.Context, provider meetingwire.MeetingProviderID) (meetingwire.MeetingCalendarGrant, error) {
	b, err := s.readyProvider(provider)
	if err != nil {
		return meetingwire.MeetingCalendarGrant{}, err
	}
	link, err := b.p.AskCalendarGrant(ctx)
	if err != nil {
		return meetingwire.MeetingCalendarGrant{}, err
	}
	return meetingwire.MeetingCalendarGrant{Link: link}, nil
}

// ---- joining now ----

// Join sends the assistant into a meeting now (POST /api/v1/meetings/join): a calendar occurrence, or a pasted link or
// typed number of whichever provider reads it. The assistant is in one meeting at a time: while another holds it, the
// answer says so (a failed join, reason busy) and nothing is asked of the provider.
func (s *Service) Join(ctx context.Context, req meetingwire.MeetingJoinRequest) (meetingwire.MeetingJoin, error) {
	b, order, err := s.order(ctx, req.Provider, req.EventID, req.Input, req.Passcode)
	if err != nil {
		return meetingwire.MeetingJoin{}, err
	}
	j, busy, freed, err := s.joinNow(ctx, b, order, nil)
	switch {
	case err != nil:
		return meetingwire.MeetingJoin{}, err
	case busy:
		lang := i18n.From(ctx).Or(s.host.UserLang())
		return meetingwire.MeetingJoin{Provider: b.p.ID(), State: meetingwire.MeetingJoinStateFailed, Reason: "busy",
			Message: i18n.T(lang, "hub-meetings.join_busy", nil), Action: meetingwire.MeetingJoinActionNone}, nil
	case freed:
		return s.Join(ctx, req) // the hold had let go: asked again, now free
	}
	return j, nil
}

// JoinAsker asks a provider's own join for order (its account, generation and the join id the join takes) in that
// provider's words: JoinThrough.
type JoinAsker func(ctx context.Context, order meetingwire.JoinOrder) (meetingwire.MeetingJoin, error)

// JoinThrough is Join for a join a provider's own route asks in its own words (Feishu's, kept for the apps that know
// only it), so the assistant is in one meeting at a time across both: what is the meeting (its number, and its event
// when one was picked). busy: another meeting holds the assistant, and nothing is asked. Else ask is asked through the
// gate, for the provider's account and generation now and with the join id the join takes, and its answer is kept as
// Join's (the hold follows the join until the provider says it let go). An error before ask is asked: the provider is
// not in the build (meetingwire.ErrNotFound), joining there is off (ErrOff), it cannot tell yet or its revocation is
// pending (ErrNotReady), or it moved on meanwhile (ErrAccountChanged).
func (s *Service) JoinThrough(ctx context.Context, provider meetingwire.MeetingProviderID, what meetingwire.JoinOrder,
	ask JoinAsker) (busy bool, err error) {
	for {
		b, err := s.readyProvider(provider)
		if err != nil {
			return false, err
		}
		order := meetingwire.JoinOrder{Account: b.b.Account, Gen: b.b.Gen, Meeting: what.Meeting, Event: what.Event,
			GiveUp: what.GiveUp}
		_, busy, freed, err := s.joinNow(ctx, b, order, ask)
		if err != nil || !freed {
			return busy, err
		}
	}
}

// joinNow holds the assistant for order at b's provider and asks for the join (ask, or the provider's Join) through
// the gate, keeping its answer (settle). busy: another meeting holds the assistant, nothing was asked; freed: the hold
// in the way let go meanwhile, nothing was asked (ask again).
func (s *Service) joinNow(ctx context.Context, b bound, order meetingwire.JoinOrder, ask JoinAsker) (j meetingwire.MeetingJoin, busy, freed bool, err error) {
	now := s.clock()
	order.JoinID = meetingwire.MeetingJoinID(newID())
	key := "now/" + string(order.JoinID)
	// Asked from before its hold is kept until its answer is: while it is, nothing lets that hold go (releaseIfFree,
	// holdState), as the provider may not know the join yet.
	s.mu.Lock()
	s.asking[key] = true
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		delete(s.asking, key)
		s.mu.Unlock()
	}()
	err = s.commit(ctx, func(next *state) error {
		if s.revoking(b.p.ID()) {
			return meetingwire.ErrNotReady // a revocation of that provider is not kept yet: nothing of it joins
		}
		if err := next.refused(b.p.ID(), b.b.Account, b.b.Gen); err != nil {
			return err // joining there moved on since the order was made
		}
		if !next.free() {
			busy = true
			return errUnchanged
		}
		inst := instance{Event: order.Event, Start: now, End: order.GiveUp, Meeting: order.Meeting, Title: order.Title, Private: order.Private}
		next.holder = &hold{Kind: kindHold, Key: key, Provider: b.p.ID(), Account: b.b.Account, Gen: b.b.Gen, Inst: inst,
			Join: order.JoinID, State: holdPending, Since: now}
		next.passFor(b.p.ID(), b.b.Account, mark{Event: order.Event, Start: now}, now) // joined now: no rule books it again
		return nil
	})
	if err != nil {
		return meetingwire.MeetingJoin{}, false, false, err
	}
	if busy {
		freed = s.releaseIfFree(ctx)
		return meetingwire.MeetingJoin{}, !freed, freed, nil
	}
	j, jerr := s.askJoin(ctx, b.p.ID(), order, ask)
	if err := s.settle(ctx, key, b.p.ID(), b.b.Account, j, jerr); err != nil {
		s.logf("keeping the answer of a join now: %v (the sweep asks the provider where it is)", err)
	}
	s.mu.Lock()
	delete(s.asking, key) // answered: the sweep woken now may decide on it (the defer covers a panic)
	s.mu.Unlock()
	s.Kick() // the sweep decides on the hold as it is now (a failed one: asked where its join is, at once)
	if jerr != nil {
		return meetingwire.MeetingJoin{}, false, false, jerr
	}
	return j, false, false, nil
}

// releaseIfFree lets the hold go when its provider says it holds nothing, or when joining there is off, for another
// account or under another generation (its join is kept to stop all the same: letHoldGo); whether it did. A pending
// booking's hand-over is the sweep's to ask again, and a join now being asked (asked) waits for its answer; one whose
// answer was an error, or never kept (a restart), is asked where it is.
func (s *Service) releaseIfFree(ctx context.Context) bool {
	snap := s.kept() // the hold as kept, whatever its generation: one revoked is let go here
	if snap == nil || snap.holder == nil {
		return true
	}
	h := *snap.holder
	b, ok := s.live(h.Provider)
	if ok && b.b.State != meetingwire.BindingUnknown && revoked(b, true, h.Account, h.Gen) {
		pending, err := s.letRevokedGo(ctx, h)
		return !pending && err == nil
	}
	if !ok || b.b.State != meetingwire.BindingReady || (h.State == holdPending && (h.Booking != "" || s.asked(h.Key))) {
		return false
	}
	if b.p.Holds(ctx, h.Join) != meetingwire.HoldNone {
		return false
	}
	return s.letHoldGo(ctx, h) == nil
}

// order is the provider and the join order of a calendar occurrence (provider, event) or a typed meeting (input), for
// the provider's account now.
func (s *Service) order(ctx context.Context, provider meetingwire.MeetingProviderID, event meetingwire.MeetingEventID,
	input, passcode string) (bound, meetingwire.JoinOrder, error) {
	passcode = strings.TrimSpace(passcode)
	if strings.TrimSpace(string(event)) != "" {
		b, err := s.readyProvider(provider)
		if err != nil {
			return bound{}, meetingwire.JoinOrder{}, err
		}
		if err := b.p.CheckPasscode(passcode); err != nil {
			return bound{}, meetingwire.JoinOrder{}, meetingwire.ErrBadInput
		}
		o, err := s.occurrence(ctx, b, event)
		if errors.Is(err, meetingwire.ErrAccountChanged) {
			return bound{}, meetingwire.JoinOrder{}, meetingwire.ErrNotReady
		}
		if err != nil || !o.o.End.After(s.clock()) {
			return bound{}, meetingwire.JoinOrder{}, meetingwire.ErrNotFound
		}
		return b, meetingwire.JoinOrder{Account: b.b.Account, Gen: b.b.Gen, Meeting: o.o.Meeting, Passcode: passcode, Event: o.o.Event,
			Title: o.o.Title, Organizer: o.o.IsOrganizer, GiveUp: o.o.End, Private: o.o.Private}, nil
	}
	bs := s.bindings()
	ready := readyOf(bs)
	if len(ready) == 0 {
		for _, b := range bs {
			if b.b.State == meetingwire.BindingUnknown {
				return bound{}, meetingwire.JoinOrder{}, meetingwire.ErrNotReady
			}
		}
		return bound{}, meetingwire.JoinOrder{}, meetingwire.ErrOff
	}
	for _, b := range ready {
		if provider != "" && b.p.ID() != provider {
			continue
		}
		meeting, _, ok := b.p.ParseMeeting(input)
		if !ok {
			continue
		}
		if err := b.p.CheckPasscode(passcode); err != nil {
			return bound{}, meetingwire.JoinOrder{}, meetingwire.ErrBadInput
		}
		return b, meetingwire.JoinOrder{Account: b.b.Account, Gen: b.b.Gen, Meeting: meeting, Passcode: passcode}, nil
	}
	return bound{}, meetingwire.JoinOrder{}, meetingwire.ErrBadInput
}

// JoinStatus is where a join is (GET /api/v1/meetings/joins/{id}).
func (s *Service) JoinStatus(ctx context.Context, id meetingwire.MeetingJoinID) (meetingwire.MeetingJoin, error) {
	providers := s.providers()
	if len(providers) == 0 {
		return meetingwire.MeetingJoin{}, meetingwire.ErrOff
	}
	for _, p := range providers {
		if j, ok := p.JoinStatus(ctx, id); ok {
			return j, nil
		}
	}
	return meetingwire.MeetingJoin{}, meetingwire.ErrNotFound
}

// StopJoin stops a wait the owner no longer wants (DELETE /api/v1/meetings/joins/{id}) and answers where the join is
// then: cancelled, or joined when the meeting started first (a meeting the assistant is in goes on).
func (s *Service) StopJoin(ctx context.Context, id meetingwire.MeetingJoinID) (meetingwire.MeetingJoin, error) {
	providers := s.providers()
	if len(providers) == 0 {
		return meetingwire.MeetingJoin{}, meetingwire.ErrOff
	}
	for _, p := range providers {
		if _, ok := p.JoinStatus(ctx, id); ok {
			p.StopJoin(ctx, id)
			j, _ := p.JoinStatus(ctx, id)
			s.Kick() // the hold lets go at the next sweep
			return j, nil
		}
	}
	return meetingwire.MeetingJoin{}, meetingwire.ErrNotFound
}

// newID is a fresh random id (a UUID).
func newID() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16])
}
