package extmgr

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/meetings"
	"github.com/nwverse/persona/server/internal/meetingwire"
)

// The assistant's online meetings at any provider (docs/protocol/protocol.md "Meetings: joining and booking ahead"):
// the routes the apps call to list the owner's upcoming meetings, send the assistant into one now, book one (or a
// whole repeating series) ahead, and set the owner's auto-join rules, and the meetings_join feature that tells the apps
// they may. The meetings layer
// (internal/meetings) does the work over the providers this build has (meetingProviders: each module's seam); the
// manager keeps its bookings in its settings, sealed as its other secrets.

// meetingsJoinFeature is the hello feature the apps offer joining and booking meetings by.
const meetingsJoinFeature = "meetings_join"

// Refusal codes of the meetings routes (meetingwire.MeetingsErrorCode).
const (
	codeMeetingsInvalid          = "invalid_request"
	codeMeetingsForbidden        = "forbidden"
	codeMeetingsOff              = "meetings_off"
	codeMeetingsNotFound         = "not_found"
	codeMeetingsCalendarFailed   = "calendar_failed"
	codeMeetingsGrantUnavailable = "calendar_grant_unavailable"
	codeMeetingsUnavailable      = "unavailable"
	codeMeetingsChanged          = "booking_changed"
	codeMeetingsLimit            = "limit_reached"
	meetingsBodyLimit            = 16 << 10
	meetingsRequestTimeout       = 45 * time.Second
)

// meetingsLayer is the manager's meetings layer, made once.
type meetingsLayer struct {
	once sync.Once
	svc  *meetings.Service
}

// meetings is this manager's meetings layer.
func (h *Manager) meetings() *meetings.Service {
	h.meetingsL.once.Do(func() { h.meetingsL.svc = meetings.New(meetingsHost{h}) })
	return h.meetingsL.svc
}

// meetingsStart reads the kept bookings and runs their loop until ctx ends.
func (h *Manager) meetingsStart(ctx context.Context) {
	svc := h.meetings()
	svc.Start(ctx)
	<-ctx.Done()
	waitCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_ = svc.Wait(waitCtx)
}

// meetingsOn reports whether some provider can join meetings here now.
func (h *Manager) meetingsOn() bool { return h != nil && !h.isMember() && h.meetings().On() }

// meetingsHost is what the meetings layer asks of the manager.
type meetingsHost struct{ h *Manager }

func (a meetingsHost) Providers() []meetingwire.Provider {
	if a.h.isMember() {
		return nil
	}
	return a.h.meetingProviders()
}

func (a meetingsHost) Setting(ctx context.Context, key string, out any) (bool, error) {
	if a.h.store == nil {
		return false, nil
	}
	return a.h.store.Setting(ctx, key, out)
}

func (a meetingsHost) PutSetting(ctx context.Context, key string, v any) error {
	if a.h.store == nil {
		return errors.New("no settings store")
	}
	return a.h.store.PutSetting(ctx, key, v)
}

func (a meetingsHost) SealSecret(plain string) (string, error)  { return a.h.sealKey(plain) }
func (a meetingsHost) OpenSecret(sealed string) (string, error) { return a.h.openKey(sealed) }
func (a meetingsHost) UserLang() i18n.Lang                      { return a.h.userLang() }
func (a meetingsHost) Logf(format string, args ...any)          { a.h.logf(format, args...) }

