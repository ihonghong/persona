package feishubot

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/larkmeetingwire"
)

// Joining a meeting the owner picks (docs/protocol/protocol.md "Joining a Feishu meeting the owner picks"): the bot
// joins by the meeting's number without an invite, reads the owner's calendar for the meetings to pick from, and tells
// the meeting who it is.

// BotJoinByNumber joins a live meeting the owner picked by its number (join_type 1), with its password when it has one,
// and returns the live meeting_id. It asks once: unlike BotJoin it never takes 121005 for the race between an invite and
// the join (no invite came first), so a wrong or expired number fails at once (docs/lessons/lark-mail.md "One Feishu
// code, two meanings: 121005 (#28501)"). Nothing is echoed: call_id belongs to an invite.
func (c *Client) BotJoinByNumber(ctx context.Context, meetingNo, password string) (string, error) {
	meetingNo = strings.TrimSpace(meetingNo)
	if meetingNo == "" {
		return "", errors.New("feishu bot join: meeting_no is required")
	}
	in := map[string]any{
		"join_identify": map[string]string{"meeting_no": meetingNo},
		"join_type":     1,
	}
	if pw := strings.TrimSpace(password); pw != "" {
		in["password"] = pw
	}
	var out struct {
		MeetingID string `json:"meeting_id"`
		ID        string `json:"id"`
		Meeting   struct {
			ID string `json:"id"`
		} `json:"meeting"`
	}
	if err := c.call(ctx, "bot join", http.MethodPost, "/open-apis/vc/v1/bots/join", in, &out); err != nil {
		return "", err
	}
	id := firstNonEmptyString(out.MeetingID, out.Meeting.ID, out.ID)
	if id == "" {
		return "", errors.New("feishu bot join: response did not contain meeting_id")
	}
	return id, nil
}

// BotMessage posts text into the meeting's chat as the bot (POST /open-apis/vc/v1/bots/message, scope
// vc:meeting.message:write; the bot must be in the meeting). uuid makes a retried post land once.
func (c *Client) BotMessage(ctx context.Context, meetingID, text, uuid string) error {
	meetingID, text = strings.TrimSpace(meetingID), strings.TrimSpace(text)
	if meetingID == "" || text == "" {
		return errors.New("feishu bot message: meeting_id and text are required")
	}
	in := map[string]string{"meeting_id": meetingID, "msg_type": "text", "content": text}
	if id := strings.TrimSpace(uuid); id != "" {
		in["uuid"] = id
	}
	return c.call(ctx, "bot message", http.MethodPost, "/open-apis/vc/v1/bots/message", in, nil)
}

// CalendarPrimaryAsUser is the id of the user's primary calendar (POST /open-apis/calendar/v4/calendars/primary),
// asked with the user's access token: asked as the app it would be the app's own calendar. Scope calendar:calendar:read
// or calendar:calendar:readonly. A refused user token is not refreshed here (as RealtimeEndpointAsUser).
func (c *Client) CalendarPrimaryAsUser(ctx context.Context, userToken string) (string, error) {
	var out struct {
		Calendars []struct {
			Calendar struct {
				CalendarID string `json:"calendar_id"`
			} `json:"calendar"`
		} `json:"calendars"`
	}
	if err := c.callAsUser(ctx, userToken, "calendar primary", http.MethodPost, "/open-apis/calendar/v4/calendars/primary?user_id_type=open_id", nil, &out); err != nil {
		return "", err
	}
	for _, cal := range out.Calendars {
		if id := strings.TrimSpace(cal.Calendar.CalendarID); id != "" {
			return id, nil
		}
	}
	return "", errors.New("feishu calendar primary: response did not contain a calendar")
}

// calendarTime is a calendar event's start or end: a timestamp (seconds, as a string) for a timed event, a date for an
// all-day one.
type calendarTime struct {
	Timestamp string `json:"timestamp"`
	Date      string `json:"date"`
}

func (t calendarTime) at() (time.Time, bool) {
	sec, err := strconv.ParseInt(strings.TrimSpace(t.Timestamp), 10, 64)
	if err != nil || sec <= 0 {
		return time.Time{}, false
	}
	return time.Unix(sec, 0).UTC(), true
}

