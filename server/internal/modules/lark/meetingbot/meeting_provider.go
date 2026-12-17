package meetingbot

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/botcard"
	"github.com/nwverse/persona/server/internal/larkmeetingwire"
	"github.com/nwverse/persona/server/internal/meetingwire"
)

// The Feishu meeting provider (docs/protocol/protocol.md "Meetings: joining and booking ahead"): the meetings layer
// (internal/meetings) reaches the bot's meetings and the owner's Feishu calendar only through meetingwire.Provider,
// which this fills over the join the owner's pick uses (joinPicked: its waits, refusals, passwords and the failure
// told in the bot's chat) and the calendar reads (the calendar view, one event by its id, and a series' instances).
// What is Feishu's stays here: bots/join's codes and their words, the calendar grant, the 9-digit meeting number and
// its links, the password.
//
//   - Every call names the account (the paired owner's open id) it expects: another owner by then answers
//     meetingwire.ErrAccountChanged, and nothing is read, joined or told.
//   - Until Start has restored the waits and the meetings the bot was in before a restart (a read that fails there is
//     made again, never taken as nothing kept), and while the bot's settings cannot be read, the provider cannot tell
//     (Binding unknown, Holds unknown): the meetings layer decides nothing.
//   - A join the meetings layer hands over carries its id (the recording id): asked again with it, the same join answers.
//   - The binding's generation is the joining generation (joinGen): an order of another one is refused, and the wait it
//     makes carries it, so nothing booked or asked before joining was switched off, or the owner changed, ever joins.
//     A join revoked while Feishu was asked answers ErrAccountChanged and tells nobody; a word to the owner (TellOwner,
//     a background failure) goes only while joining is on for that owner (joinsFor), read when it is sent.

// FeishuProvider is the provider's id.
const FeishuProvider meetingwire.MeetingProviderID = "feishu"

// seriesPages is the most instance pages one series read asks before it says it could not tell.
const seriesPages = 10

// meetingsSettingsHost is a host that says whether the bot's settings were read (extmgr larkMeetingHost): until then
// joining is neither on nor off.
type meetingsSettingsHost interface {
	MeetingsSettingsKnown() bool
}

// MeetingProvider is the service as a meeting provider (botport.MeetingService).
func (s *Service) MeetingProvider() meetingwire.Provider {
	if s == nil || s.host == nil {
		return nil
	}
	return feishuProvider{s: s}
}

type feishuProvider struct{ s *Service }

var _ meetingwire.Provider = feishuProvider{}

func (p feishuProvider) ID() meetingwire.MeetingProviderID { return FeishuProvider }

// Binding is the paired owner while the bot can join meetings here; unknown while its settings cannot be read, while
// Start restores, or while the bot is paired but not connected yet.
func (p feishuProvider) Binding() meetingwire.Binding {
	s := p.s
	if k, ok := s.host.(meetingsSettingsHost); ok && !k.MeetingsSettingsKnown() {
		return meetingwire.Binding{State: meetingwire.BindingUnknown}
	}
	if !s.restored.Load() {
		return meetingwire.Binding{State: meetingwire.BindingUnknown}
	}
	gen := s.joinGen()
	if !s.joinsOn() {
		return meetingwire.Binding{State: meetingwire.BindingOff, Gen: gen}
	}
	if !s.joinsLoaded() {
		return meetingwire.Binding{State: meetingwire.BindingUnknown} // the waits kept are not read yet
	}
	owner := s.currentOwner()
	if owner == "" {
		return meetingwire.Binding{State: meetingwire.BindingUnknown} // paired, the bot not connected yet
	}
	return meetingwire.Binding{State: meetingwire.BindingReady, Account: owner, Gen: gen}
}

// expect answers ErrOff when the bot cannot join meetings, ErrAccountChanged when the paired owner is not account.
func (p feishuProvider) expect(account string) error {
	if !p.s.joinsOn() {
		return meetingwire.ErrOff
	}
	if account == "" || p.s.currentOwner() != account {
		return meetingwire.ErrAccountChanged
	}
	return nil
}