func (h *Manager) meetingsRoutes(api *http.ServeMux) {
	api.HandleFunc("GET /api/v1/meetings/upcoming", h.getMeetingsUpcoming)
	api.HandleFunc("POST /api/v1/meetings/calendar-grant", h.postMeetingsCalendarGrant)
	api.HandleFunc("POST /api/v1/meetings/join", h.postMeetingsJoin)
	api.HandleFunc("GET /api/v1/meetings/joins/{id}", h.getMeetingsJoin)
	api.HandleFunc("DELETE /api/v1/meetings/joins/{id}", h.deleteMeetingsJoin)
	api.HandleFunc("GET /api/v1/meetings/bookings", h.getMeetingsBookings)
	api.HandleFunc("POST /api/v1/meetings/bookings", h.postMeetingsBooking)
	api.HandleFunc("DELETE /api/v1/meetings/bookings/{id}", h.deleteMeetingsBooking)
	api.HandleFunc("POST /api/v1/meetings/bookings/{id}/skip", h.postMeetingsBookingSkip)
	api.HandleFunc("GET /api/v1/meetings/rules", h.getMeetingsRules)
	api.HandleFunc("PUT /api/v1/meetings/rules", h.putMeetingsRules)
}

// meetingsCaller lets through only the owner's own signed-in apps (no pairing token, no extension, no answer-only
// device), and only while some provider can join meetings here.
func (h *Manager) meetingsCaller(w http.ResponseWriter, r *http.Request) bool {
	if !byOwnDevice(r.Context()) || principalOf(r.Context()).Extension != "" {
		writeErrCode(w, http.StatusForbidden, codeMeetingsForbidden, i18n.Err("hub-meetings.forbidden"))
		return false
	}
	if !h.meetingsOn() {
		writeMeetingsErr(w, meetingwire.ErrOff)
		return false
	}
	return true
}

// writeMeetingsErr answers err of the meetings layer as its refusal.
func writeMeetingsErr(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, meetingwire.ErrOff):
		writeErrCode(w, http.StatusConflict, codeMeetingsOff, i18n.Err("hub-meetings.err_off"))
	case errors.Is(err, meetingwire.ErrBadInput):
		writeErrCode(w, http.StatusBadRequest, codeMeetingsInvalid, i18n.Err("hub-meetings.err_input"))
	case errors.Is(err, meetingwire.ErrNotFound):
		writeErrCode(w, http.StatusNotFound, codeMeetingsNotFound, i18n.Err("hub-meetings.err_not_found"))
	case errors.Is(err, meetingwire.ErrGrantUnavailable):
		writeErrCode(w, http.StatusServiceUnavailable, codeMeetingsGrantUnavailable, i18n.Err("hub-meetings.err_grant_unavailable"))
	case errors.Is(err, meetingwire.ErrNotReady), errors.Is(err, meetingwire.ErrAccountChanged):
		writeErrCode(w, http.StatusServiceUnavailable, codeMeetingsUnavailable, i18n.Err("hub-meetings.err_unavailable"))
	case errors.Is(err, meetingwire.ErrChanged):
		writeErrCode(w, http.StatusConflict, codeMeetingsChanged, i18n.Err("hub-meetings.err_changed"))
	case errors.Is(err, meetingwire.ErrLimit):
		writeErrCode(w, http.StatusConflict, codeMeetingsLimit, i18n.Err("hub-meetings.err_limit"))
	default:
		writeErrCode(w, http.StatusBadGateway, codeMeetingsCalendarFailed, i18n.Err("hub-meetings.err_calendar"))
	}
}

// readMeetingsBody reads a JSON body into out (an empty body leaves it as it is); false, answered, when it is not one.
func readMeetingsBody(w http.ResponseWriter, r *http.Request, out any) bool {
	body, err := io.ReadAll(io.LimitReader(r.Body, meetingsBodyLimit+1))
	if err == nil && len(body) <= meetingsBodyLimit && (len(strings.TrimSpace(string(body))) == 0 || json.Unmarshal(body, out) == nil) {
		return true
	}
	writeMeetingsErr(w, meetingwire.ErrBadInput)
	return false
}

