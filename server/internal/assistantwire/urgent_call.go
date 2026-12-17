package assistantwire

import (
	"time"

	"github.com/nwverse/persona/server/internal/buswire"
	"github.com/nwverse/persona/server/internal/connectorwire"
	"github.com/nwverse/persona/server/internal/wireids"
)

// MethodCallRing is call.ring {call} → CallRingResult: a manager has the hub ring the owner's phones for an urgent call
// (docs/assistant/urgent-call.md). The manager decided the call may ring; the hub only delivers it, as a VoIP push to
// every phone registered for calls, and answers once APNs or the relay took or refused each one.
const MethodCallRing = "call.ring"

// CallRingMethod binds an urgent call ring to its delivery result.
var CallRingMethod = buswire.Method[CallRingRequest, CallRingResult]{Name: MethodCallRing}

// EventToolsChanged is assistant.tools_changed (one way, a manager → the hub): its MCP tools changed (urgent_call comes
// and goes with the owner's switch), so the hub asks for them again. Conversations started after that list the new
// ones.
const EventToolsChanged = "assistant.tools_changed"

// CallRing is one ring of an urgent call. The phone gets it sealed and names the call from it.
type CallRing struct {
	ID             UrgentCallID           `json:"id"`              // the call's id: the phone asks the manager for the matter by it
	Title          string                 `json:"title"`           // what the lock screen shows, a few words
	ConversationID wireids.ConversationID `json:"conversation_id"` // the matter's conversation, where the voice call talks
	Attempt        int                    `json:"attempt"`         // 1 the first ring, 2 the retry after a missed one
	// Kind is what the call is about: absent (or urgent) a matter that can't wait, review the weekly review meeting the
	// owner booked (#19127). The phone names the call by it before it reads the call; one from before it says urgent.
	Kind UrgentCallKind `json:"kind,omitempty"`
	// TTL is how many seconds APNs keeps trying to deliver it (0: the relay's default, 30); a phone that was offline
	// longer is not rung.
	TTL int `json:"ttl,omitempty"`
	// Computers: the computers ring too (the owner's Ring computers too, on by default): the Persona pages open now
	// that ring for calls, and the browsers with Web Push that do (docs/assistant/urgent-call.md "Who rings"). A hub
	// from before it rings the phones only.
	Computers bool `json:"computers,omitempty"`
}

// CallRingRequest is call.ring's params.
type CallRingRequest struct {
	Call CallRing `json:"call"`
}

// CallRingResult is call.ring's answer: how many devices it rang (the phones APNs or the relay took the ring for, and
// with Computers the computers that ring). With none, Reason says why: CallNoPhone (no device can ring: no phone
// registered for calls, and no computer that rings) or CallRefused (every push was refused or failed); the manager
// then sends the matter as a P0 push instead.
type CallRingResult struct {
	Devices int                   `json:"devices"`
	Reason  CallRingFailureReason `json:"reason,omitempty"`
}

// Reasons a call.ring rang no phone. These names keep the existing Go API; the schema generates the closed type.
const (
	CallNoPhone = CallRingFailureReasonNoPhone
	CallRefused = CallRingFailureReasonRefused
)

// UrgentCallTriggerID names a proactive urgent-call trigger rule.
type UrgentCallTriggerID string

const (
	// UrgentTriggerOncall is the Feishu oncall P0/P1 trigger.
	UrgentTriggerOncall UrgentCallTriggerID = "oncall"
)

// Valid reports whether id is a built-in trigger supported in this release.
func (id UrgentCallTriggerID) Valid() bool { return id == UrgentTriggerOncall }

// UrgentCallTightenAction names the automatic tightening applied after consecutive low-value feedback.
type UrgentCallTightenAction string

const (
	UrgentTightenSeverityP0Only   UrgentCallTightenAction = "severity_p0_only"
	UrgentTightenPushWindowLonger UrgentCallTightenAction = "push_window_extended"
	UrgentTightenQuietOverrideOff UrgentCallTightenAction = "quiet_override_off"
	UrgentTightenTriggerDisabled  UrgentCallTightenAction = "trigger_disabled"
	UrgentTightenRuleDisabled     UrgentCallTightenAction = "rule_disabled"
)

// UrgentCallTriggerConfig is the per-trigger configuration stored in CallSettings.Triggers.
type UrgentCallTriggerConfig struct {
	Enabled           bool                         `json:"enabled"`
	PushWindowMinutes int                          `json:"push_window_minutes,omitempty"`
	MinSeverity       connectorwire.OncallSeverity `json:"min_severity,omitempty"`
	TrustedSenders    []string                     `json:"trusted_senders,omitempty"`
	TrustedChats      []string                     `json:"trusted_chats,omitempty"`
}

// UrgentCallAutoTighten records one automatic tightening applied to a rule so the owner can inspect and undo it.
type UrgentCallAutoTighten struct {
	Entry                 string                       `json:"id,omitempty"`
	Rule                  string                       `json:"rule_id"`
	Action                UrgentCallTightenAction      `json:"change"`
	AppliedAt             string                       `json:"applied_at"`
	PreviousMinSeverity   connectorwire.OncallSeverity `json:"previous_min_severity,omitempty"`
	CurrentMinSeverity    connectorwire.OncallSeverity `json:"current_min_severity,omitempty"`
	PreviousPushWindowMin int                          `json:"previous_push_window_minutes,omitempty"`
	CurrentPushWindowMin  int                          `json:"current_push_window_minutes,omitempty"`
}

