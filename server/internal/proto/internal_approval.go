package proto

import (
	"bytes"
	"encoding/json"
	"strings"
	"time"
)

// InternalMaintenanceApproval identifies the explicit local maintenance operation,
// not an extension-name prefix or a standing authorization. Force remains part of
// the original input; the supervisor must approve each requested rerun.
func InternalMaintenanceApproval(ix Interaction) bool {
	if ix.Kind != IxPermission || ix.ToolName != "enkeep_rerun" || ix.Secret || ix.Private || len(ix.Fields) != 0 || ix.Elicitation != nil || ix.OutwardWrite || ix.DecisionClass.Valid() || ix.OwnerProposal || ix.ApprovalBatchID != "" {
		return false
	}
	var input struct {
		Force bool `json:"force"`
	}
	return bytes.HasPrefix(bytes.TrimSpace(ix.ToolInput), []byte("{")) && json.Unmarshal(ix.ToolInput, &input) == nil
}

// MaintenanceAllowed accepts a fresh explicit supervisor answer only for the
// recognized maintenance operation. Cancellation, expiry and late answers never
// authorize execution. It does not change UserAllowed's owner-only contract.
func MaintenanceAllowed(ix Interaction, r Resolution, now time.Time) bool {
	return InternalMaintenanceApproval(ix) && now.Before(ix.ExpiresAt) && r.AnsweredBy == AnsweredByAssistant &&
		r.Allow != nil && *r.Allow && !r.Cancel && !r.Dismiss && !r.Late && !r.Remembered
}

// AutonomousApprovalEligible reports whether ix satisfies hard physical-security and
// privacy boundaries required before an autonomous manager-attributed Allow may apply.
func AutonomousApprovalEligible(ix Interaction) bool {
	if ix.Kind != IxPermission || ix.Secret || ix.Private || len(ix.Fields) > 0 || ix.Elicitation != nil ||
		ix.OwnerProposal || ix.DecisionClass == DecisionInPerson || ix.HasVoiceLintHardBlocks() {
		return false
	}
	tool := strings.ToLower(strings.TrimSpace(ix.ToolName))
	for _, prefix := range []string{"mcp__persona__", "mcp__" + legacyMCPServer + "__", "persona.", legacyMCPServer + "."} {
		if rest, ok := strings.CutPrefix(tool, prefix); ok {
			tool = strings.TrimSpace(rest)
			break
		}
	}
	switch tool {
	case "", SecretRunTool, SecretHandoffTool, CommandInputTool,
		"secret_store", "personal_unlock", "auth_relay", "ask_user", "ui_confirm", "urgent_call":
		return false
	}
	if tool == "message_send" || len(ix.SenderOptions) > 0 {
		if len(ix.SenderOptions) == 0 || strings.TrimSpace(string(ix.DefaultSender)) == "" {
			return false
		}
		matches := 0
		var matched *SenderOption
		for i := range ix.SenderOptions {
			if ix.SenderOptions[i].Key == ix.DefaultSender {
				matches++
				matched = &ix.SenderOptions[i]
			}
		}
		if matches != 1 || matched.Disabled || matched.Identity != OutboundIdentityBot {
			return false
		}
	}
	return true
}

// AutonomousAllowed accepts a fresh manager-attributed autonomous approval only for
// interactions that pass AutonomousApprovalEligible and have not expired. It never
// waives physical secret forms, elicitations, Private cards, OwnerProposal, or
// DecisionInPerson, and never alters UserAllowed's owner-only contract.
func AutonomousAllowed(ix Interaction, r Resolution, now time.Time) bool {
	if !AutonomousApprovalEligible(ix) {
		return false
	}
	if !ix.ExpiresAt.IsZero() && !now.Before(ix.ExpiresAt) {
		return false
	}
	return r.AnsweredBy == AnsweredByAssistant && r.Reason == "autonomous" &&
		r.Allow != nil && *r.Allow && !r.Cancel && !r.Dismiss && !r.Late && !r.Remembered
}
