package meetingbot

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/url"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nwverse/persona/server/internal/botcard"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/kbwire"
	"github.com/nwverse/persona/server/internal/larkmeetingwire"
	"github.com/nwverse/persona/server/internal/recordingwire"
)

const (
	defaultPollInterval       = 3 * time.Second
	defaultStatusPollInterval = 20 * time.Second
	defaultUploadInterval     = 30 * time.Second
	defaultAloneTimeout       = 2 * time.Minute
	defaultInactivityTimeout  = 15 * time.Minute
	defaultMaxDuration        = 4 * time.Hour
	defaultEventsPageSize     = 50
	meetingCallTimeout        = 15 * time.Second
	wrapUpTimeout             = 15 * time.Second
	maxPagesPerPoll           = 20
)

// meetingClient matches botport.MeetingClient structurally so this module never imports botport.
type meetingClient = interface {
	AppID() string
	Domain() string
	BotInfo(ctx context.Context) (botcard.BotInfo, error)
	BotJoin(ctx context.Context, meetingNo, callID string) (string, error)
	BotLeave(ctx context.Context, meetingID string) error
	BotEvents(ctx context.Context, meetingID, pageToken string, pageSize int) (larkmeetingwire.EventsPage, error)
	MeetingGet(ctx context.Context, meetingID string) (larkmeetingwire.MeetingInfo, error)
	RealtimeEndpoint(ctx context.Context, meetingID string) (larkmeetingwire.RealtimeEndpoint, error)
	ReadSharedDoc(ctx context.Context, rawURL string, objType larkmeetingwire.DocObjType, token larkmeetingwire.DocToken) (larkmeetingwire.SharedDoc, error)
	Resource(ctx context.Context, messageID, key, kind string, limit int64) ([]byte, string, error)
	Send(ctx context.Context, idType, id, msgType, content, uuid string) (string, error)
	SendUser(ctx context.Context, openID, msgType, content, uuid string) (messageID, chatID string, err error)
	UpdateCard(ctx context.Context, messageID, card string) error
	UserName(ctx context.Context, openID string) (string, error)
}

// meetingAudioConn matches botport.MeetingAudioConn structurally so this module never imports botport.
type meetingAudioConn = interface {
	Read(ctx context.Context) (isBinary bool, data []byte, err error)
	WriteText(ctx context.Context, data []byte) error
	WriteBinary(ctx context.Context, data []byte) error
	Close() error
}

// meetingVoiceConn matches botport.MeetingVoiceConn structurally so this module never imports botport.
type meetingVoiceConn = interface {
	Read(ctx context.Context) (isBinary bool, data []byte, err error)
	WriteText(ctx context.Context, data []byte) error
	WriteBinary(ctx context.Context, data []byte) error
	Close() error
}

// Host is what the Lark meeting service asks of the extension manager (matching botport.MeetingHost).
type Host interface {
	BotClient() (client meetingClient, ownerOpenID, ownerChatID, botOpenID string, ok bool)
	MeetingsEnabled() bool
	Capture() recordingwire.Capture
	HasMeetingAudio(kind string) bool
	DialMeetingAudio(ctx context.Context, kind string) (meetingAudioConn, error)
	DialVoice(ctx context.Context) (meetingVoiceConn, error)
	MeetingPreferences(ctx context.Context) (transcription, attendance string)
	RunContext() context.Context
	Logf(format string, args ...any)
	UserLang() i18n.Lang
	UserLocation() *time.Location
	WebBase() string
	DecorateOwnerCard(ctx context.Context, cardJSON string) string
	Audit(ctx context.Context, action string, detail map[string]any)
	IsMember() bool
}

// Service manages concurrent Feishu / Lark meeting sessions behind botport.MeetingService.
type Service struct {
	host Host

	mu                 sync.Mutex
	runCtx             context.Context
	byMeetingNo        map[string]*session
	byMeetingID        map[string]*session
	cards              map[string]*cardRecord
	cachedBotID        string
	cachedBotName      string
	botNameFailedUntil time.Time
	pollInterval       time.Duration
	statusPollInterval time.Duration
	statusPollCustom   bool
	uploadInterval     time.Duration
	aloneTimeout       time.Duration
	inactivityTimeout  time.Duration
	maxDuration        time.Duration
	cardInterval       time.Duration
	cardRetryDelays    []time.Duration
	eventsPageSize     int
	audioRetry         time.Duration
	realtimeGrace      time.Duration
	realtimeRefused    []time.Duration
	voiceOutdated      []time.Duration
	voiceRetry         time.Duration
	voiceRoomPoll      time.Duration
	now                func() time.Time

	// owners: the meetings whose owner was asked to authorize realtime audio (owner_identity.go).
	owners ownerAsked
	// joins: the meetings the owner picked for the bot, those waiting to start and how each went (meeting_join.go).
	joins joinBook

	startOnce sync.Once
	// restored: Start has restored the waits and the meetings the bot was in before a restart (the meetings layer
	// decides nothing about them until then: feishuProvider.Binding, Holds).
	restored atomic.Bool
	// restoredCh closes once restored is set; readAgain asks a restore waiting to read again to read now (WaitRestored).
	restoredCh chan struct{}
	readAgain  chan struct{}
	wg         sync.WaitGroup
}

// NewService constructs a meeting session service bound to host. A nil host is safe and behaves as a no-op.
func NewService(host Host) *Service {
	s := &Service{
		host:               host,
		byMeetingNo:        map[string]*session{},
		byMeetingID:        map[string]*session{},
		cards:              map[string]*cardRecord{},
		pollInterval:       defaultPollInterval,
		statusPollInterval: defaultStatusPollInterval,
		uploadInterval:     defaultUploadInterval,
		aloneTimeout:       defaultAloneTimeout,
		inactivityTimeout:  defaultInactivityTimeout,
		maxDuration:        defaultMaxDuration,
		cardInterval:       defaultCardInterval,
		eventsPageSize:     defaultEventsPageSize,
		audioRetry:         audioRetryBaseDelay,
		realtimeGrace:      defaultRealtimeJoinGrace,
		realtimeRefused:    defaultRealtimeRefusedDelays,
		voiceOutdated:      defaultVoiceOutdatedDelays,
		now:                time.Now,
		restoredCh:         make(chan struct{}),
		readAgain:          make(chan struct{}, 1),
	}
	if host != nil {
		s.ensureMinutesHandler(host.Capture())
	}
	return s
}

func (s *Service) ensureMinutesHandler(capPort recordingwire.Capture) {
	if s == nil || capPort == nil {
		return
	}
	capPort.RegisterMinutesHandler(recordingwire.CaptureKindLark, s.OnMinutesReady)
	capPort.RegisterDocReader(recordingwire.CaptureKindLark, s.readDocForRoom)
	capPort.RegisterWaitStopper(recordingwire.CaptureKindLark, s.stopWaitingJoin)
}

type userSharedDocClient interface {
	ReadSharedDocAsUser(ctx context.Context, userToken, rawURL string, objType larkmeetingwire.DocObjType, token larkmeetingwire.DocToken) (larkmeetingwire.SharedDoc, error)
}

