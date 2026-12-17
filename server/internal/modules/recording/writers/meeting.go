package writers

import (
	"encoding/json"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/recordingwire"
)

// Re-exported from recordingwire.
const (
	RoomRuntimeUnsupported = recordingwire.RoomRuntimeUnsupported
	RoomNodeTooOld         = recordingwire.RoomNodeTooOld
	RoomMachineOffline     = recordingwire.RoomMachineOffline
	RoomStartFailed        = recordingwire.RoomStartFailed
)

// MeetingHandoff is declared in recordingwire (docs/plans/plan-kb-recording-port.md).
type MeetingHandoff = recordingwire.MeetingHandoff

// Re-exported from recordingwire.
const (
	HandoffSent         = recordingwire.HandoffSent
	HandoffFailed       = recordingwire.HandoffFailed
	MeetingHandoffsKept = recordingwire.MeetingHandoffsKept
)

// Re-exported from recordingwire.
const (
	RoomBatchingLean = recordingwire.RoomBatchingLean
)

// MeetingFollowup is declared in recordingwire (docs/plans/plan-kb-recording-port.md).
type MeetingFollowup = recordingwire.MeetingFollowup

// Re-exported from recordingwire.
var (
	ErrNotMeeting = recordingwire.ErrNotMeeting
)

// LookupRecording distinguishes a deleted recording from a missing one before reading its meeting.
func LookupRecording(store recordingwire.RecordingLookup, rawID string) (*Recording, error) {
	id, ok := recordingwire.ParseID(rawID)
	if !ok {
		return nil, ErrNotFound
	}
	if store.Tombstoned(id) {
		return nil, ErrRecordingDeleted
	}
	r, ok := store.Recording(id)
	if !ok {
		return nil, ErrNotFound
	}
	return r, nil
}

// MeetingRead is recording id's meeting.json (empty without one) and its stored upload, also on a read-only knowledge
// base: ErrRecordingDeleted after a delete, ErrNotFound with no upload of it.
func (e *engine) MeetingRead(rawID string) (Meeting, Recording, error) {
	r, err := LookupRecording(e.Store.core, rawID)
	if err != nil {
		return Meeting{}, Recording{}, err
	}
	var m Meeting
	if r.Conv != nil {
		m = r.Conv.Clone()
	}
	return m, *r, nil
}

// MeetingUpdate changes recording id's meeting.json with fn (given it and the stored upload) and writes the result
// unless fn fails or changed nothing; the revisions of the parts that changed go up and MeetingChanged hears of them.
// ErrRecordingDeleted after a delete, ErrNotFound with no upload (or deleted meanwhile), ErrReadOnly on a read-only
// knowledge base. fn runs with meeting.json locked: it must be quick and call no Engine method of the recordings.
func (e *engine) MeetingUpdate(rawID string, fn func(m *Meeting, r Recording) error) (Meeting, error) {
	id, ok := RecordingID(rawID)
	if !ok {
		return Meeting{}, ErrNotFound
	}
	st := e.Store
	st.meetMu.Lock()
	m, parts, err := e.meetingUpdateLocked(id, fn)
	st.meetMu.Unlock()
	if err == nil {
		e.meetingChanged(id, parts)
	}
	return m, err
}

// SetPrivate sets recording id's private mark (PUT /api/v1/recordings/{id}/private): any time, a trimmed recording's
// too. Errors in the contract's order: ErrRecordingDeleted, ErrNotFound, ErrReadOnly, ErrNotMeeting.
func (e *engine) SetPrivate(rawID string, private bool) (Meeting, error) {
	return e.MeetingUpdate(rawID, func(m *Meeting, r Recording) error {
		if !r.IsMeeting() {
			return ErrNotMeeting
		}
		m.Private = &private
		return nil
	})
}

// SetAttendance switches an active room meeting's attendance role between participant and listener
// (PUT /api/v1/recordings/{id}/attendance and server-hosted capture controls). Changing Room.Attendance
// bumps PartRoom and emits meeting_live so connected clients stay in sync.
func (e *engine) SetAttendance(rawID, attendance string) (Meeting, error) {
	role := strings.ToLower(strings.TrimSpace(attendance))
	if role != recordingwire.AttendanceParticipant && role != recordingwire.AttendanceListener {
		return Meeting{}, ErrBadLive
	}
	return e.MeetingUpdate(rawID, func(m *Meeting, r Recording) error {
		if !r.IsMeeting() {
			return ErrNotMeeting
		}
		if r.Complete || r.EndedAt != nil || r.Stopped() {
			return ErrTranscriptionFinal
		}
		if m.Room == nil || m.Room.Attendance == recordingwire.AttendanceOff {
			return ErrNotAttending
		}
		m.Room.Attendance = role
		return nil
	})
}

