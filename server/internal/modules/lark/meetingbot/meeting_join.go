package meetingbot

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/botcard"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/larkmeetingwire"
	"github.com/nwverse/persona/server/internal/meetingwire"
	"github.com/nwverse/persona/server/internal/recordingwire"
)

// Joining a meeting the owner picks (#32149, docs/protocol/protocol.md "Joining a Feishu meeting the owner picks"):
// besides answering an invite from inside a meeting, the bot joins a meeting the owner picks in Persona, by its number
// or from their Feishu calendar (JoinByNumber), or that the meetings layer hands it: only one the owner picked or
// booked, or one of their auto-join rules matched (protocol.md "Auto-join rules"), never because the owner is in it.
//
//   - The join is the invite's (Service.join) without a call_id, the paired owner as the one who asked, with the same
//     per-meeting dedup; joined at once, the recording is the meeting's as for an invite (RecordingID).
//   - bots/join's codes mean what they mean at this call site: 121005 is a wrong or expired number here (no invite came
//     first, so no race to wait out: feishubot BotJoinByNumber asks once), while the invite path keeps its retry. The
//     hub, not the client, says what each refusal offers (joinAffordance: retryable, action).
//   - A meeting that has not started (121014) is waited for: the join is kept (bots.feishu.meeting_joins, its password
//     sealed, with the owner who asked) under a recording id of its own, one wait per meeting number, tried again every
//     minute (bots/join asks not to poll a number fast; longer after Feishu asks to slow down) until the event ends, or
//     2 hours for a typed number, across a restart. The owner cancels it by stopping that recording
//     (recordingwire.Capture.RegisterWaitStopper); once in, the recording keeps that id.
//   - A kept join never outlives its owner or the feature: a different owner, Join online meetings off at start, an
//     unpairing (ForgetOwner) or a give-up long past drops it without telling anyone.
//   - Every pick and wait carries the joining generation it was made under (joinGen: the host keeps it with the bot's
//     settings and moves it in the same write that turns joining on or off or changes the owner). Every action of a
//     pick or a wait passes one check at the moment it acts (joinsFor: joining on, for its owner, under its generation,
//     all read then): asking Feishu to join, keeping what Feishu let it into, beginning its recording, posting the
//     owner's card and its line in the meeting (each asked right before, keep), keeping a wait or a password, restoring
//     a wait after a start, and telling the owner. One of another generation does nothing and tells nobody
//     (errOwnerChanged), so a switch-off survives a restart, a failed write of the waits and a clock set back.
//   - The kept joins are read once, one read at a time (loadWaiting): a pick made meanwhile waits for it, and nothing is
//     written over them before a read succeeded (saveKept). While Feishu is asked to let the bot in, its join counts as
//     waiting (feishuProvider.Holds), so the meetings layer never takes the bot for free meanwhile.
//   - Stopping and dropping waits (StopWaits, ForgetOwner: dropRevoked) touches only what the joining read at that
//     moment revokes: a wait asked for since, under a newer generation, is never ended or dropped, however late the
//     switch-off's clean-up runs. Dropping the kept waits from the settings is only tidying up.
//   - A meeting with a password the bot is in keeps its sealed password until its recording ends, so a restart can join
//     it again (recoverOne).
//   - A join that fails in the background (after waiting) tells the owner in the bot's chat, so a refusal such as the
//     bot being in another meeting (121007) is never only a log line.
//   - Once in, the bot posts one line in the meeting chat saying whose assistant it is and how not to be recorded
//     (bots/message); without vc:meeting.message:write it skips that quietly and the participant list shows it.
//   - The owner's calendar (Upcoming) is read with the owner's user access token for the bot's app, the same grant the
//     daily sync and the realtime fallback use (larksync OwnerToken under its one refresh lock), never lark-cli's. What
//     is cached of the owner (name, calendar, events) is the current owner's only.
//
// The logs never carry an event's title, a link, a password or a token, and a meeting number only by its last 4 digits.

const (
	// joinsKey is the setting that keeps the joins the owner picked (their passwords sealed with the manager's key,
	// which db.SealedSettings lists for its rotation).
	joinsKey = larkmeetingwire.SettingMeetingJoins
	// defaultJoinRetry is the wait between two tries of a meeting that has not started.
	defaultJoinRetry = time.Minute
	// rateLimitedRetries is how many times the wait doubles after Feishu asks to slow down (121012: back off).
	rateLimitedRetries = 4
	// maxJoinFailedTries is how many tries in a row may fail for no reason Feishu names before a wait gives up.
	maxJoinFailedTries = 10
	// typedNumberWait is how long a typed number (no calendar event) is waited for.
	typedNumberWait = 2 * time.Hour
	// staleWaitGrace is how long past its give-up a kept wait found at a start is still ended with a word to the
	// owner; one older is dropped quietly.
	staleWaitGrace = time.Hour
	// joinOutcomeKeep is how long a join's last state answers GET /api/v1/meetings/lark/join/{id}.
	joinOutcomeKeep = 12 * time.Hour
	// upcomingWindow is how far ahead the calendar is read.
	upcomingWindow = 12 * time.Hour
	// upcomingMax is the most meetings the calendar answer lists.
	upcomingMax = 5
	// calendarGrantWait is how long the hub polls the owner's calendar authorization after it is asked for.
	calendarGrantWait = 15 * time.Minute
	// noticeRefusedFor is how long the in-meeting line is not tried again after Feishu refused its permission.
	noticeRefusedFor = time.Hour
	// ownerNameTimeout bounds the owner's name lookup on a join.
	ownerNameTimeout = 3 * time.Second
	// maxPasswordLen is the longest meeting password the hub takes.
	maxPasswordLen = 64
)

// numberJoinClient is a meeting client that joins once by number with a password (feishubot BotJoinByNumber).
type numberJoinClient interface {
	BotJoinByNumber(ctx context.Context, meetingNo, password string) (string, error)
}

// meetingMessageClient is a meeting client that posts a line in the meeting chat (feishubot BotMessage).
type meetingMessageClient interface {
	BotMessage(ctx context.Context, meetingID, text, uuid string) error
}

// calendarClient is a meeting client that reads the owner's calendar with their user access token (feishubot).
type calendarClient interface {
	CalendarPrimaryAsUser(ctx context.Context, userToken string) (string, error)
	CalendarMeetingsAsUser(ctx context.Context, userToken, calendarID string, from, to time.Time) ([]larkmeetingwire.CalendarMeeting, error)
	CalendarSeriesAsUser(ctx context.Context, userToken, calendarID string, series larkmeetingwire.LarkCalendarSeriesID, from, to time.Time, pageToken string) ([]larkmeetingwire.CalendarMeeting, string, error)
	CalendarEventAsUser(ctx context.Context, userToken, calendarID, eventID string) (larkmeetingwire.CalendarMeeting, bool, error)
}

// joinStoreHost is where a host keeps the joins the owner picked (extmgr larkMeetingHost: the manager's settings in
// Postgres) and seals their passwords. Without it a kept join lives in memory only.
type joinStoreHost interface {
	Setting(ctx context.Context, key string, out any) (bool, error)
	PutSetting(ctx context.Context, key string, v any) error
	SealSecret(plain string) (string, error)
	OpenSecret(sealed string) (string, error)
}

// calendarGrantHost is what a host offers of the owner's grant for their calendar (extmgr larkMeetingHost).
type calendarGrantHost interface {
	// OwnerCalendarToken is owner's user access token when their grant reads the calendar (refused: a token a call
	// saw refused); ok false (err nil) when it does not and the owner must authorize, or owner is not the owner
	// paired now with joining meetings on.
	OwnerCalendarToken(ctx context.Context, owner, refused string) (token string, ok bool, err error)
	// CanAskOwnerCalendar reports whether the one-tap authorization can be asked for on this server.
	CanAskOwnerCalendar(ctx context.Context) bool
	// OwnerCalendarGrantLink is the page of an authorization that asks for the calendar and is still open for the
	// owner; ok false when there is none. It only reads.
	OwnerCalendarGrantLink(ctx context.Context) (link string, ok bool)
	// AskOwnerCalendarGrant starts the owner's one-tap authorization for the calendar, or joins the one under way
	// that asks for it, and gives its page; done runs once it is in, while ctx lives.
	AskOwnerCalendarGrant(ctx context.Context, done func()) (link string, err error)
}

// keptJoin is a join the owner picked that bots.feishu.meeting_joins keeps: one waiting for its meeting to start, or
// (Joined) one the bot is in whose meeting has a password, kept until its recording ends so a restart can join again.
type keptJoin struct {
	Recording   larkmeetingwire.LarkJoinRecordingID `json:"recording"`
	MeetingNo   string                              `json:"meeting_no"`
	PasswordEnc string                              `json:"password_enc,omitempty"`
	Event       larkmeetingwire.LarkCalendarEventID `json:"event,omitempty"`
	Title       string                              `json:"title,omitempty"`
	Organizer   bool                                `json:"organizer,omitempty"`
	// Private: the calendar event is private: its title may name the recording, never a notice in the chat.
	Private  bool      `json:"private,omitempty"`
	Owner    string    `json:"owner"` // the paired owner's open id when it was asked
	Since    time.Time `json:"since"`
	GiveUpAt time.Time `json:"give_up_at,omitzero"`
	Joined   bool      `json:"joined,omitempty"`
	// Gen is the joining generation it was asked under (joinGen): a wait of another is never restored or tried.
	Gen uint64 `json:"gen,omitempty"`

	password    string             // opened from PasswordEnc (or as given, without a sealing host)
	stop        context.CancelFunc // ends a wait's retry loop
	failedTries int                // tries in a row that failed for no reason Feishu names
	slowDowns   int                // tries in a row Feishu asked to slow down
}