// readSharedDocWithFallback reads a Feishu / Lark document with the bot's tenant token first. When the bot lacks access
// to a recognized document and asOwner names whose authorization may be used (the gate, toOwner, asked right before it
// is: a session's meeting's own owner while they may be told of it, sess.asOwner; the owner a room's recording keeps,
// readDocForRoom), it falls back once to that owner's read-only user access token if already granted, reporting
// usedOwner=true so callers apply outward sensitivity filtering. The token is asked for that owner only (the host
// gives none for anyone else). With asOwner nil (arbitrary URLs), only the bot's own token is used.
func (s *Service) readSharedDocWithFallback(ctx context.Context, client meetingClient, rawURL string, objType larkmeetingwire.DocObjType, token larkmeetingwire.DocToken, asOwner func() (string, bool)) (larkmeetingwire.SharedDoc, bool, error) {
	doc, err := client.ReadSharedDoc(ctx, rawURL, objType, token)
	if err == nil && (doc.Content != "" || doc.UnreadableReason == "" || (doc.ObjType == "" && doc.Token == "")) {
		return doc, false, nil
	}
	if asOwner == nil {
		return doc, false, err
	}
	uc, hasUserClient := client.(userSharedDocClient)
	gh, hasGrantHost := s.host.(ownerGrantHost)
	if !hasUserClient || !hasGrantHost {
		return doc, false, err
	}
	owner, ok := asOwner()
	if !ok || owner == "" {
		return doc, false, err
	}
	userTok, ok, tokErr := gh.OwnerMeetingToken(ctx, owner, "")
	if tokErr != nil || !ok || strings.TrimSpace(userTok) == "" {
		return doc, false, err
	}
	if now, ok := asOwner(); !ok || now != owner { // asked again: the token's refresh took its time
		return doc, false, err
	}
	userDoc, uErr := uc.ReadSharedDocAsUser(ctx, userTok, rawURL, doc.ObjType, doc.Token)
	if uErr == nil && userDoc.Content != "" {
		return userDoc, true, nil
	}
	return doc, false, err
}

// readDocForRoom implements recordingwire.CaptureDocReader so a live meeting room can open Feishu / Lark cloud document
// or wiki URLs in read-only mode on demand, while the bot's meetings are on here (joining on, not a member hub:
// joinsOn; nothing is read otherwise). The owner's grant is used only for the owner the room's recording is for,
// through its gate right before it is: the gate of its session going on (sess.asOwner, while the session is for the
// owner the capture keeps), else toOwner of the owner the capture keeps. Never for the owner paired now when they are
// not the recording's, nor for a recording whose owner is not known.
func (s *Service) readDocForRoom(ctx context.Context, in recordingwire.CaptureDocRead) (recordingwire.CaptureDoc, bool, error) {
	if !s.joinsOn() {
		return recordingwire.CaptureDoc{}, false, nil
	}
	client, _, _, _, ok := s.host.BotClient()
	if !ok || client == nil {
		return recordingwire.CaptureDoc{}, false, nil
	}
	fetchCtx, cancel := context.WithTimeout(ctx, materialFetchTimeout)
	defer cancel()
	var asOwner func() (string, bool)
	if in.AllowOwnerFallback {
		sess := s.sessionByRecordingID(string(in.RecordingID))
		switch {
		case sess == nil:
			asOwner = func() (string, bool) {
				_, ownerOpenID, _, ok := s.toOwner(string(in.Owner), nil)
				return ownerOpenID, ok
			}
		case in.Owner == "" || sess.ownedBy(in.Owner):
			asOwner = sess.asOwner // a pick's session not let in yet keeps no owner: its own gate says
		}
	}
	doc, usedOwner, err := s.readSharedDocWithFallback(fetchCtx, client, in.URL, "", "", asOwner)
	if err != nil {
		return recordingwire.CaptureDoc{URL: strings.TrimSpace(in.URL), UnreadableReason: classifyChatError("doc", err)}, true, nil
	}
	if doc.ObjType == "" && doc.Token == "" {
		return recordingwire.CaptureDoc{}, false, nil
	}
	return recordingwire.CaptureDoc{
		Title:            doc.Title,
		URL:              doc.URL,
		Content:          doc.Content,
		UnreadableReason: doc.UnreadableReason,
		UsedOwnerToken:   usedOwner,
	}, true, nil
}

// SetIntervals overrides the event poll and device-text upload intervals (primarily for tests).
// Zero or negative values keep the current interval. When poll is shortened below the default
// poll interval and no explicit status poll interval was set, the status poll interval shrinks
// alongside it so existing tests that only tune SetIntervals observe status changes promptly.
func (s *Service) SetIntervals(poll, upload time.Duration) {
	if s == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if poll > 0 {
		s.pollInterval = poll
		if !s.statusPollCustom && poll < defaultPollInterval && poll < s.statusPollInterval {
			s.statusPollInterval = poll
		}
	}
	if upload > 0 {
		s.uploadInterval = upload
	}
}

// SetStatusPollInterval overrides the periodic MeetingGet status poll interval (primarily for tests).
// Zero or negative values keep the current interval.
func (s *Service) SetStatusPollInterval(d time.Duration) {
	if s == nil || d <= 0 {
		return
	}
	s.mu.Lock()
	s.statusPollInterval = d
	s.statusPollCustom = true
	s.mu.Unlock()
}

// SetAutoLeaveTimeouts overrides the alone, inactivity, and hard total-duration timeouts (for tests).
// Zero keeps the current value; a negative duration disables that rule.
func (s *Service) SetAutoLeaveTimeouts(alone, inactivity, maxDuration time.Duration) {
	if s == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if alone != 0 {
		s.aloneTimeout = max(alone, 0)
	}
	if inactivity != 0 {
		s.inactivityTimeout = max(inactivity, 0)
	}
	if maxDuration != 0 {
		s.maxDuration = max(maxDuration, 0)
	}
}

// SetClock overrides the service clock (primarily for tests). Nil restores time.Now.
func (s *Service) SetClock(now func() time.Time) {
	if s == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if now == nil {
		s.now = time.Now
		return
	}
	s.now = now
}