// uploadRoomRole is the role an upload's room asks for, normalized as #2981's attendance is (normalizeAttendance), with
// notes besides (#8851): a value that is not one of the four is off with AttendanceUnknownRole, a role on a recording
// that is not a meeting off with AttendanceNotMeeting. The upload is cleaned (its Kind set).
func uploadRoomRole(u *RecordingUpload) (role, problem string) {
	role = strings.ToLower(strings.TrimSpace(u.Room.Attendance))
	switch {
	case u.Room.Bad:
		return "", AttendanceUnknownRole
	case role == "" || role == AttendanceOff:
		return "", ""
	case role != AttendanceNotes && role != AttendanceListener && role != AttendanceParticipant:
		return "", AttendanceUnknownRole
	case u.Kind != RecordingMeeting:
		return "", AttendanceNotMeeting
	}
	return role, ""
}

// putMeetingFields stores what upload u says of recording id's meeting: its room (an upload with room makes it a room
// meeting for good; one without turns the role of a room meeting off and changes nothing else), its first private
// mark (only a meeting's, only while it has none) and its transcription (putTranscriptionFields: the first mode named,
// then in hub mode the timeline and the end). The caller holds recMu; meeting.json is written before meta.json, so a
// crash between leaves a role no older manager reads. The upload's top-level attendance fields are cleared for a room
// meeting (they are ignored beside room, and never written to its meta.json). The meeting after it, and the parts
// that changed.
func (e *engine) putMeetingFields(id string, u *RecordingUpload, now time.Time) (*Meeting, []string, error) {
	st := e.Store
	st.meetMu.Lock()
	defer st.meetMu.Unlock()
	// From the file, under meetMu: r was read before it, and a MeetingUpdate since (the private mark, the room, the
	// follow-up) would be written back over.
	var before Meeting
	if m, err := st.readMeeting(id); err != nil {
		return nil, nil, err
	} else if m != nil {
		before = m.Clone()
	}
	m := before.Clone()
	switch {
	case u.Room != nil:
		role, problem := uploadRoomRole(u)
		u.RoomProblem = problem
		if m.Room == nil {
			m.Room = &MeetingRoom{State: RoomNone}
		}
		m.Room.Attendance = role
	case m.Room != nil:
		m.Room.Attendance = "" // once a room meeting, always one: without room it is off
	}
	if m.Room != nil {
		u.Attendance, u.AttendingSession = "", nil
	}
	if u.Private != nil && m.Private == nil && u.Kind == RecordingMeeting {
		p := *u.Private
		m.Private = &p
	}
	if u.Capture != nil && u.Kind == RecordingMeeting {
		if m.Capture == nil {
			c := *u.Capture
			c.Participants = slices.Clone(c.Participants)
			if !c.JoinedAt.IsZero() {
				c.JoinedAt = c.JoinedAt.UTC()
			}
			m.Capture = &c
		} else {
			c := *m.Capture
			if u.Capture.Kind != "" {
				c.Kind = u.Capture.Kind
			}
			if u.Capture.MeetingID != "" {
				c.MeetingID = u.Capture.MeetingID
			}
			if u.Capture.MeetingNo != "" {
				c.MeetingNo = u.Capture.MeetingNo
			}
			if u.Capture.BotOpenID != "" {
				c.BotOpenID = u.Capture.BotOpenID
			}
			// Every capture upload says who joined as the capture knows it by then (a room it named before knowing it is
			// one gone again): the list is replaced, an empty one included (#28751).
			c.Participants = slices.Clone(u.Capture.Participants)
			if u.Capture.PageToken != "" {
				c.PageToken = u.Capture.PageToken
			}
			if !u.Capture.JoinedAt.IsZero() {
				c.JoinedAt = u.Capture.JoinedAt.UTC()
			}
			if u.Capture.CardMessageID != "" {
				c.CardMessageID = u.Capture.CardMessageID
			}
			if u.Capture.CardChatID != "" {
				c.CardChatID = u.Capture.CardChatID
			}
			if c.Owner == "" {
				c.Owner = u.Capture.Owner // whom the meeting was recorded for: kept once, never another (#33037)
			}
			if !u.Capture.OwnerAskedAt.IsZero() {
				c.OwnerAskedAt = u.Capture.OwnerAskedAt.UTC()
			}
			m.Capture = &c
		}
	}
	e.putTranscriptionFields(id, &m, u, now)
	if meetingSame(before, m) {
		if m.Room == nil && m.Private == nil && m.Followup == nil && m.Transcription == nil && m.Speakers == nil && m.Capture == nil {
			return nil, nil, nil
		}
		return &m, nil, nil
	}
	parts := meetingParts(before, m)
	bumpRevs(&m, parts)
	raw, err := json.MarshalIndent(&m, "", "  ")
	if err != nil {
		return nil, nil, err
	}
	if err := os.MkdirAll(st.path(KindRecording, id), 0o700); err != nil {
		return nil, nil, err
	}
	st.recFilesMu.Lock()
	err = st.writeRecordingFile(st.path(KindRecording, id, meetingFile), append(raw, '\n'))
	st.recFilesMu.Unlock()
	if err != nil {
		return nil, nil, err
	}
	return &m, parts, nil
}

