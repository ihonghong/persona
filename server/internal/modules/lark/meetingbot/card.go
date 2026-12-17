package meetingbot

import (
	"context"
	"errors"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/botcard"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/larkmeetingwire"
	"github.com/nwverse/persona/server/internal/recordingwire"
)

const (
	defaultCardInterval    = 45 * time.Second
	cardCallTimeout        = 10 * time.Second
	cardPersistTimeout     = 5 * time.Second
	cardMaxBackoff         = 5 * time.Minute
	cardRateLimitFloor     = 60 * time.Second
	cardFinalRetryAttempts = 4
)

var defaultCardRetryDelays = []time.Duration{
	15 * time.Second,
	30 * time.Second,
	60 * time.Second,
	120 * time.Second,
}

// cardRecord serializes live and final Feishu card operations for a single recording ID.
type cardRecord struct {
	mu                 sync.Mutex
	messageID          string
	chatID             string
	lastJSON           string
	finalVersion       int
	targetFinalVersion int
	gone               bool
	// owner is whom the recording was made for (cardTo), as its capture keeps it: what a card sent without its session
	// (the minutes, a meeting found ended at a restart) goes to, read from the capture by whoever sends it ("" not
	// known: nothing is sent). A session's cards go to the session's own owner (toOwner).
	owner string
}

func (s *Service) cardRec(recordingID string) *cardRecord {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.cards == nil {
		s.cards = map[string]*cardRecord{}
	}
	rec, ok := s.cards[recordingID]
	if !ok {
		rec = &cardRecord{}
		s.cards[recordingID] = rec
	}
	return rec
}

func (s *Service) cardIntervalDur() time.Duration {
	s.mu.Lock()
	d := s.cardInterval
	s.mu.Unlock()
	if d <= 0 {
		return defaultCardInterval
	}
	return d
}

func (s *Service) cardRetrySchedule() []time.Duration {
	s.mu.Lock()
	delays := s.cardRetryDelays
	s.mu.Unlock()
	if len(delays) == 0 {
		return defaultCardRetryDelays
	}
	return delays
}

// SetCardInterval overrides the minimum spacing between live card updates (for tests).
// Zero or negative values leave the current interval unchanged.
func (s *Service) SetCardInterval(d time.Duration) {
	if s == nil || d <= 0 {
		return
	}
	s.mu.Lock()
	s.cardInterval = d
	s.mu.Unlock()
}

// SetCardRetryDelays overrides the retry schedule for failed final minutes card updates (for tests).
func (s *Service) SetCardRetryDelays(delays []time.Duration) {
	if s == nil {
		return
	}
	s.mu.Lock()
	s.cardRetryDelays = append([]time.Duration(nil), delays...)
	s.mu.Unlock()
}

func cardUUID(recordingID string) string {
	id := strings.TrimSpace(recordingID)
	if id == "" {
		return ""
	}
	if len(id) <= 47 {
		return "mc:" + id
	}
	return "mc:" + shortHash(id)
}

func (s *Service) userLang() i18n.Lang {
	if s.host != nil {
		if l := i18n.Resolve(string(s.host.UserLang())); l != "" {
			return l
		}
	}
	return i18n.En
}

func (s *Service) userLocation() *time.Location {
	if s.host != nil {
		if loc := s.host.UserLocation(); loc != nil {
			return loc
		}
	}
	return time.UTC
}

func (s *Service) webBase() string {
	if s.host == nil {
		return ""
	}
	return strings.TrimRight(strings.TrimSpace(s.host.WebBase()), "/")
}

func (s *Service) decorateCard(ctx context.Context, cardJSON string) string {
	if s.host == nil || cardJSON == "" {
		return cardJSON
	}
	return s.host.DecorateOwnerCard(ctx, cardJSON)
}

func (s *Service) ownerClient() (meetingClient, string, string, bool) {
	if s.host == nil || !s.host.MeetingsEnabled() || s.host.IsMember() {
		return nil, "", "", false
	}
	client, ownerOpenID, ownerChatID, _, ok := s.host.BotClient()
	if !ok || client == nil {
		return nil, "", "", false
	}
	ownerOpenID = strings.TrimSpace(ownerOpenID)
	ownerChatID = strings.TrimSpace(ownerChatID)
	if ownerOpenID == "" && ownerChatID == "" {
		return nil, "", "", false
	}
	return client, ownerOpenID, ownerChatID, true
}

