package meetingwire

import (
	"context"
	"errors"
	"time"
)

// The provider seam (docs/architecture/core-and-modules.md "Provider seams"; docs/protocol/protocol.md "Meetings:
// joining and booking ahead"): the meetings layer (internal/meetings, in the extension manager) knows meetings,
// calendars, bookings and joins only through Provider. A module that brings a meeting service fills it through its
// botport seam; a build without such a module lists no provider, and the meetings routes answer meetings_off. What is a
// provider's own stays behind it: its join refusals and their words, its calendar authorization, the shape of its
// meeting numbers and links, what a passcode may be.
//
// Every call that reads or acts for the owner names the account it expects (Binding.Account as the meetings layer last
// saw it): the provider refuses with ErrAccountChanged when its own is another by then, so nothing read or booked for
// one account is ever read, joined or told for the next.

var (
	// ErrBadInput: what was given is not a meeting of this provider, or a passcode it does not take; 400
	// invalid_request.
	ErrBadInput = errors.New("not a meeting of this provider")
	// ErrNotFound: no such join, booking or calendar event; 404 not_found.
	ErrNotFound = errors.New("not found")
	// ErrOff: the provider cannot join meetings here now; 409 meetings_off.
	ErrOff = errors.New("joining meetings is off")
	// ErrGrantUnavailable: the calendar authorization is not offered here; 503 calendar_grant_unavailable.
	ErrGrantUnavailable = errors.New("the calendar authorization is not offered here")
	// ErrSeriesGone: a repeating event is no longer the owner's (deleted, or they left it).
	ErrSeriesGone = errors.New("the repeating event is no longer in the owner's calendar")
	// ErrIncomplete: a series read that reached neither an occurrence ahead nor the series' end: nothing can be told
	// from it yet.
	ErrIncomplete = errors.New("the series could not be read to an answer")
	// ErrAccountChanged: the provider's account (or its joining generation, Binding.Gen) is not the one the call
	// expected (it changed meanwhile): nothing was read, joined or told; 503 unavailable.
	ErrAccountChanged = errors.New("the provider's account changed")
	// ErrNotReady: the bookings cannot be read or kept now, or the provider cannot tell yet; nothing was changed; 503
	// unavailable.
	ErrNotReady = errors.New("not ready")
	// ErrChanged: a booking is not what the request expected (a cancel's repeat); 409 booking_changed.
	ErrChanged = errors.New("the booking is not what was expected")
	// ErrLimit: too many bookings, or skipped occurrences of one series, are kept; 409 limit_reached.
	ErrLimit = errors.New("too many kept")
)

// MeetingSeriesID is a repeating calendar event, as its provider names it: what a series booking follows. Opaque
// outside its provider.
type MeetingSeriesID string

// BindingState is whether a provider can join meetings for an account now.
type BindingState string

const (
	// BindingReady: joining is on, for Binding.Account.
	BindingReady BindingState = "ready"
	// BindingOff: joining is off, or no account is paired: the provider's bookings are revoked.
	BindingOff BindingState = "off"
	// BindingUnknown: the provider cannot tell now (its settings cannot be read, it is still restoring its waits and
	// meetings after a start): nothing of it is decided, dropped or handed over until it can.
	BindingUnknown BindingState = "unknown"
)

// Binding is a provider's state and the account its joins and calendar are for (when ready).
type Binding struct {
	State   BindingState
	Account string
	// Gen is the provider's joining generation: it changes every time joining there is turned on or off or its
	// account changes, and the provider keeps it in the same write as that change (so a restart or a failed write
	// never loses it). A booking, a join and a wait carry the generation they were made under: one made under another
	// is never handed over, joined or restored, and is revoked. Known when State is ready or off.
	Gen uint64
}

// HoldState is whether a join still holds the assistant.
type HoldState string

const (
	// HoldWaiting: the assistant waits for the meeting to start (the provider tries until its give-up).
	HoldWaiting HoldState = "waiting"
	// HoldInMeeting: the assistant is in the meeting.
	HoldInMeeting HoldState = "in_meeting"
	// HoldNone: the join holds nothing (it ended, failed, was stopped, or was never one).
	HoldNone HoldState = "none"
	// HoldUnknown: the provider cannot tell yet (it is restoring after a start).
	HoldUnknown HoldState = "unknown"
)

// EventState is what a provider found of one calendar occurrence asked for by its id.
type EventState string

const (
	// EventFound: the occurrence is in the owner's calendar, as Occurrence says now (moved, renumbered, declined).
	EventFound EventState = "found"
	// EventGone: the occurrence was cancelled or deleted, or is no longer the owner's.
	EventGone EventState = "gone"
)

// Occurrence is one online meeting of a provider in the owner's calendar, as the provider read it: only timed,
// not cancelled occurrences the provider can join are given.
type Occurrence struct {
	Event MeetingEventID
	// Series is the repeating event it is an occurrence of; empty for one that does not repeat.
	Series MeetingSeriesID
	Title  string
	Start  time.Time
	End    time.Time
	// Meeting is the provider's own reference to the meeting (what its join takes); never logged whole. Display is how
	// the owner reads it.
	Meeting string
	Display string
	// IsOrganizer: the owner organizes it; OrganizerName otherwise names who does.
	IsOrganizer   bool
	OrganizerName string
	// Private: the event is private in the owner's calendar: its title never goes into a notice.
	Private bool
	// Declined: the owner declined this occurrence.
	Declined bool
	// Answer is the owner's answer to it otherwise: accepted, tentative or none yet; empty when the provider cannot say
	// (taken as not answered). An auto-join rule reads it (docs/protocol/protocol.md "Auto-join rules").
	Answer Answer
}

