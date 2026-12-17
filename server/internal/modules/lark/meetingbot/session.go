package meetingbot

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/extwire"
	"github.com/nwverse/persona/server/internal/kbwire"
	"github.com/nwverse/persona/server/internal/larkmeetingwire"
	"github.com/nwverse/persona/server/internal/recordingwire"
)

type captionEntry struct {
	sentenceID    string
	speaker       string
	speakerOpenID string
	text          string
	startTimeMs   int64
	endTimeMs     int64
	seenAt        time.Time
}

// session owns one active Feishu meeting's lifecycle, event polling, caption uploads, and wrap-up.
type session struct {
	// keepRecordingID: the recording id was given before the join (a join the owner picked that waited for its
	// meeting), so binding the live meeting id does not derive it from the meeting id.
	keepRecordingID bool

	svc     *Service
	client  meetingClient
	capture recordingwire.Capture

	mu            sync.Mutex
	recordingID   string
	meetingID     string
	meetingNo     string
	botOpenID     string
	topic         string
	startedAt     time.Time
	joinedAt      time.Time
	revision      int64
	transcription string
	attendance    string
	pageToken     string
	cardMessageID string
	cardChatID    string
	// owner is whom the meeting is recorded for (cardTo), fixed when the session is made: the owner paired when the bot
	// joined it, or the one its recording's capture keeps (a recovery, or a recording going on already; "" not known).
	// Everything told about the meeting goes to them only, and only while they are the owner paired (toOwner). The
	// capture keeps it once the meeting is theirs for good (admit nil: buildUploadLocked).
	owner string
	// admit is the keep of the pick that joined the meeting (joinsFor) until join let the bot in for good (letIn); nil
	// for an invite or a recovery. While it says false nothing about the meeting goes to the owner (toOwner).
	admit       func() bool
	attendees   []string
	attendeeSet map[string]struct{}
	// participants is who the platform says joined (MeetingCapture.Participants), rooms the names of the meeting
	// rooms in it: never attendees or participants (#28751).
	participants []string
	rooms        map[string]struct{}

	// Auto-leave tracking: wall-clock activity timestamps and live non-bot participant presence.
	sessionOpenedAt       time.Time
	lastSpeechAt          time.Time
	lastAudioAt           time.Time
	gotAnyAudio           bool
	gotHubLine            bool
	lastStatusCheck       time.Time
	aloneSince            time.Time
	presenceKnown         bool
	activeHumans          map[string]struct{}
	leftByEvent           map[string]time.Time
	knownJoinTime         map[string]int64
	seenParticipantEvents map[string]struct{}

	seedSegments     []kbwire.RecordingSegment
	captions         []captionEntry
	seenSentences    map[string]struct{}
	liveNext         int
	liveSent         int
	liveDisabled     bool
	chats            []larkmeetingwire.ChatItem
	seenChats        map[string]struct{}
	shares           []larkmeetingwire.ShareItem
	seenShares       map[string]struct{}
	fetchedArtifacts map[string]struct{}
	voiceArtifacts   []voiceMeetingArtifact
	voiceArtifactIdx map[recordingwire.ArtifactID]int

	clock *captionClock
	feed  recordingwire.CaptureFeed
	dirty bool

	audioSamples     int64
	audioHasPos      bool
	audioUplink      *audioUplink
	audioDownlinkTap func(pcm []byte)
	voiceContextSink func(raw []byte)
	onUplinkChange   func(canSpeak bool)
	// speakWhy is why the bot cannot speak in the meeting, while it says (#28501): Feishu refused its live audio.
	speakWhy recordingwire.SpeakUnavailable
	// realtime is which identity asks for the live audio (owner_identity.go); heard is the captions asked about while
	// the meeting runs on captions (captions_ask.go).
	realtime realtimeState
	heard    captionAsks

	audioCancel context.CancelFunc
	audioWG     sync.WaitGroup

	voiceMu        sync.Mutex
	voiceParentCtx context.Context
	voiceCancel    context.CancelFunc
	voiceDone      chan struct{}
	voiceStopping  bool
	voiceWG        sync.WaitGroup

	cardNotifyCh chan struct{}
	cardCancel   context.CancelFunc
	cardWG       sync.WaitGroup

	endCh   chan string
	endOnce sync.Once
}

func newSession(svc *Service, client meetingClient, capPort recordingwire.Capture, meetingNo, meetingID, topic string) *session {
	return &session{
		svc:                   svc,
		client:                client,
		capture:               capPort,
		recordingID:           RecordingID(meetingID),
		meetingID:             meetingID,
		meetingNo:             meetingNo,
		topic:                 topic,
		attendeeSet:           map[string]struct{}{},
		rooms:                 map[string]struct{}{},
		activeHumans:          map[string]struct{}{},
		leftByEvent:           map[string]time.Time{},
		knownJoinTime:         map[string]int64{},
		seenParticipantEvents: map[string]struct{}{},
		seenSentences:         map[string]struct{}{},
		seenChats:             map[string]struct{}{},
		seenShares:            map[string]struct{}{},
		fetchedArtifacts:      map[string]struct{}{},
		cardNotifyCh:          make(chan struct{}, 1),
		endCh:                 make(chan string, 1),
	}
}

// cardOwner is whom the session's meeting is recorded for, and the keep of the pick that joined it while it is let in
// (nil after).
func (sess *session) cardOwner() (string, func() bool) {
	sess.mu.Lock()
	defer sess.mu.Unlock()
	return sess.owner, sess.admit
}

// forOwner fixes whom the session is for when it is made: owner (cardTo), and the keep of the pick that joined it (nil
// none).
func (sess *session) forOwner(owner string, admit func() bool) {
	sess.mu.Lock()
	defer sess.mu.Unlock()
	sess.owner, sess.admit = owner, admit
}

// toOwner is the gate (Service.toOwner) for this session's meeting: its own owner, while the pick that joined it holds.
func (sess *session) toOwner() (meetingClient, string, string, bool) {
	owner, admit := sess.cardOwner()
	return sess.svc.toOwner(owner, admit)
}

// asOwner is whose authorization may be used for this session's meeting now (toOwner): the owner's open id, ok false
// when nobody's may.
func (sess *session) asOwner() (string, bool) {
	_, ownerOpenID, _, ok := sess.toOwner()
	return ownerOpenID, ok
}

