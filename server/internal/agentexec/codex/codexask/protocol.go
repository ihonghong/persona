package codexask

import (
	"encoding/json"

	"github.com/nwverse/persona/server/internal/proto"
)

// Request is the union of the request params the node reads from a Codex
// app-server connection (the assistant process path and the shared-server
// observer). ToolParams stays raw: it is only marshaled again onto the card.
type Request = request

type request struct {
	ThreadID    string            `json:"threadId"`
	TurnID      string            `json:"turnId"`
	ItemID      string            `json:"itemId"`
	ApprovalID  string            `json:"approvalId"`
	Kind        string            `json:"kind"`
	Reason      string            `json:"reason"`
	Command     string            `json:"command"`
	Cwd         string            `json:"cwd"`
	GrantRoot   string            `json:"grantRoot"`
	ServerName  string            `json:"serverName"`
	Message     string            `json:"message"`
	Mode        string            `json:"mode"`
	Meta        Meta              `json:"_meta"`
	Questions   []RequestQuestion `json:"questions"`
	Permissions json.RawMessage   `json:"permissions"`
}

// Meta is the _meta block of a request.
type Meta = meta

type meta struct {
	Kind       string          `json:"codex_approval_kind"`
	ToolParams json.RawMessage `json:"tool_params"`
}

// RequestQuestion is one question of the assistant-process request shape.
type RequestQuestion = requestQuestion

type requestQuestion struct {
	ID       string                  `json:"id"`
	Header   string                  `json:"header"`
	Question string                  `json:"question"`
	Options  []RequestQuestionOption `json:"options"`
}

// RequestQuestionOption is one option of a RequestQuestion.
type RequestQuestionOption = requestQuestionOption

type requestQuestionOption struct {
	Label       string `json:"label"`
	Description string `json:"description"`
}

// RemoteRequest is the shared-server observer request: Request plus the
// app-server-only fields. Command and Questions shadow the embedded shapes
// with their app-server types (the shallowest field wins in encoding/json).
type RemoteRequest = remoteRequest

type remoteRequest struct {
	Request
	ConversationID     string                     `json:"conversationId"`
	CallID             string                     `json:"callId"`
	Command            json.RawMessage            `json:"command"`
	FileChanges        map[string]json.RawMessage `json:"fileChanges"`
	ExecAmendment      json.RawMessage            `json:"proposedExecpolicyAmendment"`
	NetworkAmendments  json.RawMessage            `json:"proposedNetworkPolicyAmendments"`
	RequestedSchema    json.RawMessage            `json:"requestedSchema"`
	Title              string                     `json:"title"`
	Description        string                     `json:"description"`
	URL                string                     `json:"url"`
	ElicitationID      string                     `json:"elicitationId"`
	Questions          []RemoteQuestion           `json:"questions"`
	AvailableDecisions []json.RawMessage          `json:"availableDecisions"`
}

// RemoteQuestion is one app-server user-input question.
type RemoteQuestion = remoteQuestion

type remoteQuestion struct {
	proto.Question
	ID          string `json:"id"`
	IsOther     bool   `json:"isOther"`
	IsSecret    bool   `json:"isSecret"`
	MultiSelect bool   `json:"multiSelect"`
}

// NetworkAmendment is one proposed network-policy rule.
type NetworkAmendment = networkAmendment

type networkAmendment struct {
	Action string `json:"action"`
	Host   string `json:"host"`
}

// ApprovalAmendments are the validated "always" amendments a request offers.
type ApprovalAmendments struct {
	exec        []string
	allow, deny NetworkAmendment
}

// AnswerValues is the {"answers": [...]} body of one question key.
type AnswerValues = answerValues

type answerValues struct {
	Answers []string `json:"answers"`
}

// UserInputAnswers is the typed {"answers": {<question id>: ...}} reply. The
// question ids are dynamic map keys.
type UserInputAnswers = userInputAnswers

type userInputAnswers struct {
	Answers map[string]AnswerValues `json:"answers"`
}

// PermissionsReply is the typed permissions reply; field order is the sorted
// key order (permissions, scope).
type PermissionsReply = permissionsReply

type permissionsReply struct {
	Permissions map[string]json.RawMessage `json:"permissions"`
	Scope       string                     `json:"scope"`
}

// ElicitationReply is the typed elicitation reply; _meta sorts before action
// and content.
type ElicitationReply = elicitationReply

