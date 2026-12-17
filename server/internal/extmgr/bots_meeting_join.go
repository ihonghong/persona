package extmgr

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/botport"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/larkmeetingwire"
	"github.com/nwverse/persona/server/internal/meetingwire"
)

// Joining a Feishu meeting the owner picks (#32149, docs/protocol/protocol.md "Joining a Feishu meeting the owner
// picks"): the routes the apps call to send the meeting bot into the one meeting the owner picks in Persona, by its
// number or from their Feishu calendar, and the lark_meeting_join feature that tells the apps they may offer it. The
// Lark meeting service (internal/modules/lark/meetingbot meeting_join.go) does the work; what it asks of the manager
// for it is larkMeetingHost's (larkmeeting_host.go). The bot never joins a meeting on its own because the owner is in it.

// larkMeetingJoinFeature is the hello feature the apps show the Feishu meeting option by.
const larkMeetingJoinFeature = "lark_meeting_join"

// Refusal codes of the routes.
const (
	codeLarkMeetingJoinOff        = "lark_meeting_join_off"
	codeInvalidMeetingNo          = "invalid_meeting_no"
	codeLarkCalendarFailed        = "lark_calendar_failed"
	codeLarkCalendarGrantOff      = "lark_calendar_grant_unavailable"
	codeLarkMeetingJoinNotFound   = "join_not_found"
	codeLarkMeetingJoinForbidden  = "forbidden"
	larkMeetingJoinBodyLimit      = 16 << 10
	larkMeetingJoinRequestTimeout = 45 * time.Second
)

// larkMeetingJoinOn reports whether the bot can join a meeting the owner picks here now: the lark module is on, the bot
// is enabled and paired with meetings turned on, and this is not a member's hub.
func (h *Manager) larkMeetingJoinOn() bool {
	if h == nil || !botport.Available(h.modules()) || h.isMember() {
		return false
	}
	return larkMeetingHost{h}.MeetingsEnabled()
}

func (h *Manager) larkMeetingJoinRoutes(api *http.ServeMux) {
	api.HandleFunc("POST /api/v1/meetings/lark/join", h.postLarkMeetingJoin)
	api.HandleFunc("GET /api/v1/meetings/lark/join/{id}", h.getLarkMeetingJoin)
	api.HandleFunc("GET /api/v1/meetings/lark/upcoming", h.getLarkMeetingsUpcoming)
	api.HandleFunc("POST /api/v1/meetings/lark/calendar-grant", h.postLarkCalendarGrant)
}

// larkMeetingCaller lets through only the owner's own signed-in apps: sending the bot into a meeting and reading the
// owner's calendar are theirs alone (no pairing token, no extension, no answer-only device).
func larkMeetingCaller(w http.ResponseWriter, r *http.Request) bool {
	if byOwnDevice(r.Context()) && principalOf(r.Context()).Extension == "" {
		return true
	}
	writeErrCode(w, http.StatusForbidden, codeLarkMeetingJoinForbidden, i18n.Err("hub-meeting_join.forbidden"))
	return false
}

// writeLarkMeetingJoinErr answers err of the meeting service as its refusal.
func writeLarkMeetingJoinErr(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, larkmeetingwire.ErrJoinOff):
		writeErrCode(w, http.StatusConflict, codeLarkMeetingJoinOff, i18n.Err("hub-meeting_join.err_off"))
	case errors.Is(err, larkmeetingwire.ErrBadMeetingNo):
		writeErrCode(w, http.StatusBadRequest, codeInvalidMeetingNo, i18n.Err("hub-meeting_join.err_meeting_no"))
	case errors.Is(err, larkmeetingwire.ErrBadPassword):
		writeErrCode(w, http.StatusBadRequest, codeInvalidMeetingNo, i18n.Err("hub-meeting_join.err_password"))
	case errors.Is(err, larkmeetingwire.ErrCalendarGrantUnavailable):
		writeErrCode(w, http.StatusServiceUnavailable, codeLarkCalendarGrantOff, i18n.Err("hub-meeting_join.err_grant_unavailable"))
	default:
		writeErrCode(w, http.StatusBadGateway, codeLarkCalendarFailed, i18n.Err("hub-meeting_join.err_calendar"))
	}
}