// ownedBy reports whether the session's meeting is for owner (as its capture keeps it).
func (sess *session) ownedBy(owner recordingwire.CaptureOwnerID) bool {
	current, _ := sess.cardOwner()
	return owner != "" && string(owner) == current
}

// ownedAsCaptured makes whom the session's meeting is for the owner its capture keeps (kept: as an upload's answer or
// the live snapshot reads it; "" when it keeps none or did not say, which changes nothing) and reports whether the
// session was for someone else. The capture keeps its first owner for good, so a session going on with a recording
// begun for another owner (one its join could not see as going on) is that owner's from then on, never the one paired
// as the bot joined: nothing of it is told to anyone else.
func (sess *session) ownedAsCaptured(kept recordingwire.CaptureOwnerID) bool {
	if kept == "" {
		return false
	}
	sess.mu.Lock()
	changed := string(kept) != sess.owner
	if changed {
		sess.owner = string(kept)
	}
	recID := sess.recordingID
	sess.mu.Unlock()
	if changed {
		sess.svc.logf("meetingbot: recording %s was begun for another owner; it stays theirs", recID)
	}
	return changed
}

// capturedOwner is whom an upload's answer says its recording is for (its meeting.json's capture; "" when it says
// none).
func capturedOwner(put recordingwire.RecordingPut) recordingwire.CaptureOwnerID {
	if put.Meeting == nil || put.Meeting.Capture == nil {
		return ""
	}
	return put.Meeting.Capture.Owner
}

// letIn ends the pick's say over the session once join let the bot in for good: a meeting the bot is in stays until it
// ends, joining switched off since or not. From then on the capture keeps whom it is for (the next upload).
func (sess *session) letIn() {
	sess.mu.Lock()
	defer sess.mu.Unlock()
	sess.admit = nil
	sess.dirty = true
}

func (sess *session) seedFromActiveLocked(ac recordingwire.ActiveCapture, botOpenID, defaultTranscription, defaultAttendance string) {
	if ac.ID != "" {
		sess.recordingID = string(ac.ID)
	}
	sess.revision = ac.Revision
	if !ac.StartedAt.IsZero() {
		sess.startedAt = ac.StartedAt.UTC()
	} else {
		sess.startedAt = sess.svc.clock().UTC()
	}
	if !ac.Capture.JoinedAt.IsZero() {
		sess.joinedAt = ac.Capture.JoinedAt.UTC()
	} else {
		sess.joinedAt = sess.startedAt
	}
	sess.clock = newCaptionClock(sess.startedAt)
	if ac.Capture.PageToken != "" {
		sess.pageToken = ac.Capture.PageToken
	}
	for _, name := range ac.Capture.Participants {
		sess.addParticipantLocked(name)
	}
	if ac.Capture.CardMessageID != "" {
		sess.cardMessageID = string(ac.Capture.CardMessageID)
	}
	if ac.Capture.CardChatID != "" {
		sess.cardChatID = string(ac.Capture.CardChatID)
	}
	// The recording's own owner, fixed when it began (none kept: not known, and nothing is told about it); never the
	// one who joined it now.
	sess.owner = string(ac.Capture.Owner)
	if !ac.Capture.OwnerAskedAt.IsZero() && sess.recordingID != "" {
		sess.svc.owners.seed(sess.recordingID) // the owner got this meeting's card before (owner_identity.go)
	}
	if ac.Transcription != "" {
		sess.transcription = ac.Transcription
	} else {
		sess.transcription = defaultTranscription
	}
	if ac.Attendance != "" {
		sess.attendance = ac.Attendance
	} else {
		sess.attendance = defaultAttendance
	}
	if sess.topic == "" {
		sess.topic = strings.TrimSpace(ac.Title)
	}
	if ac.Calendar != nil {
		if sess.topic == "" {
			sess.topic = strings.TrimSpace(ac.Calendar.Title)
		}
		for _, name := range ac.Calendar.Attendees {
			sess.addAttendeeLocked(name)
		}
	}
	if botOpenID != "" {
		sess.botOpenID = botOpenID
	} else if ac.Capture.BotOpenID != "" {
		sess.botOpenID = string(ac.Capture.BotOpenID)
	}
	if len(ac.Segments) > 0 {
		sess.seedSegments = slices.Clone(ac.Segments)
	}
}

func (sess *session) setTopicIfEmpty(topic string) {
	t := strings.TrimSpace(topic)
	if t == "" {
		return
	}
	sess.mu.Lock()
	if sess.topic == "" {
		sess.topic = t
		sess.dirty = true
	}
	sess.mu.Unlock()
}

func (sess *session) addAttendeeLocked(name string) {
	clean := strings.Join(strings.Fields(name), " ")
	if clean == "" {
		return
	}
	if _, exists := sess.attendeeSet[clean]; exists {
		return
	}
	sess.attendeeSet[clean] = struct{}{}
	sess.attendees = append(sess.attendees, clean)
	sess.dirty = true
}

// addParticipantLocked records name as someone who joined the meeting.
func (sess *session) addParticipantLocked(name string) {
	clean := strings.Join(strings.Fields(name), " ")
	if clean != "" && !slices.Contains(sess.participants, clean) {
		sess.participants = append(sess.participants, clean)
		sess.dirty = true
	}
}

// notePersonLocked records p from the platform's list of participants: a meeting room only as a room; anyone else as
// an attendee, and as a participant once they joined.
func (sess *session) notePersonLocked(p larkmeetingwire.MeetingParticipant) {
	if p.UserType == larkmeetingwire.ParticipantUserRoom {
		if clean := strings.Join(strings.Fields(p.UserName), " "); clean != "" {
			if _, known := sess.rooms[clean]; !known {
				sess.rooms[clean] = struct{}{}
				sess.dirty = true
			}
		}
		return
	}
	sess.addAttendeeLocked(p.UserName)
	if joinedMeeting(p) {
		sess.addParticipantLocked(p.UserName)
	}
}

// joinedMeeting: p is or was in the meeting, not only called or ringing.
func joinedMeeting(p larkmeetingwire.MeetingParticipant) bool {
	return p.JoinTime > 0 || p.Status == larkmeetingwire.ParticipantStatusInMeeting || p.Status == larkmeetingwire.ParticipantStatusLeft
}

