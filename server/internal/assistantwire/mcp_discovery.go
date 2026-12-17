package assistantwire

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
)

// MCPVisibilityCursor returns the revision for one effective visibility decision. Open visibility needs no digest.
func MCPVisibilityCursor(base string, decision ToolVisibilityDecision) string {
	if decision.Mode == ToolVisibilityOpen {
		return base
	}
	encoded, _ := json.Marshal(decision)
	digest := sha256.Sum256(encoded)
	return base + ":visibility=" + hex.EncodeToString(digest[:16])
}

// MCPDiscoveryUnchanged is a revision-aware discovery response whose effective decision still equals the client's.
func MCPDiscoveryUnchanged(cursor string, decision ToolVisibilityDecision, session string) map[string]any {
	out := map[string]any{"revision": cursor, "unchanged": true}
	if session != "" || decision.Mode != ToolVisibilityOpen {
		out["tool_visibility"] = decision
	}
	return out
}