// CalendarMeetingsAsUser lists the occurrences in calendarID (the user's primary calendar) that overlap from..to, a
// repeating event expanded into its occurrences (GET /open-apis/calendar/v4/calendars/:calendar_id/events/instance_view,
// a window under 40 days, fewer than 1000 occurrences, one page), asked with the user's access token. Scope
// calendar:calendar.event:read or calendar:calendar:readonly. All-day and cancelled occurrences are left out.
func (c *Client) CalendarMeetingsAsUser(ctx context.Context, userToken, calendarID string, from, to time.Time) ([]larkmeetingwire.CalendarMeeting, error) {
	calendarID = strings.TrimSpace(calendarID)
	if calendarID == "" {
		return nil, errors.New("feishu calendar view: calendar_id is required")
	}
	q := url.Values{
		"start_time":   {strconv.FormatInt(from.Unix(), 10)},
		"end_time":     {strconv.FormatInt(to.Unix(), 10)},
		"user_id_type": {"open_id"},
	}
	path := "/open-apis/calendar/v4/calendars/" + url.PathEscape(calendarID) + "/events/instance_view?" + q.Encode()
	var out struct {
		Items []calendarInstance `json:"items"`
	}
	if err := c.callAsUser(ctx, userToken, "calendar view", http.MethodGet, path, nil, &out); err != nil {
		return nil, err
	}
	return calendarMeetings(out.Items, calendarID), nil
}

// calendarSeriesPage is how many occurrences one instances call asks for.
const calendarSeriesPage = 50

// CalendarSeriesAsUser lists one page of the occurrences of the repeating event series in calendarID (the user's
// primary calendar) that overlap from..to (GET /open-apis/calendar/v4/calendars/:calendar_id/events/:event_id/instances,
// a window under 2 years), from pageToken ("" for the first), and the token of the next page ("" on the last), asked
// with the user's access token, its exceptions (an occurrence moved or changed on its own) as they are now. Scope as
// CalendarMeetingsAsUser's. All-day and cancelled occurrences are left out, so a page may hold none while later pages
// do. A series that was deleted or that the user left answers Feishu's error (193001 event not found, 193002 no
// permission, 193003 event deleted).
func (c *Client) CalendarSeriesAsUser(ctx context.Context, userToken, calendarID string, series larkmeetingwire.LarkCalendarSeriesID, from, to time.Time, pageToken string) ([]larkmeetingwire.CalendarMeeting, string, error) {
	calendarID = strings.TrimSpace(calendarID)
	id := strings.TrimSpace(string(series))
	if calendarID == "" || id == "" {
		return nil, "", errors.New("feishu calendar instances: calendar_id and event_id are required")
	}
	q := url.Values{
		"start_time": {strconv.FormatInt(from.Unix(), 10)},
		"end_time":   {strconv.FormatInt(to.Unix(), 10)},
		"page_size":  {strconv.Itoa(calendarSeriesPage)},
	}
	if t := strings.TrimSpace(pageToken); t != "" {
		q.Set("page_token", t)
	}
	path := "/open-apis/calendar/v4/calendars/" + url.PathEscape(calendarID) + "/events/" + url.PathEscape(id) + "/instances?" + q.Encode()
	var out struct {
		Items     []calendarInstance `json:"items"`
		HasMore   bool               `json:"has_more"`
		PageToken string             `json:"page_token"`
	}
	if err := c.callAsUser(ctx, userToken, "calendar instances", http.MethodGet, path, nil, &out); err != nil {
		return nil, "", err
	}
	meetings := calendarMeetings(out.Items, calendarID)
	for i := range meetings {
		if meetings[i].Series == "" {
			meetings[i].Series = larkmeetingwire.LarkCalendarSeriesID(id) // asked by the series: every one is of it
		}
	}
	next := ""
	if out.HasMore {
		next = strings.TrimSpace(out.PageToken)
	}
	return meetings, next, nil
}

// CalendarEventAsUser reads one event (or one occurrence of a repeating event) of calendarID (the user's primary
// calendar) by its id, wherever it is now (GET /open-apis/calendar/v4/calendars/:calendar_id/events/:event_id), asked
// with the user's access token. false: it was cancelled, or it is not a timed event any more. Feishu's errors for one
// deleted or no longer the user's are answered as they are (193001, 193002, 193003).
func (c *Client) CalendarEventAsUser(ctx context.Context, userToken, calendarID, eventID string) (larkmeetingwire.CalendarMeeting, bool, error) {
	calendarID, eventID = strings.TrimSpace(calendarID), strings.TrimSpace(eventID)
	if calendarID == "" || eventID == "" {
		return larkmeetingwire.CalendarMeeting{}, false, errors.New("feishu calendar event: calendar_id and event_id are required")
	}
	path := "/open-apis/calendar/v4/calendars/" + url.PathEscape(calendarID) + "/events/" + url.PathEscape(eventID) + "?user_id_type=open_id"
	var out struct {
		Event calendarInstance `json:"event"`
	}
	if err := c.callAsUser(ctx, userToken, "calendar event", http.MethodGet, path, nil, &out); err != nil {
		return larkmeetingwire.CalendarMeeting{}, false, err
	}
	if strings.TrimSpace(out.Event.EventID) == "" {
		out.Event.EventID = eventID
	}
	meetings := calendarMeetings([]calendarInstance{out.Event}, calendarID)
	if len(meetings) == 0 {
		return larkmeetingwire.CalendarMeeting{}, false, nil
	}
	return meetings[0], true, nil
}

