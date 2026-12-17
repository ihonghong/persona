package larkxdm

import (
	"github.com/nwverse/persona/server/internal/assistantwire"
)

// SessionMatches reports whether a guest session belongs to the same DM key,
// allowing either the pre-adoption placeholder id or the runtime session id.
func SessionMatches(key, requestSession, session, kind, larkxKey, runtimeSession string) bool {
	if session == requestSession {
		return true
	}
	return kind == GuestKind && larkxKey == key && (runtimeSession == session || session == requestSession)
}

// AuditPayload builds the metadata-only audit params for the manager.
func AuditPayload(action, reason string, turn assistantwire.LarkxDMGuestTurn, session string) assistantwire.LarkxDMGuestAudit {
	return assistantwire.LarkxDMGuestAudit{Action: action, Reason: reason, ChatID: turn.ChatID,
		SenderID: turn.SenderID, Request: turn.RequestID, Session: session}
}

// Send classes separate the reviewed draft from the one-time hold placeholder so the extension's per-ref send
// ledger never collapses the two into one delivery.
const (
	SendClassAnswer     = "answer"
	SendClassHoldNotice = "hold_notice"
)

// SendPayload builds the channel send params for a reviewed DM answer or the one-time hold notice. The class picks a
// distinct ref so the extension's per-ref send ledger never collapses the placeholder into the approved draft; the
// extension resolves the visitor chat from reply_to (the original guest request id).
func SendPayload(chatID, requestID, text, class string) map[string]any {
	ref := "larkxdm:" + requestID
	if class == SendClassHoldNotice {
		ref = "larkxdm-hold:" + requestID
	}
	return map[string]any{"channel": "larkx", "ref": ref, "text": text,
		"kind": "answer", "reply_to": requestID}
}

// DecisionCaller is the owner-decision caller identity for larkx DM drafts.
func DecisionCaller() (string, assistantwire.OutsideDecisionSourceKind) {
	return DecisionCallerKey, assistantwire.OutsideDecisionSourceKindApp
}

// StopOutcome classifies a session.stop RPC result. A missing/retired pane is success;
// any other transport failure is retryable (the durable pending flag is kept).
func StopOutcome(err error, retired bool) bool {
	return err == nil || retired
}
