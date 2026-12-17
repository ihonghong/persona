package meetingbot

import (
	"slices"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/larkmeetingwire"
	"github.com/nwverse/persona/server/internal/recordingwire"
)

// What a meeting's uploads say about who was there (#28751): a meeting room is neither an attendee nor a participant,
// even when a join event named it before the platform's list said it is a room; someone only called or ringing is an
// attendee (as invited) but not a participant; whoever joined, by the platform's list or a join event, is both; the
// bot is neither, and the live card leaves the room out too. A session that resumes a capture keeps its participants.
func TestMeetingUploadParticipants(t *testing.T) {
	svc := NewService(&fakeHost{t: t, runCtx: t.Context()})
	sess := newSession(svc, nil, newFakeCapturePort(false), "123", "70001", "Weekly sync")
	sess.botOpenID = "ou_bot"
	sess.ingestPage(larkmeetingwire.EventsPage{Participants: []larkmeetingwire.ParticipantEvent{
		{Action: larkmeetingwire.ParticipantJoined, UserName: "Room 4F-12", OpenID: "ou_room", EventID: "e1"},
		{Action: larkmeetingwire.ParticipantJoined, UserName: "Dana", OpenID: "ou_dana", EventID: "e2"},
	}})
	sess.applyMeetingInfo(larkmeetingwire.MeetingInfo{Participants: []larkmeetingwire.MeetingParticipant{
		{UserName: "Ada", OpenID: "ou_ada", UserType: 1, Status: larkmeetingwire.ParticipantStatusInMeeting, JoinTime: 100},
		{UserName: "Bo", OpenID: "ou_bo", UserType: 1, Status: larkmeetingwire.ParticipantStatusLeft, JoinTime: 120},
		{UserName: "Cy", OpenID: "ou_cy", UserType: 1, Status: larkmeetingwire.ParticipantStatusRinging},
		{UserName: "Room 4F-12", OpenID: "ou_room", UserType: larkmeetingwire.ParticipantUserRoom, Status: larkmeetingwire.ParticipantStatusInMeeting, JoinTime: 90},
		{UserName: "Room 2B", OpenID: "ou_room2", UserType: larkmeetingwire.ParticipantUserRoom, Status: larkmeetingwire.ParticipantStatusCalling},
		{UserName: "Persona", OpenID: "ou_bot", UserType: 1, Status: larkmeetingwire.ParticipantStatusInMeeting, JoinTime: 80},
	}})
	sess.mu.Lock()
	u := sess.buildUploadLocked(time.Now(), true)
	sess.mu.Unlock()
	if u.Calendar == nil || !slices.Equal(u.Calendar.Attendees, []string{"Dana", "Ada", "Bo", "Cy"}) {
		t.Errorf("calendar %+v", u.Calendar)
	}
	if u.Capture == nil || !slices.Equal(u.Capture.Participants, []string{"Dana", "Ada", "Bo"}) {
		t.Errorf("participants %+v", u.Capture)
	}
	if card, _ := sess.buildLiveCardData(t.Context(), larkmeetingwire.MeetingCardRecording); slices.Contains(card.Attendees, "Room 4F-12") {
		t.Errorf("live card attendees %q", card.Attendees)
	}

	resumed := newSession(svc, nil, newFakeCapturePort(false), "123", "70001", "Weekly sync")
	resumed.mu.Lock()
	resumed.seedFromActiveLocked(recordingwire.ActiveCapture{ID: "r1", Revision: u.Revision, StartedAt: u.StartedAt,
		Calendar: u.Calendar, Capture: *u.Capture}, "ou_bot", "", "")
	again := resumed.buildUploadLocked(time.Now(), false)
	resumed.mu.Unlock()
	if !slices.Equal(again.Capture.Participants, []string{"Dana", "Ada", "Bo"}) {
		t.Errorf("resumed participants %q", again.Capture.Participants)
	}
}

// Finishing a capture recovered after a restart (#28751): a room the platform lists, however its name is spaced, goes
// from the calendar attendees and the participants; a calendar left with nothing but a room becomes none; whoever
// joined is a participant.
func TestRecoveredMeetingLeavesRoomsOut(t *testing.T) {
	svc := NewService(&fakeHost{t: t, runCtx: t.Context()})
	room := larkmeetingwire.MeetingParticipant{UserName: "Room  4F", OpenID: " ou_room ", UserType: larkmeetingwire.ParticipantUserRoom,
		Status: larkmeetingwire.ParticipantStatusInMeeting, JoinTime: 90}
	ada := larkmeetingwire.MeetingParticipant{UserName: " Ada ", OpenID: "ou_ada", UserType: 1, Status: larkmeetingwire.ParticipantStatusLeft, JoinTime: 100}
	bot := larkmeetingwire.MeetingParticipant{UserName: "Persona", OpenID: " ou_bot", UserType: 1, Status: larkmeetingwire.ParticipantStatusInMeeting, JoinTime: 80}
	for _, c := range []struct {
		name               string
		people             []larkmeetingwire.MeetingParticipant
		calendar, joined   []string
		wantCal, wantStays bool
	}{
		{"room and Ada", []larkmeetingwire.MeetingParticipant{room, ada, bot}, []string{"Ada"}, []string{"Ada"}, true, true},
		{"room only", []larkmeetingwire.MeetingParticipant{room, bot}, nil, nil, false, false},
	} {
		capPort := newFakeCapturePort(false)
		ac := recordingwire.ActiveCapture{ID: "r1", Revision: 3, StartedAt: time.Now().Add(-time.Hour),
			Calendar: &recordingwire.RecordingCalendar{Attendees: []string{"Room 4F"}},
			Capture:  recordingwire.MeetingCapture{Kind: recordingwire.CaptureKindLark, BotOpenID: "ou_bot", Participants: []string{"Room 4F"}}}
		svc.finalizeRecoveredEnded(t.Context(), nil, capPort, ac, larkmeetingwire.MeetingInfo{Participants: c.people})
		u, ok := capPort.lastPut()
		if !ok {
			t.Fatalf("%s: no upload", c.name)
		}
		if (u.Calendar != nil) != c.wantCal || u.Calendar != nil && !slices.Equal(u.Calendar.Attendees, c.calendar) {
			t.Errorf("%s: calendar %+v", c.name, u.Calendar)
		}
		if !slices.Equal(u.Capture.Participants, c.joined) {
			t.Errorf("%s: participants %q", c.name, u.Capture.Participants)
		}
	}
}