type elicitationReply struct {
	Meta    any             `json:"_meta"`
	Action  string          `json:"action"`
	Content json.RawMessage `json:"content"`
}

// ApprovalToolInput is the screen approval card's tool input; its fields are
// declared in the sorted JSON key order (command, detail, title).
type ApprovalToolInput = approvalToolInput

type approvalToolInput struct {
	Command string `json:"command"`
	Detail  string `json:"detail"`
	Title   string `json:"title"`
}

// LegacyDenyDecision is the legacy {"denied":{"rejection": ...}} decision.
type LegacyDenyDecision = legacyDenyDecision

type legacyDenyDecision struct {
	Denied LegacyDenyBody `json:"denied"`
}

// LegacyDenyBody is the rejected decision body.
type LegacyDenyBody = legacyDenyBody

type legacyDenyBody struct {
	Rejection string `json:"rejection"`
}

// ExecPolicyDecision is the modern execpolicy amendment decision.
type ExecPolicyDecision = execPolicyDecision

type execPolicyDecision struct {
	AcceptWithExecpolicyAmendment ExecPolicyAmendment `json:"acceptWithExecpolicyAmendment"`
}

// ExecPolicyAmendment is the modern execpolicy amendment body.
type ExecPolicyAmendment = execPolicyAmendment

type execPolicyAmendment struct {
	ExecpolicyAmendment []string `json:"execpolicy_amendment"`
}

// LegacyExecPolicyDecision is the legacy execpolicy amendment decision.
type LegacyExecPolicyDecision = legacyExecPolicyDecision

type legacyExecPolicyDecision struct {
	ApprovedExecpolicyAmendment LegacyExecPolicyAmendment `json:"approved_execpolicy_amendment"`
}

// LegacyExecPolicyAmendment is the legacy execpolicy amendment body.
type LegacyExecPolicyAmendment = legacyExecPolicyAmendment

type legacyExecPolicyAmendment struct {
	ProposedExecpolicyAmendment []string `json:"proposed_execpolicy_amendment"`
}

// NetworkPolicyDecision is the modern network-policy amendment decision.
type NetworkPolicyDecision = networkPolicyDecision

type networkPolicyDecision struct {
	ApplyNetworkPolicyAmendment NetworkPolicyAmendment `json:"applyNetworkPolicyAmendment"`
}

// NetworkPolicyAmendment wraps the rule under the wire's snake_case key.
type NetworkPolicyAmendment = networkPolicyAmendment

type networkPolicyAmendment struct {
	NetworkPolicyAmendment NetworkAmendment `json:"network_policy_amendment"`
}

// LegacyNetworkPolicyDecision is the legacy network-policy decision, whose
// outer and inner keys are both network_policy_amendment.
type LegacyNetworkPolicyDecision = legacyNetworkPolicyDecision

type legacyNetworkPolicyDecision struct {
	NetworkPolicyAmendment LegacyNetworkPolicyAmendment `json:"network_policy_amendment"`
}

// LegacyNetworkPolicyAmendment is the legacy network-policy body.
type LegacyNetworkPolicyAmendment = legacyNetworkPolicyAmendment

type legacyNetworkPolicyAmendment struct {
	NetworkPolicyAmendment NetworkAmendment `json:"network_policy_amendment"`
}

// FormFieldSchema is one form property; minLength sorts first and is omitted
// when zero.
type FormFieldSchema = formFieldSchema

type formFieldSchema struct {
	MinLength int    `json:"minLength,omitempty"`
	Title     string `json:"title"`
	Type      string `json:"type"`
}

// FormSchema is the form schema root; properties, required, type is the sorted
// key order.
type FormSchema = formSchema

type formSchema struct {
	Properties map[string]FormFieldSchema `json:"properties"`
	Required   []string                   `json:"required,omitempty"`
	Type       string                     `json:"type"`
}

// FirstUnconfirmedData is the fixed {"delivered":"unknown"} error data.
type FirstUnconfirmedData = firstUnconfirmedData

type firstUnconfirmedData struct {
	Delivered string `json:"delivered"`
}

// BusyAnswerData is the {"delivered":"none","reason": ...} busy error data.
type BusyAnswerData = busyAnswerData

type busyAnswerData struct {
	Delivered string `json:"delivered"`
	Reason    string `json:"reason"`
}

// DeliveredNoneData is the {"delivered":"none"} refusal data.
type DeliveredNoneData = deliveredNoneData

type deliveredNoneData struct {
	Delivered string `json:"delivered"`
}