// Wait blocks until all active meeting session goroutines have finished or ctx is canceled.
func (s *Service) Wait(ctx context.Context) error {
	if s == nil {
		return nil
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		s.wg.Wait()
	}()
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (s *Service) clock() time.Time {
	s.mu.Lock()
	fn := s.now
	s.mu.Unlock()
	if fn != nil {
		return fn()
	}
	return time.Now()
}

// SetAudioRetryDelay overrides the reconnect backoff when the meeting_audio stream ends unexpectedly (for tests).
func (s *Service) SetAudioRetryDelay(d time.Duration) {
	if s == nil || d <= 0 {
		return
	}
	s.mu.Lock()
	s.audioRetry = d
	s.mu.Unlock()
}

func (s *Service) audioRetryDelay() time.Duration {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.audioRetry
}

// SetRealtimeRefusal overrides, for tests, how long after the join a realtime-endpoint refusal is taken for the join
// race (a negative grace: none) and the waits before probing a refused meeting again (the last repeats). Zero and
// empty keep the current values.
func (s *Service) SetRealtimeRefusal(grace time.Duration, delays ...time.Duration) {
	if s == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if grace != 0 {
		s.realtimeGrace = max(grace, 0)
	}
	if len(delays) > 0 {
		s.realtimeRefused = slices.Clone(delays)
	}
}

func (s *Service) realtimeJoinGrace() time.Duration {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.realtimeGrace
}

// realtimeRefusedDelay is the wait before the probe after n earlier refusals in a row (n from 0), capped at the last.
func (s *Service) realtimeRefusedDelay(n int) time.Duration {
	s.mu.Lock()
	delays := s.realtimeRefused
	s.mu.Unlock()
	if len(delays) == 0 {
		delays = defaultRealtimeRefusedDelays
	}
	return delays[min(max(n, 0), len(delays)-1)]
}

// SetVoiceOutdatedDelays overrides, for tests, the waits before asking an outdated voice extension again (the last
// repeats). Empty keeps the current values.
func (s *Service) SetVoiceOutdatedDelays(delays ...time.Duration) {
	if s == nil || len(delays) == 0 {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.voiceOutdated = slices.Clone(delays)
}

// voiceOutdatedDelay is the wait before the next voice call after n earlier answers in a row without continuous
// meeting mode (n from 0), capped at the last.
func (s *Service) voiceOutdatedDelay(n int) time.Duration {
	s.mu.Lock()
	delays := s.voiceOutdated
	s.mu.Unlock()
	if len(delays) == 0 {
		delays = defaultVoiceOutdatedDelays
	}
	return delays[min(max(n, 0), len(delays)-1)]
}

func (s *Service) intervals() (poll, upload, status time.Duration, pageSize int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.pollInterval, s.uploadInterval, s.statusPollInterval, s.eventsPageSize
}

func (s *Service) autoLeaveTimeouts() (alone, inactivity, maxDuration time.Duration) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.aloneTimeout, s.inactivityTimeout, s.maxDuration
}

func (s *Service) logf(format string, args ...any) {
	if s != nil && s.host != nil {
		s.host.Logf(format, args...)
	}
}

func (s *Service) baseContext(fallback context.Context) context.Context {
	s.mu.Lock()
	ctx := s.runCtx
	s.mu.Unlock()
	if ctx != nil {
		return ctx
	}
	if s.host != nil {
		if hctx := s.host.RunContext(); hctx != nil {
			return hctx
		}
	}
	if fallback != nil {
		return fallback
	}
	return context.Background()
}

// Start records the lifecycle context and recovers any unfinished Lark captures from before a restart.
func (s *Service) Start(ctx context.Context) {
	if s == nil || s.host == nil {
		return
	}
	if ctx == nil {
		ctx = s.host.RunContext()
	}
	if ctx == nil {
		ctx = context.Background()
	}
	s.startOnce.Do(func() {
		s.mu.Lock()
		s.runCtx = ctx
		s.mu.Unlock()
		s.ensureMinutesHandler(s.host.Capture())
		var steps restoreSteps
		if !s.settingsKnown() {
			// The bot's settings cannot be read yet: whether joining is on is not known, so what was kept is neither
			// revived nor dropped until they can be.
			s.logf("meetingbot: the bot's settings cannot be read yet; the kept joins are restored once they can")
		} else if s.restore(ctx, &steps) {
			return
		}
		s.wg.Add(1)
		go func() {
			defer s.wg.Done()
			s.restoreLater(ctx, &steps)
		}()
	})
}

// settingsKnown reports whether the host has read the bot's settings (a host that cannot say always has).
func (s *Service) settingsKnown() bool {
	k, ok := s.host.(meetingsSettingsHost)
	return !ok || k.MeetingsSettingsKnown()
}

const (
	// settingsPoll is how often Start asks again whether the bot's settings can be read.
	settingsPoll = time.Second
	// restoreRetryMax is the longest Start waits before reading again what a restore could not read; the wait starts
	// at settingsPoll and doubles.
	restoreRetryMax = 30 * time.Second
)

// restoreLater restores once the bot's settings can be read (asking again every settingsPoll) and what was kept can be
// read (asking again, after a read failed, at a wait that doubles up to restoreRetryMax). Until then the provider
// cannot tell (restored), so the meetings layer neither lets a booking go nor hands one over.
func (s *Service) restoreLater(ctx context.Context, steps *restoreSteps) {
	wait := settingsPoll
	for {
		t := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			t.Stop()
			return
		case <-t.C:
		case <-s.readAgain: // a join is waiting for it (WaitRestored)
			t.Stop()
		}
		if !s.settingsKnown() {
			continue
		}
		if s.restore(ctx, steps) {
			return
		}
		wait = min(2*wait, restoreRetryMax)
	}
}

// restoreSteps is what a restore has read so far: one that failed reads only what it could not, again.
type restoreSteps struct {
	kept     bool // the kept joins were read (or, joining off, dropped)
	captures bool // the captures that were going on were listed (and resumed)
}

// restore brings back what was kept before a restart, by whether the bot may join meetings now: the joins that waited
// wait again (or, off, are dropped for good), the captures that were going on resume, then the meetings layer may ask.
// It answers whether all of it was read; until then the meetings layer is told nothing is known (restored), never that
// a wait is gone because its record could not be read.
func (s *Service) restore(ctx context.Context, steps *restoreSteps) bool {
	on := s.joinsOn()
	if on && s.currentOwner() == "" {
		// Paired with joining on, the bot not connected yet (its client cannot be had): whose the kept joins are, and
		// the meetings it was in, cannot be told. Nothing is dropped, revived or resumed until it is.
		return false
	}
	if !steps.kept {
		if on {
			steps.kept = s.loadWaiting(ctx) // the joins that waited for their meeting before a restart wait again
		} else {
			s.dropKept(ctx) // the feature is off (or no owner): kept joins are not revived later
			steps.kept = true
		}
	}
	if !steps.kept {
		// The meetings the bot was in resume only once the kept joins are read: a password meeting's password is
		// among them, and one resumed without it is refused and lost.
		return false
	}
	if !steps.captures {
		steps.captures = s.recoverActive(ctx)
	}
	if !steps.captures {
		return false
	}
	if on {
		s.pruneJoined(ctx, s.host.Capture()) // passwords kept for meetings whose recording has ended
	}
	if s.restored.CompareAndSwap(false, true) {
		close(s.restoredCh)
	}
	return true
}

// WaitRestored waits until Start has restored what was kept before a restart (from then on the provider can tell), or
// ctx ends; whether it has. A restore waiting to read again what it could not read is asked to read now.
func (s *Service) WaitRestored(ctx context.Context) bool {
	if s == nil || s.host == nil {
		return false
	}
	if s.restored.Load() {
		return true
	}
	select {
	case s.readAgain <- struct{}{}:
	default:
	}
	select {
	case <-s.restoredCh:
		return true
	case <-ctx.Done():
		return false
	}
}

// OnInvite joins an accepted owner meeting invitation and runs its capture session until the meeting ends.
func (s *Service) OnInvite(ctx context.Context, inv larkmeetingwire.Invite) {
	if s == nil || s.host == nil {
		return
	}
	if !s.host.MeetingsEnabled() || s.host.IsMember() {
		return
	}
	_, ownerOpenID, _, _, ok := s.host.BotClient()
	if ok && ownerOpenID != "" && inv.InviterOpenID != "" && string(inv.InviterOpenID) != ownerOpenID {
		s.logf("meetingbot: ignoring invite from non-owner")
		return
	}
	if _, err := s.join(ctx, joinSpec{invite: inv}); err != nil && !errors.Is(err, errJoinedAlready) {
		s.logf("meetingbot: invite join meeting_no=%s: %v", larkmeetingwire.MeetingNoTail(inv.MeetingNo), err)
	}
}