// cardTo is whom the owner's cards go to: the owner's open id, else their chat ("" none).
func cardTo(ownerOpenID, ownerChatID string) string {
	if o := strings.TrimSpace(ownerOpenID); o != "" {
		return o
	}
	if c := strings.TrimSpace(ownerChatID); c != "" {
		return "chat:" + c
	}
	return ""
}

// errCardWithheld: the card may not go to the owner paired now (toOwner); nothing was sent.
var errCardWithheld = errors.New("the card is not for the owner paired now")

// toOwner is the one gate every word to a meeting's owner passes, and every use of their authorization for it, right
// before it goes (TestEveryWordToAMeetingsOwnerPassesOneGate): its card, its minutes, its wrap-up, an answer to a
// caption, the card asking them to authorize, and their token. It answers the bot's client and the owner paired now
// only while joining meetings is on and an owner is paired (ownerClient), owner (whom the meeting was recorded for,
// fixed when it began and kept in its capture) is known and is the one paired now, and admit (the keep of the pick that
// joined the meeting, until join let the bot in for good; nil none) still holds. Anything else fails closed: an owner
// not known is never taken to be the one paired now.
func (s *Service) toOwner(owner string, admit func() bool) (meetingClient, string, string, bool) {
	client, ownerOpenID, ownerChatID, ok := s.ownerClient()
	if !ok || owner == "" || owner != cardTo(ownerOpenID, ownerChatID) || (admit != nil && !admit()) {
		return nil, "", "", false
	}
	return client, ownerOpenID, ownerChatID, true
}

// deliverCardLocked sends a new card (when rec.messageID == "") or updates the existing card in place, to the owner the
// meeting was recorded for while they may have it (toOwner: asked right before each send): sess's own owner, or with no
// session the owner rec says its capture keeps. Caller must hold rec.mu.
func (s *Service) deliverCardLocked(
	ctx context.Context,
	rec *cardRecord,
	recordingID string,
	data larkmeetingwire.MeetingCard,
	capPort recordingwire.Capture,
	sess *session,
) (changed bool, retryable bool, err error) {
	if rec.gone {
		return false, false, nil
	}
	owner, admit := rec.owner, (func() bool)(nil)
	if sess != nil {
		owner, admit = sess.cardOwner()
	}
	if _, _, _, ok := s.toOwner(owner, admit); !ok {
		return false, false, nil
	}

	lang := s.userLang()
	rawJSON := botcard.BuildMeetingCard(lang, data).JSON()
	if rec.messageID != "" && rawJSON == rec.lastJSON {
		return false, false, nil
	}

	decorated := s.decorateCard(ctx, rawJSON)
	callCtx, cancel := context.WithTimeout(ctx, cardCallTimeout)
	defer cancel()

	sendOrUpdate := func(payload string) (string, string, error) {
		// The owner as it is now, after the snapshot and the decoration took their time: their card or none.
		client, ownerOpenID, ownerChatID, ok := s.toOwner(owner, admit)
		if !ok {
			return "", "", errCardWithheld
		}
		if rec.messageID != "" {
			return rec.messageID, rec.chatID, client.UpdateCard(callCtx, rec.messageID, payload)
		}
		uuid := cardUUID(recordingID)
		if ownerOpenID != "" {
			return client.SendUser(callCtx, ownerOpenID, "interactive", payload, uuid)
		}
		mid, serr := client.Send(callCtx, "chat_id", ownerChatID, "interactive", payload, uuid)
		return mid, ownerChatID, serr
	}

	msgID, chatID, derr := sendOrUpdate(decorated)
	if derr != nil && botcard.SensitiveContentRejected(derr) {
		safeRaw := botcard.BuildMeetingSafeCard(lang, data).JSON()
		safeDecorated := s.decorateCard(ctx, safeRaw)
		if smid, schat, serr := sendOrUpdate(safeDecorated); serr == nil {
			rawJSON, msgID, chatID, derr = safeRaw, smid, schat, nil
		} else {
			derr = serr
		}
	} else if derr != nil && botcard.CardRejected(derr) {
		if stripped, strippedOK := botcard.StripLinkButtons(decorated); strippedOK {
			if smid, schat, serr := sendOrUpdate(stripped); serr == nil {
				msgID, chatID, derr = smid, schat, nil
			} else {
				derr = serr
			}
		}
	}

	if errors.Is(derr, errCardWithheld) {
		return false, false, nil
	}
	if derr != nil {
		if botcard.MessageGone(derr) {
			rec.gone = true
			s.logf("meetingbot: live card message gone recording=%s message_id=%s: %v", recordingID, rec.messageID, derr)
			return false, false, derr
		}
		isRetryable := botcard.RateLimited(derr) || botcard.Transient(derr)
		return false, isRetryable, derr
	}

	created := rec.messageID == "" && msgID != ""
	if msgID != "" {
		rec.messageID = msgID
	}
	if chatID != "" {
		rec.chatID = chatID
	}
	rec.lastJSON = rawJSON

	if created {
		if sess != nil {
			sess.mu.Lock()
			sess.cardMessageID = rec.messageID
			sess.cardChatID = rec.chatID
			sess.mu.Unlock()
		}
		if capPort != nil {
			persistCtx, pcancel := context.WithTimeout(context.WithoutCancel(ctx), cardPersistTimeout)
			if perr := capPort.UpdateCaptureCard(persistCtx, recordingID, recordingwire.CaptureCardID(rec.messageID), recordingwire.CaptureChatID(rec.chatID)); perr != nil {
				s.logf("meetingbot: persist live card id failed recording=%s: %v", recordingID, perr)
			}
			pcancel()
		}
	}
	return true, false, nil
}