// postLarkMeetingJoin is POST /api/v1/meetings/lark/join.
func (h *Manager) postLarkMeetingJoin(w http.ResponseWriter, r *http.Request) {
	if !larkMeetingCaller(w, r) {
		return
	}
	var req larkmeetingwire.LarkMeetingJoinRequest
	body, err := io.ReadAll(io.LimitReader(r.Body, larkMeetingJoinBodyLimit+1))
	if err != nil || len(body) > larkMeetingJoinBodyLimit || json.Unmarshal(body, &req) != nil {
		writeErrCode(w, http.StatusBadRequest, codeInvalidMeetingNo, i18n.Err("hub-meeting_join.err_meeting_no"))
		return
	}
	if !h.larkMeetingJoinOn() {
		writeLarkMeetingJoinErr(w, larkmeetingwire.ErrJoinOff)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), larkMeetingJoinRequestTimeout)
	defer cancel()
	out, err := h.joinLarkMeeting(ctx, req)
	if err != nil {
		writeLarkMeetingJoinErr(w, err)
		return
	}
	h.auditBot(r.Context(), botRecord{action: auditBotMeetingJoin, detail: map[string]any{"state": string(out.State),
		"reason": string(out.Reason), "calendar": req.EventID != ""}})
	writeJSON(w, out)
}

// joinLarkMeeting joins the meeting req names through the meetings layer's hold (JoinThrough), so the assistant is in
// one meeting at a time across this route, the meetings routes and the bookings: while another meeting holds it, the
// answer is a failed join (bot_busy) and Feishu is not asked. The hold follows the join (its wait, its meeting) until
// the bot lets it go, and a wait or a meeting of an older joining generation is the meetings layer's to revoke. A build
// whose meeting service is no meeting provider joins as before.
func (h *Manager) joinLarkMeeting(ctx context.Context, req larkmeetingwire.LarkMeetingJoinRequest) (larkmeetingwire.LarkMeetingJoin, error) {
	svc := h.larkMeeting()
	p := svc.MeetingProvider()
	if p == nil {
		return svc.JoinByNumber(ctx, req)
	}
	no, ok := larkmeetingwire.ParseMeetingNo(req.MeetingNo)
	if !ok {
		return larkmeetingwire.LarkMeetingJoin{}, larkmeetingwire.ErrBadMeetingNo
	}
	var (
		out    larkmeetingwire.LarkMeetingJoin
		askErr error
		asked  bool
	)
	ask := func(ctx context.Context, order meetingwire.JoinOrder) (meetingwire.MeetingJoin, error) {
		asked = true
		out, askErr = svc.JoinByNumberFor(ctx, req, order)
		switch {
		case askErr == nil:
			return meetingwire.MeetingJoin{Provider: p.ID(), JoinID: meetingwire.MeetingJoinID(out.RecordingID),
				State: meetingwire.MeetingJoinState(out.State), GiveUpAt: out.GiveUpAt}, nil
		case errors.Is(askErr, larkmeetingwire.ErrJoinOff):
			return meetingwire.MeetingJoin{}, meetingwire.ErrOff
		case errors.Is(askErr, larkmeetingwire.ErrBadMeetingNo), errors.Is(askErr, larkmeetingwire.ErrBadPassword):
			return meetingwire.MeetingJoin{}, meetingwire.ErrBadInput
		}
		return meetingwire.MeetingJoin{}, askErr
	}
	what := meetingwire.JoinOrder{Meeting: no, Event: meetingwire.MeetingEventID(req.EventID)}
	busy, err := h.meetings().JoinThrough(ctx, p.ID(), what, ask)
	if !asked && errors.Is(err, meetingwire.ErrNotReady) && svc.WaitRestored(ctx) {
		// The bot was still restoring what it kept before a restart (a pick then always waited for it): asked again.
		busy, err = h.meetings().JoinThrough(ctx, p.ID(), what, ask)
	}
	switch {
	case asked:
		return out, askErr // the join's own answer, as the route always gave it
	case errors.Is(err, meetingwire.ErrNotFound):
		return svc.JoinByNumber(ctx, req) // the meetings layer has no such provider: nothing else holds the assistant
	case errors.Is(err, meetingwire.ErrOff):
		return larkmeetingwire.LarkMeetingJoin{}, larkmeetingwire.ErrJoinOff
	case busy:
		return h.larkJoinRefused(ctx, larkmeetingwire.LarkMeetingJoinReasonBotBusy), nil
	case err != nil:
		// Joining moved on, cannot tell yet, or the hold could not be kept: Feishu is not asked.
		h.logf("meetings: holding the assistant for a Feishu join: %v", err)
		return h.larkJoinRefused(ctx, larkmeetingwire.LarkMeetingJoinReasonJoinFailed), nil
	}
	return out, nil
}