// joinOutcome is a join's last state, for its status route.
type joinOutcome struct {
	recording larkmeetingwire.LarkJoinRecordingID
	state     larkmeetingwire.LarkMeetingJoinState
	reason    larkmeetingwire.LarkMeetingJoinReason
	organizer bool
	at        time.Time
}

// joinBook is the service's joins the owner asked for: those waiting for their meeting, the password meetings the bot
// is in, the last state of each, and what is cached of the owner they are for.
type joinBook struct {
	mu     sync.Mutex
	saveMu sync.Mutex // held across a snapshot and its write, so saves land in order
	// loadMu is held across the read of the kept joins and their merge (loadWaiting): a pick that comes meanwhile
	// waits for it, so nothing is ever kept over joins not read yet.
	loadMu sync.Mutex
	loaded bool // the kept joins were read (or there are none to read): saves write from then on
	// unsaved: a save was skipped because the kept joins were not read yet; it is made once they are.
	unsaved  bool
	waiting  map[larkmeetingwire.LarkJoinRecordingID]*keptJoin
	joined   map[larkmeetingwire.LarkJoinRecordingID]*keptJoin
	outcomes map[larkmeetingwire.LarkJoinRecordingID]joinOutcome
	retry    time.Duration
	// ownGen is the joining generation of a host that keeps none (joinGen): one more every time every kept join was
	// dropped (dropKept) or the waits stopped (StopWaits). A host that keeps one moves it itself, before either is called.
	ownGen uint64
	// gotIn runs when a wait's try got in, before its end is kept (tests).
	gotIn func()

	// picking serializes picks of one meeting number (a double tap, two devices): the second sees the first's wait or
	// session instead of racing it to Feishu.
	picking map[string]*pickLock

	// owner is whose the caches below are (an open id): another owner finds them empty (forOwnerLocked).
	owner     string
	events    map[larkmeetingwire.LarkCalendarEventID]larkmeetingwire.CalendarMeeting // the calendar as last read
	calendar  string                                                                  // the owner's primary calendar id
	ownerName string
	noticeOff time.Time // in-meeting line refused until then
}

// pickLock is one meeting number's pick lock and how many picks hold or wait for it.
type pickLock struct {
	mu    sync.Mutex
	users int
}

// lockPick holds meetingNo's pick lock until the returned func is called.
func (s *Service) lockPick(meetingNo string) func() {
	s.joins.mu.Lock()
	if s.joins.picking == nil {
		s.joins.picking = map[string]*pickLock{}
	}
	l := s.joins.picking[meetingNo]
	if l == nil {
		l = &pickLock{}
		s.joins.picking[meetingNo] = l
	}
	l.users++
	s.joins.mu.Unlock()
	l.mu.Lock()
	return func() {
		l.mu.Unlock()
		s.joins.mu.Lock()
		if l.users--; l.users == 0 {
			delete(s.joins.picking, meetingNo)
		}
		s.joins.mu.Unlock()
	}
}

// forOwnerLocked makes the caches the owner's (s.joins.mu held): they are dropped when another owner asks.
func (b *joinBook) forOwnerLocked(owner string) {
	if b.owner == owner {
		return
	}
	b.owner, b.events, b.calendar, b.ownerName = owner, nil, "", ""
}

// SetJoinRetry overrides the wait between two tries of a meeting that has not started (tests).
func (s *Service) SetJoinRetry(d time.Duration) {
	if s == nil || d <= 0 {
		return
	}
	s.joins.mu.Lock()
	s.joins.retry = d
	s.joins.mu.Unlock()
}

func (s *Service) joinRetry() time.Duration {
	s.joins.mu.Lock()
	defer s.joins.mu.Unlock()
	if s.joins.retry > 0 {
		return s.joins.retry
	}
	return defaultJoinRetry
}

// joinGenHost is a host that keeps the joining generation (extmgr larkMeetingHost: with the bot's settings, moved in the
// same write that turns joining meetings on or off or changes the owner).
type joinGenHost interface {
	MeetingJoinGen() uint64
}

// joinGen is the joining generation now: a pick or a wait made under another never joins and is never kept. Never
// called with s.joins.mu held (the host's lock comes first).
func (s *Service) joinGen() uint64 {
	if g, ok := s.host.(joinGenHost); ok {
		return g.MeetingJoinGen()
	}
	s.joins.mu.Lock()
	defer s.joins.mu.Unlock()
	return s.joins.ownGen
}

// joinsOn reports whether the bot may join a meeting the owner picks here now.
func (s *Service) joinsOn() bool {
	return s != nil && s.host != nil && s.host.MeetingsEnabled() && !s.host.IsMember()
}

// joinsFor is the one check every action of a pick or a wait passes, at the moment it acts (TestEveryJoinActionIsChecked):
// joining meetings is on, for owner, under joining generation gen, all read then. False: what the action is for was
// revoked (joining switched off, or off and on again, or another owner), and nothing is done. Never called with
// s.joins.mu held.
func (s *Service) joinsFor(owner string, gen uint64) bool {
	return s.joinsOn() && owner != "" && s.currentOwner() == owner && s.joinGen() == gen
}

// currentOwner is the paired owner's open id ("" with no bot or owner).
func (s *Service) currentOwner() string {
	_, owner, _, _, ok := s.host.BotClient()
	if !ok {
		return ""
	}
	return owner
}

// lang is the language a route answers in: the request's, else the owner's.
func (s *Service) lang(ctx context.Context) i18n.Lang {
	return i18n.From(ctx).Or(s.host.UserLang())
}

// JoinByNumber joins the meeting the owner picked (POST /api/v1/meetings/lark/join): by the number they typed or
// pasted, or the one of the calendar event they picked. It answers joined with the meeting's recording, waiting with
// the recording id a meeting that has not started will have, or failed with why. larkmeetingwire.ErrJoinOff: the bot
// cannot join meetings here; larkmeetingwire.ErrBadMeetingNo / ErrBadPassword: the request is not one.
func (s *Service) JoinByNumber(ctx context.Context, req larkmeetingwire.LarkMeetingJoinRequest) (larkmeetingwire.LarkMeetingJoin, error) {
	return s.joinByNumber(ctx, req, nil)
}

// JoinByNumberFor is JoinByNumber under order, the meetings layer's (its JoinThrough holds the assistant for this join,
// so it is in one meeting at a time across this route and the meetings layer's): asked for order's account under its
// joining generation (another by now: failed, nobody told), the join takes order's join id as its recording id.
func (s *Service) JoinByNumberFor(ctx context.Context, req larkmeetingwire.LarkMeetingJoinRequest, order meetingwire.JoinOrder) (larkmeetingwire.LarkMeetingJoin, error) {
	return s.joinByNumber(ctx, req, &order)
}

func (s *Service) joinByNumber(ctx context.Context, req larkmeetingwire.LarkMeetingJoinRequest, order *meetingwire.JoinOrder) (larkmeetingwire.LarkMeetingJoin, error) {
	if !s.joinsOn() {
		return larkmeetingwire.LarkMeetingJoin{}, larkmeetingwire.ErrJoinOff
	}
	meetingNo, ok := larkmeetingwire.ParseMeetingNo(req.MeetingNo)
	if !ok {
		return larkmeetingwire.LarkMeetingJoin{}, larkmeetingwire.ErrBadMeetingNo
	}
	password := strings.TrimSpace(req.Password)
	if len([]rune(password)) > maxPasswordLen {
		return larkmeetingwire.LarkMeetingJoin{}, larkmeetingwire.ErrBadPassword
	}
	owner := s.currentOwner()
	if owner == "" {
		return larkmeetingwire.LarkMeetingJoin{}, larkmeetingwire.ErrJoinOff
	}
	s.loadWaiting(ctx)
	gen := s.joinGen()
	recording := larkmeetingwire.LarkJoinRecordingID("")
	if order != nil {
		// The account and generation the meetings layer held the assistant under: joinPicked refuses another.
		owner, gen, recording = order.Account, order.Gen, larkmeetingwire.LarkJoinRecordingID(order.JoinID)
	}
	lang := s.lang(ctx)
	now := s.clock().UTC()

	// The event the owner picked names the recording and says how long to wait, but only when it is the meeting whose
	// number came with it (as last read: the calendar is read again when it is not there); else the number is a
	// typed one.
	title, organizer, private, giveUp := "", false, false, now.Add(typedNumberWait)
	event := larkmeetingwire.LarkCalendarEventID("")
	if ev, found := s.pickedEvent(ctx, owner, req.EventID); found {
		if no, ok := larkmeetingwire.MeetingNoFromURL(ev.MeetingURL); ok && no == meetingNo {
			event, title, organizer, private = ev.Event, ev.Title, ev.OwnOrganized, ev.Private
			if ev.End.After(now) {
				giveUp = ev.End
			}
		}
	}

	ans, err := s.joinPicked(ctx, owner, gen, lang, pickSpec{meetingNo: meetingNo, password: password, event: event, title: title,
		organizer: organizer, private: private, giveUp: giveUp, recording: recording})
	if errors.Is(err, errOwnerChanged) {
		return failedAnswer(lang, "", larkmeetingwire.LarkMeetingJoinReasonJoinFailed, organizer), nil // the page's answer, nobody told
	}
	return ans, err
}

