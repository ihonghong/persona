package node

import (
	"encoding/json"

	"github.com/nwverse/persona/server/internal/agentexec/codex"
)

// codexRequestKey fingerprints a JSON-RPC request id. The implementation lives
// in agentexec/codex; this keeps the node call sites unchanged.
func codexRequestKey(raw json.RawMessage) string { return codex.RequestKey(raw) }