// withoutRoomsLocked is names without the meeting rooms known by now (a room can be named before it is known as one).
func (sess *session) withoutRoomsLocked(names []string) []string {
	return slices.DeleteFunc(slices.Clone(names), func(n string) bool {
		_, room := sess.rooms[n]
		return room
	})
}

func participantKey(openID, userName string) string {
	if id := strings.TrimSpace(openID); id != "" {
		return "id:" + id
	}
	if clean := strings.Join(strings.Fields(userName), " "); clean != "" {
		return "name:" + strings.ToLower(clean)
	}
	return ""
}

func participantNameKey(userName string) string {
	if clean := strings.Join(strings.Fields(userName), " "); clean != "" {
		return "name:" + strings.ToLower(clean)
	}
	return ""
}

func (sess *session) isBotParticipantLocked(openID string) bool {
	return sess.botOpenID != "" && strings.TrimSpace(openID) == sess.botOpenID
}

func (sess *session) markHumanActiveLocked(openID, userName string) {
	if sess.isBotParticipantLocked(openID) {
		return
	}
	key := participantKey(openID, userName)
	if key == "" {
		return
	}
	if strings.TrimSpace(openID) != "" {
		if nk := participantNameKey(userName); nk != "" {
			delete(sess.activeHumans, nk)
			delete(sess.leftByEvent, nk)
		}
	}
	sess.activeHumans[key] = struct{}{}
	delete(sess.leftByEvent, key)
	sess.presenceKnown = true
	sess.aloneSince = time.Time{}
}

func (sess *session) updateAloneStateLocked(now time.Time) {
	if !sess.presenceKnown {
		sess.aloneSince = time.Time{}
		return
	}
	if len(sess.activeHumans) > 0 {
		sess.aloneSince = time.Time{}
		return
	}
	if sess.aloneSince.IsZero() {
		sess.aloneSince = now
	}
}

func (sess *session) noteAudioReceived() {
	now := sess.svc.clock().UTC()
	sess.mu.Lock()
	sess.lastAudioAt = now
	sess.gotAnyAudio = true
	sess.mu.Unlock()
}

func (sess *session) advanceAudioSamples(pcmBytes int) {
	if pcmBytes <= 0 {
		return
	}
	sess.mu.Lock()
	sess.audioSamples += int64(pcmBytes / 2)
	sess.audioHasPos = true
	sess.mu.Unlock()
}

func (sess *session) seekAudioPosition(atSec float64) {
	if atSec < 0 {
		atSec = 0
	}
	sess.mu.Lock()
	sess.audioSamples = int64(atSec*audioSampleRateHz + 0.5)
	sess.audioHasPos = true
	sess.mu.Unlock()
}

func (sess *session) seedAudioPosition(atSec float64) {
	if atSec <= 0 {
		return
	}
	sess.mu.Lock()
	if !sess.audioHasPos {
		sess.audioSamples = int64(atSec*audioSampleRateHz + 0.5)
	}
	sess.mu.Unlock()
}

func (sess *session) audioPositionSec() float64 {
	sess.mu.Lock()
	samples := sess.audioSamples
	sess.mu.Unlock()
	if samples <= 0 {
		return 0
	}
	return float64(samples) / audioSampleRateHz
}

func (sess *session) setAudioUplink(u *audioUplink) {
	sess.mu.Lock()
	prevCan := sess.audioUplink != nil && sess.audioUplink.SupportsSpeak()
	sess.audioUplink = u
	nextCan := u != nil && u.SupportsSpeak()
	cb := sess.onUplinkChange
	sess.mu.Unlock()
	if cb != nil && prevCan != nextCan {
		cb(nextCan)
	}
}

func (sess *session) clearAudioUplink(u *audioUplink) {
	sess.mu.Lock()
	if sess.audioUplink != u {
		sess.mu.Unlock()
		return
	}
	prevCan := u != nil && u.SupportsSpeak()
	sess.audioUplink = nil
	cb := sess.onUplinkChange
	sess.mu.Unlock()
	if cb != nil && prevCan {
		cb(false)
	}
}

func (sess *session) currentAudioUplink() *audioUplink {
	sess.mu.Lock()
	u := sess.audioUplink
	sess.mu.Unlock()
	return u
}

// SupportsSpeak reports whether the active meeting_audio extension negotiated protocol 2 uplink support.
func (sess *session) SupportsSpeak() bool {
	u := sess.currentAudioUplink()
	return u != nil && u.SupportsSpeak()
}

// setSpeakUnavailable keeps why the bot cannot speak ("" once the reason no longer holds: Feishu grants the realtime
// endpoint again, the voice extension answers with continuous meeting mode), tells the capture feed (the live view's
// reason and whether it can speak, and the captions fallback) and refreshes the live card when it changed.
func (sess *session) setSpeakUnavailable(why recordingwire.SpeakUnavailable) {
	sess.changeSpeakUnavailable(why, true)
}

// changeSpeakUnavailable is setSpeakUnavailable, saying it in the log only with logIt: a reason cleared because nothing
// can learn it any more (a Listener makes no voice call) is not news.
func (sess *session) changeSpeakUnavailable(why recordingwire.SpeakUnavailable, logIt bool) {
	sess.mu.Lock()
	was := sess.speakWhy
	if was == why {
		sess.mu.Unlock()
		return
	}
	sess.speakWhy = why
	feed := sess.feed
	recordingID := sess.recordingID
	canSpeak := why != recordingwire.SpeakVoiceOutdated && sess.audioUplink != nil && sess.audioUplink.SupportsSpeak()
	sess.mu.Unlock()
	if feed != nil {
		feed.SetSpeakUnavailable(why)
		if why == recordingwire.SpeakVoiceOutdated || was == recordingwire.SpeakVoiceOutdated {
			// An outdated voice extension leaves the uplink up, so whether the bot can speak follows that reason too.
			feed.SetCanSpeak(canSpeak)
		}
	}
	switch {
	case !logIt:
	case why != "":
		sess.svc.logf("meetingbot: meeting can only be listened to recording=%s reason=%s", recordingID, why)
	case was == recordingwire.SpeakVoiceOutdated:
		sess.svc.logf("meetingbot: the voice extension can talk in meetings again recording=%s", recordingID)
	default:
		sess.svc.logf("meetingbot: realtime audio granted again recording=%s", recordingID)
	}
	sess.notifyCardUpdate()
}