// pickSpec is one meeting the owner asked the bot into: its number and password, the calendar event it is (its title,
// whether the owner organizes it) or none, and when a wait for it gives up.
type pickSpec struct {
	meetingNo string
	password  string
	event     larkmeetingwire.LarkCalendarEventID
	title     string
	organizer bool
	private   bool
	giveUp    time.Time
	// recording is the id the join takes, chosen by the meetings layer (its hand-over asks again with the same one);
	// "" makes one.
	recording larkmeetingwire.LarkJoinRecordingID
}

// joinPicked joins the meeting p names for owner under joining generation gen (as JoinByNumber and the meetings
// layer's join, meeting_provider.go, do): joined, waiting (a wait kept for a meeting that has not started, or the one
// kept for that number already), or failed with why. errOwnerChanged: joining is off, or the owner or the generation
// is another by now (joinsFor), before, during or after Feishu was asked: nothing is kept, a meeting the bot got into
// is left at once, and nobody is told.
func (s *Service) joinPicked(ctx context.Context, owner string, gen uint64, lang i18n.Lang, p pickSpec) (larkmeetingwire.LarkMeetingJoin, error) {
	meetingNo, password, title, organizer := p.meetingNo, p.password, p.title, p.organizer
	now := s.clock().UTC()
	unlock := s.lockPick(meetingNo)
	defer unlock()

	// Asked for an owner who is not the paired one any more, or under a generation that has moved on (joining was
	// switched off, or on again, meanwhile): nothing is asked of Feishu.
	if !s.joinsFor(owner, gen) {
		return larkmeetingwire.LarkMeetingJoin{}, errOwnerChanged
	}
	// A wait for this meeting kept under another generation is a stale one: it ends, and is never the answer.
	s.endStaleWait(ctx, meetingNo, gen)

	// Asked again with the id it was given before (an answer the asker lost): that join, as it is now.
	if p.recording != "" {
		s.joins.mu.Lock()
		w := s.joins.waiting[p.recording]
		o, known := s.joins.outcomes[p.recording]
		s.joins.mu.Unlock()
		switch {
		case w != nil && w.Gen == gen:
			return s.waitingAnswer(w, lang), nil
		case known && o.state == larkmeetingwire.LarkMeetingJoinStateFailed:
			return failedAnswer(lang, o.recording, o.reason, o.organizer), nil
		case known:
			return larkmeetingwire.LarkMeetingJoin{RecordingID: o.recording, State: o.state}, nil
		case s.sessionByRecordingID(string(p.recording)) != nil:
			return larkmeetingwire.LarkMeetingJoin{RecordingID: p.recording, State: larkmeetingwire.LarkMeetingJoinStateJoined}, nil
		}
	}
	// Already waiting for this meeting: the same wait (a password given now is used from the next try).
	if w := s.waitingFor(meetingNo); w != nil {
		if password != "" {
			s.joins.mu.Lock()
			w.password = password
			s.joins.mu.Unlock()
			s.saveKept(ctx)
		}
		return s.waitingAnswer(w, lang), nil
	}

	recID, err := s.join(ctx, joinSpec{invite: larkmeetingwire.Invite{MeetingNo: meetingNo, Topic: title}, byOwner: true, password: password,
		recordingID: string(p.recording), keep: func() bool { return s.joinsFor(owner, gen) }})
	if errors.Is(err, errOwnerChanged) || !s.joinsFor(owner, gen) {
		// The owner changed or left, or joining meetings was switched off (the generation moved, before ForgetOwner or
		// StopWaits ran), while Feishu was asked: nothing is kept, a meeting the bot got into meanwhile is left at once
		// (before its recording when Feishu's answer saw it: join's keep), and nobody is told. Asked again, it joins
		// for whoever the owner is then, if joining is on.
		if err == nil {
			s.leaveJoined(recID)
		}
		s.logf("meetingbot: the owner changed or joining was switched off while joining meeting_no=%s; not kept", larkmeetingwire.MeetingNoTail(meetingNo))
		return larkmeetingwire.LarkMeetingJoin{}, errOwnerChanged
	}
	switch {
	case errors.Is(err, errJoinedAlready) && recID == "":
		err = errors.New("the session in this meeting ended meanwhile") // asked again, it joins afresh
	case err == nil || errors.Is(err, errJoinedAlready):
		id := larkmeetingwire.LarkJoinRecordingID(recID)
		if err == nil {
			s.logf("meetingbot: joined the meeting the owner picked meeting_no=%s", larkmeetingwire.MeetingNoTail(meetingNo))
			if !s.keepJoinedPassword(ctx, id, meetingNo, password, owner, gen) {
				s.leaveJoined(recID)
				return larkmeetingwire.LarkMeetingJoin{}, errOwnerChanged
			}
		}
		s.noteOutcome(id, joinOutcome{recording: id, state: larkmeetingwire.LarkMeetingJoinStateJoined, at: now})
		return larkmeetingwire.LarkMeetingJoin{RecordingID: id, State: larkmeetingwire.LarkMeetingJoinStateJoined}, nil
	case errors.Is(err, errJoinUnavailable):
		return larkmeetingwire.LarkMeetingJoin{}, larkmeetingwire.ErrJoinOff
	}
	reason := pickReason(err)
	s.logf("meetingbot: joining the meeting the owner picked meeting_no=%s: %s (%v)", larkmeetingwire.MeetingNoTail(meetingNo), reason, err)
	if reason != larkmeetingwire.LarkMeetingJoinReasonNotStarted {
		return failedAnswer(lang, "", reason, organizer), nil
	}
	recording := p.recording
	if recording == "" {
		recording = newJoinRecordingID()
	}
	w := s.startWaiting(&keptJoin{Recording: recording, MeetingNo: meetingNo, Event: p.event, Title: title,
		Organizer: organizer, Private: p.private, Owner: owner, Since: now, GiveUpAt: p.giveUp, Gen: gen, password: password})
	if w == nil {
		return larkmeetingwire.LarkMeetingJoin{}, errOwnerChanged // the generation moved meanwhile
	}
	s.saveKept(ctx)
	return s.waitingAnswer(w, lang), nil
}

// JoinStatus is where the join recording id names is (GET /api/v1/meetings/lark/join/{id}); false when this hub does
// not know it (never asked, or its state outlived joinOutcomeKeep or a restart).
func (s *Service) JoinStatus(ctx context.Context, id larkmeetingwire.LarkJoinRecordingID) (larkmeetingwire.LarkMeetingJoin, bool) {
	if s == nil || s.host == nil || strings.TrimSpace(string(id)) == "" {
		return larkmeetingwire.LarkMeetingJoin{}, false
	}
	if s.joinsOn() {
		s.loadWaiting(ctx)
	}
	lang := s.lang(ctx)
	s.joins.mu.Lock()
	w := s.joins.waiting[id]
	o, known := s.joins.outcomes[id]
	s.joins.mu.Unlock()
	if w != nil {
		return s.waitingAnswer(w, lang), true
	}
	if known {
		if o.state == larkmeetingwire.LarkMeetingJoinStateFailed {
			return failedAnswer(lang, o.recording, o.reason, o.organizer), true
		}
		return larkmeetingwire.LarkMeetingJoin{RecordingID: o.recording, State: o.state}, true
	}
	if s.sessionByRecordingID(string(id)) != nil {
		return larkmeetingwire.LarkMeetingJoin{RecordingID: id, State: larkmeetingwire.LarkMeetingJoinStateJoined}, true
	}
	return larkmeetingwire.LarkMeetingJoin{}, false
}

func (s *Service) waitingAnswer(w *keptJoin, lang i18n.Lang) larkmeetingwire.LarkMeetingJoin {
	s.joins.mu.Lock()
	defer s.joins.mu.Unlock()
	return larkmeetingwire.LarkMeetingJoin{RecordingID: w.Recording, State: larkmeetingwire.LarkMeetingJoinStateWaiting,
		Reason:   larkmeetingwire.LarkMeetingJoinReasonNotStarted,
		Message:  reasonMessage(lang, larkmeetingwire.LarkMeetingJoinReasonNotStarted, w.Organizer),
		GiveUpAt: w.GiveUpAt}
}

// failedAnswer is a failed join's answer: the reason in the owner's words and what the client offers beside it.
func failedAnswer(lang i18n.Lang, id larkmeetingwire.LarkJoinRecordingID, reason larkmeetingwire.LarkMeetingJoinReason, organizer bool) larkmeetingwire.LarkMeetingJoin {
	retryable, action := joinAffordance(reason)
	return larkmeetingwire.LarkMeetingJoin{RecordingID: id, State: larkmeetingwire.LarkMeetingJoinStateFailed, Reason: reason,
		Message: reasonMessage(lang, reason, organizer), Retryable: retryable, Action: action}
}

// noteOutcome keeps o as the last state of the join id names, dropping those older than joinOutcomeKeep.
func (s *Service) noteOutcome(id larkmeetingwire.LarkJoinRecordingID, o joinOutcome) {
	if id == "" {
		return
	}
	s.joins.mu.Lock()
	defer s.joins.mu.Unlock()
	if s.joins.outcomes == nil {
		s.joins.outcomes = map[larkmeetingwire.LarkJoinRecordingID]joinOutcome{}
	}
	for id, old := range s.joins.outcomes {
		if o.at.Sub(old.at) > joinOutcomeKeep {
			delete(s.joins.outcomes, id)
		}
	}
	s.joins.outcomes[id] = o
}