// notifyCardUpdate nudges the session's background card loop that meeting state changed.
func (sess *session) notifyCardUpdate() {
	if sess == nil || sess.cardNotifyCh == nil {
		return
	}
	select {
	case sess.cardNotifyCh <- struct{}{}:
	default:
	}
}

func (sess *session) startCardLoop(ctx context.Context) {
	cardCtx, cancel := context.WithCancel(ctx)
	sess.mu.Lock()
	sess.cardCancel = cancel
	sess.mu.Unlock()

	sess.cardWG.Add(1)
	go func() {
		defer sess.cardWG.Done()
		sess.runCardLoop(cardCtx)
	}()
}

func (sess *session) stopCardLoop() {
	sess.mu.Lock()
	cancel := sess.cardCancel
	sess.cardCancel = nil
	sess.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	sess.cardWG.Wait()
}

func (sess *session) runCardLoop(ctx context.Context) {
	interval := sess.svc.cardIntervalDur()
	ticker := time.NewTicker(interval)
	defer ticker.Stop()

	var (
		nextAllowed = time.Now().Add(interval)
		backoff     time.Duration
	)

	attempt := func() {
		now := time.Now()
		if now.Before(nextAllowed) {
			return
		}
		retryable, err := sess.syncLiveCard(ctx, larkmeetingwire.MeetingCardRecording)
		nowAfter := time.Now()
		if err != nil {
			if retryable {
				backoff = nextCardBackoff(backoff, interval, botcard.RateLimited(err))
				nextAllowed = nowAfter.Add(backoff)
			} else {
				backoff = 0
				nextAllowed = nowAfter.Add(interval)
			}
			return
		}
		backoff = 0
		nextAllowed = nowAfter.Add(interval)
	}

	for {
		select {
		case <-ctx.Done():
			return
		case <-sess.cardNotifyCh:
			attempt()
		case <-ticker.C:
			attempt()
		}
	}
}

func nextCardBackoff(cur, interval time.Duration, rateLimited bool) time.Duration {
	base := interval
	if rateLimited && interval >= 5*time.Second && base < cardRateLimitFloor {
		base = cardRateLimitFloor
	}
	if cur <= 0 {
		return base
	}
	next := cur * 2
	maxCap := cardMaxBackoff
	if interval < 5*time.Second && maxCap > interval*8 {
		maxCap = interval * 8
	}
	if next > maxCap {
		return maxCap
	}
	return next
}