// access is the owner's calendar access for account.
func (p feishuProvider) access(ctx context.Context, account string) (ownerCalendarAccess, larkmeetingwire.LarkUpcomingMeetings, bool, error) {
	if err := p.expect(account); err != nil {
		return ownerCalendarAccess{}, larkmeetingwire.LarkUpcomingMeetings{}, false, err
	}
	acc, none, ready, err := p.s.calendarAccess(ctx)
	if errors.Is(err, larkmeetingwire.ErrJoinOff) {
		return acc, none, false, meetingwire.ErrOff
	}
	if err != nil {
		return acc, none, false, err
	}
	if ready && acc.owner != account {
		return acc, none, false, meetingwire.ErrAccountChanged
	}
	return acc, none, ready, nil
}

// Calendar reads account's Feishu calendar view from..to.
func (p feishuProvider) Calendar(ctx context.Context, account string, from, to time.Time) (meetingwire.CalendarRead, error) {
	acc, none, ready, err := p.access(ctx, account)
	if err != nil {
		return meetingwire.CalendarRead{}, err
	}
	if !ready {
		return calendarState(none), nil
	}
	meetings, err := p.s.readOwnerCalendar(ctx, &acc, from, to)
	if errors.Is(err, errCalendarScope) {
		return calendarState(p.s.needsGrant(ctx, acc.grants)), nil
	}
	if err != nil {
		return meetingwire.CalendarRead{}, err
	}
	out := meetingwire.CalendarRead{Access: meetingwire.MeetingCalendarAccessReady, Occurrences: occurrences(meetings)}
	// A pick of the legacy route (JoinByNumber's event_id) finds these too.
	events := make(map[larkmeetingwire.LarkCalendarEventID]larkmeetingwire.CalendarMeeting, len(meetings))
	for _, m := range meetings {
		events[m.Event] = m
	}
	p.s.joins.mu.Lock()
	p.s.joins.forOwnerLocked(acc.owner)
	if len(events) <= maxCachedEvents {
		p.s.joins.events = events
	}
	p.s.joins.mu.Unlock()
	return out, nil
}

// maxCachedEvents is the most calendar events kept for the legacy route's picks.
const maxCachedEvents = 1000

// calendarState is the legacy upcoming answer that says why the calendar cannot be read, as a provider's read.
func calendarState(up larkmeetingwire.LarkUpcomingMeetings) meetingwire.CalendarRead {
	access := meetingwire.MeetingCalendarAccessUnavailable
	if up.Calendar == larkmeetingwire.LarkCalendarAccessNeedsGrant {
		access = meetingwire.MeetingCalendarAccessNeedsGrant
	}
	return meetingwire.CalendarRead{Access: access, GrantPending: up.GrantPending, GrantLink: up.GrantLink}
}

// occurrences are the Feishu video meetings among meetings, with their numbers.
func occurrences(meetings []larkmeetingwire.CalendarMeeting) []meetingwire.Occurrence {
	out := make([]meetingwire.Occurrence, 0, len(meetings))
	for _, m := range meetings {
		if o, ok := occurrenceOf(m); ok {
			out = append(out, o)
		}
	}
	return out
}

// occurrenceOf is m as a provider's occurrence: false when it is no Feishu video meeting with a number.
func occurrenceOf(m larkmeetingwire.CalendarMeeting) (meetingwire.Occurrence, bool) {
	if !m.FeishuVideo {
		return meetingwire.Occurrence{}, false
	}
	// The number is the meeting link's last 9 digits (unverified against a live calendar: MeetingNoFromURL).
	no, ok := larkmeetingwire.MeetingNoFromURL(m.MeetingURL)
	if !ok {
		return meetingwire.Occurrence{}, false
	}
	o := meetingwire.Occurrence{Event: meetingwire.MeetingEventID(m.Event), Series: meetingwire.MeetingSeriesID(m.Series),
		Title: m.Title, Start: m.Start, End: m.End, Meeting: no, Display: groupDigits(no), IsOrganizer: m.OwnOrganized,
		Private: m.Private, Declined: m.Declined(), Answer: m.Answer()}
	if !m.OwnOrganized {
		o.OrganizerName = m.OrganizerName
	}
	return o, true
}