// getMeetingsUpcoming is GET /api/v1/meetings/upcoming?days=&from=.
func (h *Manager) getMeetingsUpcoming(w http.ResponseWriter, r *http.Request) {
	if !h.meetingsCaller(w, r) {
		return
	}
	q := r.URL.Query()
	days := 0
	if raw := strings.TrimSpace(q.Get("days")); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n < 1 {
			writeMeetingsErr(w, meetingwire.ErrBadInput)
			return
		}
		days = n
	}
	var from time.Time
	if raw := strings.TrimSpace(q.Get("from")); raw != "" {
		t, err := time.Parse(time.RFC3339, raw)
		if err != nil {
			writeMeetingsErr(w, meetingwire.ErrBadInput)
			return
		}
		from = t
	}
	ctx, cancel := context.WithTimeout(r.Context(), meetingsRequestTimeout)
	defer cancel()
	out, err := h.meetings().Upcoming(ctx, from, days)
	if err != nil {
		if !errors.Is(err, meetingwire.ErrOff) {
			h.logf("meetings: reading the owner's calendar: %v", err)
		}
		writeMeetingsErr(w, err)
		return
	}
	writeJSON(w, out)
}

// postMeetingsCalendarGrant is POST /api/v1/meetings/calendar-grant.
func (h *Manager) postMeetingsCalendarGrant(w http.ResponseWriter, r *http.Request) {
	if !h.meetingsCaller(w, r) {
		return
	}
	var req meetingwire.MeetingCalendarGrantRequest
	if !readMeetingsBody(w, r, &req) {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), meetingsRequestTimeout)
	defer cancel()
	out, err := h.meetings().AskCalendarGrant(ctx, req.Provider)
	if err != nil {
		h.logf("meetings: asking the owner to authorize the calendar: %v", err)
		writeMeetingsErr(w, err)
		return
	}
	h.auditBot(r.Context(), botRecord{action: auditMeetingsCalendarGrant, detail: map[string]any{"provider": string(req.Provider)}})
	writeJSON(w, out)
}

// postMeetingsJoin is POST /api/v1/meetings/join.
func (h *Manager) postMeetingsJoin(w http.ResponseWriter, r *http.Request) {
	if !h.meetingsCaller(w, r) {
		return
	}
	var req meetingwire.MeetingJoinRequest
	if !readMeetingsBody(w, r, &req) {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), meetingsRequestTimeout)
	defer cancel()
	out, err := h.meetings().Join(ctx, req)
	if err != nil {
		writeMeetingsErr(w, err)
		return
	}
	h.auditBot(r.Context(), botRecord{action: auditMeetingsJoin, detail: map[string]any{"provider": string(out.Provider),
		"state": string(out.State), "reason": out.Reason, "calendar": req.EventID != ""}})
	writeJSON(w, out)
}

// getMeetingsJoin is GET /api/v1/meetings/joins/{id}.
func (h *Manager) getMeetingsJoin(w http.ResponseWriter, r *http.Request) {
	if !h.meetingsCaller(w, r) {
		return
	}
	out, err := h.meetings().JoinStatus(r.Context(), meetingwire.MeetingJoinID(strings.TrimSpace(r.PathValue("id"))))
	if err != nil {
		writeMeetingsErr(w, err)
		return
	}
	writeJSON(w, out)
}

// deleteMeetingsJoin is DELETE /api/v1/meetings/joins/{id}: the owner stops a wait.
func (h *Manager) deleteMeetingsJoin(w http.ResponseWriter, r *http.Request) {
	if !h.meetingsCaller(w, r) {
		return
	}
	out, err := h.meetings().StopJoin(r.Context(), meetingwire.MeetingJoinID(strings.TrimSpace(r.PathValue("id"))))
	if err != nil {
		writeMeetingsErr(w, err)
		return
	}
	writeJSON(w, out)
}

// getMeetingsBookings is GET /api/v1/meetings/bookings.
func (h *Manager) getMeetingsBookings(w http.ResponseWriter, r *http.Request) {
	if !h.meetingsCaller(w, r) {
		return
	}
	out, err := h.meetings().Bookings(r.Context())
	if err != nil {
		writeMeetingsErr(w, err)
		return
	}
	writeJSON(w, out)
}