// syncLiveCard builds and delivers the live card for state (recording, transcribing, or ended).
// Never blocks or fails recording; returns (retryable, err) so callers can back off on rate limits.
func (sess *session) syncLiveCard(ctx context.Context, state larkmeetingwire.MeetingCardState) (bool, error) {
	if sess == nil || sess.svc == nil || sess.svc.host == nil {
		return false, nil
	}
	sess.mu.Lock()
	recordingID := sess.recordingID
	cardMsgID := sess.cardMessageID
	cardChatID := sess.cardChatID
	sess.mu.Unlock()

	rec := sess.svc.cardRec(recordingID)
	rec.mu.Lock()
	defer rec.mu.Unlock()

	// Never overwrite a card that has already transitioned to final minutes.
	if rec.finalVersion > 0 {
		return false, nil
	}
	if rec.messageID == "" && cardMsgID != "" {
		rec.messageID = cardMsgID
	}
	if rec.chatID == "" && cardChatID != "" {
		rec.chatID = cardChatID
	}

	data, kept := sess.buildLiveCardData(ctx, state)
	if sess.ownedAsCaptured(kept.owner) {
		// The recording is another owner's than the session said (its capture keeps the owner it began for): this card
		// is neither sent nor taken over; from now on the session is that owner's, told only as the gate lets them be.
		return false, nil
	}
	snapCardID, snapChatID := kept.cardID, kept.chatID
	if rec.messageID == "" && snapCardID != "" {
		rec.messageID = snapCardID
		if rec.chatID == "" {
			rec.chatID = snapChatID
		}
		sess.mu.Lock()
		if sess.cardMessageID == "" {
			sess.cardMessageID = snapCardID
		}
		if sess.cardChatID == "" {
			sess.cardChatID = snapChatID
		}
		sess.mu.Unlock()
	}

	_, retryable, err := sess.svc.deliverCardLocked(ctx, rec, recordingID, data, sess.capture, sess)
	if err != nil {
		sess.svc.logf("meetingbot: live card sync failed recording=%s state=%s: %v", recordingID, state, err)
	}
	return retryable, err
}

// liveCardKept is what the recording's live snapshot keeps of its card and owner ("" each when not known): the card's
// message and chat ids, and whom the recording is for (its capture's owner).
type liveCardKept struct {
	cardID, chatID string
	owner          recordingwire.CaptureOwnerID
}

// buildLiveCardData is the live card's data for state, from the session and the recording's live snapshot, with what
// the snapshot keeps of the card and the recording's owner.
func (sess *session) buildLiveCardData(ctx context.Context, state larkmeetingwire.MeetingCardState) (larkmeetingwire.MeetingCard, liveCardKept) {
	now := sess.svc.clock().UTC()

	sess.mu.Lock()
	recordingID := sess.recordingID
	title := strings.TrimSpace(sess.topic)
	startedAt := sess.startedAt
	attendees := sess.withoutRoomsLocked(sess.attendees)
	sess.mu.Unlock()

	var snap recordingwire.CaptureLiveSnapshot
	var hasSnap bool
	if sess.capture != nil && recordingID != "" {
		snapCtx, cancel := context.WithTimeout(ctx, cardPersistTimeout)
		if got, err := sess.capture.LiveSnapshot(snapCtx, recordingID); err == nil {
			snap = got
			hasSnap = true
		}
		cancel()
	}

	if hasSnap {
		if snapTitle := strings.TrimSpace(snap.Title); snapTitle != "" {
			title = snapTitle
		}
		if startedAt.IsZero() && !snap.StartedAt.IsZero() {
			startedAt = snap.StartedAt
		}
		for _, a := range snap.Attendees {
			if a = strings.TrimSpace(a); a != "" && !containsString(attendees, a) {
				attendees = append(attendees, a)
			}
		}
	}

	var endedAt time.Time
	var elapsed time.Duration
	if state == larkmeetingwire.MeetingCardTranscribing || state == larkmeetingwire.MeetingCardEnded {
		end := now
		if hasSnap && !snap.EndedAt.IsZero() {
			end = snap.EndedAt.UTC()
		}
		endedAt = end
		if !startedAt.IsZero() && end.After(startedAt) {
			elapsed = end.Sub(startedAt)
		} else if hasSnap && snap.Duration > 0 {
			elapsed = time.Duration(snap.Duration * float64(time.Second))
		}
	} else if !startedAt.IsZero() && now.After(startedAt) {
		elapsed = now.Sub(startedAt)
	}

	data := larkmeetingwire.MeetingCard{
		State:       state,
		RecordingID: recordingwire.ID(recordingID),
		WebBase:     sess.svc.webBase(),
		Location:    sess.svc.userLocation(),
		Title:       title,
		StartedAt:   startedAt,
		EndedAt:     endedAt,
		Elapsed:     elapsed,
		Attendees:   attendees,
	}
	if state == larkmeetingwire.MeetingCardRecording {
		if sess.canSpeak() {
			data.CanSpeak = true
			data.Attendance = larkmeetingwire.MeetingCardAttendance(sess.currentAttendance())
		} else {
			data.SpeakUnavailable = sess.speakUnavailable()
		}
	}
	if hasSnap {
		for _, t := range snap.Topics {
			data.Topics = append(data.Topics, larkmeetingwire.MeetingCardTopic{
				Title: t.Title,
				State: larkmeetingwire.MeetingCardTopicState(t.State),
				Note:  t.Note,
			})
		}
		for _, h := range snap.Highlights {
			if txt := strings.TrimSpace(h.Text); txt != "" {
				data.Highlights = append(data.Highlights, txt)
			}
		}
		data.Materials = materialsFromArtifacts(snap.Artifacts)
	}
	return data, liveCardKept{
		cardID: strings.TrimSpace(string(snap.CardMessageID)),
		chatID: strings.TrimSpace(string(snap.CardChatID)),
		owner:  recordingwire.CaptureOwnerID(strings.TrimSpace(string(snap.Owner))),
	}
}