// groupDigits is a meeting number as Feishu writes it: digits in threes.
func groupDigits(no string) string {
	var b strings.Builder
	for i, r := range no {
		if i > 0 && i%3 == 0 {
			b.WriteByte(' ')
		}
		b.WriteRune(r)
	}
	return b.String()
}

// goneCode reports whether Feishu said an event or series is not (or no longer) the owner's: not found (193001), not
// theirs to read (193002: they left it) or deleted (193003).
func goneCode(err error) bool {
	switch botcard.ErrorCode(err) {
	case 193001, 193002, 193003:
		return true
	}
	return false
}

// Event reads one occurrence of account's calendar by its id, wherever it is now: gone when Feishu says it was
// cancelled, deleted or is not the owner's, or when it is no Feishu video meeting any more.
func (p feishuProvider) Event(ctx context.Context, account string, id meetingwire.MeetingEventID) (meetingwire.Occurrence, meetingwire.EventState, error) {
	acc, _, ready, err := p.access(ctx, account)
	if err != nil {
		return meetingwire.Occurrence{}, "", err
	}
	if !ready {
		return meetingwire.Occurrence{}, "", errCalendarScope
	}
	var m larkmeetingwire.CalendarMeeting
	found := false
	err = acc.readAs(ctx, func(token string) error {
		calendar, cerr := p.s.primaryCalendar(ctx, acc.cc, acc.owner, token)
		if cerr != nil {
			return cerr
		}
		callCtx, cancel := context.WithTimeout(ctx, meetingCallTimeout)
		defer cancel()
		var rerr error
		m, found, rerr = acc.cc.CalendarEventAsUser(callCtx, token, calendar, string(id))
		return rerr
	})
	if goneCode(err) {
		return meetingwire.Occurrence{}, meetingwire.EventGone, nil
	}
	if err != nil {
		return meetingwire.Occurrence{}, "", err
	}
	if !found {
		return meetingwire.Occurrence{}, meetingwire.EventGone, nil
	}
	if m.Series == "" {
		m.Series = larkmeetingwire.LarkCalendarSeriesID(seriesOf(string(m.Event)))
	}
	o, ok := occurrenceOf(m)
	if !ok {
		return meetingwire.Occurrence{}, meetingwire.EventGone, nil
	}
	return o, meetingwire.EventFound, nil
}

// seriesOf is the repeating event an occurrence id names ("" for one that does not repeat): Feishu names an occurrence
// "<uid>_<original start>" and the event itself "<uid>_0" (feishubot's seriesOf reads the calendar view's).
func seriesOf(eventID string) string {
	i := strings.LastIndexByte(eventID, '_')
	if i <= 0 || i == len(eventID)-1 {
		return ""
	}
	suffix := eventID[i+1:]
	for _, r := range suffix {
		if r < '0' || r > '9' {
			return ""
		}
	}
	if strings.TrimLeft(suffix, "0") == "" || len(suffix) < 9 {
		return ""
	}
	return eventID[:i] + "_0"
}

// Series reads a repeating event's occurrences from..to (its instances), page after page until one ahead of from is
// found or the last page is read. meetingwire.ErrSeriesGone: Feishu says it is not found, not the owner's (they left
// it) or deleted; meetingwire.ErrIncomplete: seriesPages pages held none ahead and there are more.
func (p feishuProvider) Series(ctx context.Context, account string, series meetingwire.MeetingSeriesID, from, to time.Time) ([]meetingwire.Occurrence, error) {
	acc, _, ready, err := p.access(ctx, account)
	if err != nil {
		return nil, err
	}
	if !ready {
		return nil, errCalendarScope
	}
	ahead := p.s.clock().UTC()
	var out []meetingwire.Occurrence
	page := ""
	for range seriesPages {
		var meetings []larkmeetingwire.CalendarMeeting
		var next string
		err = acc.readAs(ctx, func(token string) error {
			calendar, cerr := p.s.primaryCalendar(ctx, acc.cc, acc.owner, token)
			if cerr != nil {
				return cerr
			}
			callCtx, cancel := context.WithTimeout(ctx, meetingCallTimeout)
			defer cancel()
			var rerr error
			meetings, next, rerr = acc.cc.CalendarSeriesAsUser(callCtx, token, calendar, larkmeetingwire.LarkCalendarSeriesID(series), from, to, page)
			return rerr
		})
		if goneCode(err) {
			return nil, meetingwire.ErrSeriesGone
		}
		if err != nil {
			return nil, err
		}
		found := false
		for _, o := range occurrences(meetings) {
			out = append(out, o)
			found = found || o.End.After(ahead)
		}
		if found || next == "" {
			return out, nil
		}
		page = next
	}
	return nil, meetingwire.ErrIncomplete
}

