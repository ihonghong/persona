package cindy

import (
	"encoding/json"
	"errors"
	"os"
	"slices"

	"github.com/nwverse/persona/server/internal/agentjson"
	"github.com/nwverse/persona/server/internal/hooks"
	"github.com/nwverse/persona/server/internal/lazyre"
	"github.com/nwverse/persona/server/internal/nodeclient"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/transcript"
)

// userHome reports the current user's home directory, matching the node helper.
func userHome() string {
	h, _ := os.UserHomeDir()
	return h
}

// validID reports whether id is a Persona session id.
func validID(id string) bool { return nodeclient.ValidSessionID(id) }

// runtimeIDRe validates an external runtime id (the same grammar the node registry uses).
var runtimeIDRe = lazyre.New(`^[A-Za-z0-9][A-Za-z0-9_.-]{0,127}$`)

var cindyEffortLevels = append([]string{"auto"}, proto.EffortLevels...)

// validModes validates a permission mode / effort pair against the shared vocabularies.
// The bridge only needs the nil/non-nil verdict.
func validModes(mode, effort string) error {
	if mode != "" && !slices.Contains(proto.PermissionModes, mode) {
		return errors.New("unknown permission mode " + mode)
	}
	if effort != "" && !slices.Contains(cindyEffortLevels, effort) {
		return errors.New("unknown effort level " + effort)
	}
	return nil
}

// bridgePreview renders the short last-text preview for a bridge session row.
func bridgePreview(text string) string {
	words := transcript.WithoutBotmuxSentinel(text)
	if text != "" && words == "" {
		return transcript.BotmuxSentinel
	}
	return hooks.Snippet(words, 200)
}

// toolSummary builds the short, redacted summary shown on a permission card.
// It is the extracted copy of the node helper so the bridge stays independent of node.
func toolSummary(name string, input json.RawMessage) string {
	var m agentjson.Object
	_ = json.Unmarshal(input, &m)
	pick := func(keys ...string) string {
		for _, k := range keys {
			if s, ok := m[k].(string); ok && s != "" {
				return s
			}
		}
		return ""
	}
	switch name {
	case "Bash":
		return pick("command")
	case "Edit", "Write", "Read", "MultiEdit", "NotebookEdit":
		return pick("file_path", "notebook_path")
	case "WebFetch":
		return pick("url")
	case "WebSearch":
		return pick("query")
	}
	if s := pick("description", "command", "path", "url", "query", "prompt"); s != "" {
		return s
	}
	// Never surface an argument named like a credential (#4734).
	if s := proto.ArgGist(input); s != "" {
		return hooks.Snippet(s, 200)
	}
	if s := proto.RedactArgs(input); s != "" && s != "{}" && s != "null" {
		return hooks.Snippet(s, 200)
	}
	return name
}
