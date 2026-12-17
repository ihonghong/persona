package codexstart

import (
	"encoding/json"
	"strings"

	"github.com/nwverse/persona/server/internal/agentexec/codex/codexask"
)

// ApprovalPolicyMatches reports whether the effective approval policy in a
// thread/start reply equals the explicit policy requested. Both sides are
// compared as compact JSON so whitespace and key ordering cannot differ.
func ApprovalPolicyMatches(effective json.RawMessage, want string) bool {
	wanted, err := json.Marshal(want)
	if err != nil {
		return false
	}
	return codexask.CompactJSON(effective) == string(wanted)
}

// ListTurnsUnsupported reports the older app-server error for a paginated
// rollout whose list_turns method is unavailable until settings are written.
func ListTurnsUnsupported(code int, message string) bool {
	return code == -32601 && strings.Contains(message, "list_turns")
}

// MethodNotFound reports the JSON-RPC -32601 "method not found" code.
func MethodNotFound(code int) bool { return code == -32601 }