// AskCalendarGrant starts (or joins) the owner's one-tap authorization of their calendar.
func (p feishuProvider) AskCalendarGrant(ctx context.Context) (string, error) {
	out, err := p.s.AskCalendarGrant(ctx)
	switch {
	case errors.Is(err, larkmeetingwire.ErrJoinOff):
		return "", meetingwire.ErrOff
	case errors.Is(err, larkmeetingwire.ErrCalendarGrantUnavailable):
		return "", meetingwire.ErrGrantUnavailable
	case err != nil:
		return "", err
	}
	return out.Link, nil
}

// ParseMeeting reads a 9-digit meeting number (spaces or dashes allowed) or a Feishu / Lark meeting link.
func (p feishuProvider) ParseMeeting(input string) (string, string, bool) {
	no, ok := larkmeetingwire.ParseMeetingNo(input)
	if !ok {
		return "", "", false
	}
	return no, groupDigits(no), true
}

// CheckPasscode refuses a password longer than Feishu takes.
func (p feishuProvider) CheckPasscode(passcode string) error {
	if len([]rune(strings.TrimSpace(passcode))) > maxPasswordLen {
		return meetingwire.ErrBadInput
	}
	return nil
}

// Join joins the meeting as the owner's pick does, for order.Account and order.Gen only: at once, or a wait until
// order.GiveUp (2 hours for a typed number). order.JoinID is the recording id it takes (asked again with it, the same join answers). A
// background join that fails is told to the owner in the bot's chat, by the meeting's number when it is private.
func (p feishuProvider) Join(ctx context.Context, order meetingwire.JoinOrder) (meetingwire.MeetingJoin, error) {
	s := p.s
	if err := p.expect(order.Account); err != nil {
		return meetingwire.MeetingJoin{}, err
	}
	no, ok := larkmeetingwire.ParseMeetingNo(order.Meeting)
	if !ok {
		return meetingwire.MeetingJoin{}, meetingwire.ErrBadInput
	}
	password := strings.TrimSpace(order.Passcode)
	if p.CheckPasscode(password) != nil {
		return meetingwire.MeetingJoin{}, meetingwire.ErrBadInput
	}
	s.loadWaiting(ctx)
	if s.joinGen() != order.Gen {
		return meetingwire.MeetingJoin{}, meetingwire.ErrAccountChanged // asked before joining was switched off or on again
	}
	lang := s.lang(ctx)
	giveUp := order.GiveUp
	if now := s.clock().UTC(); !giveUp.After(now) {
		giveUp = now.Add(typedNumberWait)
	}
	ans, err := s.joinPicked(ctx, order.Account, order.Gen, lang, pickSpec{meetingNo: no, password: password,
		event: larkmeetingwire.LarkCalendarEventID(order.Event), title: order.Title, organizer: order.Organizer,
		private: order.Private, giveUp: giveUp, recording: larkmeetingwire.LarkJoinRecordingID(order.JoinID)})
	switch {
	case errors.Is(err, errOwnerChanged):
		return meetingwire.MeetingJoin{}, meetingwire.ErrAccountChanged // revoked before, during or after the ask: nobody told
	case errors.Is(err, larkmeetingwire.ErrJoinOff):
		return meetingwire.MeetingJoin{}, meetingwire.ErrOff
	case err != nil:
		return meetingwire.MeetingJoin{}, err
	}
	if order.Background && ans.State == larkmeetingwire.LarkMeetingJoinStateFailed {
		// Nobody is looking at a page: the owner is told as a wait's failure is (only while the order is current).
		s.tellOwnerJoinFailed(context.WithoutCancel(ctx), &keptJoin{Recording: larkmeetingwire.LarkJoinRecordingID(order.JoinID), MeetingNo: no,
			Title: order.Title, Organizer: order.Organizer, Private: order.Private, Owner: order.Account, Gen: order.Gen}, ans.Reason)
	}
	return meetingJoin(ans), nil
}

