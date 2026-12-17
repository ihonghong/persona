package feishubot

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/botcard"
	"github.com/nwverse/persona/server/internal/larkmeetingwire"
	"github.com/nwverse/persona/server/internal/meetingwire"
)

func TestBotJoinByNumberAsksOnceWithThePassword(t *testing.T) {
	waited := false
	prev := callSleep
	callSleep = func(context.Context, time.Duration) error { waited = true; return nil }
	t.Cleanup(func() { callSleep = prev })

	var bodies []map[string]any
	code := 0
	c := meetingTestServer(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/open-apis/vc/v1/bots/join" || r.Method != http.MethodPost {
			http.NotFound(w, r)
			return
		}
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		bodies = append(bodies, body)
		if code != 0 {
			w.WriteHeader(http.StatusBadRequest)
			okJSON(w, map[string]any{"code": code, "msg": "refused"})
			return
		}
		okJSON(w, map[string]any{"code": 0, "data": map[string]any{"meeting_id": "7000111"}})
	})

	id, err := c.BotJoinByNumber(t.Context(), " 123456789 ", "2468")
	if err != nil || id != "7000111" {
		t.Fatalf("BotJoinByNumber = %q, %v", id, err)
	}
	body := bodies[0]
	if _, has := body["call_id"]; has || body["password"] != "2468" || body["join_type"] != float64(1) {
		t.Fatalf("body = %v, want no call_id, the password and join_type 1", body)
	}
	if ident, _ := body["join_identify"].(map[string]any); ident["meeting_no"] != "123456789" {
		t.Fatalf("join_identify = %v", body["join_identify"])
	}

	// 121005 here is a wrong or expired number: asked once, never retried as the invite race is (BotJoin).
	bodies, code = nil, 121005
	if _, err := c.BotJoinByNumber(t.Context(), "123456789", ""); errorCode(err) != 121005 {
		t.Fatalf("err = %v, want 121005", err)
	}
	if len(bodies) != 1 || waited {
		t.Fatalf("calls = %d (waited %v), want one call and no wait", len(bodies), waited)
	}
	if _, has := bodies[0]["password"]; has {
		t.Fatalf("an empty password was sent: %v", bodies[0])
	}
	// The invite path keeps its retry.
	bodies = nil
	if _, err := c.BotJoin(t.Context(), "123456789", "call_1"); errorCode(err) != 121005 || len(bodies) != meetingJoinMaxAttempts {
		t.Fatalf("BotJoin: err %v after %d calls, want 121005 after %d", err, len(bodies), meetingJoinMaxAttempts)
	}
}

func TestBotMessagePostsTextIntoTheMeeting(t *testing.T) {
	var got map[string]any
	var auth string
	c := meetingTestServer(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/open-apis/vc/v1/bots/message" {
			http.NotFound(w, r)
			return
		}
		auth = r.Header.Get("Authorization")
		_ = json.NewDecoder(r.Body).Decode(&got)
		okJSON(w, map[string]any{"code": 0, "data": map[string]any{"uuid": got["uuid"]}})
	})
	if err := c.BotMessage(t.Context(), "7000111", " Hello, I take notes. ", "notice-1"); err != nil {
		t.Fatalf("BotMessage: %v", err)
	}
	want := map[string]any{"meeting_id": "7000111", "msg_type": "text", "content": "Hello, I take notes.", "uuid": "notice-1"}
	if fmt.Sprint(got) != fmt.Sprint(want) || auth != "Bearer tok" {
		t.Fatalf("body %v with %q, want %v as the app", got, auth, want)
	}
	if err := c.BotMessage(t.Context(), "", "text", ""); err == nil {
		t.Fatal("a message without a meeting must fail before any call")
	}
}