// joinSpec is one join: an invite's (with its call_id) or the owner's pick of a meeting (byOwner: no call_id, its
// password, the paired owner as the one who asked, and the recording id a join that waited for its meeting already
// gave the owner).
type joinSpec struct {
	invite      larkmeetingwire.Invite
	byOwner     bool
	password    string
	recordingID string
	// keep is asked once Feishu let the bot in, before anything of the meeting is recorded or posted (an owner's pick:
	// joinsFor); false makes the bot leave at once and join answer errOwnerChanged.
	keep func() bool
}

var (
	// errRecordingUnavailable: the meeting's recording could not be kept (it expired or was stopped); the bot left.
	errRecordingUnavailable = errors.New("the meeting's recording is unavailable")
	// errJoinedAlready: the bot is in that meeting already (an invite or a pick before this one); join answers its
	// recording.
	errJoinedAlready = errors.New("already in this meeting")
	// errJoinUnavailable: the bot, the meetings feature or the recording capture is not there to join with.
	errJoinUnavailable = errors.New("meeting joins are unavailable")
)

// join joins one meeting and starts its capture session: the body an invite (OnInvite) and the owner's pick
// (JoinByNumber, meeting_join.go) share, with the same per-meeting dedup (a slot by meeting number and meeting id taken
// before the join, so two at once collapse into one session). It answers the session's recording id once the session
// runs; with errJoinedAlready, the recording of the session already in that meeting; else the join's error (a
// *botcard.APIError from bots/join, whose code the caller reads as its call site means it).
func (s *Service) join(ctx context.Context, spec joinSpec) (string, error) {
	client, ownerOpenID, ownerChatID, hostBotOpenID, ok := s.host.BotClient()
	if !ok || client == nil {
		return "", errJoinUnavailable
	}
	inv := spec.invite
	meetingNo := strings.TrimSpace(inv.MeetingNo)
	if meetingNo == "" {
		return "", errors.New("no meeting number")
	}
	capPort := s.host.Capture()
	if capPort == nil {
		return "", errJoinUnavailable
	}
	s.ensureMinutesHandler(capPort)

	runCtx := s.baseContext(ctx)
	if err := runCtx.Err(); err != nil {
		return "", err
	}

	// Reserve a slot by meeting_no (and invite meeting_id when present) before the join so duplicate concurrent
	// invites and picks collapse into one session.
	placeholder := newSession(s, client, capPort, meetingNo, strings.TrimSpace(string(inv.MeetingID)), strings.TrimSpace(inv.Topic))
	if spec.recordingID != "" {
		placeholder.recordingID = spec.recordingID
		placeholder.keepRecordingID = true
	}
	placeholder.forOwner(cardTo(ownerOpenID, ownerChatID), spec.keep) // what is told of it goes to this owner only
	if !s.reserveSlot(placeholder) {
		return s.activeRecordingID(strings.TrimSpace(string(inv.MeetingID)), meetingNo), errJoinedAlready
	}

	joinCtx, cancelJoin := context.WithTimeout(runCtx, meetingCallTimeout)
	var liveMeetingID string
	var err error
	switch nc, isNumberClient := client.(numberJoinClient); {
	case spec.byOwner && isNumberClient:
		liveMeetingID, err = nc.BotJoinByNumber(joinCtx, meetingNo, spec.password)
	case spec.byOwner:
		err = errNoNumberJoin // never the invite's join for a pick: it would retry 121005 and drop the password
	default:
		liveMeetingID, err = client.BotJoin(joinCtx, meetingNo, string(inv.CallID))
	}
	cancelJoin()
	if err != nil {
		s.releaseSlot(placeholder)
		return "", err
	}
	liveMeetingID = strings.TrimSpace(liveMeetingID)
	if !s.bindMeetingID(placeholder, liveMeetingID) {
		s.releaseSlot(placeholder)
		return s.activeRecordingID(liveMeetingID, ""), errJoinedAlready
	}
	if spec.keep != nil && !spec.keep() {
		// Whoever it joined for no longer wants it there (joining was switched off, or on again, or the owner changed
		// while Feishu was asked): it leaves before its recording begins or any card is posted. Asked again before each
		// of those (launchSession) and the line in the meeting, as the calls between take time. The slot goes once
		// it left (as leaveRevoked): until then the bot still holds that meeting.
		s.leaveBestEffort(runCtx, client, liveMeetingID)
		s.releaseSlot(placeholder)
		return "", errOwnerChanged
	}

	botOpenID := s.resolveBotOpenID(runCtx, client, hostBotOpenID, string(inv.BotOpenID))
	actives, err := capPort.ActiveCaptures(runCtx, recordingwire.CaptureKindLark)
	if err != nil {
		// Whether the meeting's recording goes on, and whose it is, cannot be told: the bot leaves rather than take it
		// for a new one (its recording may be another owner's). Asked again, it joins afresh.
		s.logf("meetingbot: reading the recordings going on failed meeting_id=%s: %v; leaving", liveMeetingID, err)
		s.leaveBestEffort(runCtx, client, liveMeetingID)
		s.releaseSlot(placeholder)
		return "", fmt.Errorf("reading the recordings going on: %w", err)
	}
	var existing *recordingwire.ActiveCapture
	// The meeting's recording that is still open: the one its meeting id names, or one a join that waited gave its own
	// id (its capture says the meeting).
	meetingRec := RecordingID(liveMeetingID)
	for i := range actives {
		if string(actives[i].ID) == meetingRec || strings.TrimSpace(string(actives[i].Capture.MeetingID)) == liveMeetingID {
			ac := actives[i]
			existing = &ac
			break
		}
	}
	if spec.byOwner {
		inv.MeetingID = larkmeetingwire.MeetingID(liveMeetingID)
		inv.InviterOpenID = larkmeetingwire.OpenID(ownerOpenID)
		inv.InviterName = s.ownerName(runCtx, client, ownerOpenID)
	}
	if err := s.launchSession(runCtx, placeholder, inv, botOpenID, existing, spec.keep); err != nil {
		return "", err
	}
	if spec.byOwner {
		if spec.keep != nil && !spec.keep() {
			// Revoked once its recording began: it ends as it is (a card posted says so; none is posted now), nothing
			// is said in the meeting.
			placeholder.requestEnd("owner_stop")
			return "", errOwnerChanged
		}
		placeholder.letIn()
		// Nobody invited the bot from inside: it says in the meeting chat whose assistant it is (meeting_join.go).
		s.wg.Add(1)
		go func() {
			defer s.wg.Done()
			s.announce(runCtx, client, liveMeetingID, inv.InviterName, spec.keep)
		}()
		// The meeting is the owner's for good: its capture keeps whom it is for now, not only at the next upload.
		if _, err := placeholder.uploadState(runCtx, false); err != nil {
			s.logf("meetingbot: keeping whom the recording is for failed meeting_id=%s: %v", liveMeetingID, err)
		}
	}
	placeholder.mu.Lock()
	recID := placeholder.recordingID
	placeholder.mu.Unlock()
	return recID, nil
}

// activeRecordingID is the recording of the session in the meeting meetingID or meetingNo names ("" when none).
func (s *Service) activeRecordingID(meetingID, meetingNo string) string {
	sess := s.findSession(meetingID, meetingNo)
	if sess == nil {
		return ""
	}
	sess.mu.Lock()
	defer sess.mu.Unlock()
	return sess.recordingID
}