// meetingJoin is the legacy answer as the meetings layer's: the join id is the recording id.
func meetingJoin(j larkmeetingwire.LarkMeetingJoin) meetingwire.MeetingJoin {
	out := meetingwire.MeetingJoin{Provider: FeishuProvider, JoinID: meetingwire.MeetingJoinID(j.RecordingID),
		State: meetingwire.MeetingJoinState(j.State), Reason: string(j.Reason), Message: j.Message, GiveUpAt: j.GiveUpAt,
		Retryable: j.Retryable, Action: meetingwire.MeetingJoinActionNone}
	if j.State == larkmeetingwire.LarkMeetingJoinStateJoined {
		out.RecordingID = meetingwire.MeetingRecordingID(j.RecordingID)
	}
	switch j.Action {
	case larkmeetingwire.LarkMeetingJoinActionPassword:
		out.Action = meetingwire.MeetingJoinActionPasscode
	case larkmeetingwire.LarkMeetingJoinActionEnablePermissions:
		out.Action = meetingwire.MeetingJoinActionProviderSettings
	}
	return out
}

// JoinStatus is where a join (a recording id) is.
func (p feishuProvider) JoinStatus(ctx context.Context, id meetingwire.MeetingJoinID) (meetingwire.MeetingJoin, bool) {
	j, ok := p.s.JoinStatus(ctx, larkmeetingwire.LarkJoinRecordingID(id))
	if !ok {
		return meetingwire.MeetingJoin{}, false
	}
	return meetingJoin(j), true
}

// StopJoin ends the wait id names.
func (p feishuProvider) StopJoin(ctx context.Context, id meetingwire.MeetingJoinID) bool {
	return p.s.stopWaitingJoin(ctx, string(id))
}

// Holds says whether the bot still waits for (or is being let into), or is in, the meeting of join id; unknown until
// Start restored the waits and the meetings the bot was in before a restart, and while joining is on and the waits
// kept are not read: a wait whose record could not be read is never said to be gone.
func (p feishuProvider) Holds(_ context.Context, id meetingwire.MeetingJoinID) meetingwire.HoldState {
	if !p.s.restored.Load() || (p.s.joinsOn() && !p.s.joinsLoaded()) {
		return meetingwire.HoldUnknown
	}
	if id == "" {
		return meetingwire.HoldNone
	}
	p.s.joins.mu.Lock()
	waiting := p.s.joins.waiting[larkmeetingwire.LarkJoinRecordingID(id)] != nil
	p.s.joins.mu.Unlock()
	switch {
	case waiting:
		return meetingwire.HoldWaiting
	case p.s.sessionByRecordingID(string(id)) != nil:
		return meetingwire.HoldInMeeting
	case p.s.joiningByRecordingID(string(id)):
		return meetingwire.HoldWaiting // Feishu is asked to let the bot in right now: it is not let go meanwhile
	}
	return meetingwire.HoldNone
}

// TellOwner tells account text in the bot's chat, while joining meetings is on and account is the paired owner (both
// read when it is sent): ErrOff, ErrAccountChanged otherwise, and nothing is sent.
func (p feishuProvider) TellOwner(ctx context.Context, account, text, key string) error {
	if err := p.expect(account); err != nil {
		return err
	}
	client, owner, _, _, ok := p.s.host.BotClient()
	if !ok || client == nil || owner == "" {
		return meetingwire.ErrOff
	}
	if owner != account {
		return meetingwire.ErrAccountChanged
	}
	sendCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), meetingCallTimeout)
	defer cancel()
	// Feishu takes at most 50 characters as the message's dedup key: the key's hash, so two notices never share one.
	sum := sha256.Sum256([]byte(key))
	_, _, err := client.SendUser(sendCtx, owner, botcard.TypeText, botcard.TextContent(text), "meet-"+hex.EncodeToString(sum[:20]))
	return err
}