func (s *Service) updateRecoveredEndedCard(
	ctx context.Context,
	capPort recordingwire.Capture,
	ac recordingwire.ActiveCapture,
	title string,
	attendees []string,
	endedAt time.Time,
	duration float64,
	hasSpeech bool,
) {
	if s == nil || s.host == nil || ac.Capture.CardMessageID == "" {
		return
	}
	recID := string(ac.ID)
	rec := s.cardRec(recID)
	rec.mu.Lock()
	defer rec.mu.Unlock()

	if rec.finalVersion > 0 {
		return
	}
	if rec.messageID == "" {
		rec.messageID = string(ac.Capture.CardMessageID)
	}
	if rec.chatID == "" {
		rec.chatID = string(ac.Capture.CardChatID)
	}
	rec.owner = string(ac.Capture.Owner) // whom the meeting was recorded for, as its capture keeps it

	state := larkmeetingwire.MeetingCardEnded
	if hasSpeech {
		state = larkmeetingwire.MeetingCardTranscribing
	}

	endCopy := endedAt.UTC()
	elapsed := time.Duration(duration * float64(time.Second))
	if elapsed <= 0 && !ac.StartedAt.IsZero() && endCopy.After(ac.StartedAt) {
		elapsed = endCopy.Sub(ac.StartedAt)
	}

	data := larkmeetingwire.MeetingCard{
		State:       state,
		RecordingID: recordingwire.ID(recID),
		WebBase:     s.webBase(),
		Location:    s.userLocation(),
		Title:       title,
		StartedAt:   ac.StartedAt,
		EndedAt:     endCopy,
		Elapsed:     elapsed,
		Attendees:   attendees,
	}
	if capPort != nil {
		snapCtx, cancel := context.WithTimeout(ctx, cardPersistTimeout)
		if snap, err := capPort.LiveSnapshot(snapCtx, recID); err == nil {
			for _, t := range snap.Topics {
				data.Topics = append(data.Topics, larkmeetingwire.MeetingCardTopic{Title: t.Title, State: larkmeetingwire.MeetingCardTopicState(t.State), Note: t.Note})
			}
			for _, h := range snap.Highlights {
				if txt := strings.TrimSpace(h.Text); txt != "" {
					data.Highlights = append(data.Highlights, txt)
				}
			}
			data.Materials = materialsFromArtifacts(snap.Artifacts)
		}
		cancel()
	}

	if _, _, err := s.deliverCardLocked(ctx, rec, recID, data, capPort, nil); err != nil {
		s.logf("meetingbot: update recovered ended card failed recording=%s: %v", recID, err)
	}
}