// RoomMeetings are the recordings that are room meetings, oldest first: what the room keeper looks at after a
// restart.
func (e *engine) RoomMeetings() []Recording {
	var out []Recording
	for _, r := range e.Store.Recordings() {
		if r.RoomMeeting() {
			out = append(out, *r)
		}
	}
	slices.SortFunc(out, func(a, b Recording) int {
		if c := a.StartedAt.Compare(b.StartedAt); c != 0 {
			return c
		}
		return strings.Compare(string(a.ID), string(b.ID))
	})
	return out
}

// UpdateCapturePageToken updates capture.page_token in recording rawID's meeting.json.
// Errors: ErrRecordingDeleted, ErrNotFound, ErrReadOnly, recordingwire.ErrNoCapture.
func (e *engine) UpdateCapturePageToken(rawID, pageToken string) error {
	_, err := e.MeetingUpdate(rawID, func(m *Meeting, _ Recording) error {
		if m.Capture == nil {
			return recordingwire.ErrNoCapture
		}
		m.Capture.PageToken = strings.TrimSpace(pageToken)
		return nil
	})
	return err
}

// UpdateCaptureCard persists capture.card_message_id and capture.card_chat_id in recording rawID's meeting.json.
// Non-empty fields replace the stored value; empty fields leave the stored value untouched.
// Errors: ErrRecordingDeleted, ErrNotFound, ErrReadOnly, recordingwire.ErrNoCapture.
func (e *engine) UpdateCaptureCard(rawID string, messageID recordingwire.CaptureCardID, chatID recordingwire.CaptureChatID) error {
	_, err := e.MeetingUpdate(rawID, func(m *Meeting, _ Recording) error {
		if m.Capture == nil {
			return recordingwire.ErrNoCapture
		}
		if mid := recordingwire.CaptureCardID(strings.TrimSpace(string(messageID))); mid != "" {
			m.Capture.CardMessageID = mid
		}
		if cid := recordingwire.CaptureChatID(strings.TrimSpace(string(chatID))); cid != "" {
			m.Capture.CardChatID = cid
		}
		return nil
	})
	return err
}

// UpdateCaptureOwnerAsked persists capture.owner_asked_at (at, UTC) in recording rawID's meeting.json; a time already
// kept stays (the first ask is the one that counts).
// Errors: ErrRecordingDeleted, ErrNotFound, ErrReadOnly, recordingwire.ErrNoCapture.
func (e *engine) UpdateCaptureOwnerAsked(rawID string, at time.Time) error {
	_, err := e.MeetingUpdate(rawID, func(m *Meeting, _ Recording) error {
		if m.Capture == nil {
			return recordingwire.ErrNoCapture
		}
		if m.Capture.OwnerAskedAt.IsZero() && !at.IsZero() {
			m.Capture.OwnerAskedAt = at.UTC()
		}
		return nil
	})
	return err
}

// ActiveCaptures lists recordings whose capture.kind matches kind (or any capture kind when kind is "")
// and that have not yet completed, ended, stopped, or been trimmed, oldest first.
func (e *engine) ActiveCaptures(kind recordingwire.CaptureKind) []recordingwire.ActiveCapture {
	out := []recordingwire.ActiveCapture{}
	for _, r := range e.Store.Recordings() {
		if r.Complete || r.EndedAt != nil || r.Stopped() || r.Trimmed() {
			continue
		}
		if r.Conv == nil || r.Conv.Capture == nil {
			continue
		}
		if kind != "" && r.Conv.Capture.Kind != kind {
			continue
		}
		var cal *recordingwire.RecordingCalendar
		if r.Calendar != nil {
			c := *r.Calendar
			c.Attendees = slices.Clone(c.Attendees)
			cal = &c
		}
		mode := ""
		if r.Conv.Transcription != nil {
			mode = r.Conv.Transcription.Mode
		}
		var segs []RecordingSegment
		if raw, err := e.Store.recordingRead(string(r.ID), "segments.json"); err == nil && len(raw) > 0 {
			_ = json.Unmarshal(raw, &segs)
		}
		out = append(out, recordingwire.ActiveCapture{
			ID:            r.ID,
			Revision:      r.Revision,
			StartedAt:     r.StartedAt,
			Duration:      r.Duration,
			Title:         r.Title,
			Language:      r.Language,
			Device:        r.Device,
			Calendar:      cal,
			Attendance:    r.AttendanceRole(),
			Transcription: mode,
			Capture:       captureCopy(*r.Conv.Capture),
			Segments:      segs,
		})
	}
	slices.SortFunc(out, func(a, b recordingwire.ActiveCapture) int {
		if c := a.StartedAt.Compare(b.StartedAt); c != 0 {
			return c
		}
		return strings.Compare(string(a.ID), string(b.ID))
	})
	return out
}

// captureCopy is c with a list of its own.
func captureCopy(c recordingwire.MeetingCapture) recordingwire.MeetingCapture {
	c.Participants = slices.Clone(c.Participants)
	return c
}

// RoomView is declared in recordingwire (docs/plans/plan-kb-recording-port.md).
type RoomView = recordingwire.RoomView

// ConvView is declared in recordingwire (docs/plans/plan-kb-recording-port.md).
type ConvView = recordingwire.ConvView

// HasMinutes: recording id has minutes that can be read.
func (s *store) HasMinutes(id string) bool { return s.hasMinutes(id) }
