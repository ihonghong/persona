package node

import "github.com/nwverse/persona/server/internal/agentexec/claude"

// The plugin slash-command policy lives in the execution domain
// (agentexec/claude); this wrapper keeps the node call sites stable.
func ccPluginSafeSlash(text string) bool { return claude.CCPluginSafeSlash(text) }
