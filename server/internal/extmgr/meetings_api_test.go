package extmgr

import (
	"context"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/meetingwire"
)

// routeProvider is a meeting provider for the routes: one meeting tomorrow, joins that wait.
type routeProvider struct {
	start time.Time
	state *meetingwire.BindingState // ready when nil
	gen   func() uint64             // the joining generation (0 when nil): the bot's, as its settings keep it
}

func (p routeProvider) ID() meetingwire.MeetingProviderID { return "fake" }
func (p routeProvider) Binding() meetingwire.Binding {
	var gen uint64
	if p.gen != nil {
		gen = p.gen()
	}
	if p.state != nil && *p.state != meetingwire.BindingReady {
		return meetingwire.Binding{State: *p.state, Gen: gen}
	}
	return meetingwire.Binding{State: meetingwire.BindingReady, Account: "acct", Gen: gen}
}
func (p routeProvider) Calendar(context.Context, string, time.Time, time.Time) (meetingwire.CalendarRead, error) {
	return meetingwire.CalendarRead{Access: meetingwire.MeetingCalendarAccessReady, Occurrences: []meetingwire.Occurrence{p.first()}}, nil
}
func (p routeProvider) first() meetingwire.Occurrence {
	return meetingwire.Occurrence{Event: "ev_1", Series: "ev_0", Title: "Weekly", Start: p.start, End: p.start.Add(time.Hour),
		Meeting: "123456789", Display: "123 456 789"}
}
func (p routeProvider) second() meetingwire.Occurrence {
	later := p.start.Add(60 * 24 * time.Hour)
	return meetingwire.Occurrence{Event: "ev_2", Series: "ev_0", Title: "Weekly", Start: later, End: later.Add(time.Hour),
		Meeting: "123456789", Display: "123 456 789"}
}
func (p routeProvider) Event(_ context.Context, _ string, id meetingwire.MeetingEventID) (meetingwire.Occurrence, meetingwire.EventState, error) {
	for _, o := range []meetingwire.Occurrence{p.first(), p.second()} {
		if o.Event == id {
			return o, meetingwire.EventFound, nil
		}
	}
	return meetingwire.Occurrence{}, meetingwire.EventGone, nil
}
func (p routeProvider) Series(context.Context, string, meetingwire.MeetingSeriesID, time.Time, time.Time) ([]meetingwire.Occurrence, error) {
	return []meetingwire.Occurrence{p.second()}, nil
}
func (p routeProvider) AskCalendarGrant(context.Context) (string, error) {
	return "https://example.com/grant", nil
}
func (p routeProvider) ParseMeeting(input string) (string, string, bool) {
	return "123456789", "123 456 789", input == "123456789"
}
func (p routeProvider) CheckPasscode(string) error { return nil }
func (p routeProvider) Join(_ context.Context, o meetingwire.JoinOrder) (meetingwire.MeetingJoin, error) {
	return meetingwire.MeetingJoin{Provider: "fake", JoinID: o.JoinID, State: meetingwire.MeetingJoinStateWaiting}, nil
}
func (p routeProvider) JoinStatus(_ context.Context, id meetingwire.MeetingJoinID) (meetingwire.MeetingJoin, bool) {
	return meetingwire.MeetingJoin{Provider: "fake", JoinID: id, State: meetingwire.MeetingJoinStateWaiting}, id != "zzz"
}
func (p routeProvider) StopJoin(context.Context, meetingwire.MeetingJoinID) bool { return true }
func (p routeProvider) Holds(context.Context, meetingwire.MeetingJoinID) meetingwire.HoldState {
	return meetingwire.HoldNone
}
func (p routeProvider) TellOwner(context.Context, string, string, string) error { return nil }