// clearSpeakUnavailable clears why the bot cannot speak only while it is why, saying so in the log: the realtime
// endpoint granted again does not clear an outdated voice extension, and the reverse.
func (sess *session) clearSpeakUnavailable(why recordingwire.SpeakUnavailable) {
	if sess.speakUnavailable() == why {
		sess.changeSpeakUnavailable("", true)
	}
}

// forgetSpeakUnavailable is clearSpeakUnavailable without a log line: nothing was learned, the reason only no longer
// holds what the page shows (a Listener makes no voice call to find the voice extension updated).
func (sess *session) forgetSpeakUnavailable(why recordingwire.SpeakUnavailable) {
	if sess.speakUnavailable() == why {
		sess.changeSpeakUnavailable("", false)
	}
}

// canSpeak says whether the bot can speak in the meeting now: its audio extension negotiated the uplink and the voice
// extension is not too old to talk (it keeps the uplink up but cannot use it).
func (sess *session) canSpeak() bool {
	return sess.SupportsSpeak() && sess.speakUnavailable() != recordingwire.SpeakVoiceOutdated
}

// speakUnavailable is why the bot cannot speak in the meeting ("" when no reason is known).
func (sess *session) speakUnavailable() recordingwire.SpeakUnavailable {
	sess.mu.Lock()
	defer sess.mu.Unlock()
	return sess.speakWhy
}

// pastRealtimeJoinGrace reports whether this session joined long enough ago that a realtime-endpoint refusal is
// Feishu's answer for the meeting rather than the join race. Every session starts right after its BotJoin (an invite,
// a re-invite and a recovery after a restart alike), so the grace counts from when it opened, not from the recording's
// first join.
func (sess *session) pastRealtimeJoinGrace() bool {
	grace := sess.svc.realtimeJoinGrace()
	sess.mu.Lock()
	opened := sess.sessionOpenedAt
	if opened.IsZero() {
		opened = sess.joinedAt
	}
	sess.mu.Unlock()
	return opened.IsZero() || sess.svc.clock().UTC().Sub(opened) >= grace
}

func (sess *session) setAudioDownlinkTap(fn func(pcm []byte)) {
	sess.mu.Lock()
	sess.audioDownlinkTap = fn
	sess.mu.Unlock()
}

func (sess *session) audioTap() func(pcm []byte) {
	sess.mu.Lock()
	fn := sess.audioDownlinkTap
	sess.mu.Unlock()
	return fn
}

func (sess *session) applyMeetingInfo(info larkmeetingwire.MeetingInfo) {
	now := sess.svc.clock().UTC()
	sess.mu.Lock()
	defer sess.mu.Unlock()
	if sess.topic == "" && strings.TrimSpace(info.Topic) != "" {
		sess.topic = strings.TrimSpace(info.Topic)
		sess.dirty = true
	}
	if len(info.Participants) == 0 {
		sess.updateAloneStateLocked(now)
		return
	}

	infoActive := map[string]struct{}{}
	infoLeft := map[string]struct{}{}
	sawBot := false
	sawAnyLeave := false
	for _, p := range info.Participants {
		oid := strings.TrimSpace(string(p.OpenID))
		if sess.isBotParticipantLocked(oid) {
			sawBot = true
			continue
		}
		sess.notePersonLocked(p)
		key := participantKey(oid, p.UserName)
		if key == "" {
			continue
		}
		if oid != "" {
			if nk := participantNameKey(p.UserName); nk != "" {
				delete(sess.activeHumans, nk)
				if leftAt, ok := sess.leftByEvent[nk]; ok {
					delete(sess.leftByEvent, nk)
					if _, exists := sess.leftByEvent[key]; !exists {
						sess.leftByEvent[key] = leftAt
					}
				}
			}
		}

		isLeft := false
		switch p.Status {
		case larkmeetingwire.ParticipantStatusLeft:
			isLeft = true
			sawAnyLeave = true
		case larkmeetingwire.ParticipantStatusInMeeting,
			larkmeetingwire.ParticipantStatusCalling,
			larkmeetingwire.ParticipantStatusRinging:
			isLeft = false
		default:
			if p.LeaveTime > 0 && (p.JoinTime == 0 || p.LeaveTime >= p.JoinTime) {
				isLeft = true
				sawAnyLeave = true
			}
		}

		prevJoin := sess.knownJoinTime[key]
		if p.JoinTime > prevJoin {
			sess.knownJoinTime[key] = p.JoinTime
		}

		if isLeft {
			infoLeft[key] = struct{}{}
			continue
		}

		// If BotEvents already delivered participant_left for this human and MeetingGet gives no
		// live status=in_meeting or newer join_time, avoid resurrecting them from a static list.
		if _, leftEv := sess.leftByEvent[key]; leftEv {
			if p.Status == larkmeetingwire.ParticipantStatusInMeeting || (p.JoinTime > 0 && p.JoinTime > prevJoin) {
				delete(sess.leftByEvent, key)
				infoActive[key] = struct{}{}
			}
			continue
		}
		infoActive[key] = struct{}{}
	}

	if len(infoActive) > 0 {
		sess.activeHumans = infoActive
		sess.presenceKnown = true
	} else if sawBot || sawAnyLeave || len(infoLeft) > 0 || sess.presenceKnown {
		clear(sess.activeHumans)
		sess.presenceKnown = true
	}
	sess.updateAloneStateLocked(now)
}

func (sess *session) requestEnd(reason string) {
	sess.endOnce.Do(func() {
		sess.endCh <- reason
	})
}

const feedReadyWait = 250 * time.Millisecond

