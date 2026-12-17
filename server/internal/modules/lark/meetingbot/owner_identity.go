package meetingbot

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/botcard"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/larkmeetingwire"
	"github.com/nwverse/persona/server/internal/larksyncwire"
)

// Asking as the owner (docs/extensions/bots.md "When Feishu refuses the bot's audio"): Feishu refuses some meetings'
// live audio to the bot's app identity (121005 from the realtime endpoint, #28501) and opens it to a person who may see
// the meeting. After the app is refused, the endpoint is asked again as the owner, with the owner's user access token
// for the bot's app:
//
//  1. a token the owner granted (refreshed silently when it must be) is used at once: no card, no message;
//  2. only when there is none to use (never granted, or its refresh was refused) the owner gets one card with a link
//     that authorizes in one tap, at most once per meeting (kept in the meeting's capture, so a restart sends none
//     either), and only after the join grace (a refusal in the first seconds may be the join race); while the meeting
//     runs it waits for the grant and asks again at once when it comes, and once it ends it waits no more;
//  3. until then, or if the owner never taps, the app's identity goes on as before (probing on #28501's schedule);
//  4. when neither identity gets the audio, the meeting goes on from Feishu's captions (captions_ask.go).
//
// The log says which identity got the endpoint or was refused, never the token or the endpoint's URL.

// Identities the realtime endpoint is asked with, as the log names them.
const (
	identityApp  = "app"
	identityUser = "user"
)

// User access token refusals (larkauth's tokenRefusedCodes): the tenant token's own codes a user token gets too, and
// the user token's invalid (99991668) and expired (99991677).
const (
	codeUserTokenInvalid = 99991668
	codeUserTokenExpired = 99991677
)

// userTokenGone says whether code refuses the user access token a call was made with: one a refresh may cure.
func userTokenGone(code int) bool {
	return botcard.TokenGone(code) || code == codeUserTokenInvalid || code == codeUserTokenExpired
}

// ownerGrantHost is what the extension manager offers of the owner's grant (extmgr larkMeetingHost); a host without it
// asks as the app only.
type ownerGrantHost interface {
	// OwnerMeetingToken is owner's user access token (owner: the open id the gate answered, toOwner), refreshed
	// silently when it ends soon or was refused (refused: the token a call saw refused). ok false (err nil): there is
	// none to use and the owner must authorize, or owner is not the owner paired now with joining meetings on, whose
	// token alone the host gives.
	OwnerMeetingToken(ctx context.Context, owner, refused string) (token string, ok bool, err error)
	// AskOwnerMeetingGrant starts owner's one-tap authorization, or joins the one under way, and gives its page; done
	// runs once it is in, while ctx (the waiting meeting's life) has not ended. An error when owner is not the owner
	// paired now with joining meetings on.
	AskOwnerMeetingGrant(ctx context.Context, owner string, done func()) (link string, err error)
	// AwaitOwnerMeetingGrant joins owner's authorization under way without starting one; false when there is none, or
	// owner is not the owner paired now with joining meetings on.
	AwaitOwnerMeetingGrant(ctx context.Context, owner string, done func()) bool
}

// ownerMarker is a capture port that keeps, in the meeting's capture, that its owner was asked (the recording module's
// capturePort): a restarted hub reads it back from ActiveCaptures.
type ownerMarker interface {
	MarkCaptureOwnerAsked(ctx context.Context, id string, at time.Time) error
}

// userEndpointClient is a meeting client that can ask the realtime endpoint as a user (feishubot.Client).
type userEndpointClient interface {
	RealtimeEndpointAsUser(ctx context.Context, meetingID, userToken string) (larkmeetingwire.RealtimeEndpoint, error)
}

// ownerAsked is the meetings whose owner got the authorization card (by recording id, which a re-invite and a restart
// keep), so a second session of the same meeting never sends a second one.
type ownerAsked struct {
	mu   sync.Mutex
	sent map[string]bool
}

// claim reports whether recordingID's card is still to send, and marks it sent.
func (o *ownerAsked) claim(recordingID string) bool {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.sent[recordingID] {
		return false
	}
	o.markLocked(recordingID)
	return true
}

// seed records that recordingID's card went out before a restart (its capture says so).
func (o *ownerAsked) seed(recordingID string) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.markLocked(recordingID)
}