// OnEnded signals an active session that Feishu delivered vc.bot.meeting_ended_v1.
func (s *Service) OnEnded(_ context.Context, ended larkmeetingwire.Ended) {
	if s == nil {
		return
	}
	sess := s.findSession(strings.TrimSpace(string(ended.MeetingID)), strings.TrimSpace(ended.MeetingNo))
	if sess == nil {
		return
	}
	sess.requestEnd("meeting_ended_event")
}

func (s *Service) reserveSlot(sess *session) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if sess.meetingNo != "" {
		if existing, ok := s.byMeetingNo[sess.meetingNo]; ok {
			existing.setTopicIfEmpty(sess.topic)
			return false
		}
	}
	if sess.meetingID != "" {
		if existing, ok := s.byMeetingID[sess.meetingID]; ok {
			existing.setTopicIfEmpty(sess.topic)
			return false
		}
	}
	if sess.meetingNo != "" {
		s.byMeetingNo[sess.meetingNo] = sess
	}
	if sess.meetingID != "" {
		s.byMeetingID[sess.meetingID] = sess
	}
	return true
}

func (s *Service) bindMeetingID(sess *session, liveMeetingID string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if liveMeetingID == "" {
		return false
	}
	if existing, ok := s.byMeetingID[liveMeetingID]; ok && existing != sess {
		return false
	}
	if sess.meetingID != "" && sess.meetingID != liveMeetingID {
		if s.byMeetingID[sess.meetingID] == sess {
			delete(s.byMeetingID, sess.meetingID)
		}
	}
	sess.mu.Lock()
	sess.meetingID = liveMeetingID
	if !sess.keepRecordingID {
		sess.recordingID = RecordingID(liveMeetingID)
	}
	sess.mu.Unlock()
	s.byMeetingID[liveMeetingID] = sess
	return true
}

func (s *Service) releaseSlot(sess *session) {
	s.mu.Lock()
	defer s.mu.Unlock()
	sess.mu.Lock()
	mno, mid := sess.meetingNo, sess.meetingID
	sess.mu.Unlock()
	if mno != "" && s.byMeetingNo[mno] == sess {
		delete(s.byMeetingNo, mno)
	}
	if mid != "" && s.byMeetingID[mid] == sess {
		delete(s.byMeetingID, mid)
	}
}

func (s *Service) findSession(meetingID, meetingNo string) *session {
	s.mu.Lock()
	defer s.mu.Unlock()
	if meetingID != "" {
		if sess, ok := s.byMeetingID[meetingID]; ok {
			return sess
		}
	}
	if meetingNo != "" {
		if sess, ok := s.byMeetingNo[meetingNo]; ok {
			return sess
		}
	}
	return nil
}

func (s *Service) resolveBotOpenID(ctx context.Context, client meetingClient, candidates ...string) string {
	for _, c := range candidates {
		if id := strings.TrimSpace(c); id != "" {
			s.mu.Lock()
			s.cachedBotID = id
			s.mu.Unlock()
			return id
		}
	}
	s.mu.Lock()
	cached := s.cachedBotID
	s.mu.Unlock()
	if cached != "" {
		return cached
	}
	infoCtx, cancel := context.WithTimeout(ctx, meetingCallTimeout)
	defer cancel()
	info, err := client.BotInfo(infoCtx)
	if err != nil {
		s.logf("meetingbot: BotInfo failed (self-echo filter inactive until known): %v", err)
		return ""
	}
	id := strings.TrimSpace(info.OpenID)
	name := strings.TrimSpace(info.Name)
	if id != "" || name != "" {
		s.mu.Lock()
		if id != "" {
			s.cachedBotID = id
		}
		if name != "" {
			s.cachedBotName = name
		}
		s.mu.Unlock()
	}
	return id
}

var (
	botDisplayNameTimeout = 2 * time.Second
	botDisplayNameNegTTL  = 5 * time.Minute
)

// resolveBotDisplayName returns the Feishu bot's configured display name from BotInfo, cached on Service
// so continuous voice calls can recognize when participants address the bot by its Feishu display name.
// Uses a short timeout and negative cache so slow or failing BotInfo calls never stall voice connects.
func (s *Service) resolveBotDisplayName(ctx context.Context, client meetingClient) string {
	now := s.clock()
	s.mu.Lock()
	cached := s.cachedBotName
	negUntil := s.botNameFailedUntil
	s.mu.Unlock()
	if cached != "" || client == nil || (!negUntil.IsZero() && now.Before(negUntil)) {
		return cached
	}
	infoCtx, cancel := context.WithTimeout(ctx, botDisplayNameTimeout)
	defer cancel()
	info, err := client.BotInfo(infoCtx)
	if err != nil {
		failedUntil := s.clock().Add(botDisplayNameNegTTL)
		s.mu.Lock()
		s.botNameFailedUntil = failedUntil
		s.mu.Unlock()
		return ""
	}
	id := strings.TrimSpace(info.OpenID)
	name := strings.TrimSpace(info.Name)
	var failedUntil time.Time
	if name == "" {
		failedUntil = s.clock().Add(botDisplayNameNegTTL)
	}
	s.mu.Lock()
	if id != "" && s.cachedBotID == "" {
		s.cachedBotID = id
	}
	if name != "" {
		s.cachedBotName = name
		s.botNameFailedUntil = time.Time{}
	} else {
		s.botNameFailedUntil = failedUntil
	}
	s.mu.Unlock()
	return name
}

func (s *Service) resolveMeetingPreferences(ctx context.Context) (transcription, attendance string) {
	prefTr, prefAtt := "", ""
	if s.host != nil {
		prefTr, prefAtt = s.host.MeetingPreferences(ctx)
	}
	switch strings.ToLower(strings.TrimSpace(prefTr)) {
	case recordingwire.TranscriptionDevice:
		transcription = recordingwire.TranscriptionDevice
	default:
		if s.host != nil && s.host.HasMeetingAudio(string(recordingwire.CaptureKindLark)) {
			transcription = recordingwire.TranscriptionHub
		} else {
			transcription = recordingwire.TranscriptionDevice
		}
	}
	switch strings.ToLower(strings.TrimSpace(prefAtt)) {
	case recordingwire.AttendanceOff, recordingwire.AttendanceNotes,
		recordingwire.AttendanceListener, recordingwire.AttendanceParticipant:
		attendance = strings.ToLower(strings.TrimSpace(prefAtt))
	default:
		attendance = recordingwire.AttendanceListener
	}
	return transcription, attendance
}

