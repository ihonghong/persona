package transcript

import (
	"bytes"
	"encoding/json"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

// ClaudeModelSetMarkers are the byte substrings ObserveClaudeModelSet looks for in a transcript line: a slash command
// and a local command's output, as a user line (older Claude Code) or a system local_command line (newer).
var ClaudeModelSetMarkers = [][]byte{[]byte("command-name>"), []byte("<local-command-std")}

// ObserveClaudeModelSet records a model switch Claude Code carried out on the main thread: `/model <id>` followed by
// its own output line "Set model to …" (#34074). A /model typed into the terminal and one Persona typed
// (node/model_switch.go) look the same. A bare /model (a pick in Claude Code's menu) names no id and a refused one
// prints something else: neither is recorded. Another command, or any output, ends what a /model waited for.
// Sidechain lines never count.
func (m *Meta) ObserveClaudeModelSet(line []byte) {
	if !bytes.Contains(line, ClaudeModelSetMarkers[0]) && !bytes.Contains(line, ClaudeModelSetMarkers[1]) {
		return
	}
	var e struct {
		Type        string          `json:"type"`
		Subtype     string          `json:"subtype"`
		Timestamp   time.Time       `json:"timestamp"`
		IsSidechain bool            `json:"isSidechain"`
		Content     json.RawMessage `json:"content"`
		Message     struct {
			Content json.RawMessage `json:"content"`
		} `json:"message"`
	}
	if unmarshalLine(line, &e) != nil || e.IsSidechain {
		return
	}
	var raw json.RawMessage
	switch {
	case e.Type == "user":
		raw = e.Message.Content
	case e.Type == "system" && e.Subtype == "local_command":
		raw = e.Content
	default:
		return
	}
	text := strings.TrimSpace(rawString(raw))
	switch {
	case strings.HasPrefix(text, "<command-name>") || strings.HasPrefix(text, "<command-message>"):
		args := firstTag(text, "command-args")
		m.claudeModelAsked = firstTag(text, "command-name") == "/model" && proto.ValidModelID(args)
		m.claudeModelArgs = ""
		if m.claudeModelAsked {
			m.claudeModelArgs = args
		}
	case strings.HasPrefix(text, "<local-command-stdout>") || strings.HasPrefix(text, "<local-command-stderr>"):
		asked, args := m.claudeModelAsked, m.claudeModelArgs
		m.claudeModelAsked, m.claudeModelArgs = false, ""
		out := strings.TrimSpace(ansiRe.ReplaceAllString(firstTag(text, "local-command-stdout"), ""))
		if asked && strings.HasPrefix(out, "Set model to ") && !e.Timestamp.IsZero() && !e.Timestamp.Before(m.ClaudeModelSetAt) {
			m.ClaudeModelSet, m.ClaudeModelSetAt = args, e.Timestamp
		}
	}
}