func (sess *session) openFeed(ctx context.Context, recordingID, attendance string) error {
	readyCh := make(chan struct{})
	var readyOnce sync.Once
	markReady := func() {
		readyOnce.Do(func() { close(readyCh) })
	}
	cb := recordingwire.CaptureCallbacks{
		OnReady: func(ready recordingwire.CaptureReady) {
			sess.seedAudioPosition(ready.From)
			markReady()
		},
		OnStop: func() {
			sess.requestEnd("owner_stop")
		},
		OnLine: func(line recordingwire.CaptureLine) {
			now := sess.svc.clock().UTC()
			sess.mu.Lock()
			if sess.clock != nil {
				sess.clock.ObserveHubLine(line)
			}
			if strings.TrimSpace(line.Text) != "" {
				sess.gotHubLine = true
				sess.lastSpeechAt = now
				sess.aloneSince = time.Time{}
			}
			sess.mu.Unlock()
		},
		OnInterim: func(_ float64, text string) {
			if strings.TrimSpace(text) == "" {
				return
			}
			now := sess.svc.clock().UTC()
			sess.mu.Lock()
			sess.lastSpeechAt = now
			sess.aloneSince = time.Time{}
			sess.mu.Unlock()
		},
		OnReminder: func(reason string, minutes int) {
			sess.svc.logf("meetingbot: recording reminder recording=%s reason=%s minutes=%d", recordingID, reason, minutes)
		},
		OnAttendance: func(att string) {
			sess.setAttendance(att)
			sess.notifyCardUpdate()
		},
		OnError: func(code string, fatal bool) {
			if fatal && code == "recording_stopped" {
				sess.requestEnd("recording_stopped")
			}
		},
	}
	feed, err := sess.capture.OpenFeed(ctx, recordingID, cb)
	if err != nil {
		return err
	}
	tl := &recordingwire.Timeline{
		Roles: []recordingwire.TimelineRole{{At: 0, Attendance: attendance}},
	}
	if err := feed.Start(tl); err != nil {
		_ = feed.Close()
		return err
	}
	// Wait briefly for the feed's initial OnReady so resume seeds audioSamples before the audio goroutine
	// can process binary frames or a role switch lands on the timeline.
	readyTimer := time.NewTimer(feedReadyWait)
	select {
	case <-readyCh:
	case <-feed.Done():
	case <-ctx.Done():
	case <-readyTimer.C:
		sess.svc.logf("meetingbot: capture feed initial OnReady timed out after %v recording=%s", feedReadyWait, recordingID)
	}
	readyTimer.Stop()
	sess.mu.Lock()
	sess.feed = feed
	sess.voiceParentCtx = ctx
	sess.onUplinkChange = func(canSpeak bool) {
		feed.SetCanSpeak(canSpeak && sess.speakUnavailable() != recordingwire.SpeakVoiceOutdated)
		sess.reconcileVoice()
		sess.notifyCardUpdate()
	}
	audioCtx, audioCancel := context.WithCancel(ctx)
	sess.audioCancel = audioCancel
	sess.mu.Unlock()

	sess.audioWG.Add(1)
	go func() {
		defer sess.audioWG.Done()
		sess.runAudioStream(audioCtx, feed)
	}()
	return nil
}

func (sess *session) stopAudioStream() {
	sess.mu.Lock()
	cancel := sess.audioCancel
	sess.audioCancel = nil
	sess.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	sess.audioWG.Wait()
}

func (sess *session) run(ctx context.Context) {
	pollInterval, uploadInterval, statusInterval, _ := sess.svc.intervals()
	pollTicker := time.NewTicker(pollInterval)
	defer pollTicker.Stop()
	uploadTicker := time.NewTicker(uploadInterval)
	defer uploadTicker.Stop()
	statusTicker := time.NewTicker(statusInterval)
	defer statusTicker.Stop()

	sess.startCardLoop(ctx)

	// Kick an immediate initial poll so captions and participants arrive right away.
	sess.pollOnce(ctx)
	sess.checkAutoLeave()

	for {
		select {
		case reason := <-sess.endCh:
			sess.wrapUp(ctx, reason)
			return
		case <-ctx.Done():
			sess.detachOnShutdown()
			return
		case <-pollTicker.C:
			sess.pollOnce(ctx)
			if sess.statusCheckDue(statusInterval) {
				sess.checkMeetingStatus(ctx)
			}
			sess.checkAutoLeave()
		case <-statusTicker.C:
			sess.checkMeetingStatus(ctx)
			sess.checkAutoLeave()
		case <-uploadTicker.C:
			if put, err := sess.uploadState(ctx, false); err != nil {
				sess.svc.logf("meetingbot: periodic upload failed recording=%s: %v", sess.recordingID, err)
			} else if put.Stopped || put.Status == recordingwire.RecordingExpired {
				sess.requestEnd("hub_stopped")
			}
			sess.checkAutoLeave()
		}
	}
}

func (sess *session) statusCheckDue(interval time.Duration) bool {
	if interval <= 0 {
		return false
	}
	now := sess.svc.clock().UTC()
	sess.mu.Lock()
	last := sess.lastStatusCheck
	sess.mu.Unlock()
	return !last.IsZero() && now.Sub(last) >= interval
}

func (sess *session) checkMeetingStatus(ctx context.Context) {
	if ctx.Err() != nil {
		return
	}
	now := sess.svc.clock().UTC()
	sess.mu.Lock()
	meetingID := sess.meetingID
	recordingID := sess.recordingID
	hasFeed := sess.feed != nil
	sess.lastStatusCheck = now
	sess.mu.Unlock()

	checkCtx, cancel := context.WithTimeout(ctx, meetingCallTimeout)
	info, err := sess.client.MeetingGet(checkCtx, meetingID)
	cancel()
	if err != nil {
		if isTerminalMeetingError(err) {
			sess.requestEnd(terminalEndReason(err))
			return
		}
		sess.svc.logf("meetingbot: check meeting status failed meeting_id=%s: %v", meetingID, err)
	} else {
		sess.applyMeetingInfo(info)
		sess.notifyCardUpdate()
		if info.Status.IsEnded() {
			sess.requestEnd("meeting_status_ended")
			return
		}
	}

	if !hasFeed {
		sess.checkDeviceOwnerStop(ctx, recordingID)
	}
}

func (sess *session) checkDeviceOwnerStop(ctx context.Context, recordingID string) {
	actCtx, cancelAct := context.WithTimeout(ctx, meetingCallTimeout)
	actives, err := sess.capture.ActiveCaptures(actCtx, recordingwire.CaptureKindLark)
	cancelAct()
	if err != nil {
		return
	}
	for _, ac := range actives {
		if string(ac.ID) == recordingID {
			return
		}
	}
	sess.requestEnd("owner_stop")
}