func TestMeetingsRoutes(t *testing.T) {
	w := newBotWorld(t)
	w.h.meetingsRoutes(w.mux.(*http.ServeMux))
	w.pair(t)
	svc := installFakeMeetingService(w.h)

	// No provider (the lark module left out, or its bot not a provider): off, and no feature.
	if code, out := w.doAsCaller(t, ownApp, "GET", "/api/v1/meetings/upcoming", ""); code != http.StatusConflict || out["code"] != codeMeetingsOff {
		t.Fatalf("no provider: %d %v", code, out)
	}
	if slices.Contains(w.h.features(), meetingsJoinFeature) {
		t.Fatal("meetings_join without a provider")
	}

	svc.provider = routeProvider{start: time.Now().Add(26 * time.Hour).Truncate(time.Second)}
	if !slices.Contains(w.h.features(), meetingsJoinFeature) {
		t.Fatal("no meetings_join with a provider")
	}
	for _, p := range []principal{{Role: roleFull, ID: "dev_paired", Paired: true}, {Role: roleFull, ID: "dev_ext", Extension: "x"}, {Role: roleAnswer, ID: "w"}} {
		if code, out := w.doAsCaller(t, p, "GET", "/api/v1/meetings/bookings", ""); code != http.StatusForbidden || out["code"] != codeMeetingsForbidden {
			t.Fatalf("%+v: %d %v", p, code, out)
		}
	}
	code, out := w.doAsCaller(t, ownApp, "GET", "/api/v1/meetings/upcoming?days=14", "")
	events, _ := out["events"].([]any)
	if code != http.StatusOK || len(events) != 1 || events[0].(map[string]any)["repeating"] != true {
		t.Fatalf("upcoming: %d %v", code, out)
	}
	if code, out := w.doAsCaller(t, ownApp, "GET", "/api/v1/meetings/upcoming?days=x", ""); code != http.StatusBadRequest || out["code"] != codeMeetingsInvalid {
		t.Fatalf("bad days: %d %v", code, out)
	}
	code, out = w.doAsCaller(t, ownApp, "POST", "/api/v1/meetings/bookings", `{"provider":"fake","event_id":"ev_1","repeat":"series"}`)
	id, _ := out["id"].(string)
	if code != http.StatusOK || id == "" || out["repeat"] != "series" || out["source"] != "owner" || out["provider"] != "fake" {
		t.Fatalf("book: %d %v", code, out)
	}
	if code, out := w.doAsCaller(t, ownApp, "POST", "/api/v1/meetings/bookings", `{"input":"nope","start":"2030-01-01T00:00:00Z"}`); code != http.StatusBadRequest || out["code"] != codeMeetingsInvalid {
		t.Fatalf("bad booking: %d %v", code, out)
	}
	code, out = w.doAsCaller(t, ownApp, "GET", "/api/v1/meetings/bookings", "")
	if list, _ := out["bookings"].([]any); code != http.StatusOK || len(list) != 1 {
		t.Fatalf("bookings: %d %v", code, out)
	}
	code, out = w.doAsCaller(t, ownApp, "POST", "/api/v1/meetings/bookings/"+id+"/skip", ``)
	if next, _ := out["next"].(map[string]any); code != http.StatusOK || out["id"] != id || next["event_id"] != "ev_2" {
		t.Fatalf("skip: %d %v", code, out)
	}
	code, out = w.doAsCaller(t, ownApp, "POST", "/api/v1/meetings/join", `{"input":"123456789"}`)
	joinID, _ := out["join_id"].(string)
	if code != http.StatusOK || joinID == "" || out["state"] != "waiting" {
		t.Fatalf("join: %d %v", code, out)
	}
	if code, out := w.doAsCaller(t, ownApp, "GET", "/api/v1/meetings/joins/"+joinID, ""); code != http.StatusOK || out["state"] != "waiting" {
		t.Fatalf("join status: %d %v", code, out)
	}
	if code, out := w.doAsCaller(t, ownApp, "GET", "/api/v1/meetings/joins/zzz", ""); code != http.StatusNotFound || out["code"] != codeMeetingsNotFound {
		t.Fatalf("unknown join: %d %v", code, out)
	}
	// A cancel says what it expects to cancel: never wider than asked.
	if code, out := w.doAsCaller(t, ownApp, "DELETE", "/api/v1/meetings/bookings/"+id, ""); code != http.StatusBadRequest || out["code"] != codeMeetingsInvalid {
		t.Fatalf("cancel without a repeat: %d %v", code, out)
	}
	if code, out := w.doAsCaller(t, ownApp, "DELETE", "/api/v1/meetings/bookings/"+id+"?repeat=once", ""); code != http.StatusConflict || out["code"] != codeMeetingsChanged {
		t.Fatalf("a series cancelled as one meeting: %d %v", code, out)
	}
	code, out = w.doAsCaller(t, ownApp, "DELETE", "/api/v1/meetings/bookings/"+id+"?repeat=series", "")
	if list, _ := out["bookings"].([]any); code != http.StatusOK || len(list) != 0 {
		t.Fatalf("cancel: %d %v", code, out)
	}
	if code, out := w.doAsCaller(t, ownApp, "DELETE", "/api/v1/meetings/bookings/"+id+"?repeat=series", ""); code != http.StatusNotFound {
		t.Fatalf("cancel again: %d %v", code, out)
	}

	// A provider that cannot tell yet: the routes say so (unavailable), never an empty list or off.
	unknown := meetingwire.BindingUnknown
	svc.provider = routeProvider{start: time.Now().Add(26 * time.Hour).Truncate(time.Second), state: &unknown}
	if code, out := w.doAsCaller(t, ownApp, "GET", "/api/v1/meetings/upcoming", ""); code != http.StatusServiceUnavailable || out["code"] != codeMeetingsUnavailable {
		t.Fatalf("upcoming while the provider cannot tell: %d %v", code, out)
	}
	if !slices.Contains(w.h.features(), meetingsJoinFeature) {
		t.Fatal("meetings_join went while the provider cannot tell")
	}
}