// postMeetingsBooking is POST /api/v1/meetings/bookings: the owner books a meeting (source owner).
func (h *Manager) postMeetingsBooking(w http.ResponseWriter, r *http.Request) {
	if !h.meetingsCaller(w, r) {
		return
	}
	var req meetingwire.MeetingBookingRequest
	if !readMeetingsBody(w, r, &req) {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), meetingsRequestTimeout)
	defer cancel()
	out, err := h.meetings().Book(ctx, meetings.OwnerBooking(req))
	if err != nil {
		writeMeetingsErr(w, err)
		return
	}
	h.auditBot(r.Context(), botRecord{action: auditMeetingsBook, detail: map[string]any{"provider": string(out.Provider),
		"repeat": string(out.Repeat), "calendar": req.EventID != ""}})
	writeJSON(w, out)
}

// deleteMeetingsBooking is DELETE /api/v1/meetings/bookings/{id}?repeat=once|series: repeat is what the client showed
// the booking covers; a booking that is not that is refused (booking_changed), never cancelled wider than asked.
func (h *Manager) deleteMeetingsBooking(w http.ResponseWriter, r *http.Request) {
	if !h.meetingsCaller(w, r) {
		return
	}
	expect := meetingwire.MeetingBookingRepeat(strings.TrimSpace(r.URL.Query().Get("repeat")))
	if !expect.Valid() {
		writeMeetingsErr(w, meetingwire.ErrBadInput)
		return
	}
	out, err := h.meetings().Cancel(r.Context(), meetingwire.MeetingBookingID(strings.TrimSpace(r.PathValue("id"))), expect)
	if err != nil {
		writeMeetingsErr(w, err)
		return
	}
	h.auditBot(r.Context(), botRecord{action: auditMeetingsBookCancel})
	writeJSON(w, out)
}

// postMeetingsBookingSkip is POST /api/v1/meetings/bookings/{id}/skip.
func (h *Manager) postMeetingsBookingSkip(w http.ResponseWriter, r *http.Request) {
	if !h.meetingsCaller(w, r) {
		return
	}
	var req meetingwire.MeetingBookingSkip
	if !readMeetingsBody(w, r, &req) {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), meetingsRequestTimeout)
	defer cancel()
	out, err := h.meetings().Skip(ctx, meetingwire.MeetingBookingID(strings.TrimSpace(r.PathValue("id"))), req.EventID)
	if err != nil {
		writeMeetingsErr(w, err)
		return
	}
	writeJSON(w, out)
}

// getMeetingsRules is GET /api/v1/meetings/rules: the owner's auto-join rules at each provider that can join now.
func (h *Manager) getMeetingsRules(w http.ResponseWriter, r *http.Request) {
	if !h.meetingsCaller(w, r) {
		return
	}
	out, err := h.meetings().Rules(r.Context())
	if err != nil {
		writeMeetingsErr(w, err)
		return
	}
	writeJSON(w, out)
}

// putMeetingsRules is PUT /api/v1/meetings/rules: the owner replaces their auto-join rules at a provider.
func (h *Manager) putMeetingsRules(w http.ResponseWriter, r *http.Request) {
	if !h.meetingsCaller(w, r) {
		return
	}
	var req meetingwire.MeetingRuleSet
	if !readMeetingsBody(w, r, &req) {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), meetingsRequestTimeout)
	defer cancel()
	out, err := h.meetings().SetRules(ctx, req)
	if err != nil {
		writeMeetingsErr(w, err)
		return
	}
	var on []string
	for _, rule := range out.Rules {
		if rule.On {
			on = append(on, string(rule.Kind))
		}
	}
	// Never the keywords: they may name a meeting.
	h.auditBot(r.Context(), botRecord{action: auditMeetingsRules, detail: map[string]any{"provider": string(out.Provider), "on": on,
		"include_private": out.IncludePrivate, "include_unanswered": out.IncludeUnanswered}})
	writeJSON(w, out)
}