// Answer is the owner's answer to a calendar occurrence they did not decline (Occurrence.Declined says that).
type Answer string

const (
	// AnswerAccepted: the owner accepted it (an organizer's own event counts as accepted).
	AnswerAccepted Answer = "accepted"
	// AnswerTentative: the owner said maybe.
	AnswerTentative Answer = "tentative"
	// AnswerNone: the owner has not answered yet.
	AnswerNone Answer = "none"
)

// CalendarRead is a provider's calendar as read: its access, the open authorization's page while one is pending, and
// the occurrences when ready.
type CalendarRead struct {
	Access       MeetingCalendarAccess
	GrantPending bool
	GrantLink    string
	Occurrences  []Occurrence
}

// JoinOrder is one meeting the meetings layer sends the provider's assistant into.
type JoinOrder struct {
	// Account is the account the join is for, and Gen the joining generation it was asked under (Binding.Gen): the
	// provider refuses (ErrAccountChanged) when its own account or generation is another, and never keeps or joins a
	// wait of an older generation.
	Account string
	Gen     uint64
	// JoinID is the id the join takes, chosen ahead by a booking's hand-over so that asking again (after a restart cut
	// the answer off) finds the same join instead of starting another; empty lets the provider choose.
	JoinID MeetingJoinID
	// Meeting is the provider's reference (Occurrence.Meeting, or what ParseMeeting gave); Passcode as the owner gave it.
	Meeting  string
	Passcode string
	// Event, Title and Organizer say which calendar occurrence it is (none for a typed meeting); GiveUp is when a wait
	// for it to start ends (zero: the provider's own wait for a typed meeting).
	Event     MeetingEventID
	Title     string
	Organizer bool
	GiveUp    time.Time
	// Private: the title may name the recording, never a notice (the provider names the meeting by its number there).
	Private bool
	// Background: a booking's hand-over, with nobody looking at a page: the provider tells the owner itself, on its
	// own channel, when it fails.
	Background bool
}

// Provider is one meeting provider as the meetings layer asks of it. Every call answers ErrOff when the provider
// cannot join meetings here now.
type Provider interface {
	// ID names the provider: stable, lower-case, the label clients show for it.
	ID() MeetingProviderID
	// Binding is whether the provider can join meetings now, and for which account.
	Binding() Binding

	// Calendar reads account's calendar from..to (under 40 days).
	Calendar(ctx context.Context, account string, from, to time.Time) (CalendarRead, error)
	// Event reads one occurrence of account's calendar by its id, wherever it is now (moved out of any window).
	Event(ctx context.Context, account string, id MeetingEventID) (Occurrence, EventState, error)
	// Series reads the occurrences of a repeating event from..to (under 2 years), at least to its first one ahead of
	// from or to its end: ErrSeriesGone when it is no longer the owner's (deleted, or they left it), ErrIncomplete
	// when neither was reached.
	Series(ctx context.Context, account string, series MeetingSeriesID, from, to time.Time) ([]Occurrence, error)
	// AskCalendarGrant starts (or joins) the owner's one-tap authorization of the calendar and gives its page.
	AskCalendarGrant(ctx context.Context) (string, error)

	// ParseMeeting reads a pasted link or typed number as one of the provider's meetings: its reference and how the
	// owner reads it; false when it is not one.
	ParseMeeting(input string) (meeting, display string, ok bool)
	// CheckPasscode refuses (ErrBadInput) a passcode the provider never takes.
	CheckPasscode(passcode string) error
	// Join sends the assistant into the meeting: joined, waiting (the provider tries until GiveUp) or failed, in the
	// language of ctx (i18n.From). An order with a JoinID the provider follows already answers that join. An order of
	// another account or generation (Gen), also one that becomes so while the provider is asked, answers
	// ErrAccountChanged, keeps nothing, leaves a meeting it got into and tells nobody.
	Join(ctx context.Context, order JoinOrder) (MeetingJoin, error)
	// JoinStatus is where a join the provider follows is; false when it does not know it.
	JoinStatus(ctx context.Context, id MeetingJoinID) (MeetingJoin, bool)
	// StopJoin ends a wait the owner stopped (a booking cancelled or skipped); false when it was none. A meeting the
	// assistant is in goes on.
	StopJoin(ctx context.Context, id MeetingJoinID) bool
	// Holds says whether the join id names still holds the assistant: waiting, in the meeting, none, or unknown while
	// the provider restores after a start.
	Holds(ctx context.Context, id MeetingJoinID) HoldState

	// TellOwner tells account text on the provider's own channel (its chat with them); key makes a repeat land once.
	// ErrOff while joining there is off, ErrAccountChanged for another account: nothing is sent.
	TellOwner(ctx context.Context, account, text, key string) error
}