// newJoinRecordingID is a fresh recording id (a random UUID) for a join that waits for its meeting.
func newJoinRecordingID() larkmeetingwire.LarkJoinRecordingID {
	var b [16]byte
	_, _ = rand.Read(b[:])
	b[6] = (b[6] & 0x0f) | 0x40 // version 4
	b[8] = (b[8] & 0x3f) | 0x80 // RFC 4122 variant
	return larkmeetingwire.LarkJoinRecordingID(fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16]))
}

// pickReason is why bots/join refused the owner's pick, by its code as this call site means it: no invite came first,
// so 121005 is a wrong or expired number, never the invite race.
func pickReason(err error) larkmeetingwire.LarkMeetingJoinReason {
	switch botcard.ErrorCode(err) {
	case 121003, 99991672, 99991676:
		return larkmeetingwire.LarkMeetingJoinReasonNoPermission
	case 121004:
		return larkmeetingwire.LarkMeetingJoinReasonMeetingUnavailable
	case 121005:
		return larkmeetingwire.LarkMeetingJoinReasonMeetingNotFound
	case 121006:
		return larkmeetingwire.LarkMeetingJoinReasonMeetingFull
	case 121007:
		return larkmeetingwire.LarkMeetingJoinReasonBotBusy
	case 121008:
		return larkmeetingwire.LarkMeetingJoinReasonMeetingLocked
	case 121009:
		return larkmeetingwire.LarkMeetingJoinReasonPasswordRequired
	case 121010:
		return larkmeetingwire.LarkMeetingJoinReasonPasswordWrong
	case 121011:
		return larkmeetingwire.LarkMeetingJoinReasonPasswordAttempts
	case 121012, 99991400:
		return larkmeetingwire.LarkMeetingJoinReasonRateLimited
	case 121013:
		return larkmeetingwire.LarkMeetingJoinReasonNotAllowed
	case 121014:
		return larkmeetingwire.LarkMeetingJoinReasonNotStarted
	case 121015:
		return larkmeetingwire.LarkMeetingJoinReasonSecurityBlocked
	case 121016:
		return larkmeetingwire.LarkMeetingJoinReasonAgentsNotAllowed
	}
	return larkmeetingwire.LarkMeetingJoinReasonJoinFailed
}

// joinAffordance is what a client offers beside a failed join's words, decided here so no client maps reasons itself:
// whether sending it again as it is may work, and what else to offer (the password, the meeting permissions).
func joinAffordance(reason larkmeetingwire.LarkMeetingJoinReason) (retryable bool, action larkmeetingwire.LarkMeetingJoinAction) {
	switch reason {
	case larkmeetingwire.LarkMeetingJoinReasonPasswordRequired, larkmeetingwire.LarkMeetingJoinReasonPasswordWrong:
		return true, larkmeetingwire.LarkMeetingJoinActionPassword
	case larkmeetingwire.LarkMeetingJoinReasonNoPermission:
		return true, larkmeetingwire.LarkMeetingJoinActionEnablePermissions
	case larkmeetingwire.LarkMeetingJoinReasonMeetingNotFound, larkmeetingwire.LarkMeetingJoinReasonMeetingUnavailable,
		larkmeetingwire.LarkMeetingJoinReasonPasswordAttempts, larkmeetingwire.LarkMeetingJoinReasonSecurityBlocked,
		larkmeetingwire.LarkMeetingJoinReasonNotAllowed, larkmeetingwire.LarkMeetingJoinReasonNotStartedTimeout,
		larkmeetingwire.LarkMeetingJoinReasonNotStarted:
		return false, larkmeetingwire.LarkMeetingJoinActionNone
	}
	return true, larkmeetingwire.LarkMeetingJoinActionNone
}

// errNoNumberJoin: the bot's client cannot join by number without an invite; a pick never falls back to the invite's
// join, which would retry 121005 and drop the password.
var errNoNumberJoin = errors.New("the bot's client cannot join a meeting by its number")

// errOwnerChanged: a join was asked for an owner who is not the paired one any more, or under a joining generation that
// moved on (joinsFor): nothing of it is kept, the bot is not left in its meeting, and nobody is told.
var errOwnerChanged = errors.New("the paired owner or the joining generation is not the one the join was asked for")

// keepsWaiting reports whether a wait's try that failed with err is tried again: the meeting has still not started,
// Feishu asked to slow down, or the failure may pass (the network). Anything Feishu refused for good ends it, and so
// do its internal error and invalid parameters (121001, 121002: asking again cannot help).
func keepsWaiting(err error) bool {
	if errors.Is(err, errNoNumberJoin) {
		return false
	}
	switch botcard.ErrorCode(err) {
	case 121001, 121002:
		return false
	}
	switch pickReason(err) {
	case larkmeetingwire.LarkMeetingJoinReasonNotStarted, larkmeetingwire.LarkMeetingJoinReasonRateLimited,
		larkmeetingwire.LarkMeetingJoinReasonJoinFailed:
		return true
	}
	return false
}

// reasonMessage is reason in the owner's words in lang; organizer picks the words for the meeting's organizer where
// they can act themselves.
func reasonMessage(lang i18n.Lang, reason larkmeetingwire.LarkMeetingJoinReason, organizer bool) string {
	if !reason.Valid() {
		reason = larkmeetingwire.LarkMeetingJoinReasonJoinFailed
	}
	key := "hub-meeting_join.reason_" + string(reason)
	if organizer && reason == larkmeetingwire.LarkMeetingJoinReasonAgentsNotAllowed {
		key += "_organizer"
	}
	return i18n.T(lang, key)
}

// ---- the kept joins ----

// loadWaiting reads the kept joins once: a wait of the current owner and joining generation waits again (one whose
// give-up passed long ago is dropped quietly), a joined one keeps its password for a restart's join, and one of another
// owner, or a wait of another generation (joining was switched off since), is dropped. One read at a time, and every
// caller waits for one under way (loadMu): they are taken for read only once a read succeeded and what it read is
// merged, so a save never writes over joins not read yet (saveKept); a read that fails is made again next time. It
// answers whether the kept joins are read (false: the read failed).
func (s *Service) loadWaiting(ctx context.Context) bool {
	s.joins.loadMu.Lock()
	defer s.joins.loadMu.Unlock()
	s.joins.mu.Lock()
	if s.joins.loaded {
		s.joins.mu.Unlock()
		return true
	}
	madeMeanwhile := len(s.joins.waiting)+len(s.joins.joined) > 0 // while the kept ones could not be read
	s.joins.mu.Unlock()
	store, ok := s.host.(joinStoreHost)
	if !ok {
		s.readKept()
		return true
	}
	var kept []keptJoin
	readCtx, cancel := context.WithTimeout(ctx, meetingCallTimeout)
	found, err := store.Setting(readCtx, joinsKey, &kept)
	cancel()
	if err != nil {
		s.logf("meetingbot: reading the joins the owner picked: %v (read again next time)", err)
		return false
	}
	if !found || len(kept) == 0 {
		if s.readKept() || madeMeanwhile {
			s.saveKept(ctx)
		}
		return true
	}
	// The joining as it is after they were read: a join kept for a newer generation was kept after that one began.
	gen, owner, on := s.joinGen(), s.currentOwner(), s.joinsOn()
	if on && owner == "" {
		// Paired with joining on, the bot not connected yet: whose they are cannot be told, so none is taken for read,
		// dropped or written over (read again once it is connected).
		s.logf("meetingbot: the bot is not connected yet; the joins the owner picked are read once it is")
		return false
	}
	now := s.clock()
	dropped := 0
	var waits []*keptJoin
	for i := range kept {
		k := kept[i]
		if k.Recording == "" || k.MeetingNo == "" || revokedJoin(&k, on, owner, gen) ||
			(!k.Joined && k.GiveUpAt.Add(staleWaitGrace).Before(now)) {
			dropped++
			continue
		}
		if k.PasswordEnc != "" {
			pw, err := store.OpenSecret(k.PasswordEnc)
			if err != nil {
				// Kept sealed as it is (the next save keeps it): a later key may open it; this join tries without.
				s.logf("meetingbot: opening a kept join's password meeting_no=%s: %v", larkmeetingwire.MeetingNoTail(k.MeetingNo), err)
			} else {
				k.password = pw
			}
		}
		if k.Joined {
			if s.joinGen() != gen {
				// The owner or the feature changed meanwhile: what that change dropped stays dropped. A save skipped
				// while they could not be read (a password meeting joined meanwhile) is made now.
				if s.readKept() {
					s.saveKept(ctx)
				}
				return true
			}
			s.joins.mu.Lock()
			if s.joins.joined == nil {
				s.joins.joined = map[larkmeetingwire.LarkJoinRecordingID]*keptJoin{}
			}
			s.joins.joined[k.Recording] = &k
			s.joins.mu.Unlock()
			continue
		}
		waits = append(waits, &k)
	}
	for _, w := range waits {
		s.logf("meetingbot: waiting again for meeting_no=%s to start", larkmeetingwire.MeetingNoTail(w.MeetingNo))
		if s.startWaiting(w) == nil {
			if s.readKept() { // the generation moved meanwhile; a save skipped before is made now
				s.saveKept(ctx)
			}
			return true
		}
	}
	if dropped > 0 {
		s.logf("meetingbot: dropped %d kept joins of another owner, switched off since or long past", dropped)
	}
	if s.readKept() || dropped > 0 || madeMeanwhile {
		s.saveKept(ctx)
	}
	return true
}

