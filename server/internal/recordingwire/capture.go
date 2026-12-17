package recordingwire

import (
	"context"
	"errors"
	"time"

	"github.com/nwverse/persona/server/internal/kbwire"
)

// DeviceLark is RecordingUpload.Device for a meeting captured server-side by the Feishu / Lark bot.
const DeviceLark = "lark"

// CaptureEndAtCursor tells CaptureFeed.End to end the recording at the feed's current stream position
// (equivalent to omitting "at" in the WebSocket "end" frame).
const CaptureEndAtCursor float64 = -1

// CaptureKind identifies the server-internal capture source persisted in meeting.json's capture.kind.
// JSON decoding keeps unknown values for forward compatibility.
type CaptureKind string

const (
	CaptureKindLark CaptureKind = "lark"
)

// Valid reports whether k is one of the known capture kinds.
func (k CaptureKind) Valid() bool { return k == CaptureKindLark }

// CaptureMeetingID is the external platform's meeting identifier for a server-captured meeting.
type CaptureMeetingID string

// String returns the ID as stored on disk and on the wire.
func (v CaptureMeetingID) String() string { return string(v) }

// CaptureBotID is the bot identity (for Lark, its open_id) participating in a server-captured meeting.
type CaptureBotID string

// String returns the ID as stored on disk and on the wire.
func (v CaptureBotID) String() string { return string(v) }

// CaptureCardID is the external chat platform's message ID for a live meeting-minutes card.
type CaptureCardID string

// String returns the ID as stored on disk and on the wire.
func (v CaptureCardID) String() string { return string(v) }

// CaptureChatID is the external chat platform's chat ID where the live meeting-minutes card lives.
type CaptureChatID string

// String returns the ID as stored on disk and on the wire.
func (v CaptureChatID) String() string { return string(v) }

// CaptureOwnerID is whom a server-captured meeting was recorded for: the bot's owner paired when the bot joined it,
// as the bot addresses them (for Lark, their open_id, or "chat:" and their chat ID for an owner known by chat only).
type CaptureOwnerID string

// String returns the ID as stored on disk and on the wire.
func (v CaptureOwnerID) String() string { return string(v) }

// MeetingCapture is the server-internal capture state persisted in meeting.json under "capture", used to
// store pagination state, live card message identity, and recover active captures across restarts.
// Apps do not read it, so its changes raise no live-view revision.
type MeetingCapture struct {
	// Participants is who the meeting platform says joined, by name: meeting rooms, the bot and people only called
	// are left out; empty when it said nothing. The minutes list them as the attendees (#28751).
	Participants []string `json:"participants,omitempty"`

	Kind          CaptureKind      `json:"kind"`
	MeetingID     CaptureMeetingID `json:"meeting_id,omitempty"`
	MeetingNo     string           `json:"meeting_no,omitempty"`
	BotOpenID     CaptureBotID     `json:"bot_open_id,omitempty"`
	PageToken     string           `json:"page_token,omitempty"`
	JoinedAt      time.Time        `json:"joined_at,omitzero"`
	CardMessageID CaptureCardID    `json:"card_message_id,omitempty"`
	CardChatID    CaptureChatID    `json:"card_chat_id,omitempty"`
	// Owner is whom the meeting was recorded for, kept once the meeting is theirs for good (an invite's at once, a
	// pick's once the bot was let in for it) and never changed after: what the bot tells about the meeting, and the
	// authorization it uses for it, are that owner's only. Empty: not known (a recording kept by an older version, or a
	// pick revoked before it was let in), and nothing is told about it.
	Owner CaptureOwnerID `json:"owner,omitempty"`
	// OwnerAskedAt is when the owner was sent the card that authorizes hearing this meeting as them (meetingbot
	// owner_identity.go): one card a meeting, also across a restart.
	OwnerAskedAt time.Time `json:"owner_asked_at,omitzero"`
}

