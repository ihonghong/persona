package larkmeetingwire

import (
	"errors"
	"net/url"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/meetingwire"
)

// Joining a meeting the owner picks (docs/protocol/protocol.md "Joining a Feishu meeting the owner picks"): the wire
// shapes are generated from schema/wire/lark-meeting-join.schema.json (meeting_join_gen.go); this file holds what the
// meeting service and the bot's client exchange beside them.

var (
	// ErrJoinOff: the bot cannot join meetings here now (no paired bot, the meetings feature off, or a member hub);
	// the routes answer 409 lark_meeting_join_off.
	ErrJoinOff = errors.New("joining Feishu meetings is off on this server")
	// ErrBadMeetingNo: what was given is neither a 9-digit meeting number nor a meeting link; 400 invalid_meeting_no.
	ErrBadMeetingNo = errors.New("not a Feishu meeting number or link")
	// ErrBadPassword: the meeting password is longer than 64 characters; 400 invalid_meeting_no.
	ErrBadPassword = errors.New("the meeting password is too long")
	// ErrCalendarGrantUnavailable: the owner's one-tap calendar authorization is not offered on this server; 503
	// lark_calendar_grant_unavailable.
	ErrCalendarGrantUnavailable = errors.New("the calendar authorization is not offered on this server")
)

// SettingMeetingJoins is the manager's setting that keeps the joins the owner picked that wait for their meeting to
// start (a list), and SealedMeetingJoinFields the fields of each that are sealed with the manager's secret.key (its
// key rotation re-seals them, db.SealedSettings).
const SettingMeetingJoins = "bots.feishu.meeting_joins"

// SealedMeetingJoinFields are the sealed fields of a kept join: the meeting's password.
var SealedMeetingJoinFields = []string{"password_enc"}

// LarkCalendarSeriesID is a repeating event in the owner's Feishu calendar, as Feishu names it: the event whose
// occurrences a series booking joins (GET /open-apis/calendar/v4/calendars/:calendar_id/events/:event_id/instances,
// the meetings layer's Series through the Feishu provider). Opaque outside the bot's client, which reads it from an
// occurrence (feishubot CalendarMeetingsAsUser).
type LarkCalendarSeriesID string

// MeetingNoLength is how many digits a Feishu / Lark meeting number has.
const MeetingNoLength = 9

// ParseMeetingNo reads a meeting number the owner typed or pasted: the 9 digits, with spaces or dashes between them
// as Feishu writes them ("123 456 789"), or a meeting link whose path ends in /j/<9 digits> on a Feishu or Lark host
// (MeetingNoFromURL). ok is false for anything else, so a client's own reading is never trusted.
func ParseMeetingNo(input string) (string, bool) {
	s := strings.TrimSpace(input)
	if s == "" {
		return "", false
	}
	if no, ok := MeetingNoFromURL(s); ok {
		return no, true
	}
	var b strings.Builder
	for _, r := range s {
		switch {
		case r >= '0' && r <= '9':
			b.WriteRune(r)
		case r == ' ' || r == '-' || r == '\u00a0':
		default:
			return "", false
		}
	}
	if b.Len() != MeetingNoLength {
		return "", false
	}
	return b.String(), true
}

// MeetingNoFromURL is the meeting number in a Feishu / Lark meeting link (https://vc.feishu.cn/j/123456789, with or
// without the scheme, a query or a fragment): the 9 digits after /j/ on a feishu.cn, larksuite.com or larkoffice.com
// host. The open platform defines the number as the link's last 9 digits (GET /open-apis/vc/v1/meetings/list_by_no);
// that a calendar event's vchat.meeting_url always has this shape is not verified against a live calendar yet.
func MeetingNoFromURL(raw string) (string, bool) {
	s := strings.TrimSpace(raw)
	if !strings.Contains(s, "/j/") {
		return "", false
	}
	if !strings.Contains(s, "://") {
		s = "https://" + s
	}
	u, err := url.Parse(s)
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || !larkMeetingHost(u.Hostname()) {
		return "", false
	}
	path := strings.TrimRight(u.Path, "/")
	i := strings.LastIndex(path, "/j/")
	if i < 0 {
		return "", false
	}
	no := path[i+len("/j/"):]
	if len(no) != MeetingNoLength {
		return "", false
	}
	for _, r := range no {
		if r < '0' || r > '9' {
			return "", false
		}
	}
	return no, true
}

// larkMeetingHost reports whether host is a Feishu or Lark host a meeting link may be on.
func larkMeetingHost(host string) bool {
	host = strings.ToLower(strings.TrimSuffix(host, "."))
	for _, root := range []string{"feishu.cn", "larksuite.com", "larkoffice.com"} {
		if host == root || strings.HasSuffix(host, "."+root) {
			return true
		}
	}
	return false
}

// MeetingNoTail is a meeting number as the logs may say it: its last 4 digits, so a log never carries a number someone
// could join with.
func MeetingNoTail(meetingNo string) string {
	no := strings.TrimSpace(meetingNo)
	if len(no) <= 4 {
		return "…" + no
	}
	return "…" + no[len(no)-4:]
}

// CalendarMeeting is one occurrence of an event in the owner's primary Feishu calendar, as the calendar view gives it
// to the bot's app asked with the owner's user access token (feishubot CalendarMeetingsAsUser). Only timed occurrences
// that are not cancelled are given.
type CalendarMeeting struct {
	Event LarkCalendarEventID
	Title string
	Start time.Time
	End   time.Time
	// FeishuVideo: the event carries a Feishu video meeting (vchat.vc_type "vc"), not a third-party link or none.
	FeishuVideo bool
	// MeetingURL is the meeting's link (vchat.meeting_url). Never logged.
	MeetingURL string
	// OwnOrganized: the event's organizer calendar is the owner's primary calendar.
	OwnOrganized bool
	// OrganizerName is the organizer's display name as the event gives it.
	OrganizerName string
	// Private: the event is private in the owner's calendar (visibility "private").
	Private bool
	// Series is the repeating event this is an occurrence of; empty for an event that does not repeat.
	Series LarkCalendarSeriesID
	// RSVP is the owner's answer to this occurrence as the calendar gives it (self_rsvp_status: "accept", "decline",
	// "tentative"; anything else is not answered yet).
	RSVP string
}

// Declined reports whether the owner declined this occurrence.
func (m CalendarMeeting) Declined() bool { return m.answered("decline") }

// Answer is the owner's answer to this occurrence for the meetings layer (a declined one is Declined): the organizer's
// own event counts as accepted.
func (m CalendarMeeting) Answer() meetingwire.Answer {
	switch {
	case m.OwnOrganized || m.answered("accept"):
		return meetingwire.AnswerAccepted
	case m.answered("tentative"):
		return meetingwire.AnswerTentative
	}
	return meetingwire.AnswerNone
}

func (m CalendarMeeting) answered(rsvp string) bool {
	return strings.EqualFold(strings.TrimSpace(m.RSVP), rsvp)
}