// OnMinutesReady transforms the owner's live meeting card into the final minutes card in place
// once meeting minutes are written. It returns true for Lark meeting-bot recordings so the generic
// Feishu minutes-ready push is suppressed and the owner never receives duplicate cards.
func (s *Service) OnMinutesReady(ctx context.Context, rec recordingwire.Recording, minutes recordingwire.Minutes) bool {
	if s == nil || s.host == nil || !isLarkMeetingRecording(rec) {
		return false
	}
	// Respect the meetings switch and mesh member role: never send/update Feishu meeting cards when off,
	// and still return true so the legacy generic Feishu notice does not leak through for meeting-bot recordings.
	if !s.host.MeetingsEnabled() || s.host.IsMember() {
		return true
	}

	recID := string(rec.ID)
	capPort := s.host.Capture()
	card := s.cardRec(recID)

	version := minutes.Version
	if version <= 0 {
		version = 1
	}

	card.mu.Lock()
	if card.finalVersion >= version {
		card.mu.Unlock()
		return true
	}
	if version > card.targetFinalVersion {
		card.targetFinalVersion = version
	}
	// Whom the meeting was recorded for, as its capture keeps it (never the session's memory, nor the owner paired now):
	// with none known, nothing is sent.
	card.owner = ""
	if rec.Conv != nil && rec.Conv.Capture != nil {
		card.owner = string(rec.Conv.Capture.Owner)
		if card.messageID == "" {
			card.messageID = string(rec.Conv.Capture.CardMessageID)
			card.chatID = string(rec.Conv.Capture.CardChatID)
		}
	}
	if (card.owner == "" || card.messageID == "") && capPort != nil {
		snapCtx, cancel := context.WithTimeout(ctx, cardPersistTimeout)
		if snap, err := capPort.LiveSnapshot(snapCtx, recID); err == nil {
			if card.owner == "" {
				card.owner = string(snap.Owner)
			}
			if card.messageID == "" && snap.CardMessageID != "" {
				card.messageID = string(snap.CardMessageID)
				if card.chatID == "" {
					card.chatID = string(snap.CardChatID)
				}
			}
		}
		cancel()
	}

	data := s.buildFinalCardData(ctx, rec, minutes, capPort)
	_, retryable, err := s.deliverCardLocked(ctx, card, recID, data, capPort, nil)
	if err == nil {
		card.finalVersion = version
		card.mu.Unlock()
		return true
	}
	s.logf("meetingbot: final minutes card update failed recording=%s version=%d: %v", recID, version, err)
	card.mu.Unlock()

	if retryable {
		s.scheduleFinalCardRetry(recID, version, data, capPort)
	}
	return true
}

func (s *Service) scheduleFinalCardRetry(recordingID string, version int, data larkmeetingwire.MeetingCard, capPort recordingwire.Capture) {
	runCtx := s.baseContext(context.Background())
	if runCtx.Err() != nil {
		return
	}
	delays := s.cardRetrySchedule()
	if len(delays) > cardFinalRetryAttempts {
		delays = delays[:cardFinalRetryAttempts]
	}
	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		card := s.cardRec(recordingID)
		for attempt, delay := range delays {
			timer := time.NewTimer(delay)
			select {
			case <-runCtx.Done():
				timer.Stop()
				return
			case <-timer.C:
			}
			card.mu.Lock()
			if card.finalVersion >= version || card.targetFinalVersion > version || card.gone {
				card.mu.Unlock()
				return
			}
			_, retryable, err := s.deliverCardLocked(runCtx, card, recordingID, data, capPort, nil)
			if err == nil {
				card.finalVersion = version
				card.mu.Unlock()
				return
			}
			s.logf("meetingbot: final minutes card retry %d failed recording=%s version=%d: %v", attempt+1, recordingID, version, err)
			card.mu.Unlock()
			if !retryable {
				return
			}
		}
	}()
}