func TestCalendarMeetingsAsUser(t *testing.T) {
	now := time.Date(2026, 12, 15, 8, 0, 0, 0, time.UTC)
	ts := func(t time.Time) map[string]any { return map[string]any{"timestamp": fmt.Sprint(t.Unix())} }
	var paths, auths []string
	var refused atomic.Bool
	c := meetingTestServer(t, func(w http.ResponseWriter, r *http.Request) {
		paths = append(paths, r.Method+" "+r.URL.Path+"?"+r.URL.RawQuery)
		auths = append(auths, r.Header.Get("Authorization"))
		if refused.Load() {
			w.WriteHeader(http.StatusUnauthorized)
			okJSON(w, map[string]any{"code": 99991677, "msg": "token expired"})
			return
		}
		switch {
		case r.URL.Path == "/open-apis/calendar/v4/calendars/primary":
			okJSON(w, map[string]any{"code": 0, "data": map[string]any{"calendars": []any{
				map[string]any{"calendar": map[string]any{"calendar_id": "cal_owner"}}}}})
		case strings.HasSuffix(r.URL.Path, "/events/instance_view"):
			okJSON(w, map[string]any{"code": 0, "data": map[string]any{"items": []any{
				map[string]any{"event_id": "ev_1", "summary": " Weekly sync ", "start_time": ts(now), "end_time": ts(now.Add(time.Hour)),
					"vchat":                 map[string]any{"vc_type": "vc", "meeting_url": "https://vc.feishu.cn/j/123456789"},
					"organizer_calendar_id": "cal_alex", "event_organizer": map[string]any{"display_name": "Alex Doe"},
					"visibility": "private", "status": "confirmed"},
				map[string]any{"event_id": "ev_2", "summary": "Mine", "start_time": ts(now), "end_time": ts(now.Add(time.Hour)),
					"vchat": map[string]any{"vc_type": "third_party", "meeting_url": "https://example.com/m"}, "organizer_calendar_id": "cal_owner"},
				map[string]any{"event_id": "ev_cancelled", "summary": "Gone", "start_time": ts(now), "end_time": ts(now.Add(time.Hour)), "status": "cancelled"},
				map[string]any{"event_id": "ev_allday", "summary": "Holiday", "start_time": map[string]any{"date": "2026-12-15"}, "end_time": map[string]any{"date": "2026-12-16"}},
			}}})
		default:
			http.NotFound(w, r)
		}
	})

	cal, err := c.CalendarPrimaryAsUser(t.Context(), "u-owner")
	if err != nil || cal != "cal_owner" {
		t.Fatalf("CalendarPrimaryAsUser = %q, %v", cal, err)
	}
	got, err := c.CalendarMeetingsAsUser(t.Context(), "u-owner", cal, now.Add(-time.Hour), now.Add(12*time.Hour))
	if err != nil {
		t.Fatalf("CalendarMeetingsAsUser: %v", err)
	}
	want := []larkmeetingwire.CalendarMeeting{
		{Event: "ev_1", Title: "Weekly sync", Start: now, End: now.Add(time.Hour), FeishuVideo: true,
			MeetingURL: "https://vc.feishu.cn/j/123456789", OrganizerName: "Alex Doe", Private: true},
		{Event: "ev_2", Title: "Mine", Start: now, End: now.Add(time.Hour), MeetingURL: "https://example.com/m", OwnOrganized: true},
	}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("meetings =\n%+v\nwant\n%+v", got, want)
	}
	for _, a := range auths {
		if a != "Bearer u-owner" {
			t.Fatalf("asked with %q, want the user's token (never the app's)", a)
		}
	}
	wantView := fmt.Sprintf("GET /open-apis/calendar/v4/calendars/cal_owner/events/instance_view?end_time=%d&start_time=%d&user_id_type=open_id",
		now.Add(12*time.Hour).Unix(), now.Add(-time.Hour).Unix())
	if len(paths) != 2 || !strings.HasPrefix(paths[0], "POST /open-apis/calendar/v4/calendars/primary") || paths[1] != wantView {
		t.Fatalf("paths = %v", paths)
	}

	// A refused user token is not refreshed here (the grant does it): one call, its code in the error.
	refused.Store(true)
	paths = nil
	if _, err := c.CalendarMeetingsAsUser(t.Context(), "u-old", cal, now, now.Add(time.Hour)); errorCode(err) != 99991677 {
		t.Fatalf("err = %v, want the refusal's code", err)
	}
	if len(paths) != 1 {
		t.Fatalf("a refused user token was sent %d times", len(paths))
	}
	if strings.Contains(fmt.Sprint(err), "u-old") {
		t.Fatalf("the error carries the token: %v", err)
	}
	if _, err := c.CalendarPrimaryAsUser(t.Context(), ""); err == nil {
		t.Fatal("no user token must fail before any call")
	}
}