// Turning Join online meetings off drops the bookings at once and for good: on again before the loop ran, none comes
// back.
func TestTurningJoiningOffRevokesTheBookings(t *testing.T) {
	w := newBotWorld(t)
	w.h.meetingsRoutes(w.mux.(*http.ServeMux))
	w.pair(t)
	svc := installFakeMeetingService(w.h)
	// The provider's generation is the bot's, as its settings keep it: turning joining off and on moves it.
	svc.provider = routeProvider{start: time.Now().Add(26 * time.Hour).Truncate(time.Second), gen: larkMeetingHost{w.h}.MeetingJoinGen}
	if code := w.doAs(t, "dev_phone", "PUT", "/api/v1/bots/feishu", `{"features":{"meetings":true}}`); code != http.StatusOK {
		t.Fatalf("turning joining on: %d", code)
	}
	start := time.Now().Add(48 * time.Hour).UTC().Format(time.RFC3339)
	if code, out := w.doAsCaller(t, ownApp, "POST", "/api/v1/meetings/bookings", `{"input":"123456789","start":"`+start+`"}`); code != http.StatusOK {
		t.Fatalf("book: %d %v", code, out)
	}
	if code := w.doAs(t, "dev_phone", "PUT", "/api/v1/bots/feishu", `{"features":{"meetings":false}}`); code != http.StatusOK {
		t.Fatalf("turning joining off: %d", code)
	}
	if code := w.doAs(t, "dev_phone", "PUT", "/api/v1/bots/feishu", `{"features":{"meetings":true}}`); code != http.StatusOK {
		t.Fatalf("turning joining on: %d", code)
	}
	code, out := w.doAsCaller(t, ownApp, "GET", "/api/v1/meetings/bookings", "")
	if list, _ := out["bookings"].([]any); code != http.StatusOK || len(list) != 0 {
		t.Fatalf("a booking outlived joining turned off: %d %v", code, out)
	}
}

// While the bot's settings cannot be read, the Feishu provider can tell neither on nor off: the meetings layer drops
// nothing meanwhile.
func TestUnreadBotSettingsAreNeitherOnNorOff(t *testing.T) {
	w := newBotWorld(t)
	w.pair(t)
	if code := w.doAs(t, "dev_phone", "PUT", "/api/v1/bots/feishu", `{"features":{"meetings":true}}`); code != http.StatusOK {
		t.Fatalf("turning joining on: %d", code)
	}
	svc := w.h.larkMeeting()
	svc.Start(w.ctx)
	p := svc.MeetingProvider()
	if p == nil {
		t.Skip("the lark module is not in this build")
	}
	if b := p.Binding(); b.State != meetingwire.BindingReady || b.Account == "" {
		t.Fatalf("Binding = %+v", b)
	}
	w.h.bots.mu.Lock()
	w.h.bots.loaded, w.h.bots.loadErr, w.h.bots.loadAfter = false, errBotSettingsUnread, w.h.bots.clock().Add(time.Hour)
	w.h.bots.mu.Unlock()
	if b := p.Binding(); b.State != meetingwire.BindingUnknown {
		t.Fatalf("Binding with the bot's settings unread = %+v, want unknown (never off)", b)
	}
}