// UrgentCallPresence is the owner's live presence and optional inbox item status checked before escalating to a call.
type UrgentCallPresence struct {
	DesktopActive bool `json:"desktop_active"`
	InMeeting     bool `json:"in_meeting"`
	ItemHandled   bool `json:"item_handled"`
}

// UrgentCallOncallInput is a Feishu inbox item's structured oncall attributes handed to the urgent-call evaluator.
type UrgentCallOncallInput struct {
	ItemKey      string                       `json:"item_key"`
	Source       string                       `json:"source"`
	Title        string                       `json:"title"`
	Summary      string                       `json:"summary"`
	SenderApp    string                       `json:"sender_app,omitempty"`
	SenderName   string                       `json:"sender_name,omitempty"`
	Chat         string                       `json:"chat_id,omitempty"`
	ChatName     string                       `json:"chat_name"`
	TicketRef    string                       `json:"ticket_ref,omitempty"`
	Severity     connectorwire.OncallSeverity `json:"severity"`
	Assigned     bool                         `json:"assigned"`
	Mentioned    bool                         `json:"mentioned"`
	Handled      bool                         `json:"handled"`
	SentAt       time.Time                    `json:"sent_at,omitzero"`
	Conversation wireids.ConversationID       `json:"conversation_id,omitempty"`
	Machine      wireids.MachineID            `json:"machine_id,omitempty"`
}

// UrgentCallFeedbackResponse is the JSON response from POST /api/v1/assistant/calls/{id}/feedback.
type UrgentCallFeedbackResponse struct {
	CallID        UrgentCallID           `json:"call_id"`
	Feedback      CallFeedbackVerdict    `json:"feedback"`
	AutoTightened *UrgentCallAutoTighten `json:"auto_tightened,omitempty"`
}

// OutboundCallPurpose classifies why an outbound call is launching a realtime voice session.
type OutboundCallPurpose string

const (
	OutboundPurposeUrgent OutboundCallPurpose = "urgent"
	OutboundPurposeOncall OutboundCallPurpose = "oncall"
	OutboundPurposeReport OutboundCallPurpose = "report"
)

// Valid reports whether p is a known outbound call purpose.
func (p OutboundCallPurpose) Valid() bool {
	return p == OutboundPurposeUrgent || p == OutboundPurposeOncall || p == OutboundPurposeReport
}

// CallFeedbackVerdict is the owner's one-tap post-call rating for whether the call was worth ringing.
type CallFeedbackVerdict string

const (
	CallFeedbackWorthIt    CallFeedbackVerdict = "worth_it"
	CallFeedbackPushEnough CallFeedbackVerdict = "push_enough"
)

// Valid reports whether v is a known post-call feedback verdict.
func (v CallFeedbackVerdict) Valid() bool {
	return v == CallFeedbackWorthIt || v == CallFeedbackPushEnough
}

// OutboundCallContextPacket is the reusable context payload for launching an outbound call
// into a realtime duplex voice session (urgent calls, oncall escalations, and future report callbacks).
type OutboundCallContextPacket struct {
	CallID          UrgentCallID                 `json:"call_id"`
	Kind            UrgentCallKind               `json:"kind,omitempty"`
	Purpose         OutboundCallPurpose          `json:"purpose,omitempty"`
	Rule            string                       `json:"rule_id,omitempty"`
	RuleText        string                       `json:"rule_text,omitempty"`
	Title           string                       `json:"title"`
	OpeningLine     string                       `json:"opening_line"`
	Reason          string                       `json:"reason,omitempty"`
	Body            string                       `json:"body,omitempty"`
	Severity        connectorwire.OncallSeverity `json:"severity,omitempty"`
	SourceRef       string                       `json:"source_ref,omitempty"`
	ConversationID  wireids.ConversationID       `json:"conversation_id,omitempty"`
	MachineID       wireids.MachineID            `json:"machine_id,omitempty"`
	InteractionID   wireids.InteractionID        `json:"interaction_id,omitempty"`
	FallbackAfterMS int                          `json:"fallback_after_ms,omitempty"`
}

// urgentCallRoutes are the urgent calls' routes (docs/assistant/urgent-call.md): the settings, a test call, and a
// call as the phone reads and reports it. The manager keeps them; the hub relays them like Routes. The apps learn where
// a call is from the urgent_call message (ws.broadcast).
var urgentCallRoutes = []string{
	"GET /api/v1/assistant/urgent-call",
	"PUT /api/v1/assistant/urgent-call",
	"POST /api/v1/assistant/urgent-call/test",
	"POST /api/v1/assistant/urgent-call/undo-tighten",
	"GET /api/v1/assistant/calls",
	"GET /api/v1/assistant/calls/{id}",
	"POST /api/v1/assistant/calls/{id}/state",
	"POST /api/v1/assistant/calls/{id}/feedback",
}

func init() { Routes = append(Routes, urgentCallRoutes...) }