func TestCalendarSeriesAndOccurrenceIDs(t *testing.T) {
	now := time.Date(2026, 12, 15, 8, 0, 0, 0, time.UTC)
	ts := func(t time.Time) map[string]any { return map[string]any{"timestamp": fmt.Sprint(t.Unix())} }
	var paths []string
	code := 0
	c := meetingTestServer(t, func(w http.ResponseWriter, r *http.Request) {
		paths = append(paths, r.URL.Path+"?"+r.URL.RawQuery)
		if code != 0 {
			w.WriteHeader(http.StatusForbidden)
			okJSON(w, map[string]any{"code": code, "msg": "event is deleted"})
			return
		}
		if r.URL.Query().Get("page_token") == "" {
			// The first page: one cancelled occurrence only, and more to read.
			okJSON(w, map[string]any{"code": 0, "data": map[string]any{"has_more": true, "page_token": "p2", "items": []any{
				map[string]any{"event_id": "uid-1_1765180800", "summary": "Weekly", "start_time": ts(now.Add(-time.Hour)),
					"end_time": ts(now), "status": "cancelled"},
			}}})
			return
		}
		okJSON(w, map[string]any{"code": 0, "data": map[string]any{"has_more": false, "items": []any{
			// An occurrence as Feishu names it (the series' id with its original start), and one moved on its own.
			map[string]any{"event_id": "uid-1_1765785600", "summary": "Weekly", "start_time": ts(now), "end_time": ts(now.Add(time.Hour)),
				"vchat": map[string]any{"vc_type": "vc", "meeting_url": "https://vc.feishu.cn/j/123456789"}, "self_rsvp_status": "accept"},
			map[string]any{"event_id": "uid-1_1766390400", "summary": "Weekly", "start_time": ts(now.Add(170 * time.Hour)),
				"end_time": ts(now.Add(171 * time.Hour)), "is_exception": true, "recurring_event_id": "uid-1_0",
				"vchat": map[string]any{"vc_type": "vc", "meeting_url": "https://vc.feishu.cn/j/123456789"}, "self_rsvp_status": "decline"},
		}}})
	})
	first, next, err := c.CalendarSeriesAsUser(t.Context(), "u-owner", "cal_owner", "uid-1_0", now, now.Add(30*24*time.Hour), "")
	if err != nil || len(first) != 0 || next != "p2" {
		t.Fatalf("the first page = %+v, %q, %v; want none usable and the next page", first, next, err)
	}
	got, next, err := c.CalendarSeriesAsUser(t.Context(), "u-owner", "cal_owner", "uid-1_0", now, now.Add(30*24*time.Hour), next)
	if err != nil || len(got) != 2 || next != "" {
		t.Fatalf("CalendarSeriesAsUser = %+v, %q, %v", got, next, err)
	}
	if got[0].Series != "uid-1_0" || got[0].Declined() || got[0].Answer() != meetingwire.AnswerAccepted || got[1].Series != "uid-1_0" || !got[1].Declined() || got[1].Answer() == meetingwire.AnswerAccepted {
		t.Fatalf("series and RSVP = %+v", got)
	}
	if want := "/open-apis/calendar/v4/calendars/cal_owner/events/uid-1_0/instances"; !strings.HasPrefix(paths[0], want+"?") ||
		!strings.Contains(paths[0], "page_size=50") || !strings.Contains(paths[1], "page_token=p2") {
		t.Fatalf("paths = %v", paths)
	}
	code = 193003
	if _, _, err := c.CalendarSeriesAsUser(t.Context(), "u-owner", "cal_owner", "uid-1_0", now, now.Add(time.Hour), ""); botcard.ErrorCode(err) != 193003 {
		t.Fatalf("a deleted series: %v", err)
	}

	for id, want := range map[string]larkmeetingwire.LarkCalendarSeriesID{
		"uid-2_0": "", "uid-2_1765785600": "uid-2_0", "plain": "", "uid_": "", "a_b_1765785600": "a_b_0", "uid-3_17x": "", "ev_1": "",
	} {
		if got := seriesOf(id, ""); got != want {
			t.Errorf("seriesOf(%q) = %q, want %q", id, got, want)
		}
	}
	if got := seriesOf("uid-4_1765785600", "other_0"); got != "other_0" {
		t.Errorf("an exception's recurring_event_id wins: %q", got)
	}
}

func TestCalendarEventByID(t *testing.T) {
	now := time.Date(2026, 12, 15, 8, 0, 0, 0, time.UTC)
	ts := func(t time.Time) map[string]any { return map[string]any{"timestamp": fmt.Sprint(t.Unix())} }
	status, code := "confirmed", 0
	var paths []string
	c := meetingTestServer(t, func(w http.ResponseWriter, r *http.Request) {
		paths = append(paths, r.URL.Path)
		if code != 0 {
			w.WriteHeader(http.StatusNotFound)
			okJSON(w, map[string]any{"code": code, "msg": "event not found"})
			return
		}
		okJSON(w, map[string]any{"code": 0, "data": map[string]any{"event": map[string]any{
			"event_id": "uid-5_0", "summary": "Moved far", "start_time": ts(now.Add(40 * 24 * time.Hour)),
			"end_time": ts(now.Add(40*24*time.Hour + time.Hour)), "status": status, "visibility": "private",
			"vchat": map[string]any{"vc_type": "vc", "meeting_url": "https://vc.feishu.cn/j/555666777"}, "self_rsvp_status": "decline"}}})
	})
	m, found, err := c.CalendarEventAsUser(t.Context(), "u-owner", "cal_owner", "uid-5_0")
	if err != nil || !found || !m.Start.Equal(now.Add(40*24*time.Hour)) || !m.Private || !m.Declined() || m.MeetingURL == "" {
		t.Fatalf("CalendarEventAsUser = %+v, %v, %v", m, found, err)
	}
	if paths[0] != "/open-apis/calendar/v4/calendars/cal_owner/events/uid-5_0" {
		t.Fatalf("path = %s", paths[0])
	}
	status = "cancelled"
	if _, found, err := c.CalendarEventAsUser(t.Context(), "u-owner", "cal_owner", "uid-5_0"); err != nil || found {
		t.Fatalf("a cancelled event = %v, %v", found, err)
	}
	code = 193001
	if _, _, err := c.CalendarEventAsUser(t.Context(), "u-owner", "cal_owner", "uid-5_0"); botcard.ErrorCode(err) != 193001 {
		t.Fatalf("a deleted event: %v", err)
	}
}
