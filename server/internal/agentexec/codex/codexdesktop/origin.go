package codexdesktop

import (
	"encoding/json"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

// Origin is the classified provenance of one Codex rollout's session_meta
// header. Every field is unexported; the accessors below are the only way the
// node package reads the facts.
type Origin struct {
	desktop      bool
	persona      bool
	cli          bool
	exec         bool
	sub          bool
	userChat     bool
	agentCreated bool
	guardian     bool

	originator string
	source     string
	parent     string
	root       string

	started *proto.SessionHierarchy
}

// Accessors for the classified facts.

func (o Origin) Desktop() bool      { return o.desktop }
func (o Origin) Persona() bool      { return o.persona }
func (o Origin) CLI() bool          { return o.cli }
func (o Origin) Exec() bool         { return o.exec }
func (o Origin) Sub() bool          { return o.sub }
func (o Origin) UserChat() bool     { return o.userChat }
func (o Origin) AgentCreated() bool { return o.agentCreated }
func (o Origin) Guardian() bool     { return o.guardian }
func (o Origin) Originator() string { return o.originator }
func (o Origin) Source() string     { return o.source }
func (o Origin) Parent() string     { return o.parent }
func (o Origin) Root() string       { return o.root }
func (o Origin) Started() *proto.SessionHierarchy {
	return o.started
}

// SourceObjectParser reads a thread source that is a JSON object: the spawned
// parent (thread_spawn.parent_thread_id) and whether it is a guardian review or
// a subagent. The node injects nodekit's parser.
type SourceObjectParser func(raw json.RawMessage) (parent string, guardian, sub bool)

// ParseOriginHeader decodes and classifies the first session_meta line of a
// rollout. appClient is the originator name Persona starts desktop chats with.
// It returns ok=false when the line is not a session_meta record; the caller
// applies its negative-cache policy.
func ParseOriginHeader(line []byte, appClient string, parseSource SourceObjectParser) (Origin, bool) {
	var m struct {
		Timestamp string `json:"timestamp"`
		Type      string `json:"type"`
		Payload   struct {
			Originator   string          `json:"originator"`
			Parent       string          `json:"parent_thread_id"`
			SessionID    string          `json:"session_id"`
			ThreadSource string          `json:"thread_source"`
			Source       json.RawMessage `json:"source"`
		} `json:"payload"`
	}
	if json.Unmarshal(line, &m) != nil || m.Type != "session_meta" {
		return Origin{}, false
	}
	o := Origin{
		desktop:    m.Payload.Originator == "Codex Desktop" || m.Payload.Originator == "codex_work_desktop" || m.Payload.Originator == appClient,
		persona:    m.Payload.Originator == appClient,
		cli:        m.Payload.Originator == "codex-tui" || m.Payload.Originator == "codex_cli_rs",
		originator: m.Payload.Originator,
	}
	if at, err := time.Parse(time.RFC3339Nano, m.Timestamp); err == nil && !at.IsZero() {
		o.started = &proto.SessionHierarchy{StartedAt: at.UTC()}
	}
	var source string
	if json.Unmarshal(m.Payload.Source, &source) != nil {
		source = "" // an object: a subagent
	}
	o.source = source
	o.exec = source == "exec" || m.Payload.Originator == "codex_exec" || strings.HasPrefix(m.Payload.Originator, "codex_sdk")
	o.userChat = o.desktop && source == "vscode" && m.Payload.ThreadSource == "user"
	o.agentCreated = m.Payload.ThreadSource == "agent_created_thread"
	var spawned string
	if parseSource != nil {
		spawned, o.guardian, o.sub = parseSource(m.Payload.Source)
	}
	o.parent = firstNonEmpty(m.Payload.Parent, spawned)
	o.sub = o.sub || o.parent != "" || source == "subagent" || m.Payload.ThreadSource == "subagent"
	if o.sub {
		o.root = m.Payload.SessionID
	}
	if o.sub || o.agentCreated || o.exec {
		if o.started != nil {
			o.started.AgentIntroduced = true
		} else {
			o.started = &proto.SessionHierarchy{AgentIntroduced: true}
		}
	}
	return o, true
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if v != "" {
			return v
		}
	}
	return ""
}

// InteractiveClass reports whether classified origin facts describe a
// user-facing interactive thread rather than an exec/SDK run, subagent,
// guardian review or unattributed record.
func InteractiveClass(exec, sub, guardian bool, parent string, cli, desktop bool, originator, source string) bool {
	if exec || sub || guardian || parent != "" {
		return false
	}
	return cli || desktop || originator != "" || source == "cli" || source == "vscode"
}

// AppOriginClass reports the usual desktop safeguards: a desktop origin that
// is not an exec run, subagent, spawned child or guardian review.
func AppOriginClass(desktop, exec, sub, guardian bool, parent string) bool {
	return desktop && !exec && !sub && parent == "" && !guardian
}

// SharedStampClass reports a shared app-server stamped with the assistant
// client name on a non-subagent vscode source (#10438).
func SharedStampClass(originator, source, client string, sub bool) bool {
	return originator == client && source == "vscode" && !sub
}