func (o *ownerAsked) markLocked(recordingID string) {
	if o.sent == nil {
		o.sent = map[string]bool{}
	}
	o.sent[recordingID] = true
}

// realtimeState is a session's part in asking for the meeting's live audio as one identity or the other.
type realtimeState struct {
	mu sync.Mutex
	// asUser: the owner's identity got the endpoint last; it is asked first from then on.
	asUser bool
	// granted is the identity that got the endpoint last, for logging a change only.
	granted string
	// wake is signalled when the owner's grant came in: a refused meeting asks again at once.
	wake chan struct{}
	// noGrantLogged: the log said once that the owner has not authorized (the extension asks every few seconds).
	noGrantLogged bool
	// life is the session's audio stream (runAudioStream's context): what waits for the owner ends with it.
	life context.Context
	// waiting: this session asked the owner, or joined the ask under way (one way or the other, once).
	waiting bool
}

func (r *realtimeState) wakeCh() chan struct{} {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.wake == nil {
		r.wake = make(chan struct{}, 1)
	}
	return r.wake
}

// setLife keeps the audio stream's context: asking the owner and waiting for the grant end with it.
func (r *realtimeState) setLife(ctx context.Context) {
	r.mu.Lock()
	r.life = ctx
	r.mu.Unlock()
}

// realtimeEndpoint asks Feishu for the meeting's realtime endpoint: as the app, and after the app is refused as the
// owner (first as the owner once that identity has worked). refused says the app was refused and the owner's identity
// did not get it either (refused too, or not granted); err is the last failure when there is no endpoint.
func (sess *session) realtimeEndpoint(ctx context.Context, meetingID, recordingID string) (ep larkmeetingwire.RealtimeEndpoint, refused bool, err error) {
	rt := &sess.realtime
	rt.mu.Lock()
	userFirst := rt.asUser
	rt.mu.Unlock()
	if userFirst {
		ep, userTried, uerr := sess.realtimeAsOwner(ctx, meetingID, recordingID)
		if uerr == nil {
			return ep, false, nil
		}
		if userTried {
			rt.mu.Lock()
			rt.asUser = false
			rt.mu.Unlock()
		}
	}
	ep, err = sess.client.RealtimeEndpoint(ctx, meetingID)
	if err == nil && ep.WebSocketURL() != "" {
		sess.realtimeGranted(identityApp, meetingID, recordingID)
		return ep, false, nil
	}
	sess.svc.logf("meetingbot: fetch realtime endpoint failed meeting_id=%s recording=%s identity=%s%s",
		meetingID, recordingID, identityApp, formatRealtimeEndpointFailure(ep, err))
	if !isRealtimeRefused(err) {
		return larkmeetingwire.RealtimeEndpoint{}, false, err
	}
	if userFirst {
		return larkmeetingwire.RealtimeEndpoint{}, true, err // the owner was asked first and did not get it either
	}
	uep, _, uerr := sess.realtimeAsOwner(ctx, meetingID, recordingID)
	if uerr == nil {
		return uep, false, nil
	}
	return larkmeetingwire.RealtimeEndpoint{}, true, err
}