// readKept takes the kept joins for read (loadWaiting, loadMu held, once they are merged); whether a save was skipped
// before (saveKept), to be made now.
func (s *Service) readKept() bool {
	s.joins.mu.Lock()
	defer s.joins.mu.Unlock()
	s.joins.loaded = true
	skipped := s.joins.unsaved
	s.joins.unsaved = false
	return skipped
}

// joinsLoaded reports whether the kept joins were read (or dropped at a start with joining off): until then a wait
// that is not in memory may still be kept.
func (s *Service) joinsLoaded() bool {
	s.joins.mu.Lock()
	defer s.joins.mu.Unlock()
	return s.joins.loaded
}

// revokedJoin reports whether kept join k is one the joining (on, owner, gen: read after k was seen) revokes: another
// owner's (or there is none), or a wait while joining is off or of another generation. A meeting with a password the
// bot is in stays kept for its owner while they stay paired; at a start with joining off (all) it goes too.
func revokedJoin(k *keptJoin, on bool, owner string, gen uint64) bool {
	return owner == "" || k.Owner != owner || (!k.Joined && (!on || k.Gen != gen))
}

// dropKept forgets the kept joins at a start with joining meetings off, without telling anyone: their loops stop and
// their passwords are gone, those of the meetings the bot was in too (dropRevoked).
func (s *Service) dropKept(ctx context.Context) {
	s.joins.loadMu.Lock() // after a read under way, never merged after this
	s.joins.mu.Lock()
	s.joins.loaded = true
	s.joins.outcomes = nil
	s.joins.mu.Unlock()
	s.joins.loadMu.Unlock()
	s.nextOwnGen()
	s.dropRevoked(ctx, true)
}

// StopWaits ends the joins still waiting for their meeting that the joining now revokes, telling nobody (extmgr, when
// joining meetings is switched off while the owner stays paired, after the settings that say so moved the joining
// generation): turned on again, none of them joins. A pick or a wait under way already keeps nothing and joins nothing
// (its generation is an older one). The password meetings the bot is in stay kept. However late it runs, a wait asked
// for since (joining on again) is never touched (dropRevoked).
func (s *Service) StopWaits(ctx context.Context) {
	if s == nil || s.host == nil {
		return
	}
	s.nextOwnGen()
	s.dropRevoked(ctx, false)
}

// nextOwnGen moves the joining generation of a host that keeps none (joinGen); one that keeps it moved it itself,
// before StopWaits, ForgetOwner or a start's drop runs.
func (s *Service) nextOwnGen() {
	if _, ok := s.host.(joinGenHost); ok {
		return
	}
	s.joins.mu.Lock()
	s.joins.ownGen++
	s.joins.mu.Unlock()
}

// dropRevoked ends and drops, telling nobody, every kept join the joining revokes (revokedJoin; all: a start with
// joining off, which drops the password meetings the bot was in too), first those running now, then those kept in the
// settings (also those never read since a start), and nothing else. Each is looked at against the joining read after
// it was seen, so one asked for under a newer generation (which began before it was asked) is never taken for
// revoked, however late this runs. It runs to its end whether or not the request that asked for it does; a write that
// fails loses nothing (a wait of an older generation is never restored).
func (s *Service) dropRevoked(ctx context.Context, all bool) {
	revoked := func(k *keptJoin, on bool, owner string, gen uint64) bool {
		return revokedJoin(k, on, owner, gen) || (all && !on)
	}
	s.joins.mu.Lock()
	waits := make([]*keptJoin, 0, len(s.joins.waiting))
	for _, w := range s.joins.waiting {
		waits = append(waits, w)
	}
	joined := make([]*keptJoin, 0, len(s.joins.joined))
	for _, k := range s.joins.joined {
		joined = append(joined, k)
	}
	s.joins.mu.Unlock()
	on, owner, gen := s.joinsOn(), s.currentOwner(), s.joinGen()
	for _, w := range waits {
		if revoked(w, on, owner, gen) {
			s.logf("meetingbot: joining meetings was switched off or the owner changed; stopped waiting for meeting_no=%s", larkmeetingwire.MeetingNoTail(w.MeetingNo))
			s.endWaiting(ctx, w, larkmeetingwire.LarkMeetingJoinStateCancelled, "", "")
		}
	}
	s.joins.mu.Lock()
	for _, k := range joined {
		if revoked(k, on, owner, gen) && s.joins.joined[k.Recording] == k {
			delete(s.joins.joined, k.Recording)
		}
	}
	s.joins.mu.Unlock()
	s.dropKeptRevoked(ctx, revoked)
}

// dropKeptRevoked takes out of the joins kept in the settings those revoked (by the joining read after they were),
// keeping every other record as it is (one this build cannot read too).
func (s *Service) dropKeptRevoked(ctx context.Context, revoked func(k *keptJoin, on bool, owner string, gen uint64) bool) {
	store, ok := s.host.(joinStoreHost)
	if !ok {
		return
	}
	s.joins.saveMu.Lock()
	defer s.joins.saveMu.Unlock()
	storeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), meetingCallTimeout)
	defer cancel()
	var kept []json.RawMessage
	found, err := store.Setting(storeCtx, joinsKey, &kept)
	if err != nil {
		s.logf("meetingbot: reading the joins kept, to drop those revoked: %v", err)
		return
	}
	if !found {
		return
	}
	on, owner, gen := s.joinsOn(), s.currentOwner(), s.joinGen()
	left := make([]json.RawMessage, 0, len(kept))
	for _, raw := range kept {
		var k keptJoin
		if json.Unmarshal(raw, &k) == nil && revoked(&k, on, owner, gen) {
			continue
		}
		left = append(left, raw) // not revoked (or a record this build cannot read): kept as it is
	}
	if len(left) == len(kept) {
		return
	}
	if err := store.PutSetting(storeCtx, joinsKey, left); err != nil {
		s.logf("meetingbot: dropping the joins revoked: %v (of an older generation or owner: never restored)", err)
	}
}

// ForgetOwner ends every kept join of another owner than the paired one (or all, with none) and forgets what was cached
// of the owner, saying nothing to anyone: the paired owner changed or left (extmgr's pairing and unpairing). However
// late it runs, the joins of the owner paired now, under the generation now, are never touched (dropRevoked).
func (s *Service) ForgetOwner(ctx context.Context) {
	if s == nil || s.host == nil {
		return
	}
	s.nextOwnGen()
	s.dropRevoked(ctx, false)
	owner := s.currentOwner()
	s.joins.mu.Lock()
	if s.joins.owner != owner || owner == "" {
		s.joins.forOwnerLocked("")
		s.joins.outcomes = nil // the last owner's joins: not this one's to ask about
	}
	s.joins.mu.Unlock()
}

// saveKept keeps the joins waiting now and the password meetings the bot is in (passwords sealed), or none. Saves are
// serialized from the snapshot to the write, so an older snapshot never lands after a newer one. Nothing is written
// over kept joins that could not be read yet: loadWaiting saves once it read and merged them.
func (s *Service) saveKept(ctx context.Context) {
	store, ok := s.host.(joinStoreHost)
	if !ok {
		return
	}
	s.joins.saveMu.Lock()
	defer s.joins.saveMu.Unlock()
	s.joins.mu.Lock()
	if !s.joins.loaded {
		s.joins.unsaved = true
		s.joins.mu.Unlock()
		s.logf("meetingbot: the joins kept could not be read yet; keeping these once they are")
		return
	}
	kept := make([]keptJoin, 0, len(s.joins.waiting)+len(s.joins.joined))
	for _, set := range []map[larkmeetingwire.LarkJoinRecordingID]*keptJoin{s.joins.waiting, s.joins.joined} {
		for _, w := range set {
			k := *w
			k.stop = nil
			if w.password != "" {
				sealed, err := store.SealSecret(w.password)
				if err != nil {
					continue // a password that cannot be sealed is not kept: the join lives in memory only
				}
				k.PasswordEnc = sealed
			}
			kept = append(kept, k)
		}
	}
	s.joins.mu.Unlock()
	slices.SortFunc(kept, func(a, b keptJoin) int { return a.Since.Compare(b.Since) })
	saveCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), meetingCallTimeout)
	defer cancel()
	if err := store.PutSetting(saveCtx, joinsKey, kept); err != nil {
		s.logf("meetingbot: keeping the joins the owner picked: %v", err)
	}
}

// keepJoinedPassword keeps a password meeting the bot joined until its recording ends, so a restart joins it again;
// false, keeping nothing, when the joining generation moved since the pick began (the owner changed or left, or joining
// was switched off). It is kept first and the generation looked at after, so a change that ran meanwhile either saw it
// or is seen.
func (s *Service) keepJoinedPassword(ctx context.Context, id larkmeetingwire.LarkJoinRecordingID, meetingNo, password, owner string, gen uint64) bool {
	if id == "" || password == "" {
		return s.joinsFor(owner, gen)
	}
	k := &keptJoin{Recording: id, MeetingNo: meetingNo, Owner: owner, Since: s.clock().UTC(), Joined: true, Gen: gen, password: password}
	s.joins.mu.Lock()
	if s.joins.joined == nil {
		s.joins.joined = map[larkmeetingwire.LarkJoinRecordingID]*keptJoin{}
	}
	s.joins.joined[id] = k
	s.joins.mu.Unlock()
	if !s.joinsFor(owner, gen) {
		s.joins.mu.Lock()
		if s.joins.joined[id] == k {
			delete(s.joins.joined, id)
		}
		s.joins.mu.Unlock()
		return false
	}
	s.saveKept(ctx)
	return true
}

