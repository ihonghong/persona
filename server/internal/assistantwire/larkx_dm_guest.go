package assistantwire

import (
	"encoding/json"
	"time"
)

// LarkxDMRequestID is the source message id of one private-DM trigger.
type LarkxDMRequestID string

// LarkxDMChatID is the source one-to-one chat id.
type LarkxDMRequestChatID string

// LarkxDMSenderID is the source visitor's stable account id.
type LarkxDMSenderID string

// MethodLarkxDMGuest is larkx.guest: an allowlisted visitor's private-DM request, admitted by the extension manager.
// The assistant keeps this path separate from channels.receive, whose messages act for the owner.
const MethodLarkxDMGuest = "larkx.guest"

// MethodLarkxWorkspaceRevoked is larkx.workspace_revoked: the extension manager tells the assistant that a
// workspace grant or its read-only provider changed, so the guest research session for the key must stop at once.
// The manager cancels in-flight read app-calls and the assistant stops the node process running the multi-turn guest.
const MethodLarkxWorkspaceRevoked = "larkx.workspace_revoked"

// LarkxWorkspaceRevoke identifies the visitor conversation whose workspace access was revoked.
type LarkxWorkspaceRevoke struct {
	SenderID LarkxDMSenderID      `json:"sender_id"`
	ChatID   LarkxDMRequestChatID `json:"chat_id"`
	Request  LarkxDMRequestID     `json:"request_id,omitempty"`
}

// PluginsLarkxDMAudit is an assistant-to-manager app.call, never an extension HTTP route.
const PluginsLarkxDMAudit = "plugins.larkx_dm_audit"

type LarkxWorkspaceBinding struct {
	SenderID  LarkxDMSenderID      `json:"sender_id"`
	ChatID    LarkxDMRequestChatID `json:"chat_id"`
	RequestID LarkxDMRequestID     `json:"request_id"`
	Revision  string               `json:"revision"`
}

type LarkxWorkspaceRequest struct {
	LarkxWorkspaceBinding
	Action string          `json:"action"`
	Tool   string          `json:"tool,omitempty"`
	Args   json.RawMessage `json:"args,omitempty"`
	Text   string          `json:"text,omitempty"`
}

type LarkxWorkspaceResponse struct {
	Text string `json:"text,omitempty"`
}

type LarkxWorkspaceQuery struct {
	RequestID LarkxDMRequestID `json:"request_id"`
	Resource  string           `json:"resource"`
	Path      string           `json:"path,omitempty"`
	Keyword   string           `json:"keyword,omitempty"`
	FirstLine int              `json:"first_line,omitempty"`
	LastLine  int              `json:"last_line,omitempty"`
	Start     string           `json:"start,omitempty"`
	End       string           `json:"end,omitempty"`
	Key       string           `json:"key,omitempty"`
}

// LarkxDMGuestTurn is one admitted visitor request. Policy and selected context settings come from the manager's
// saved larkx configuration; none of these fields is accepted from an arbitrary extension token.
type LarkxDMGuestTurn struct {
	RequestID LarkxDMRequestID     `json:"request_id"`
	MessageID LarkxDMRequestID     `json:"message_id"`
	ChatID    LarkxDMRequestChatID `json:"chat_id"`
	SenderID  LarkxDMSenderID      `json:"sender_id"`
	Question  string               `json:"question"`

	Mode          string   `json:"mode"`
	ProjectSlugs  []string `json:"project_slugs,omitempty"`
	TopicSlugs    []string `json:"topic_slugs,omitempty"`
	MemoryFiles   []string `json:"memory_files,omitempty"`
	MainSummaries []string `json:"main_summaries,omitempty"`
	OwnerNote     string   `json:"owner_note,omitempty"`
	// VisitorRules is the exact sender+chat visitor-specific rules text. It wins over OwnerNote when non-empty.
	VisitorRules string `json:"visitor_rules,omitempty"`
	// ReadOnlyTools opens the curated standard read-only hub tool tier (KB/task/todo/agent reads).
	ReadOnlyTools bool `json:"readonly_tools,omitempty"`
	// FullSession opens or reuses an ordinary Persona conversation instead of an isolated guest process.
	FullSession   bool   `json:"full_session,omitempty"`
	Review        string `json:"review,omitempty"`
	OnReviewError string `json:"on_review_error,omitempty"`
	// ReviewPrompt is the owner's optional supplementary guidance for the review model. Empty keeps the built-in
	// prompt; it can refine business boundaries but never removes the hard safety floor.
	ReviewPrompt string `json:"review_prompt,omitempty"`
	// HoldNotice is the owner's optional custom one-line notice sent to the visitor when a draft is held. Empty uses
	// the localized built-in notice.
	HoldNotice        string   `json:"hold_notice,omitempty"`
	MaxAnswer         int      `json:"max_answer,omitempty"`
	IdleHours         int      `json:"idle_hours,omitempty"`
	WorkspaceRevision string   `json:"workspace_revision,omitempty"`
	WorkspaceTools    []string `json:"workspace_tools,omitempty"`
	WorkspaceAutoSend bool     `json:"workspace_auto_send,omitempty"`

	ExpiresAt time.Time `json:"expires_at"`
}

// LarkxDMGuestAudit is channels.larkx_guest_audit: metadata only, never the question, draft or answer.
type LarkxDMGuestAudit struct {
	Action   string               `json:"action"`
	Reason   string               `json:"reason,omitempty"`
	ChatID   LarkxDMRequestChatID `json:"chat_id,omitempty"`
	SenderID LarkxDMSenderID      `json:"sender_id,omitempty"`
	Request  LarkxDMRequestID     `json:"request_id,omitempty"`
	Session  string               `json:"session_id,omitempty"`
}