// realtimeAsOwner asks the realtime endpoint as the owner. tried says a user token was sent; a meeting without one
// to use asks the owner to authorize (askOwnerOnce). A token Feishu refuses as a token is refreshed and tried once
// more; a refresh that is refused asks the owner at once.
func (sess *session) realtimeAsOwner(ctx context.Context, meetingID, recordingID string) (ep larkmeetingwire.RealtimeEndpoint, tried bool, err error) {
	grants, ok := sess.svc.host.(ownerGrantHost)
	uc, ok2 := sess.client.(userEndpointClient)
	if !ok || !ok2 {
		return ep, false, errRealtimeRefused
	}
	owner, ok := sess.asOwner()
	if !ok {
		// Joining is off, the meeting is another owner's (or not known) or its pick was revoked: the owner paired now
		// is not asked for, and their token not used.
		return ep, false, errRealtimeRefused
	}
	tok, have, err := grants.OwnerMeetingToken(ctx, owner, "")
	if err != nil {
		sess.svc.logf("meetingbot: the owner's identity is unavailable meeting_id=%s recording=%s: %s",
			meetingID, recordingID, errCategory(err))
		return ep, false, err
	}
	if !have {
		sess.noOwnerGrant(meetingID, recordingID)
		return ep, false, errRealtimeRefused
	}
	if now, ok := sess.asOwner(); !ok || now != owner {
		return larkmeetingwire.RealtimeEndpoint{}, false, errRealtimeRefused
	}
	ep, err = uc.RealtimeEndpointAsUser(ctx, meetingID, tok)
	if err != nil && userTokenGone(botcard.ErrorCode(err)) {
		sess.svc.logf("meetingbot: the owner's token was refused meeting_id=%s recording=%s%s; refreshing",
			meetingID, recordingID, formatRealtimeEndpointFailure(ep, err))
		if now, ok := sess.asOwner(); !ok || now != owner {
			return larkmeetingwire.RealtimeEndpoint{}, true, errRealtimeRefused
		}
		var rerr error
		tok, have, rerr = grants.OwnerMeetingToken(ctx, owner, tok)
		switch {
		case rerr != nil:
			return larkmeetingwire.RealtimeEndpoint{}, true, rerr
		case !have: // the refresh was refused: the owner authorizes again, asked now rather than at the next probe
			sess.noOwnerGrant(meetingID, recordingID)
			return larkmeetingwire.RealtimeEndpoint{}, true, errRealtimeRefused
		}
		if now, ok := sess.asOwner(); !ok || now != owner {
			return larkmeetingwire.RealtimeEndpoint{}, true, errRealtimeRefused
		}
		ep, err = uc.RealtimeEndpointAsUser(ctx, meetingID, tok)
	}
	if err == nil && ep.WebSocketURL() != "" {
		sess.realtime.mu.Lock()
		sess.realtime.asUser = true
		sess.realtime.mu.Unlock()
		sess.realtimeGranted(identityUser, meetingID, recordingID)
		return ep, true, nil
	}
	sess.svc.logf("meetingbot: fetch realtime endpoint failed meeting_id=%s recording=%s identity=%s%s",
		meetingID, recordingID, identityUser, formatRealtimeEndpointFailure(ep, err))
	if err == nil {
		err = errRealtimeRefused
	}
	return larkmeetingwire.RealtimeEndpoint{}, true, err
}

// noOwnerGrant: the owner has no grant to use for this meeting; logged once, and the owner is asked (askOwnerOnce).
func (sess *session) noOwnerGrant(meetingID, recordingID string) {
	sess.realtime.mu.Lock()
	first := !sess.realtime.noGrantLogged
	sess.realtime.noGrantLogged = true
	sess.realtime.mu.Unlock()
	if first {
		sess.svc.logf("meetingbot: no owner authorization for realtime audio meeting_id=%s recording=%s", meetingID, recordingID)
	}
	sess.askOwnerOnce(recordingID)
}

// realtimeGranted logs which identity got the endpoint, when it changed.
func (sess *session) realtimeGranted(identity, meetingID, recordingID string) {
	sess.realtime.mu.Lock()
	changed := sess.realtime.granted != identity
	sess.realtime.granted = identity
	sess.realtime.mu.Unlock()
	if changed {
		sess.svc.logf("meetingbot: realtime endpoint granted meeting_id=%s recording=%s identity=%s", meetingID, recordingID, identity)
	}
}