// endStaleWait ends, telling nobody, the wait for meetingNo when it was kept under another generation than gen: it
// never joins, and a pick never answers with it.
func (s *Service) endStaleWait(ctx context.Context, meetingNo string, gen uint64) {
	w := s.waitingFor(meetingNo)
	if w == nil || w.Gen == gen {
		return
	}
	s.logf("meetingbot: a wait for meeting_no=%s from before joining was switched off or the owner changed; ended", larkmeetingwire.MeetingNoTail(meetingNo))
	s.endWaiting(ctx, w, larkmeetingwire.LarkMeetingJoinStateCancelled, "", "")
}

// leaveJoined makes the bot leave the meeting it just joined as recording id: whoever it joined for no longer wants
// it there (they stopped waiting, or are no longer the owner).
func (s *Service) leaveJoined(recordingID string) {
	if sess := s.sessionByRecordingID(recordingID); sess != nil {
		sess.requestEnd("owner_stop")
	}
}

// joinedPassword is the password kept for the meeting recording id is of ("" when none).
func (s *Service) joinedPassword(recordingID string) string {
	s.joins.mu.Lock()
	defer s.joins.mu.Unlock()
	if k := s.joins.joined[larkmeetingwire.LarkJoinRecordingID(recordingID)]; k != nil {
		return k.password
	}
	return ""
}

// forgetJoined drops the password kept for the meeting recording id is of: its recording ended.
func (s *Service) forgetJoined(ctx context.Context, recordingID string) {
	id := larkmeetingwire.LarkJoinRecordingID(recordingID)
	s.joins.mu.Lock()
	_, had := s.joins.joined[id]
	delete(s.joins.joined, id)
	s.joins.mu.Unlock()
	if had {
		s.saveKept(ctx)
	}
}

// pruneJoined drops the passwords kept for recordings that are no longer active after a start's recovery.
func (s *Service) pruneJoined(ctx context.Context, capPort recordingwire.Capture) {
	s.joins.mu.Lock()
	n := len(s.joins.joined)
	s.joins.mu.Unlock()
	if n == 0 || capPort == nil {
		return
	}
	actives, err := capPort.ActiveCaptures(ctx, recordingwire.CaptureKindLark)
	if err != nil {
		return
	}
	s.joins.mu.Lock()
	dropped := false
	for id := range s.joins.joined {
		if !slices.ContainsFunc(actives, func(ac recordingwire.ActiveCapture) bool { return string(ac.ID) == string(id) }) {
			delete(s.joins.joined, id)
			dropped = true
		}
	}
	s.joins.mu.Unlock()
	if dropped {
		s.saveKept(ctx)
	}
}

// ---- waiting for a meeting to start ----

// waitingFor is the join waiting for meetingNo, nil when none.
func (s *Service) waitingFor(meetingNo string) *keptJoin {
	s.joins.mu.Lock()
	defer s.joins.mu.Unlock()
	return s.waitingForLocked(meetingNo)
}

func (s *Service) waitingForLocked(meetingNo string) *keptJoin {
	for _, w := range s.joins.waiting {
		if w.MeetingNo == meetingNo {
			return w
		}
	}
	return nil
}

// startWaiting keeps w and tries it again until it is in, fails, is given up or cancelled, and gives it; when a wait
// for the same meeting number is kept already (two asks at once), that one is given instead and w is dropped. nil, w
// dropped, when the joining generation is not w's (the owner changed or left, or joining was switched off): w is kept
// first and the generation looked at after, so StopWaits or ForgetOwner either ends it or it ends itself.
func (s *Service) startWaiting(w *keptJoin) *keptJoin {
	if !s.joinsFor(w.Owner, w.Gen) {
		return nil
	}
	ctx, stop := context.WithCancel(s.baseContext(nil))
	s.joins.mu.Lock()
	if s.joins.waiting == nil {
		s.joins.waiting = map[larkmeetingwire.LarkJoinRecordingID]*keptJoin{}
	}
	if existing := s.waitingForLocked(w.MeetingNo); existing != nil && existing.Gen == w.Gen {
		if w.password != "" {
			existing.password = w.password
		}
		s.joins.mu.Unlock()
		stop()
		return existing
	}
	if existing := s.joins.waiting[w.Recording]; existing != nil && existing.Gen == w.Gen {
		s.joins.mu.Unlock()
		stop()
		return existing
	}
	w.stop = stop
	s.joins.waiting[w.Recording] = w
	s.joins.mu.Unlock()
	if !s.joinsFor(w.Owner, w.Gen) {
		s.takeWaiting(w, nil) // the generation moved while it was kept: it never waits
		return nil
	}
	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		s.waitLoop(ctx, w)
	}()
	return w
}

// nextTry is how long a wait waits before its next try: a minute, doubled for each time in a row Feishu asked to slow
// down (up to rateLimitedRetries times), never past its give-up.
func (s *Service) nextTry(w *keptJoin) time.Duration {
	d := s.joinRetry()
	s.joins.mu.Lock()
	slow := min(w.slowDowns, rateLimitedRetries)
	s.joins.mu.Unlock()
	d <<= slow
	return min(d, max(w.GiveUpAt.Sub(s.clock()), time.Millisecond))
}

func (s *Service) waitLoop(ctx context.Context, w *keptJoin) {
	for {
		if !s.clock().Before(w.GiveUpAt) {
			s.endWaiting(ctx, w, larkmeetingwire.LarkMeetingJoinStateFailed, larkmeetingwire.LarkMeetingJoinReasonNotStartedTimeout, "")
			return
		}
		timer := time.NewTimer(s.nextTry(w))
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-timer.C:
		}
		if ctx.Err() != nil {
			return
		}
		if !s.joinsFor(w.Owner, w.Gen) {
			s.endWaiting(ctx, w, larkmeetingwire.LarkMeetingJoinStateCancelled, "", "")
			return
		}
		if !s.clock().Before(w.GiveUpAt) {
			continue // given up at the top
		}
		s.joins.mu.Lock()
		password := w.password
		s.joins.mu.Unlock()
		recID, err := s.join(ctx, joinSpec{invite: larkmeetingwire.Invite{MeetingNo: w.MeetingNo, Topic: w.Title}, byOwner: true,
			password: password, recordingID: string(w.Recording), keep: func() bool { return s.joinsFor(w.Owner, w.Gen) }})
		if ctx.Err() != nil {
			// Cancelled (or the hub stopping) while trying: a join that got in meanwhile leaves again at once, so the
			// bot never stays in a meeting the owner stopped waiting for.
			if err == nil && !s.stillWaiting(w) {
				s.leaveJoined(recID)
			}
			return
		}
		if errors.Is(err, errOwnerChanged) {
			s.endWaiting(ctx, w, larkmeetingwire.LarkMeetingJoinStateCancelled, "", "") // revoked while Feishu was asked: left, nobody told
			return
		}
		if err == nil || errors.Is(err, errJoinedAlready) {
			// The wait ends and a password meeting is kept as joined in one step, only while the wait is still kept:
			// one the owner stopped, or that was dropped with its owner, while Feishu was asked leaves at once.
			s.joins.mu.Lock()
			gotIn := s.joins.gotIn
			s.joins.mu.Unlock()
			if gotIn != nil {
				gotIn()
			}
			if !s.joinsFor(w.Owner, w.Gen) {
				// Joining was switched off, or the owner changed, while Feishu was asked: the bot leaves at once.
				if err == nil {
					s.leaveJoined(recID)
				}
				s.endWaiting(ctx, w, larkmeetingwire.LarkMeetingJoinStateCancelled, "", "")
				return
			}
			var keep *keptJoin
			if err == nil && password != "" {
				keep = &keptJoin{Recording: larkmeetingwire.LarkJoinRecordingID(recID), MeetingNo: w.MeetingNo, Owner: w.Owner,
					Since: s.clock().UTC(), Joined: true, Gen: w.Gen, password: password}
			}
			if !s.takeWaiting(w, keep) {
				if err == nil {
					s.leaveJoined(recID)
				}
				return
			}
			s.logf("meetingbot: the meeting the owner picked started; joined meeting_no=%s", larkmeetingwire.MeetingNoTail(w.MeetingNo))
			s.finishWaiting(ctx, w, larkmeetingwire.LarkMeetingJoinStateJoined, "", larkmeetingwire.LarkJoinRecordingID(recID))
			return
		}
		if errors.Is(err, errJoinUnavailable) {
			s.endWaiting(ctx, w, larkmeetingwire.LarkMeetingJoinStateCancelled, "", "")
			return
		}
		reason := pickReason(err)
		if keepsWaiting(err) {
			s.joins.mu.Lock()
			if reason == larkmeetingwire.LarkMeetingJoinReasonRateLimited {
				w.slowDowns++
			} else {
				w.slowDowns = 0
			}
			if reason == larkmeetingwire.LarkMeetingJoinReasonJoinFailed {
				w.failedTries++
			} else {
				w.failedTries = 0
			}
			gaveUp := w.failedTries >= maxJoinFailedTries
			s.joins.mu.Unlock()
			if !gaveUp {
				continue
			}
		}
		s.logf("meetingbot: stopped waiting for meeting_no=%s: %s (%v)", larkmeetingwire.MeetingNoTail(w.MeetingNo), reason, err)
		s.endWaiting(ctx, w, larkmeetingwire.LarkMeetingJoinStateFailed, reason, "")
		return
	}
}