func (sess *session) checkAutoLeave() {
	now := sess.svc.clock().UTC()
	aloneTimeout, inactivityTimeout, maxDuration := sess.svc.autoLeaveTimeouts()

	sess.mu.Lock()
	if maxDuration > 0 && !sess.startedAt.IsZero() && now.Sub(sess.startedAt) >= maxDuration {
		sess.mu.Unlock()
		sess.requestEnd("max_duration")
		return
	}
	if aloneTimeout > 0 && sess.presenceKnown && len(sess.activeHumans) == 0 && !sess.aloneSince.IsZero() && now.Sub(sess.aloneSince) >= aloneTimeout {
		sess.mu.Unlock()
		sess.requestEnd("alone_timeout")
		return
	}
	if inactivityTimeout > 0 {
		base := sess.sessionOpenedAt
		if base.IsZero() {
			base = sess.joinedAt
		}
		speechRef := sess.lastSpeechAt
		if speechRef.IsZero() {
			speechRef = base
		}
		audioRef := sess.lastAudioAt
		if audioRef.IsZero() {
			audioRef = base
		}
		if !speechRef.IsZero() && !audioRef.IsZero() &&
			now.Sub(speechRef) >= inactivityTimeout &&
			now.Sub(audioRef) >= inactivityTimeout {
			sess.mu.Unlock()
			sess.requestEnd("inactivity_timeout")
			return
		}
	}
	sess.mu.Unlock()
}

func (sess *session) pollOnce(ctx context.Context) {
	if ctx.Err() != nil {
		return
	}
	_, _, _, pageSize := sess.svc.intervals()
	sess.mu.Lock()
	meetingID := sess.meetingID
	recordingID := sess.recordingID
	token := sess.pageToken
	hasFeed := sess.feed != nil
	sess.mu.Unlock()

	gotNew := false
	ended := false
	for pageNum := 0; pageNum < maxPagesPerPoll; pageNum++ {
		pollCtx, cancel := context.WithTimeout(ctx, meetingCallTimeout)
		page, err := sess.client.BotEvents(pollCtx, meetingID, token, pageSize)
		cancel()
		if err != nil {
			if isTerminalMeetingError(err) {
				sess.requestEnd(terminalEndReason(err))
				return
			}
			sess.svc.logf("meetingbot: poll events failed meeting_id=%s: %v", meetingID, err)
			return
		}

		if nextTok := strings.TrimSpace(page.PageToken); nextTok != "" && nextTok != token {
			token = nextTok
			sess.mu.Lock()
			sess.pageToken = token
			sess.mu.Unlock()
			tokCtx, cancelTok := context.WithTimeout(ctx, meetingCallTimeout)
			if err := sess.capture.UpdateCapturePageToken(tokCtx, recordingID, token); err != nil && !errors.Is(err, recordingwire.ErrNoCapture) {
				sess.svc.logf("meetingbot: update page_token failed recording=%s: %v", recordingID, err)
			}
			cancelTok()
		}

		added, pending := sess.ingestPage(page)
		if added {
			gotNew = true
		}
		if len(pending) > 0 {
			sess.persistMaterials(ctx, pending)
		}
		sess.flushDeviceLiveLines(ctx)
		if added || len(pending) > 0 {
			sess.notifyCardUpdate()
		}
		if page.Ended {
			ended = true
			break
		}
		if !page.HasMore || page.PageToken == "" {
			break
		}
	}

	sess.askAddressedCaptions(ctx)
	if ended {
		sess.requestEnd("events_ended")
		return
	}

	// In device mode (no open CaptureFeed), detect owner stop promptly when no new events arrived.
	if !gotNew && !hasFeed {
		sess.checkDeviceOwnerStop(ctx, recordingID)
	}
}