// CaptureLiveSnapshot is a read-only snapshot of an online meeting's live notes, shared material,
// persisted card identity, and final minutes state for updating the owner's live meeting card.
type CaptureLiveSnapshot struct {
	Title             string
	StartedAt         time.Time
	EndedAt           time.Time
	Duration          float64
	Complete          bool
	Stopped           bool
	HubTranscribed    bool
	TranscriptionDone bool
	MinutesState      MinutesState
	Attendees         []string
	Topics            []LiveTopic
	TopicsRev         int64
	Highlights        []LiveHighlight
	HighlightsRev     int64
	LiveLinesCount    int
	Artifacts         []Artifact
	ArtifactsRev      int64
	CardMessageID     CaptureCardID
	CardChatID        CaptureChatID
	Owner             CaptureOwnerID
	Room              *RoomView
	Minutes           *Minutes
}

// ActiveCapture is one in-progress server-captured meeting returned by Capture.ActiveCaptures for restart recovery.
type ActiveCapture struct {
	ID            ID                        `json:"id"`
	Revision      int64                     `json:"revision"`
	StartedAt     time.Time                 `json:"started_at"`
	Duration      float64                   `json:"duration"`
	Title         string                    `json:"title,omitempty"`
	Language      string                    `json:"language,omitempty"`
	Device        string                    `json:"device"`
	Calendar      *RecordingCalendar        `json:"calendar,omitempty"`
	Attendance    string                    `json:"attendance,omitempty"`
	Transcription string                    `json:"transcription,omitempty"`
	Capture       MeetingCapture            `json:"capture"`
	Segments      []kbwire.RecordingSegment `json:"segments,omitempty"`
}

// CaptureStopState is what Capture.Stop did (matching POST /api/v1/recordings/{id}/stop's "state").
type CaptureStopState string

const (
	// CaptureStopStopping means the active audio feed was told to stop and will finish on its own
	// (the hub ends the recording after stopGrace if it does not).
	CaptureStopStopping CaptureStopState = "stopping"
	// CaptureStopEnded means the recording is over (already ended, or ended immediately by the hub).
	CaptureStopEnded CaptureStopState = "ended"
)

// Valid reports whether s is one of the stop states above.
func (s CaptureStopState) Valid() bool {
	return s == CaptureStopStopping || s == CaptureStopEnded
}

// SpeakUnavailable says why a live meeting's capture source cannot speak in it (#28501): the live view's
// speak_unavailable beside the attendance switch, and the live meeting card's note. The empty value is no reason (the
// source can speak, or says nothing). Clients treat it as an open set and read an unknown value as "Persona can only
// listen in this meeting".
type SpeakUnavailable string

// SpeakRealtimeRefused: the meeting service refused the bot the meeting's live audio (Feishu's realtime endpoint
// answered no permission), so it can neither hear nor speak there, and the meeting is transcribed from the service's
// captions.
const SpeakRealtimeRefused SpeakUnavailable = "realtime_refused"

// SpeakVoiceOutdated: the hub's voice extension is too old to talk in a meeting (#28665): its call announced no
// continuous meeting mode (feature meeting_duplex), so the bot hears the meeting and transcribes it but cannot answer
// aloud until the extension is updated. The live audio keeps coming.
const SpeakVoiceOutdated SpeakUnavailable = "voice_outdated"

// Valid reports whether u is a reason this build knows.
func (u SpeakUnavailable) Valid() bool { return u == SpeakRealtimeRefused || u == SpeakVoiceOutdated }

// CaptureReady is the payload of the audio feed's "ready" event.
type CaptureReady struct {
	From float64
	Gaps [][2]float64
	Next int
}

// CaptureLine is the payload of the audio feed's "line" event.
type CaptureLine struct {
	N     int
	Start float64
	End   float64
	Text  string
}