// stillWaiting reports whether w is still kept as waiting (the owner has not cancelled it).
func (s *Service) stillWaiting(w *keptJoin) bool {
	s.joins.mu.Lock()
	defer s.joins.mu.Unlock()
	return s.joins.waiting[w.Recording] == w
}

// endWaiting ends w's wait in state (with reason when it failed; joined names the recording it joined, which is w's
// own unless the bot was in that meeting already), keeps the joins left, and tells the owner of a failure.
func (s *Service) endWaiting(ctx context.Context, w *keptJoin, state larkmeetingwire.LarkMeetingJoinState, reason larkmeetingwire.LarkMeetingJoinReason, joined larkmeetingwire.LarkJoinRecordingID) {
	if s.takeWaiting(w, nil) {
		s.finishWaiting(ctx, w, state, reason, joined)
	}
}

// takeWaiting drops w from the waits and stops it, keeping keep (when not nil) as a password meeting joined in the same
// step; false, doing nothing, when w was ended already (cancelled, or dropped with its owner, meanwhile).
func (s *Service) takeWaiting(w *keptJoin, keep *keptJoin) bool {
	s.joins.mu.Lock()
	if s.joins.waiting[w.Recording] != w {
		s.joins.mu.Unlock()
		return false
	}
	delete(s.joins.waiting, w.Recording)
	if keep != nil {
		if s.joins.joined == nil {
			s.joins.joined = map[larkmeetingwire.LarkJoinRecordingID]*keptJoin{}
		}
		s.joins.joined[keep.Recording] = keep
	}
	stop := w.stop
	s.joins.mu.Unlock()
	if stop != nil {
		stop()
	}
	return true
}

// finishWaiting notes how w's wait ended (taken by takeWaiting), keeps the joins left, and tells the owner of a failure.
func (s *Service) finishWaiting(ctx context.Context, w *keptJoin, state larkmeetingwire.LarkMeetingJoinState, reason larkmeetingwire.LarkMeetingJoinReason, joined larkmeetingwire.LarkJoinRecordingID) {
	now := s.clock().UTC()
	answer := w.Recording
	if joined != "" {
		answer = joined // the waiting id answers the recording the bot is in (another when it was in that meeting already)
		s.noteOutcome(joined, joinOutcome{recording: joined, state: state, at: now})
	}
	s.noteOutcome(w.Recording, joinOutcome{recording: answer, state: state, reason: reason, organizer: w.Organizer, at: now})
	s.saveKept(ctx)
	if state == larkmeetingwire.LarkMeetingJoinStateFailed {
		s.tellOwnerJoinFailed(context.WithoutCancel(ctx), w, reason)
	}
}

// stopWaitingJoin ends the wait recording id names, the owner having stopped it (recordingwire.CaptureWaitStopper):
// whether it was one.
func (s *Service) stopWaitingJoin(ctx context.Context, id string) bool {
	if s == nil || s.host == nil {
		return false
	}
	if s.joinsOn() {
		s.loadWaiting(ctx)
	}
	s.joins.mu.Lock()
	w := s.joins.waiting[larkmeetingwire.LarkJoinRecordingID(strings.TrimSpace(id))]
	s.joins.mu.Unlock()
	if w == nil {
		return false
	}
	s.logf("meetingbot: the owner stopped waiting for meeting_no=%s", larkmeetingwire.MeetingNoTail(w.MeetingNo))
	s.endWaiting(ctx, w, larkmeetingwire.LarkMeetingJoinStateCancelled, "", "")
	return true
}

// tellOwnerJoinFailed tells the owner who asked, in the bot's chat, that a join that waited could not get in, and why:
// nobody may be looking at the page that asked for it any more. Only while joining is on for that owner under the
// join's generation (joinsFor, at that moment): a revoked one, or another owner, is told nothing.
func (s *Service) tellOwnerJoinFailed(ctx context.Context, w *keptJoin, reason larkmeetingwire.LarkMeetingJoinReason) {
	if !s.joinsFor(w.Owner, w.Gen) {
		return
	}
	client, ownerOpenID, _, _, ok := s.host.BotClient()
	if !ok || client == nil || ownerOpenID == "" || ownerOpenID != w.Owner {
		return
	}
	lang := s.host.UserLang()
	args := i18n.Args{"reason": reasonMessage(lang, reason, w.Organizer), "tail": strings.TrimPrefix(larkmeetingwire.MeetingNoTail(w.MeetingNo), "…")}
	key := "hub-meeting_join.owner_failed_number"
	if strings.TrimSpace(w.Title) != "" && !w.Private { // a private event is named by its number, never its title
		key, args["title"] = "hub-meeting_join.owner_failed", w.Title
	}
	sendCtx, cancel := context.WithTimeout(ctx, meetingCallTimeout)
	defer cancel()
	if _, _, err := client.SendUser(sendCtx, ownerOpenID, botcard.TypeText, botcard.TextContent(i18n.T(lang, key, args)), "join-"+string(w.Recording)[:min(len(w.Recording), 36)]); err != nil {
		s.logf("meetingbot: telling the owner a join failed: %v", err)
	}
}

// ---- the owner's name and the line in the meeting ----

// ownerName is the paired owner's display name (cached for that owner), "" when Feishu does not say.
func (s *Service) ownerName(ctx context.Context, client meetingClient, ownerOpenID string) string {
	s.joins.mu.Lock()
	s.joins.forOwnerLocked(ownerOpenID)
	name := s.joins.ownerName
	s.joins.mu.Unlock()
	if name != "" || ownerOpenID == "" || client == nil {
		return name
	}
	nameCtx, cancel := context.WithTimeout(ctx, ownerNameTimeout)
	defer cancel()
	got, err := client.UserName(nameCtx, ownerOpenID)
	if err != nil {
		return ""
	}
	name = strings.TrimSpace(got)
	if name != "" {
		s.joins.mu.Lock()
		if s.joins.owner == ownerOpenID {
			s.joins.ownerName = name
		}
		s.joins.mu.Unlock()
	}
	return name
}

// announce posts the bot's one line in the meeting chat after it joined a meeting the owner picked: whose assistant
// it is, that it takes notes, and how not to be recorded. It is skipped, quietly, when the app lacks the permission,
// and when whoever the bot joined for no longer wants it there (keep, asked right before it is posted: the bot leaves
// by its pick's own check, joinPicked).
func (s *Service) announce(ctx context.Context, client meetingClient, meetingID, ownerName string, keep func() bool) {
	mc, ok := client.(meetingMessageClient)
	if !ok || strings.TrimSpace(meetingID) == "" {
		return
	}
	now := s.clock()
	s.joins.mu.Lock()
	refused := now.Before(s.joins.noticeOff)
	s.joins.mu.Unlock()
	if refused {
		return
	}
	lang := s.host.UserLang()
	text := i18n.T(lang, "hub-meeting_join.notice_unnamed")
	if ownerName != "" {
		text = i18n.T(lang, "hub-meeting_join.notice", i18n.Args{"owner": ownerName})
	}
	if keep != nil && !keep() {
		return
	}
	sendCtx, cancel := context.WithTimeout(ctx, meetingCallTimeout)
	defer cancel()
	err := mc.BotMessage(sendCtx, meetingID, text, "notice-"+RecordingID(meetingID))
	if err == nil {
		return
	}
	if noticeRefused(err) {
		s.joins.mu.Lock()
		s.joins.noticeOff = now.Add(noticeRefusedFor)
		s.joins.mu.Unlock()
		return
	}
	s.logf("meetingbot: in-meeting notice meeting_id=%s: %v", meetingID, err)
}

// noticeRefused reports whether Feishu refused the in-meeting line for want of its permission.
func noticeRefused(err error) bool {
	switch botcard.ErrorCode(err) {
	case 99991672, 99991676, 99991679, 121003:
		return true
	}
	return false
}

// ---- the owner's calendar ----

// pickedEvent is the owner's calendar event id names, as their calendar was last read, or read now when it is not
// there.
func (s *Service) pickedEvent(ctx context.Context, owner string, id larkmeetingwire.LarkCalendarEventID) (larkmeetingwire.CalendarMeeting, bool) {
	if strings.TrimSpace(string(id)) == "" {
		return larkmeetingwire.CalendarMeeting{}, false
	}
	lookup := func() (larkmeetingwire.CalendarMeeting, bool) {
		s.joins.mu.Lock()
		defer s.joins.mu.Unlock()
		s.joins.forOwnerLocked(owner)
		ev, ok := s.joins.events[id]
		return ev, ok
	}
	if ev, ok := lookup(); ok {
		return ev, true
	}
	if _, err := s.Upcoming(ctx); err != nil {
		return larkmeetingwire.CalendarMeeting{}, false
	}
	return lookup()
}