// launchSession starts the capture session of the meeting the bot is in: its recording, the owner's card and the
// session's loop. keep (an owner's pick: joinsFor; nil for an invite or a recovery) is asked again right before the
// recording begins and right before the owner's card is posted: false makes the bot leave at once (a recording begun
// is completed as it is, no card posted) and launchSession answer errOwnerChanged.
func (s *Service) launchSession(
	runCtx context.Context,
	sess *session,
	inv larkmeetingwire.Invite,
	botOpenID string,
	existing *recordingwire.ActiveCapture,
	keep func() bool,
) error {
	now := s.clock().UTC()
	transcription, attendance := s.resolveMeetingPreferences(runCtx)

	sess.mu.Lock()
	sess.botOpenID = botOpenID
	sess.sessionOpenedAt = now
	sess.lastSpeechAt = now
	sess.lastStatusCheck = now
	if existing != nil {
		sess.seedFromActiveLocked(*existing, botOpenID, transcription, attendance)
	} else {
		sess.startedAt = now
		sess.joinedAt = now
		sess.transcription = transcription
		sess.attendance = attendance
		sess.clock = newCaptionClock(now)
	}
	if inv.InviterName != "" && (botOpenID == "" || string(inv.InviterOpenID) != botOpenID) {
		sess.addAttendeeLocked(inv.InviterName)
	}
	meetingID := sess.meetingID
	sess.mu.Unlock()

	// Best-effort initial meeting metadata (topic + participants).
	metaCtx, cancelMeta := context.WithTimeout(runCtx, meetingCallTimeout)
	if info, err := sess.client.MeetingGet(metaCtx, meetingID); err == nil {
		sess.applyMeetingInfo(info)
		if info.Status.IsEnded() {
			sess.requestEnd("meeting_status_ended")
		}
	} else if isTerminalMeetingError(err) {
		sess.requestEnd(terminalEndReason(err))
	}
	cancelMeta()

	if keep != nil && !keep() {
		s.leaveRevoked(runCtx, sess, meetingID, false)
		return errOwnerChanged
	}
	// Initial recording upload establishes transcription mode (falling back to device if hub is not ready),
	// room attendance, calendar metadata, device="lark", and capture metadata.
	put, err := sess.uploadState(runCtx, false)
	if err != nil {
		s.logf("meetingbot: initial recording upload failed meeting_id=%s: %v", meetingID, err)
		s.leaveBestEffort(runCtx, sess.client, meetingID)
		s.releaseSlot(sess)
		return fmt.Errorf("initial recording upload: %w", err)
	}
	if put.Status == recordingwire.RecordingExpired || put.Stopped {
		s.logf("meetingbot: recording %s unavailable after initial upload (status=%s stopped=%v); leaving", sess.recordingID, put.Status, put.Stopped)
		s.leaveBestEffort(runCtx, sess.client, meetingID)
		s.releaseSlot(sess)
		return errRecordingUnavailable
	}

	sess.mu.Lock()
	if put.Transcription != "" {
		sess.transcription = put.Transcription
	}
	effectiveTranscription := sess.transcription
	effectiveAttendance := sess.attendance
	recID := sess.recordingID
	sess.mu.Unlock()

	// Seed already-persisted artifacts and live log cursor on restart recovery / re-invite so
	// replayed events do not duplicate or unnecessarily re-fetch shared documents or live lines.
	if existing != nil {
		artCtx, cancelArt := context.WithTimeout(runCtx, meetingCallTimeout)
		if arts, err := sess.capture.Artifacts(artCtx, recID); err == nil && len(arts) > 0 {
			sess.mu.Lock()
			sess.seedArtifactsLocked(arts)
			sess.mu.Unlock()
		}
		if snap, err := sess.capture.LiveSnapshot(artCtx, recID); err == nil {
			sess.mu.Lock()
			sess.liveNext = snap.LiveLinesCount
			if sess.cardMessageID == "" && snap.CardMessageID != "" {
				sess.cardMessageID = string(snap.CardMessageID)
			}
			if sess.cardChatID == "" && snap.CardChatID != "" {
				sess.cardChatID = string(snap.CardChatID)
			}
			sess.mu.Unlock()
		}
		cancelArt()
	}

	if keep != nil && !keep() {
		s.leaveRevoked(runCtx, sess, meetingID, true)
		return errOwnerChanged
	}
	// Send the owner's live meeting card on join (or refresh the persisted card on restart recovery).
	// Best-effort: failures are logged and retried by the background card loop without blocking capture.
	_, _ = sess.syncLiveCard(runCtx, larkmeetingwire.MeetingCardRecording)

	if effectiveTranscription == recordingwire.TranscriptionHub {
		if err := sess.openFeed(runCtx, recID, effectiveAttendance); err != nil {
			if errors.Is(err, recordingwire.ErrRecordingStopped) {
				s.logf("meetingbot: recording %s stopped before feed opened; leaving", recID)
				s.leaveBestEffort(runCtx, sess.client, meetingID)
				s.releaseSlot(sess)
				return errRecordingUnavailable
			}
			if !errors.Is(err, recordingwire.ErrNotHub) {
				s.logf("meetingbot: open capture feed failed recording=%s: %v", recID, err)
			}
		}
	}

	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		defer s.releaseSlot(sess)
		sess.run(runCtx)
		if runCtx.Err() == nil {
			s.forgetJoined(runCtx, recID) // the meeting's recording ended: its kept password goes (a stop detaches instead)
		}
	}()
	return nil
}

// leaveRevoked makes the bot leave the meeting it is launching a session in for someone who no longer wants it there
// (launchSession's keep): the slot is let go, and a recording begun already (begun) is completed as it is, without any
// card.
func (s *Service) leaveRevoked(ctx context.Context, sess *session, meetingID string, begun bool) {
	s.logf("meetingbot: joining was switched off or the owner changed while the session was launched meeting_id=%s; leaving", meetingID)
	if begun {
		doneCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), meetingCallTimeout)
		if _, err := sess.uploadState(doneCtx, true); err != nil {
			s.logf("meetingbot: completing the recording of meeting_id=%s after leaving: %v", meetingID, err)
		}
		cancel()
	}
	s.leaveBestEffort(ctx, sess.client, meetingID)
	s.releaseSlot(sess)
}