// CaptureCallbacks receives the server-to-recorder events of an in-process audio feed (the same events
// sent over the phone audio WebSocket). Any nil callback is ignored. Callbacks run sequentially on a
// dedicated delivery goroutine in frame order, never under hubRun locks; callbacks must not block
// waiting on CaptureFeed.End or CaptureFeed.Done (Close is always safe).
type CaptureCallbacks struct {
	OnReady      func(CaptureReady)
	OnAck        func(at float64)
	OnLine       func(CaptureLine)
	OnInterim    func(start float64, text string)
	OnProblem    func(code string) // "" when the standing problem clears
	OnStop       func()
	OnReminder   func(reason string, minutes int)
	OnAttendance func(attendance string)
	OnError      func(code string, fatal bool)
}

// CaptureFeedError reports a structured audio feed refusal or termination with the audio socket's wire code.
type CaptureFeedError struct {
	Code string
	Err  error
}

// Error implements error.
func (e *CaptureFeedError) Error() string {
	if e == nil {
		return ""
	}
	if e.Err != nil && e.Code != "" {
		return e.Code + ": " + e.Err.Error()
	}
	if e.Code != "" {
		return e.Code
	}
	if e.Err != nil {
		return e.Err.Error()
	}
	return "capture feed error"
}

// Unwrap returns the underlying sentinel error, if any.
func (e *CaptureFeedError) Unwrap() error {
	if e == nil {
		return nil
	}
	return e.Err
}

var (
	// ErrNoCapture: the recording has no capture block in meeting.json.
	ErrNoCapture = errors.New("recording has no capture state")
	// ErrFeedClosed: the in-process audio feed is already closed or ended.
	ErrFeedClosed = errors.New("capture feed is closed")
	// ErrFeedNotStarted: an audio or control frame was sent before Start.
	ErrFeedNotStarted = errors.New("capture feed has not started")
	// ErrFeedStarted: Start was called more than once on the same feed.
	ErrFeedStarted = errors.New("capture feed already started")
	// ErrRecordingStopped: the hub already ended the recording via stop.
	ErrRecordingStopped = errors.New("recording was stopped")
)

// CaptureFeed is the in-process equivalent of a meeting's audio WebSocket (GET /api/v1/recordings/{id}/audio).
// Call Start once (optionally with a timeline), then send 16 kHz mono signed 16-bit LE PCM frames via Audio,
// Seek, Role and Speaking, and finish with End (or Close to detach without ending the meeting).
//
// SetCanSpeak says whether the source can speak in the meeting now; SetSpeakUnavailable says why it cannot ("" once
// the reason no longer holds). SpeakRealtimeRefused also means no live audio is coming: the hub fills the live log
// from the source's uploaded text (its captions) at once rather than after the fallback's wait.
type CaptureFeed interface {
	Start(timeline *Timeline) error
	Audio(pcm []byte) error
	Seek(at float64) error
	Role(at float64, attendance string) error
	Speaking(on bool, at float64, text string) error
	SetCanSpeak(canSpeak bool)
	SetSpeakUnavailable(why SpeakUnavailable)
	End(at float64) error
	Close() error
	Done() <-chan struct{}
}