// calendarInstance is one occurrence as the calendar view and a series' instances give it.
type calendarInstance struct {
	EventID             string       `json:"event_id"`
	Summary             string       `json:"summary"`
	StartTime           calendarTime `json:"start_time"`
	EndTime             calendarTime `json:"end_time"`
	Status              string       `json:"status"`
	Visibility          string       `json:"visibility"`
	OrganizerCalendarID string       `json:"organizer_calendar_id"`
	RecurringEventID    string       `json:"recurring_event_id"`
	SelfRSVPStatus      string       `json:"self_rsvp_status"`
	EventOrganizer      struct {
		DisplayName string `json:"display_name"`
	} `json:"event_organizer"`
	Vchat struct {
		VCType     string `json:"vc_type"`
		MeetingURL string `json:"meeting_url"`
	} `json:"vchat"`
}

// calendarMeetings is the timed occurrences of items that are not cancelled, in calendarID (the user's primary).
func calendarMeetings(items []calendarInstance, calendarID string) []larkmeetingwire.CalendarMeeting {
	meetings := make([]larkmeetingwire.CalendarMeeting, 0, len(items))
	for _, it := range items {
		start, okStart := it.StartTime.at()
		end, okEnd := it.EndTime.at()
		if !okStart || !okEnd || strings.EqualFold(it.Status, "cancelled") || strings.TrimSpace(it.EventID) == "" {
			continue
		}
		organizer := strings.TrimSpace(it.OrganizerCalendarID)
		meetings = append(meetings, larkmeetingwire.CalendarMeeting{
			Event:         larkmeetingwire.LarkCalendarEventID(strings.TrimSpace(it.EventID)),
			Title:         strings.TrimSpace(it.Summary),
			Start:         start,
			End:           end,
			FeishuVideo:   strings.EqualFold(strings.TrimSpace(it.Vchat.VCType), "vc"),
			MeetingURL:    strings.TrimSpace(it.Vchat.MeetingURL),
			OwnOrganized:  organizer != "" && organizer == calendarID,
			OrganizerName: strings.TrimSpace(it.EventOrganizer.DisplayName),
			Private:       strings.EqualFold(strings.TrimSpace(it.Visibility), "private"),
			Series:        seriesOf(it.EventID, it.RecurringEventID),
			RSVP:          it.SelfRSVPStatus,
		})
	}
	return meetings
}

// minOccurrenceSuffix is the fewest digits an occurrence's original start (Unix seconds) has.
const minOccurrenceSuffix = 9

// seriesOf is the repeating event an occurrence is of, "" for one that does not repeat: an exception's
// recurring_event_id, else the series an occurrence id names. Feishu names an occurrence of a repeating event by the
// event's id with the occurrence's original start as its suffix ("<uid>_1713168000", the instances and
// instance_start_time_admin documentation; the suffix stays when the occurrence is moved) and the event itself, as one
// that does not repeat, with the suffix 0 ("<uid>_0"). That the calendar view always names occurrences this way is not
// verified against a live calendar yet.
func seriesOf(eventID, recurringEventID string) larkmeetingwire.LarkCalendarSeriesID {
	if id := strings.TrimSpace(recurringEventID); id != "" {
		return larkmeetingwire.LarkCalendarSeriesID(id)
	}
	id := strings.TrimSpace(eventID)
	i := strings.LastIndexByte(id, '_')
	if i <= 0 || i == len(id)-1 {
		return ""
	}
	suffix := id[i+1:]
	for _, r := range suffix {
		if r < '0' || r > '9' {
			return ""
		}
	}
	if strings.TrimLeft(suffix, "0") == "" || len(suffix) < minOccurrenceSuffix {
		return "" // "<uid>_0": an event that does not repeat (or the repeating event itself); no start that short
	}
	return larkmeetingwire.LarkCalendarSeriesID(id[:i] + "_0")
}

// callAsUser is call with a user's access token handed in as it is (never refreshed here: the caller asks its grant for
// a fresh one when Feishu refuses it). Neither the token nor a URL that carries one is ever in an error.
func (c *Client) callAsUser(ctx context.Context, userToken, op, method, path string, in, out any) error {
	userToken = strings.TrimSpace(userToken)
	if userToken == "" {
		return errors.New("feishu " + op + ": a user token is required")
	}
	var payload []byte
	if in != nil {
		payload, _ = json.Marshal(in)
	} else if method == http.MethodPost {
		payload = []byte("{}")
	}
	return c.callBodyAs(ctx, func(context.Context, bool) (string, error) { return userToken, nil }, false, op, method, path,
		payload, "application/json; charset=utf-8", out, method != http.MethodPost)
}