func (s *Service) buildFinalCardData(ctx context.Context, rec recordingwire.Recording, m recordingwire.Minutes, capPort recordingwire.Capture) larkmeetingwire.MeetingCard {
	title := strings.TrimSpace(m.Title)
	if title == "" {
		title = strings.TrimSpace(rec.Renamed)
	}
	if title == "" {
		title = strings.TrimSpace(rec.Title)
	}
	if title == "" {
		title = strings.TrimSpace(rec.Name)
	}

	startedAt := m.Start
	if startedAt.IsZero() {
		startedAt = rec.StartedAt
	}
	var endedAt time.Time
	if !m.End.IsZero() {
		endedAt = m.End
	} else if rec.EndedAt != nil && !rec.EndedAt.IsZero() {
		endedAt = *rec.EndedAt
	}
	var elapsed time.Duration
	if !startedAt.IsZero() && !endedAt.IsZero() && endedAt.After(startedAt) {
		elapsed = endedAt.Sub(startedAt)
	} else if rec.Duration > 0 {
		elapsed = time.Duration(rec.Duration * float64(time.Second))
	}

	attendees := append([]string(nil), m.Attendees...)
	if len(attendees) == 0 && rec.Calendar != nil {
		attendees = append(attendees, rec.Calendar.Attendees...)
	}

	var headline string
	var conclusions []string
	if m.Overview != nil {
		headline = strings.TrimSpace(m.Overview.Headline)
		for _, c := range m.Overview.Conclusions {
			if t := strings.TrimSpace(c.Text); t != "" {
				conclusions = append(conclusions, t)
			}
		}
	}

	decisions := make([]string, 0, len(m.Decisions))
	for _, d := range m.Decisions {
		if t := strings.TrimSpace(d.Text); t != "" {
			decisions = append(decisions, t)
		}
	}

	if len(conclusions) == 0 && len(decisions) == 0 {
		for _, p := range m.Points {
			if t := strings.TrimSpace(p.Text); t != "" {
				conclusions = append(conclusions, t)
			}
		}
	}

	actions := make([]larkmeetingwire.MeetingCardAction, 0, len(m.Actions))
	for _, a := range m.Actions {
		by := strings.TrimSpace(a.By)
		if by == "" {
			by = strings.TrimSpace(a.DueDate)
		}
		actions = append(actions, larkmeetingwire.MeetingCardAction{
			Who:  a.Who,
			What: a.What,
			By:   by,
		})
	}

	openItems := make([]string, 0, len(m.Open))
	for _, o := range m.Open {
		if t := strings.TrimSpace(o.Text); t != "" {
			openItems = append(openItems, t)
		}
	}

	materials := materialsFromReferences(m.References)
	if len(materials) == 0 && capPort != nil {
		artCtx, cancel := context.WithTimeout(ctx, cardPersistTimeout)
		if arts, err := capPort.Artifacts(artCtx, string(rec.ID)); err == nil && len(arts) > 0 {
			materials = materialsFromArtifacts(arts)
		}
		cancel()
	}

	return larkmeetingwire.MeetingCard{
		State:       larkmeetingwire.MeetingCardFinal,
		RecordingID: rec.ID,
		WebBase:     s.webBase(),
		Location:    s.userLocation(),
		Title:       title,
		StartedAt:   startedAt,
		EndedAt:     endedAt,
		Elapsed:     elapsed,
		Attendees:   attendees,
		Headline:    headline,
		Conclusions: conclusions,
		Decisions:   decisions,
		Actions:     actions,
		OpenItems:   openItems,
		Materials:   materials,
	}
}

func materialsFromArtifacts(arts []recordingwire.Artifact) []larkmeetingwire.MeetingCardMaterial {
	if len(arts) == 0 {
		return nil
	}
	out := make([]larkmeetingwire.MeetingCardMaterial, 0, len(arts))
	for _, a := range arts {
		out = append(out, larkmeetingwire.MeetingCardMaterial{
			N:                a.N,
			Kind:             a.Kind,
			Title:            a.Title,
			URL:              a.URL,
			Sharer:           a.Sharer,
			HasImage:         a.HasImage,
			Cited:            a.Cited,
			UnreadableReason: a.UnreadableReason,
		})
	}
	return out
}

func materialsFromReferences(refs []recordingwire.MinutesReference) []larkmeetingwire.MeetingCardMaterial {
	if len(refs) == 0 {
		return nil
	}
	out := make([]larkmeetingwire.MeetingCardMaterial, 0, len(refs))
	for _, r := range refs {
		out = append(out, larkmeetingwire.MeetingCardMaterial{
			N:                r.N,
			Kind:             r.Kind,
			Title:            r.Title,
			URL:              r.URL,
			Sharer:           r.Sharer,
			HasImage:         r.HasImage,
			Cited:            r.Cited,
			UnreadableReason: r.UnreadableReason,
		})
	}
	return out
}

func isLarkMeetingRecording(r recordingwire.Recording) bool {
	if r.Device == recordingwire.DeviceLark {
		return true
	}
	return r.Conv != nil && r.Conv.Capture != nil && r.Conv.Capture.Kind == recordingwire.CaptureKindLark
}