// Capture is the server-internal meeting capture port implemented by the recording module.
type Capture interface {
	// Put stores a recording upload through the same writer and hub-mode path as PUT /api/v1/recordings/{id}.
	Put(ctx context.Context, id string, u RecordingUpload) (RecordingPut, error)
	// OpenFeed opens an in-process audio feed for hub-transcribed meeting id, equivalent to the audio WebSocket.
	OpenFeed(ctx context.Context, id string, cb CaptureCallbacks) (CaptureFeed, error)
	// Stop ends meeting id using the same stop logic as POST /api/v1/recordings/{id}/stop.
	Stop(ctx context.Context, id string) (CaptureStopState, error)
	// SetAttendance updates recording id's live attendance role ("participant" or "listener") in meeting.json.
	SetAttendance(ctx context.Context, id, attendance string) error
	// UpdateCapturePageToken updates capture.page_token in recording id's meeting.json.
	UpdateCapturePageToken(ctx context.Context, id, pageToken string) error
	// UpdateCaptureCard persists the live meeting card's message and chat IDs in recording id's meeting.json.
	UpdateCaptureCard(ctx context.Context, id string, messageID CaptureCardID, chatID CaptureChatID) error
	// ActiveCaptures lists recordings whose capture.kind matches kind (or any capture kind when kind is "")
	// and that have not yet completed, ended, stopped, or been trimmed.
	ActiveCaptures(ctx context.Context, kind CaptureKind) ([]ActiveCapture, error)
	// AppendLive appends device-mode caption lines to recording id's live log at position from, driving the
	// existing live-notes room pipeline, and returns the live log's next position.
	AppendLive(ctx context.Context, id string, from int, segs []LiveSegment) (int, error)
	// LiveSnapshot returns recording id's current live notes (topics, highlights), shared artifacts,
	// persisted card ID, and final minutes state when available.
	LiveSnapshot(ctx context.Context, id string) (CaptureLiveSnapshot, error)
	// RegisterMinutesHandler registers a callback invoked when minutes are written for a recording whose
	// capture kind matches kind. Returning true indicates the capture provider delivered the minutes
	// (for example, by updating its live card in place) and suppresses the legacy generic Feishu push.
	RegisterMinutesHandler(kind CaptureKind, fn func(context.Context, Recording, Minutes) bool)
	// RegisterDocReader registers a read-only cloud document reader for capture kind so a live meeting room
	// can open shared document URLs on demand without importing platform-specific capture modules.
	RegisterDocReader(kind CaptureKind, fn CaptureDocReader)
	// UpsertArtifact persists or updates a shared meeting artifact (magic-share document or chat media/link)
	// on recording id, deduplicated across retries and restart recovery.
	UpsertArtifact(ctx context.Context, id string, in ArtifactUpsert) (Artifact, bool, error)
	// Artifacts returns the shared artifacts already stored on recording id (used on restart recovery).
	Artifacts(ctx context.Context, id string) ([]Artifact, error)
	// RegisterWaitStopper registers what ends a recording capture kind holds before it is written: POST
	// /api/v1/recordings/{id}/stop (and Stop) asks it when id is no recording yet, so the owner stops a join that waits
	// for its meeting the way they stop the meeting. A nil fn removes it.
	RegisterWaitStopper(kind CaptureKind, fn CaptureWaitStopper)
}

// CaptureWaitStopper ends a recording its capture kind holds before the recording is written (a meeting bot's join
// waiting for its meeting to start): true when id was one of its own and the wait is over now.
type CaptureWaitStopper func(ctx context.Context, id string) bool

// CaptureDoc is the read-only text of a cloud document fetched by a capture module for a live meeting room.
// UsedOwnerToken is true when the document was fetched through the owner's read-only user grant fallback
// rather than the bot's own identity, so callers apply outward sensitivity filtering.
type CaptureDoc struct {
	Title            string
	URL              string
	Content          string
	UnreadableReason string
	UsedOwnerToken   bool
}

// CaptureDocRead is what a live meeting room asks a capture kind's CaptureDocReader to read.
type CaptureDocRead struct {
	// URL is the cloud document's link.
	URL string
	// RecordingID is the room's recording ("" not known).
	RecordingID ID
	// Owner is whom the room's recording was made for, as its capture keeps it (MeetingCapture.Owner; "" none known).
	// The owner's grant is only ever used for them, and only while the capture kind may still speak for them (its
	// session's own say while it goes on).
	Owner CaptureOwnerID
	// AllowOwnerFallback: the URL matches a document or link captured in this meeting, so the reader may fall back to
	// Owner's read-only user grant if the bot lacks access. When false, only the bot's own identity is used.
	AllowOwnerFallback bool
}

// CaptureDocReader reads a cloud document in read-only mode on behalf of a capture kind (in: CaptureDocRead).
// ok is false when in.URL is not recognized as a document URL for that capture kind, or the capture kind reads
// nothing now.
type CaptureDocReader func(ctx context.Context, in CaptureDocRead) (doc CaptureDoc, ok bool, err error)