// Upcoming is the owner's Feishu video meetings going on now or starting in the next 12 hours (GET
// /api/v1/meetings/lark/upcoming), read from their primary calendar with their user access token for the bot's app.
// larkmeetingwire.ErrJoinOff: the bot cannot join meetings here; another error: Feishu could not be read.
func (s *Service) Upcoming(ctx context.Context) (larkmeetingwire.LarkUpcomingMeetings, error) {
	acc, none, ready, err := s.calendarAccess(ctx)
	if err != nil || !ready {
		return none, err
	}
	now := s.clock().UTC()
	meetings, err := s.readOwnerCalendar(ctx, &acc, now.Add(-upcomingWindow), now.Add(upcomingWindow))
	if errors.Is(err, errCalendarScope) {
		return s.needsGrant(ctx, acc.grants), nil
	}
	if err != nil {
		return none, err
	}
	out := larkmeetingwire.LarkUpcomingMeetings{Calendar: larkmeetingwire.LarkCalendarAccessReady, Events: []larkmeetingwire.LarkUpcomingMeeting{}}
	events := map[larkmeetingwire.LarkCalendarEventID]larkmeetingwire.CalendarMeeting{}
	horizon := now.Add(upcomingWindow)
	for _, m := range meetings {
		if !m.FeishuVideo || !m.End.After(now) || !m.Start.Before(horizon) {
			continue
		}
		// The number is the meeting link's last 9 digits (unverified against a live calendar: MeetingNoFromURL).
		no, ok := larkmeetingwire.MeetingNoFromURL(m.MeetingURL)
		if !ok {
			continue
		}
		events[m.Event] = m
		ev := larkmeetingwire.LarkUpcomingMeeting{EventID: m.Event, Title: m.Title, Start: m.Start, End: m.End,
			MeetingNo: no, IsOrganizer: m.OwnOrganized, InProgress: !m.Start.After(now), Private: m.Private}
		if !m.OwnOrganized {
			ev.OrganizerName = m.OrganizerName
		}
		out.Events = append(out.Events, ev)
	}
	slices.SortStableFunc(out.Events, func(a, b larkmeetingwire.LarkUpcomingMeeting) int {
		if a.InProgress != b.InProgress {
			if a.InProgress {
				return -1
			}
			return 1
		}
		return a.Start.Compare(b.Start)
	})
	if len(out.Events) > upcomingMax {
		out.Events = out.Events[:upcomingMax]
	}
	s.joins.mu.Lock()
	s.joins.forOwnerLocked(acc.owner)
	s.joins.events = events
	s.joins.mu.Unlock()
	return out, nil
}

// ownerCalendarAccess is what reading the owner's calendar needs: the bot's client that reads it, the owner and their
// token, and the grant that refreshes it; ready false with the answer that says why it cannot be read (needs_grant,
// unavailable).
type ownerCalendarAccess struct {
	cc     calendarClient
	grants calendarGrantHost
	owner  string
	token  string
}

// calendarAccess is the owner's calendar access, or (ready false) the upcoming answer that says why there is none.
// larkmeetingwire.ErrJoinOff: the bot cannot join meetings here.
func (s *Service) calendarAccess(ctx context.Context) (ownerCalendarAccess, larkmeetingwire.LarkUpcomingMeetings, bool, error) {
	none := larkmeetingwire.LarkUpcomingMeetings{Events: []larkmeetingwire.LarkUpcomingMeeting{}}
	if !s.joinsOn() {
		return ownerCalendarAccess{}, none, false, larkmeetingwire.ErrJoinOff
	}
	client, owner, _, _, ok := s.host.BotClient()
	if !ok || client == nil || owner == "" {
		return ownerCalendarAccess{}, none, false, larkmeetingwire.ErrJoinOff
	}
	cc, isCalendarClient := client.(calendarClient)
	grants, hasGrants := s.host.(calendarGrantHost)
	if !isCalendarClient || !hasGrants {
		none.Calendar = larkmeetingwire.LarkCalendarAccessUnavailable
		return ownerCalendarAccess{}, none, false, nil
	}
	token, ok, err := grants.OwnerCalendarToken(ctx, owner, "")
	if err != nil {
		return ownerCalendarAccess{}, none, false, err
	}
	if !ok {
		return ownerCalendarAccess{}, s.needsGrant(ctx, grants), false, nil
	}
	return ownerCalendarAccess{cc: cc, grants: grants, owner: owner, token: token}, none, true, nil
}

// needsGrant is the upcoming answer while the owner's grant does not read the calendar: needs_grant with the open
// authorization's page when it can be asked for here, else unavailable.
func (s *Service) needsGrant(ctx context.Context, grants calendarGrantHost) larkmeetingwire.LarkUpcomingMeetings {
	none := larkmeetingwire.LarkUpcomingMeetings{Calendar: larkmeetingwire.LarkCalendarAccessUnavailable, Events: []larkmeetingwire.LarkUpcomingMeeting{}}
	if grants.CanAskOwnerCalendar(ctx) {
		none.Calendar = larkmeetingwire.LarkCalendarAccessNeedsGrant
		// The open authorization's page comes with it, so a reload shows it again without asking for another
		// (AskCalendarGrant would replace one near its end, and stop polling the page the owner is on).
		if link, open := grants.OwnerCalendarGrantLink(ctx); open && link != "" {
			none.GrantPending, none.GrantLink = true, link
		}
	}
	return none
}

// errCalendarScope: the owner's grant (or the app) does not hold the calendar's scope after all.
var errCalendarScope = errors.New("the owner's grant does not read the calendar")

// readAs runs read with the owner's calendar token, once more with a fresh one when Feishu refused it (the grant
// refreshes it under its one lock, only while a.owner is still the owner paired). errCalendarScope: the grant does
// not read the calendar.
func (a *ownerCalendarAccess) readAs(ctx context.Context, read func(token string) error) error {
	for attempt := 0; ; attempt++ {
		err := read(a.token)
		if err == nil {
			return nil
		}
		code := botcard.ErrorCode(err)
		if attempt == 0 && userTokenGone(code) {
			fresh, ok, terr := a.grants.OwnerCalendarToken(ctx, a.owner, a.token)
			if terr == nil && ok && fresh != a.token {
				a.token = fresh
				continue
			}
		}
		if code == 99991679 || code == 99991672 || code == 191002 {
			return fmt.Errorf("%w: %w", errCalendarScope, err)
		}
		return err
	}
}

// readOwnerCalendar reads the owner's calendar view from..to with acc (under 40 days). errCalendarScope: the grant does
// not read the calendar.
func (s *Service) readOwnerCalendar(ctx context.Context, acc *ownerCalendarAccess, from, to time.Time) ([]larkmeetingwire.CalendarMeeting, error) {
	var meetings []larkmeetingwire.CalendarMeeting
	err := acc.readAs(ctx, func(token string) error {
		var rerr error
		meetings, rerr = s.readCalendar(ctx, acc.cc, acc.owner, token, from, to)
		return rerr
	})
	return meetings, err
}

// readCalendar reads the owner's primary calendar view from..to (under 40 days).
func (s *Service) readCalendar(ctx context.Context, cc calendarClient, owner, token string, from, to time.Time) ([]larkmeetingwire.CalendarMeeting, error) {
	calendar, err := s.primaryCalendar(ctx, cc, owner, token)
	if err != nil {
		return nil, err
	}
	callCtx, cancel := context.WithTimeout(ctx, meetingCallTimeout)
	defer cancel()
	return cc.CalendarMeetingsAsUser(callCtx, token, calendar, from, to)
}

// primaryCalendar is the owner's primary calendar id, as cached for them or asked now.
func (s *Service) primaryCalendar(ctx context.Context, cc calendarClient, owner, token string) (string, error) {
	s.joins.mu.Lock()
	s.joins.forOwnerLocked(owner)
	calendar := s.joins.calendar
	s.joins.mu.Unlock()
	if calendar != "" {
		return calendar, nil
	}
	callCtx, cancel := context.WithTimeout(ctx, meetingCallTimeout)
	defer cancel()
	id, err := cc.CalendarPrimaryAsUser(callCtx, token)
	if err != nil {
		return "", err
	}
	s.joins.mu.Lock()
	if s.joins.owner == owner {
		s.joins.calendar = id
	}
	s.joins.mu.Unlock()
	return id, nil
}

// AskCalendarGrant starts the owner's one-tap authorization for reading their calendar (POST
// /api/v1/meetings/lark/calendar-grant) and gives its page. larkmeetingwire.ErrCalendarGrantUnavailable: it is not
// offered here.
func (s *Service) AskCalendarGrant(ctx context.Context) (larkmeetingwire.LarkCalendarGrant, error) {
	if !s.joinsOn() {
		return larkmeetingwire.LarkCalendarGrant{}, larkmeetingwire.ErrJoinOff
	}
	grants, ok := s.host.(calendarGrantHost)
	if !ok || !grants.CanAskOwnerCalendar(ctx) {
		return larkmeetingwire.LarkCalendarGrant{}, larkmeetingwire.ErrCalendarGrantUnavailable
	}
	// The authorization is polled for a while after the owner asked, whether or not this request lasts.
	waitCtx, cancel := context.WithTimeout(s.baseContext(ctx), calendarGrantWait)
	link, err := grants.AskOwnerCalendarGrant(waitCtx, cancel)
	if err != nil {
		cancel()
		return larkmeetingwire.LarkCalendarGrant{}, fmt.Errorf("%w: %w", larkmeetingwire.ErrCalendarGrantUnavailable, err)
	}
	return larkmeetingwire.LarkCalendarGrant{Link: link}, nil
}