func (sess *session) ingestPage(page larkmeetingwire.EventsPage) (bool, []pendingMaterial) {
	now := sess.svc.clock().UTC()
	sess.mu.Lock()
	defer sess.mu.Unlock()

	gotNew := false
	var pending []pendingMaterial
	for _, item := range page.Transcripts {
		text := strings.TrimSpace(item.Text)
		if text == "" {
			continue
		}
		// Drop lines spoken by the bot's own open_id (self-echo filter).
		if sess.isBotParticipantLocked(string(item.SpeakerOpenID)) {
			continue
		}
		var key string
		if sid := strings.TrimSpace(string(item.SentenceID)); sid != "" {
			key = "s:" + sid
		} else {
			key = fmt.Sprintf("t:%s|%s|%d", strings.TrimSpace(item.Speaker), text, item.StartTimeMs)
		}
		if _, seen := sess.seenSentences[key]; seen {
			continue
		}
		sess.seenSentences[key] = struct{}{}
		gotNew = true
		sess.lastSpeechAt = now
		sess.addAttendeeLocked(item.Speaker)
		sess.markHumanActiveLocked(string(item.SpeakerOpenID), item.Speaker)
		sess.captions = append(sess.captions, captionEntry{
			sentenceID:    strings.TrimSpace(string(item.SentenceID)),
			speaker:       strings.TrimSpace(item.Speaker),
			speakerOpenID: strings.TrimSpace(string(item.SpeakerOpenID)),
			text:          text,
			startTimeMs:   item.StartTimeMs,
			endTimeMs:     item.EndTimeMs,
			seenAt:        now,
		})
		sess.dirty = true
	}

	for _, chat := range page.Chats {
		var key string
		if mid := strings.TrimSpace(string(chat.MessageID)); mid != "" {
			key = "m:" + mid
		} else {
			key = fmt.Sprintf("c:%s|%s|%s|%s|%d", strings.TrimSpace(chat.Sender), strings.TrimSpace(chat.Text), string(chat.ImageKey), string(chat.FileKey), chat.TimeMs)
		}
		if _, seen := sess.seenChats[key]; seen {
			continue
		}
		sess.seenChats[key] = struct{}{}
		isBot := sess.isBotParticipantLocked(string(chat.SenderOpenID))
		if !isBot {
			gotNew = true
			sess.addAttendeeLocked(chat.Sender)
			sess.markHumanActiveLocked(string(chat.SenderOpenID), chat.Sender)
		}
		sess.chats = append(sess.chats, chat)
		if !isBot && chatHasMaterial(chat) {
			pending = append(pending, pendingMaterial{isChat: true, chat: chat, seenAt: now})
		}
	}

	for _, sh := range page.Shares {
		key := fmt.Sprintf("%s|%s|%s", sh.Action, strings.TrimSpace(string(sh.ShareID)), strings.TrimSpace(sh.URL))
		if _, seen := sess.seenShares[key]; seen {
			continue
		}
		sess.seenShares[key] = struct{}{}
		isBot := sess.isBotParticipantLocked(string(sh.SharedByOpenID))
		if !isBot {
			gotNew = true
			sess.addAttendeeLocked(sh.SharedBy)
			sess.markHumanActiveLocked(string(sh.SharedByOpenID), sh.SharedBy)
		}
		sess.shares = append(sess.shares, sh)
		pending = append(pending, pendingMaterial{share: sh, seenAt: now})
	}

	if len(page.Participants) > 0 {
		beforeHumans := maps.Clone(sess.activeHumans)
		beforeAttendees := len(sess.attendeeSet)
		for _, p := range page.Participants {
			oid := strings.TrimSpace(string(p.OpenID))
			if sess.isBotParticipantLocked(oid) {
				continue
			}
			key := participantKey(oid, p.UserName)
			if p.EventID != "" || p.TimeMs != 0 {
				var evKey string
				if eid := strings.TrimSpace(string(p.EventID)); eid != "" {
					evKey = "e:" + eid
				} else {
					evKey = fmt.Sprintf("p:%s|%s|%d", p.Action, key, p.TimeMs)
				}
				if _, seen := sess.seenParticipantEvents[evKey]; seen {
					continue
				}
				sess.seenParticipantEvents[evKey] = struct{}{}
			}
			if _, room := sess.rooms[strings.Join(strings.Fields(p.UserName), " ")]; !room {
				sess.addAttendeeLocked(p.UserName)
				if p.Action == larkmeetingwire.ParticipantJoined {
					sess.addParticipantLocked(p.UserName)
				}
			}
			if key == "" {
				continue
			}
			if oid != "" {
				if nk := participantNameKey(p.UserName); nk != "" {
					delete(sess.activeHumans, nk)
					delete(sess.leftByEvent, nk)
				}
			}
			if p.Action == larkmeetingwire.ParticipantLeft {
				delete(sess.activeHumans, key)
				sess.leftByEvent[key] = now
				sess.presenceKnown = true
			} else {
				sess.activeHumans[key] = struct{}{}
				delete(sess.leftByEvent, key)
				sess.presenceKnown = true
			}
		}
		if !maps.Equal(beforeHumans, sess.activeHumans) || len(sess.attendeeSet) != beforeAttendees {
			gotNew = true
		}
		sess.updateAloneStateLocked(now)
	}

	return gotNew, pending
}

func (sess *session) buildUploadLocked(now time.Time, complete bool) recordingwire.RecordingUpload {
	if sess.clock != nil {
		if complete {
			sess.clock.CalibrateFinal(now, sess.captions)
		} else {
			sess.clock.MaybeCalibrate(now, sess.captions)
		}
	}
	segs := make([]kbwire.RecordingSegment, 0, len(sess.seedSegments)+len(sess.captions))
	segs = append(segs, sess.seedSegments...)
	maxEnd := 0.0
	for _, seg := range segs {
		if seg.End > maxEnd {
			maxEnd = seg.End
		}
	}
	for _, c := range sess.captions {
		start, end := sess.clock.CaptionSpan(c.startTimeMs, c.endTimeMs, c.seenAt)
		if end > maxEnd {
			maxEnd = end
		}
		segs = append(segs, kbwire.RecordingSegment{
			Start: start,
			End:   end,
			Text:  c.text,
		})
	}
	duration := maxEnd
	if !sess.startedAt.IsZero() {
		if elapsed := now.Sub(sess.startedAt).Seconds(); elapsed > duration {
			duration = roundMillis(elapsed)
		}
	}
	if duration < 0 {
		duration = 0
	}

	var cal *recordingwire.RecordingCalendar
	if attendees := sess.withoutRoomsLocked(sess.attendees); sess.topic != "" || len(attendees) > 0 {
		cal = &recordingwire.RecordingCalendar{
			Title:     sess.topic,
			Attendees: attendees,
		}
	}

	sess.revision++
	u := recordingwire.RecordingUpload{
		Revision:      sess.revision,
		StartedAt:     sess.startedAt,
		Duration:      duration,
		Device:        recordingwire.DeviceLark,
		Title:         sess.topic,
		Segments:      segs,
		Complete:      complete,
		Kind:          recordingwire.RecordingMeeting,
		Calendar:      cal,
		Transcription: sess.transcription,
		Capture: &recordingwire.MeetingCapture{
			Kind:          recordingwire.CaptureKindLark,
			MeetingID:     recordingwire.CaptureMeetingID(sess.meetingID),
			MeetingNo:     sess.meetingNo,
			BotOpenID:     recordingwire.CaptureBotID(sess.botOpenID),
			PageToken:     sess.pageToken,
			JoinedAt:      sess.joinedAt,
			CardMessageID: recordingwire.CaptureCardID(sess.cardMessageID),
			CardChatID:    recordingwire.CaptureChatID(sess.cardChatID),
			Owner:         sess.keptOwnerLocked(),
			Participants:  sess.withoutRoomsLocked(sess.participants),
		},
	}
	if complete {
		ended := now.UTC()
		u.EndedAt = &ended
	}
	u.SetRoom(sess.attendance)
	sess.dirty = false
	return u
}

// keptOwnerLocked is whom the capture keeps the meeting is for: its owner once the meeting is theirs for good (an
// invite or a recovery at once, a pick once join let the bot in: admit nil), else none yet. A pick revoked before is
// never kept as anyone's, so nothing about it is told after a restart either.
func (sess *session) keptOwnerLocked() recordingwire.CaptureOwnerID {
	if sess.admit != nil {
		return ""
	}
	return recordingwire.CaptureOwnerID(sess.owner)
}