// joiningByRecordingID reports whether Feishu is being asked to let the bot in for a join that took recording id
// (its slot taken by meeting number, its meeting not known yet): the join holds the bot (feishuProvider.Holds).
func (s *Service) joiningByRecordingID(recordingID string) bool {
	id := strings.ToLower(strings.TrimSpace(recordingID))
	if id == "" {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, sess := range s.byMeetingNo {
		sess.mu.Lock()
		match := strings.EqualFold(sess.recordingID, id)
		sess.mu.Unlock()
		if match {
			return true
		}
	}
	return false
}

// recoverActive resumes or wraps up any unfinished Lark meeting captures persisted before a restart. It answers false
// when they could not be listed (Start lists them again), true when they were or there is nothing to resume.
func (s *Service) recoverActive(ctx context.Context) bool {
	if !s.host.MeetingsEnabled() || s.host.IsMember() {
		return true
	}
	capPort := s.host.Capture()
	if capPort == nil {
		return true
	}
	client, _, _, hostBotOpenID, ok := s.host.BotClient()
	if !ok || client == nil {
		return false // paired with joining on, the bot not connected yet: resumed once it is
	}
	actives, err := capPort.ActiveCaptures(ctx, recordingwire.CaptureKindLark)
	if err != nil {
		s.logf("meetingbot: list active captures for recovery failed: %v (listed again shortly)", err)
		return false
	}
	for _, ac := range actives {
		if ctx.Err() != nil {
			return false
		}
		s.recoverOne(ctx, client, capPort, hostBotOpenID, ac)
	}
	return true
}

func (s *Service) recoverOne(
	ctx context.Context,
	client meetingClient,
	capPort recordingwire.Capture,
	hostBotOpenID string,
	ac recordingwire.ActiveCapture,
) {
	meetingID := strings.TrimSpace(string(ac.Capture.MeetingID))
	meetingNo := strings.TrimSpace(ac.Capture.MeetingNo)
	if meetingID == "" {
		return
	}
	if s.findSession(meetingID, meetingNo) != nil {
		return
	}

	checkCtx, cancelCheck := context.WithTimeout(ctx, meetingCallTimeout)
	info, infoErr := client.MeetingGet(checkCtx, meetingID)
	cancelCheck()
	if infoErr == nil {
		if meetingNo == "" && info.MeetingNo != "" {
			meetingNo = strings.TrimSpace(info.MeetingNo)
		}
		if info.Status.IsEnded() {
			s.finalizeRecoveredEnded(ctx, client, capPort, ac, info)
			return
		}
	} else if isTerminalMeetingError(infoErr) {
		s.finalizeRecoveredEnded(ctx, client, capPort, ac, info)
		return
	}

	_, _, maxDur := s.autoLeaveTimeouts()
	if maxDur > 0 && !ac.StartedAt.IsZero() && s.clock().UTC().Sub(ac.StartedAt) >= maxDur {
		s.logf("meetingbot: finalizing recovered meeting_id=%s past max duration (%s)", meetingID, maxDur)
		s.finalizeRecoveredEnded(ctx, client, capPort, ac, info)
		return
	}

	if meetingNo == "" {
		s.logf("meetingbot: cannot recover meeting_id=%s without meeting_no", meetingID)
		return
	}

	topic := ac.Title
	if topic == "" && ac.Calendar != nil {
		topic = ac.Calendar.Title
	}
	if topic == "" && infoErr == nil {
		topic = info.Topic
	}

	sess := newSession(s, client, capPort, meetingNo, meetingID, topic)
	sess.recordingID = string(ac.ID)
	// Whom the meeting was recorded for, as its capture keeps it, never the owner paired as it resumes: another owner
	// (or one not known) is told nothing of it (toOwner).
	sess.forOwner(string(ac.Capture.Owner), nil)
	if !s.reserveSlot(sess) {
		return
	}

	joinCtx, cancelJoin := context.WithTimeout(ctx, meetingCallTimeout)
	var liveMeetingID string
	var err error
	if pw := s.joinedPassword(string(ac.ID)); pw != "" {
		// A meeting the owner picked that has a password: joined again with it (the invite's join has none to give).
		if nc, ok := client.(numberJoinClient); ok {
			liveMeetingID, err = nc.BotJoinByNumber(joinCtx, meetingNo, pw)
		} else {
			err = errNoNumberJoin
		}
	} else {
		liveMeetingID, err = client.BotJoin(joinCtx, meetingNo, "")
	}
	cancelJoin()
	if err != nil {
		s.releaseSlot(sess)
		if isEndedJoinError(err) {
			s.finalizeRecoveredEnded(ctx, client, capPort, ac, info)
			return
		}
		s.logf("meetingbot: recovery join failed meeting_id=%s meeting_no=%s: %v", meetingID, larkmeetingwire.MeetingNoTail(meetingNo), err)
		return
	}
	if liveMeetingID = strings.TrimSpace(liveMeetingID); liveMeetingID != "" && liveMeetingID != meetingID {
		// Preserve the original recording ID when recovering an existing capture, while updating live meeting_id.
		s.mu.Lock()
		if s.byMeetingID[meetingID] == sess {
			delete(s.byMeetingID, meetingID)
		}
		sess.mu.Lock()
		sess.meetingID = liveMeetingID
		sess.mu.Unlock()
		s.byMeetingID[liveMeetingID] = sess
		s.mu.Unlock()
	}

	botOpenID := s.resolveBotOpenID(ctx, client, string(ac.Capture.BotOpenID), hostBotOpenID)
	acCopy := ac
	_ = s.launchSession(ctx, sess, larkmeetingwire.Invite{MeetingNo: meetingNo, MeetingID: larkmeetingwire.MeetingID(meetingID), Topic: topic}, botOpenID, &acCopy, nil) // it logs its failure
}

func (s *Service) finalizeRecoveredEnded(
	ctx context.Context,
	client meetingClient,
	capPort recordingwire.Capture,
	ac recordingwire.ActiveCapture,
	info larkmeetingwire.MeetingInfo,
) {
	wrapCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), wrapUpTimeout)
	defer cancel()

	endedAt := s.clock().UTC()
	duration := ac.Duration
	if !ac.StartedAt.IsZero() {
		if elapsed := endedAt.Sub(ac.StartedAt).Seconds(); elapsed > duration {
			duration = roundMillis(elapsed)
		}
	}
	for _, seg := range ac.Segments {
		if seg.End > duration {
			duration = seg.End
		}
	}

	cal := ac.Calendar
	participants := slices.Clone(ac.Capture.Participants)
	if info.Topic != "" || len(info.Participants) > 0 {
		var cp recordingwire.RecordingCalendar
		if cal != nil {
			cp = *cal
			cp.Attendees = append([]string(nil), cal.Attendees...)
		}
		if cp.Title == "" {
			cp.Title = info.Topic
		}
		// A meeting room is a place, not an attendee; who joined are the participants (#28751). Names compare on one
		// line, as the session stores them.
		var rooms []string
		bot := strings.TrimSpace(string(ac.Capture.BotOpenID))
		for _, p := range info.Participants {
			name := strings.Join(strings.Fields(p.UserName), " ")
			if name == "" || (bot != "" && strings.TrimSpace(string(p.OpenID)) == bot) {
				continue
			}
			if p.UserType == larkmeetingwire.ParticipantUserRoom {
				rooms = append(rooms, name)
				continue
			}
			if !containsString(cp.Attendees, name) {
				cp.Attendees = append(cp.Attendees, name)
			}
			if joinedMeeting(p) && !containsString(participants, name) {
				participants = append(participants, name)
			}
		}
		isRoom := func(n string) bool { return containsString(rooms, strings.Join(strings.Fields(n), " ")) }
		cp.Attendees = slices.DeleteFunc(cp.Attendees, isRoom)
		participants = slices.DeleteFunc(participants, isRoom)
		cal = nil // a calendar left with nothing but a room says nothing
		if cp.Title != "" || len(cp.Attendees) > 0 {
			cal = &cp
		}
	}

	segs := ac.Segments
	if segs == nil {
		segs = []kbwire.RecordingSegment{}
	}
	title := ac.Title
	if title == "" && cal != nil {
		title = cal.Title
	}
	attendance := ac.Attendance
	if attendance == "" {
		attendance = recordingwire.AttendanceListener
	}
	capCopy := ac.Capture
	capCopy.Participants = participants
	u := recordingwire.RecordingUpload{
		Revision:      ac.Revision + 1,
		StartedAt:     ac.StartedAt,
		EndedAt:       &endedAt,
		Duration:      duration,
		Language:      ac.Language,
		Device:        recordingwire.DeviceLark,
		Title:         title,
		Segments:      segs,
		Complete:      true,
		Kind:          recordingwire.RecordingMeeting,
		Calendar:      cal,
		Transcription: ac.Transcription,
		Capture:       &capCopy,
	}
	u.SetRoom(attendance)
	if put, err := capPort.Put(wrapCtx, string(ac.ID), u); err != nil {
		s.logf("meetingbot: finalize recovered recording %s failed: %v", ac.ID, err)
	} else if put.Status == recordingwire.RecordingStale && put.Revision >= u.Revision {
		u.Revision = put.Revision + 1
		if _, err := capPort.Put(wrapCtx, string(ac.ID), u); err != nil {
			s.logf("meetingbot: finalize recovered recording %s retry failed: %v", ac.ID, err)
		}
	}
	var attendees []string
	if cal != nil {
		attendees = cal.Attendees
	}
	hasSpeech := len(segs) > 0 || ac.Transcription == recordingwire.TranscriptionHub
	s.updateRecoveredEndedCard(wrapCtx, capPort, ac, title, attendees, endedAt, duration, hasSpeech)
	s.leaveBestEffort(wrapCtx, client, string(ac.Capture.MeetingID))
	s.forgetJoined(wrapCtx, string(ac.ID))
}