// larkJoinRefused is the failed join of reason (bot_busy or join_failed) the route answers when Feishu was not asked.
func (h *Manager) larkJoinRefused(ctx context.Context, reason larkmeetingwire.LarkMeetingJoinReason) larkmeetingwire.LarkMeetingJoin {
	lang := i18n.From(ctx).Or(h.userLang())
	key := "hub-meeting_join.reason_join_failed"
	if reason == larkmeetingwire.LarkMeetingJoinReasonBotBusy {
		key = "hub-meeting_join.reason_bot_busy"
	}
	return larkmeetingwire.LarkMeetingJoin{State: larkmeetingwire.LarkMeetingJoinStateFailed, Reason: reason,
		Message: i18n.T(lang, key), Retryable: true, Action: larkmeetingwire.LarkMeetingJoinActionNone}
}

// getLarkMeetingJoin is GET /api/v1/meetings/lark/join/{id}.
func (h *Manager) getLarkMeetingJoin(w http.ResponseWriter, r *http.Request) {
	if !larkMeetingCaller(w, r) {
		return
	}
	if !h.larkMeetingJoinOn() {
		writeLarkMeetingJoinErr(w, larkmeetingwire.ErrJoinOff)
		return
	}
	id := larkmeetingwire.LarkJoinRecordingID(strings.TrimSpace(r.PathValue("id")))
	out, ok := h.larkMeeting().JoinStatus(r.Context(), id)
	if !ok {
		writeErrCode(w, http.StatusNotFound, codeLarkMeetingJoinNotFound, i18n.Err("hub-meeting_join.err_not_found"))
		return
	}
	writeJSON(w, out)
}

// getLarkMeetingsUpcoming is GET /api/v1/meetings/lark/upcoming.
func (h *Manager) getLarkMeetingsUpcoming(w http.ResponseWriter, r *http.Request) {
	if !larkMeetingCaller(w, r) {
		return
	}
	if !h.larkMeetingJoinOn() {
		writeLarkMeetingJoinErr(w, larkmeetingwire.ErrJoinOff)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), larkMeetingJoinRequestTimeout)
	defer cancel()
	out, err := h.larkMeeting().Upcoming(ctx)
	if err != nil {
		if !errors.Is(err, larkmeetingwire.ErrJoinOff) {
			h.logf("meetings: reading the owner's Feishu calendar: %v", err)
		}
		writeLarkMeetingJoinErr(w, err)
		return
	}
	writeJSON(w, out)
}

// postLarkCalendarGrant is POST /api/v1/meetings/lark/calendar-grant.
func (h *Manager) postLarkCalendarGrant(w http.ResponseWriter, r *http.Request) {
	if !larkMeetingCaller(w, r) {
		return
	}
	if !h.larkMeetingJoinOn() {
		writeLarkMeetingJoinErr(w, larkmeetingwire.ErrJoinOff)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), larkMeetingJoinRequestTimeout)
	defer cancel()
	out, err := h.larkMeeting().AskCalendarGrant(ctx)
	if err != nil {
		h.logf("meetings: asking the owner to authorize the calendar: %v", err)
		writeLarkMeetingJoinErr(w, err)
		return
	}
	h.auditBot(r.Context(), botRecord{action: auditBotMeetingCalendarGrant})
	writeJSON(w, out)
}
