package extmgr

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"testing"
)

// The web's Feishu meeting card (web/src/modules/recording/meetings/LarkJoin.tsx and lark-join.ts) keeps working on a
// hub with the provider-neutral meetings layer, with the real meeting bot and recording module on Postgres: the hello
// still lists lark_meeting_join, and every route the card calls answers with only the fields its wire defines
// (schema/wire/lark-meeting-join.schema.json), as before.

// larkWire is each definition of the Feishu-only wire with its fields.
func larkWire(t *testing.T) map[string]map[string]bool {
	t.Helper()
	raw, err := os.ReadFile("../../../schema/wire/lark-meeting-join.schema.json")
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Defs map[string]struct {
			Properties map[string]json.RawMessage `json:"properties"`
			Required   []string                   `json:"required"`
		} `json:"$defs"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	out := map[string]map[string]bool{}
	for name, d := range doc.Defs {
		fields := map[string]bool{}
		for k := range d.Properties {
			fields[k] = true
		}
		out[name] = fields
	}
	return out
}

func TestTheFeishuMeetingCardsRoutesAnswerAsBefore(t *testing.T) {
	world := newJoinE2EWorld(t)
	hub := newJoinE2EHub(t, world.database, world.dir, world.api, world.layer, true)
	wire := larkWire(t)
	as := func(what string, out map[string]any, def string, need ...string) {
		t.Helper()
		for k := range out {
			if !wire[def][k] {
				t.Errorf("%s answers %q, which %s does not have: %v", what, k, def, out)
			}
		}
		for _, k := range need {
			if _, ok := out[k]; !ok {
				t.Errorf("%s answers no %q: %v", what, k, out)
			}
		}
	}

	if f := hub.w.h.features(); !slices.Contains(f, larkMeetingJoinFeature) || !slices.Contains(f, meetingsJoinFeature) {
		t.Fatalf("the hello lists %v: the card shows by lark_meeting_join beside meetings_join", f)
	}

	// A meeting that has not started is waited for; the card reads the wait again, and cancels it through the
	// recording's stop.
	code, out := hub.do(t, "POST", "/api/v1/meetings/lark/join", `{"meeting_no":"111 111 111"}`)
	if code != http.StatusOK || out["state"] != "waiting" {
		t.Fatalf("a pick of a meeting not started: %d %v", code, out)
	}
	as("a wait", out, "LarkMeetingJoin", "state", "recording_id", "message", "give_up_at")
	waiting, _ := out["recording_id"].(string)
	code, out = hub.do(t, "GET", "/api/v1/meetings/lark/join/"+waiting, "")
	if code != http.StatusOK || out["state"] != "waiting" || out["recording_id"] != waiting {
		t.Fatalf("the wait read again: %d %v", code, out)
	}
	as("the wait read again", out, "LarkMeetingJoin", "state", "recording_id", "message", "give_up_at")
	rec := httptest.NewRecorder()
	world.recordings.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/v1/recordings/"+waiting+"/stop", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("stopping the wait's recording: %d %s", rec.Code, rec.Body.String())
	}
	code, out = hub.do(t, "GET", "/api/v1/meetings/lark/join/"+waiting, "")
	if code != http.StatusOK || out["state"] != "cancelled" {
		t.Fatalf("the wait after its recording was stopped: %d %v", code, out)
	}
	as("a cancelled wait", out, "LarkMeetingJoin", "state", "recording_id")

	// A meeting going on is joined, with its recording.
	world.meetings.start("123456789")
	code, out = hub.do(t, "POST", "/api/v1/meetings/lark/join", `{"meeting_no":"123456789"}`)
	if code != http.StatusOK || out["state"] != "joined" || out["recording_id"] == "" {
		t.Fatalf("a pick of a meeting going on: %d %v", code, out)
	}
	as("a join", out, "LarkMeetingJoin", "state", "recording_id")
	joined, _ := out["recording_id"].(string)
	if code, out = hub.do(t, "GET", "/api/v1/meetings/lark/join/"+joined, ""); code != http.StatusOK || out["state"] != "joined" {
		t.Fatalf("the join read again: %d %v", code, out)
	}

	// A refusal names its code, the card's words for it are the hub's.
	code, out = hub.do(t, "POST", "/api/v1/meetings/lark/join", `{"meeting_no":"nope"}`)
	if code != http.StatusBadRequest || out["code"] != codeInvalidMeetingNo {
		t.Fatalf("a number that is not one: %d %v", code, out)
	}
	as("a refusal", out, "LarkMeetingJoinError", "error", "code")
	if code, out = hub.do(t, "GET", "/api/v1/meetings/lark/join/00000000-0000-4000-8000-000000000000", ""); code != http.StatusNotFound ||
		out["code"] != codeLarkMeetingJoinNotFound {
		t.Fatalf("a join this hub does not know: %d %v", code, out)
	}

	// The calendar answers in its own wire; without the owner's calendar grant here, it says so (the card offers the
	// number), and the authorization is refused as unavailable the same way.
	code, out = hub.do(t, "GET", "/api/v1/meetings/lark/upcoming", "")
	if code != http.StatusOK {
		t.Fatalf("the calendar: %d %v", code, out)
	}
	as("the calendar", out, "LarkUpcomingMeetings", "calendar", "events")
	if events, _ := out["events"].([]any); events == nil || len(events) != 0 {
		t.Fatalf("the calendar's events without a grant: %v", out["events"])
	}
	code, out = hub.do(t, "POST", "/api/v1/meetings/lark/calendar-grant", "")
	switch code {
	case http.StatusOK:
		as("the calendar authorization", out, "LarkCalendarGrant", "link")
	default:
		as("the calendar authorization refused", out, "LarkMeetingJoinError", "error", "code")
	}
}