func (s *Service) leaveBestEffort(ctx context.Context, client meetingClient, meetingID string) {
	if client == nil || strings.TrimSpace(meetingID) == "" {
		return
	}
	leaveCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), meetingCallTimeout)
	defer cancel()
	if err := client.BotLeave(leaveCtx, meetingID); err != nil {
		s.logf("meetingbot: leave failed meeting_id=%s: %v", meetingID, err)
	}
}

func isEndedJoinError(err error) bool {
	return isTerminalMeetingError(err)
}

// isTerminalMeetingError reports whether an error from Feishu's meeting APIs (BotEvents, MeetingGet,
// BotJoin) indicates the meeting has ended, no longer exists, or the bot is no longer in the meeting.
// Network, timeout, cancellation, rate-limit, token, and permission errors always return false.
func isTerminalMeetingError(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, larkmeetingwire.ErrMeetingEnded) {
		return true
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return false
	}
	var netErr net.Error
	if errors.As(err, &netErr) {
		return false
	}
	var urlErr *url.Error
	if errors.As(err, &urlErr) {
		return false
	}
	rawMsg := err.Error()
	var apiErr *botcard.APIError
	if errors.As(err, &apiErr) {
		rawMsg = apiErr.Msg
	}
	lower := strings.ToLower(rawMsg)
	isAuthOrThrottleMsg := strings.Contains(lower, "permission") ||
		strings.Contains(lower, "forbidden") ||
		strings.Contains(lower, "scope") ||
		strings.Contains(lower, "rate limit") ||
		strings.Contains(lower, "too many requests")

	if code := botcard.ErrorCode(err); code != 0 {
		switch {
		case botcard.TokenGone(code):
			return false
		case code == 99991672 || code == 99991676 || code == 99991679 || code == 99991401 || code == 99991400 || code == 230429:
			return false
		case code == 20001 || code == 121104:
			return true
		case code == 121005 || code == 131006:
			return !isAuthOrThrottleMsg
		}
	}
	if isAuthOrThrottleMsg {
		return false
	}
	if larkmeetingwire.IsMeetingEndedMessage(rawMsg) {
		return true
	}
	return strings.Contains(lower, "meeting ended") ||
		strings.Contains(lower, "meeting is ended") ||
		strings.Contains(lower, "meeting not exist") ||
		strings.Contains(lower, "meeting does not exist") ||
		strings.Contains(lower, "meeting not found") ||
		strings.Contains(lower, "not in meeting") ||
		strings.Contains(lower, "not in the meeting") ||
		strings.Contains(lower, "not a participant") ||
		strings.Contains(lower, "not participant") ||
		strings.Contains(lower, "removed from meeting") ||
		strings.Contains(lower, "removed from the meeting") ||
		(strings.Contains(lower, "kicked") && (strings.Contains(lower, "meeting") || strings.Contains(lower, "bot"))) ||
		strings.Contains(rawMsg, "会议不存在") || // i18n-ignore: third-party Feishu error text
		strings.Contains(rawMsg, "不在会议中") || // i18n-ignore: third-party Feishu error text
		strings.Contains(rawMsg, "已离会") || // i18n-ignore: third-party Feishu error text
		strings.Contains(rawMsg, "被移出") // i18n-ignore: third-party Feishu error text
}

func terminalEndReason(err error) string {
	switch botcard.ErrorCode(err) {
	case 20001:
		return "events_20001"
	case 121104:
		return "bot_not_in_meeting"
	case 131006, 121005:
		return "meeting_not_found"
	}
	if errors.Is(err, larkmeetingwire.ErrMeetingEnded) {
		return "events_20001"
	}
	return "meeting_terminal_error"
}

func containsString(list []string, target string) bool {
	for _, s := range list {
		if s == target {
			return true
		}
	}
	return false
}

func (s *Service) sessionByRecordingID(recordingID string) *session {
	id := strings.ToLower(strings.TrimSpace(recordingID))
	if id == "" {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, sess := range s.byMeetingID {
		if strings.EqualFold(sess.recordingID, id) {
			return sess
		}
	}
	return nil
}

// SetAttendance switches an active meeting session between participant and listener from a Feishu card button,
// immediately updating the full-duplex voice session, recording timeline, meeting.json, and returning the updated card.
func (s *Service) SetAttendance(ctx context.Context, recordingID, attendance string) (*botcard.CardResponse, error) {
	if s == nil || s.host == nil || !s.host.MeetingsEnabled() || s.host.IsMember() {
		return nil, nil
	}
	lang := s.userLang()
	target := strings.ToLower(strings.TrimSpace(attendance))
	if target != recordingwire.AttendanceParticipant && target != recordingwire.AttendanceListener {
		return &botcard.CardResponse{
			Toast: &botcard.Toast{Type: "error", Content: i18n.T(lang, "botcard-meeting.toast_unavailable")},
		}, nil
	}
	sess := s.sessionByRecordingID(recordingID)
	ours := false
	if sess != nil {
		// Its meeting is the paired owner's (toOwner), else their press changes nothing of it: the card it answers
		// with would show it to them.
		_, ours = sess.asOwner()
	}
	if !ours || !sess.SupportsSpeak() {
		return &botcard.CardResponse{
			Toast: &botcard.Toast{Type: "error", Content: i18n.T(lang, "botcard-meeting.toast_unavailable")},
		}, nil
	}
	sess.setAttendance(target)
	if sess.capture != nil {
		if err := sess.capture.SetAttendance(ctx, sess.recordingID, target); err != nil {
			s.logf("meetingbot: persist attendance recording=%s role=%s failed: %v", sess.recordingID, target, err)
		}
	}
	data, kept := sess.buildLiveCardData(ctx, larkmeetingwire.MeetingCardRecording)
	if sess.ownedAsCaptured(kept.owner) {
		// The recording is another owner's than the session said: its card is not shown to the owner paired now.
		return &botcard.CardResponse{
			Toast: &botcard.Toast{Type: "error", Content: i18n.T(lang, "botcard-meeting.toast_unavailable")},
		}, nil
	}
	card := botcard.BuildMeetingCard(lang, data)
	rec := s.cardRec(sess.recordingID)
	rec.mu.Lock()
	rec.lastJSON = card.JSON()
	rec.mu.Unlock()

	toastKey := "botcard-meeting.toast_listener"
	if target == recordingwire.AttendanceParticipant {
		toastKey = "botcard-meeting.toast_participant"
	}
	return &botcard.CardResponse{
		Toast: &botcard.Toast{Type: "success", Content: i18n.T(lang, toastKey)},
		Card:  card.Raw(),
	}, nil
}