// askOwnerOnce has this session wait for the owner's grant, past the join grace and once a session: the first session
// of a meeting to get here sends the owner the card (kept in the capture, so a restart sends none); a later one (a
// re-invite, or the session a restart recovered) joins the authorization under way without a card. The waiting ends
// with the session's audio stream, and the ask runs on its own goroutine (the extension's ask is answered now); no card
// goes out once the stream has ended.
func (sess *session) askOwnerOnce(recordingID string) {
	if !sess.pastRealtimeJoinGrace() {
		return
	}
	grants, ok := sess.svc.host.(ownerGrantHost)
	if _, owned := sess.asOwner(); !ok || !owned {
		return // nobody to ask for this meeting now (toOwner): asked again at the next probe
	}
	rt := &sess.realtime
	rt.mu.Lock()
	life := rt.life
	if rt.waiting || life == nil || life.Err() != nil {
		rt.mu.Unlock()
		return
	}
	rt.waiting = true
	rt.mu.Unlock()
	wake := rt.wakeCh()
	done := func() {
		if life.Err() != nil {
			return
		}
		sess.svc.logf("meetingbot: the owner authorized realtime audio recording=%s; asking again", recordingID)
		select {
		case wake <- struct{}{}:
		default:
		}
	}
	if !sess.svc.owners.claim(recordingID) {
		// The owner was asked for this meeting already (before a restart, or by another session): wait for the same.
		if owner, ok := sess.asOwner(); ok && grants.AwaitOwnerMeetingGrant(life, owner, done) {
			sess.svc.logf("meetingbot: waiting for the owner's authorization asked earlier recording=%s", recordingID)
		}
		return
	}
	sess.audioWG.Add(1)
	go func() {
		defer sess.audioWG.Done()
		if marker, ok := sess.capture.(ownerMarker); ok {
			markCtx, cancel := context.WithTimeout(life, meetingCallTimeout)
			if err := marker.MarkCaptureOwnerAsked(markCtx, recordingID, sess.svc.clock().UTC()); err != nil {
				sess.svc.logf("meetingbot: keeping that the owner was asked failed recording=%s: %s", recordingID, errCategory(err))
			}
			cancel()
		}
		owner, ok := sess.asOwner()
		if !ok {
			return // the owner paired now is not whom the meeting is for, or joining went off meanwhile: nobody is asked
		}
		link, err := grants.AskOwnerMeetingGrant(life, owner, done)
		if life.Err() != nil {
			return // the meeting ended meanwhile: no card for it
		}
		if err != nil || link == "" {
			sess.svc.logf("meetingbot: cannot ask the owner to authorize recording=%s: %s; going on as the app",
				recordingID, errCategory(err))
			return
		}
		sess.sendOwnerGrantCard(life, recordingID, link)
	}()
}

// sendOwnerGrantCard sends the owner the card whose button authorizes Persona to hear the meeting as them.
func (sess *session) sendOwnerGrantCard(ctx context.Context, recordingID, link string) {
	lang := sess.svc.host.UserLang()
	sess.mu.Lock()
	title := sess.topic
	sess.mu.Unlock()
	if title == "" {
		title = i18n.T(lang, "botcard-meeting.default_title")
	}
	card := botcard.NewCard(i18n.T(lang, "botcard-meeting.owner_grant_title"), botcard.Orange, i18n.T(lang, "botcard-meeting.owner_grant_title")).
		Markdown(botcard.EscapeMarkdown(i18n.T(lang, "botcard-meeting.owner_grant_body", i18n.Args{"title": title}))).
		Buttons(botcard.LinkBtn(i18n.T(lang, "botcard-meeting.owner_grant_button"), link)).
		Note(i18n.T(lang, "botcard-meeting.owner_grant_note"))
	client, ownerOpenID, _, ok := sess.toOwner()
	if !ok || ownerOpenID == "" {
		return // nobody to ask: joining is off, the meeting is another owner's (or not known) or its pick was revoked
	}
	sendCtx, cancel := context.WithTimeout(ctx, cardCallTimeout)
	defer cancel()
	if _, _, err := client.SendUser(sendCtx, ownerOpenID, botcard.TypeInteractive, card.JSON(), ownerGrantUUID(recordingID)); err != nil {
		sess.svc.logf("meetingbot: sending the owner's authorization card failed recording=%s: %s", recordingID, errCategory(err))
		return
	}
	sess.svc.logf("meetingbot: asked the owner to authorize realtime audio recording=%s", recordingID)
}

// realtimeWait waits d, or less when the owner's grant came in; false when ctx or done ended first.
func (sess *session) realtimeWait(ctx context.Context, done <-chan struct{}, d time.Duration) bool {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-done:
		return false
	case <-timer.C:
	case <-sess.realtime.wakeCh():
	}
	return true
}

// ownerGrantUUID is the authorization card's send-once id for recording (Feishu takes at most 50 characters).
func ownerGrantUUID(recordingID string) string {
	sum := sha256.Sum256([]byte("persona-owner-grant:" + recordingID))
	return "owner-grant-" + hex.EncodeToString(sum[:16])
}

// errCategory is err as the log may say it: a sanitized category, never its text (which may hold a URL or a token).
func errCategory(err error) string {
	if err == nil {
		return "none"
	}
	var le *larksyncwire.Error
	if errors.As(err, &le) && le != nil && le.Kind != "" {
		return le.Kind
	}
	return classifyRealtimeEndpointFailure(larkmeetingwire.RealtimeEndpoint{}, err).category
}