func (sess *session) uploadState(ctx context.Context, complete bool) (recordingwire.RecordingPut, error) {
	now := sess.svc.clock().UTC()
	sess.mu.Lock()
	recID := sess.recordingID
	u := sess.buildUploadLocked(now, complete)
	sess.mu.Unlock()

	putCtx, cancel := context.WithTimeout(ctx, meetingCallTimeout)
	put, err := sess.capture.Put(putCtx, recID, u)
	cancel()
	if err != nil {
		return put, err
	}
	sess.ownedAsCaptured(capturedOwner(put))
	// If a newer revision already exists (for example, re-invite continuing the same recording),
	// advance past it and re-upload once.
	if put.Status == recordingwire.RecordingStale && put.Revision >= u.Revision {
		sess.mu.Lock()
		if put.Revision > sess.revision {
			sess.revision = put.Revision
		}
		u = sess.buildUploadLocked(sess.svc.clock().UTC(), complete)
		sess.mu.Unlock()

		retryCtx, cancelRetry := context.WithTimeout(ctx, meetingCallTimeout)
		put, err = sess.capture.Put(retryCtx, recID, u)
		cancelRetry()
		if err == nil {
			sess.ownedAsCaptured(capturedOwner(put))
		}
	}
	return put, err
}

func (sess *session) flushDeviceLiveLines(ctx context.Context) {
	if ctx.Err() != nil || sess.capture == nil {
		return
	}
	now := sess.svc.clock().UTC()
	sess.mu.Lock()
	if sess.liveDisabled || sess.transcription == recordingwire.TranscriptionHub || sess.attendance == recordingwire.AttendanceOff {
		sess.mu.Unlock()
		return
	}
	if sess.liveSent >= len(sess.captions) {
		sess.mu.Unlock()
		return
	}
	if sess.clock != nil {
		sess.clock.MaybeCalibrate(now, sess.captions)
	}
	recID := sess.recordingID
	from := sess.liveNext
	startIdx := sess.liveSent
	endIdx := len(sess.captions)
	if endIdx-startIdx > 200 {
		endIdx = startIdx + 200
	}
	batch := make([]recordingwire.LiveSegment, 0, endIdx-startIdx)
	for _, c := range sess.captions[startIdx:endIdx] {
		st, en := sess.clock.CaptionSpan(c.startTimeMs, c.endTimeMs, c.seenAt)
		txt := c.text
		if spk := strings.TrimSpace(c.speaker); spk != "" {
			txt = spk + ": " + txt
		}
		batch = append(batch, recordingwire.LiveSegment{Start: st, End: en, Text: txt})
	}
	sess.mu.Unlock()

	liveCtx, cancel := context.WithTimeout(ctx, meetingCallTimeout)
	nextPos, err := sess.capture.AppendLive(liveCtx, recID, from, batch)
	cancel()
	if err != nil {
		var gap *recordingwire.LiveGapError
		switch {
		case errors.As(err, &gap):
			sess.mu.Lock()
			sess.liveNext = gap.Next
			sess.mu.Unlock()
			retryCtx, rcancel := context.WithTimeout(ctx, meetingCallTimeout)
			nextPos, err = sess.capture.AppendLive(retryCtx, recID, gap.Next, batch)
			rcancel()
			if err != nil {
				sess.svc.logf("meetingbot: append live retry failed recording=%s: %v", recID, err)
				return
			}
		case errors.Is(err, recordingwire.ErrHubTranscribes),
			errors.Is(err, recordingwire.ErrNotAttending),
			errors.Is(err, recordingwire.ErrLiveFull):
			sess.mu.Lock()
			sess.liveDisabled = true
			sess.mu.Unlock()
			return
		default:
			sess.svc.logf("meetingbot: append live failed recording=%s: %v", recID, err)
			return
		}
	}

	sess.mu.Lock()
	sess.liveSent = endIdx
	sess.liveNext = nextPos
	sess.mu.Unlock()
}

func (sess *session) wrapUp(ctx context.Context, reason string) {
	wrapCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), wrapUpTimeout)
	defer cancel()

	sess.stopCardLoop()
	sess.stopVoiceSession(extwire.MAClearStop)
	sess.stopAudioStream()

	sess.mu.Lock()
	feed := sess.feed
	sess.feed = nil
	meetingID := sess.meetingID
	recordingID := sess.recordingID
	hasSpeech := (sess.transcription == recordingwire.TranscriptionHub && (sess.gotAnyAudio || sess.gotHubLine)) || len(sess.seedSegments) > 0 || len(sess.captions) > 0
	sess.mu.Unlock()

	sess.svc.logf("meetingbot: wrapping up meeting_id=%s recording=%s reason=%s", meetingID, recordingID, reason)

	if feed != nil {
		if err := feed.End(recordingwire.CaptureEndAtCursor); err != nil &&
			!errors.Is(err, recordingwire.ErrFeedClosed) &&
			!errors.Is(err, recordingwire.ErrRecordingStopped) {
			sess.svc.logf("meetingbot: feed end failed recording=%s: %v", recordingID, err)
		}
	}

	if _, err := sess.uploadState(wrapCtx, true); err != nil {
		sess.svc.logf("meetingbot: final upload failed recording=%s: %v", recordingID, err)
	}

	endState := larkmeetingwire.MeetingCardEnded
	if hasSpeech {
		endState = larkmeetingwire.MeetingCardTranscribing
	}
	_, _ = sess.syncLiveCard(wrapCtx, endState)

	sess.svc.leaveBestEffort(wrapCtx, sess.client, meetingID)
}

// detachOnShutdown closes the capture feed without ending the recording or leaving the meeting,
// flushing any pending captions/page_token so restart recovery can seamlessly resume it.
func (sess *session) detachOnShutdown() {
	sess.stopCardLoop()
	sess.stopVoiceSession(extwire.MAClearStop)
	sess.stopAudioStream()

	flushCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	sess.mu.Lock()
	feed := sess.feed
	sess.feed = nil
	dirty := sess.dirty
	sess.mu.Unlock()

	if feed != nil {
		_ = feed.Close()
	}
	if dirty {
		_, _ = sess.uploadState(flushCtx, false)
	}
}
