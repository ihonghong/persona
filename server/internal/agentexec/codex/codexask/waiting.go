package codexask

import (
	"crypto/rand"
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/lazyre"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/screen"
)

// WaitPrefix starts a waiting row's id: a UUID whose first group is fixed, so
// the row is known as one after the node restarts, from the pane binding the
// hub gives back (loadState), with nothing more stored. A Codex thread's id (a
// UUIDv7) starts with its time in milliseconds, which reaches c0de0000 in
// some six thousand years; a Claude session's is random.
const WaitPrefix = "c0de0000-"

// WaitID makes a waiting row id with the fixed prefix and a random UUID tail,
// replicating the node's crypto/rand UUID v4 construction.
func WaitID() string { return WaitPrefix[:8] + newUUID()[8:] }

// IsWaitID reports whether id is a well-formed waiting row id.
func IsWaitID(id string) bool { return len(id) == 36 && strings.HasPrefix(id, WaitPrefix) }

func newUUID() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	b[6] = b[6]&0x0f | 0x40
	b[8] = b[8]&0x3f | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16])
}

// LoadingRE matches Codex 0.153 drawing its input box before its model is known
// ("model:     loading" in the header).
var LoadingRE = lazyre.New(`(?m)^\W*(model|directory):\s+loading\b`)

// BusyStarting reports whether Codex is starting its MCP servers.
func BusyStarting(text string) bool { return strings.Contains(text, "Starting MCP servers") }

// SkipUpdateKeys returns the keys that skip Codex's update offer when the
// screen is exactly the known three-choice dialog, else nil.
func SkipUpdateKeys(text string) []string {
	plain := screen.Plain(text)
	view := screen.ReadCodex(text).View
	if !strings.Contains(plain, "Update available") ||
		(view != screen.CodexDialog && !(view == "" && strings.Contains(plain, "esc skip"))) {
		return nil
	}
	d := screen.ParseDialog(text)
	if d == nil || len(d.Options) != 3 {
		return nil
	}
	first := d.Options[0].Label
	if (first == "Update now" || strings.HasPrefix(first, "Update now (")) &&
		d.Options[1].Label == "Skip" && d.Options[2].Label == "Skip until next version" {
		return []string{"escape"}
	}
	return nil
}

// WaitRow makes a listed session the waiting row it is: Codex is open but no
// turn has run, whatever herdr says of the pane, unless a dialog holds it.
func WaitRow(s *proto.Session, a host.Agent) {
	s.AwaitingFirstMessage = true
	s.Agent = "codex"
	s.Title = "" // not the terminal's ("codex", then the directory Codex shows): the directory, as for any untitled row
	if s.Cwd != "" {
		s.Title = filepath.Base(s.Cwd)
	}
	s.CodexRoute, s.CodexRouteNote = "", ""
	s.LastText, s.Asks = "", ""
	if a.AgentStatus == proto.StatusBlocked {
		s.Status = proto.StatusBlocked
	} else {
		s.Status = proto.StatusIdle
	}
	s.Capabilities = &proto.SessionCapabilities{Read: true, Send: true, Terminal: true}
}

// MessageShown reports whether the screen shows message as a user message of
// Codex's: a "› " line with the lines indented under it, matched once wrapping
// and indentation are removed. The input box is such a block too.
func MessageShown(text, message string) bool {
	want := strings.Join(strings.Fields(message), " ")
	if want == "" {
		return false
	}
	lines := strings.Split(screen.Plain(text), "\n")
	for i := 0; i < len(lines); i++ {
		l := strings.TrimLeft(lines[i], " ")
		rest, ok := strings.CutPrefix(l, "› ")
		if !ok {
			continue
		}
		block := []string{rest}
		for j := i + 1; j < len(lines) && strings.HasPrefix(lines[j], "  ") && strings.TrimSpace(lines[j]) != ""; j++ {
			block = append(block, lines[j])
		}
		if strings.Join(strings.Fields(strings.Join(block, " ")), " ") == want {
			return true
		}
	}
	return false
}

// WithSessionID is params with session_id replaced.
func WithSessionID(params json.RawMessage, id string) json.RawMessage {
	return WithParam(params, "session_id", id)
}

// WithParam is params with key set to value; params that are not a JSON object
// pass through unchanged.
func WithParam(params json.RawMessage, key string, value any) json.RawMessage {
	var m map[string]json.RawMessage
	if json.Unmarshal(params, &m) != nil || m == nil {
		return params
	}
	m[key], _ = json.Marshal(value)
	b, err := json.Marshal(m)
	if err != nil {
		return params
	}
	return b
}
