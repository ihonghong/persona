package scheduletest

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/transcript"
)

// TranscriptChat is a conversation transcript file in one of the two formats nodes read. Every page uses the real
// transcript.File.PageTurns, including its injected-prompt recognition and terminal records.
type TranscriptChat struct {
	t     *testing.T
	codex bool
	file  *transcript.File
	path  string
	mu    sync.Mutex
	n     int
}

// NewTranscriptChat creates an empty real transcript in the selected runtime format.
func NewTranscriptChat(t *testing.T, codex bool) *TranscriptChat {
	t.Helper()
	c := &TranscriptChat{t: t, codex: codex, path: filepath.Join(t.TempDir(), "chat.jsonl")}
	c.file = transcript.NewFile(c.path)
	if codex {
		c.write(`{"timestamp":"2026-10-28T08:42:16.027Z","ordinal":0,"type":"session_meta","payload":{"session_id":"01a1","id":"01a1","cwd":"/r/fake","originator":"traex-tui","cli_version":"0.210.1"}}`)
	}
	return c
}

func (c *TranscriptChat) write(line string) {
	c.t.Helper()
	c.mu.Lock()
	defer c.mu.Unlock()
	f, err := os.OpenFile(c.path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		c.t.Fatal(err)
	}
	if _, err := f.WriteString(line + "\n"); err != nil {
		c.t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		c.t.Fatal(err)
	}
	if _, err := c.file.Refresh(); err != nil {
		c.t.Fatal(err)
	}
}

// Write appends one raw transcript record and refreshes its pager. Fixtures use it for runtime records without a named helper.
func (c *TranscriptChat) Write(line string) { c.write(line) }

// File returns the real transcript pager for assertions that need a different page size.
func (c *TranscriptChat) File() *transcript.File { return c.file }

// Mutex returns the lock serializing transcript writes and page reads.
func (c *TranscriptChat) Mutex() *sync.Mutex { return &c.mu }

func (c *TranscriptChat) id(prefix string) string {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.n++
	return fmt.Sprintf("%s%d", prefix, c.n)
}

func quoteTranscriptJSON(text string) string {
	b, _ := json.Marshal(text)
	return string(b)
}

// User appends a scheduled (injected) or ordinary user message.
func (c *TranscriptChat) User(text string) {
	c.t.Helper()
	id := c.id("u")
	if c.codex {
		c.write(fmt.Sprintf(`{"timestamp":"2026-10-28T08:42:48.954Z","ordinal":%s,"type":"history_mutation","payload":{"display_completions":[{"turn_id":"t","item":{"type":"UserMessage","id":%q,"content":[{"type":"text","text":%s,"text_elements":[]}]}}],"version":1,"operation":"append","items":[]}}`, id[1:], id, quoteTranscriptJSON(text)))
		return
	}
	c.write(fmt.Sprintf(`{"type":"user","uuid":%q,"message":{"role":"user","content":%s}}`, id, quoteTranscriptJSON(text)))
}

// Assistant appends an assistant reply.
func (c *TranscriptChat) Assistant(text string) {
	c.t.Helper()
	id := c.id("a")
	if c.codex {
		c.write(fmt.Sprintf(`{"timestamp":"2026-10-28T08:43:50.000Z","ordinal":%s,"type":"history_mutation","payload":{"display_completions":[{"turn_id":"t","item":{"type":"AgentMessage","id":%q,"content":[{"type":"Text","text":%s}],"phase":"final_answer"}}]}}`, id[1:], id, quoteTranscriptJSON(text)))
		return
	}
	c.write(fmt.Sprintf(`{"type":"assistant","uuid":%q,"message":{"role":"assistant","content":[{"type":"text","text":%s}]}}`, id, quoteTranscriptJSON(text)))
}

// End writes the runtime's own terminal record, so Page exercises the same turn_duration evidence as a node.
func (c *TranscriptChat) End() {
	c.t.Helper()
	id := c.id("d")
	if c.codex {
		c.write(`{"type":"event_msg","payload":{"type":"task_complete","turn_id":"t","duration_ms":1000}}`)
		return
	}
	c.write(fmt.Sprintf(`{"type":"system","subtype":"turn_duration","uuid":%q,"parentUuid":%q,"durationMs":1000}`, id, fmt.Sprintf("a%d", c.n-1)))
}

// ToolCall appends a tool call and its result. Claude's transcript carries the result as a user line.
func (c *TranscriptChat) ToolCall(result string) {
	c.t.Helper()
	call, line := c.id("tu"), c.id("r")
	c.write(fmt.Sprintf(`{"type":"assistant","uuid":%q,"message":{"role":"assistant","content":[{"type":"tool_use","id":%q,"name":"Bash","input":{"command":"ls"}}]}}`, c.id("a"), call))
	c.write(fmt.Sprintf(`{"type":"user","uuid":%q,"message":{"role":"user","content":[{"type":"tool_result","tool_use_id":%q,"content":%s}]}}`, line, call, quoteTranscriptJSON(result)))
}

// Queued appends a message the user sent while the agent worked. Codex has no equivalent record.
func (c *TranscriptChat) Queued(text string) {
	c.t.Helper()
	c.write(fmt.Sprintf(`{"type":"attachment","uuid":%q,"attachment":{"type":"queued_command","prompt":%s,"commandMode":"prompt","origin":{"kind":"human"}}}`, c.id("q"), quoteTranscriptJSON(text)))
}

// Page returns up to turns turns through the real transcript pager.
func (c *TranscriptChat) Page(turns int) []proto.Item {
	c.mu.Lock()
	defer c.mu.Unlock()
	items, _, _ := c.file.PageTurns(0, turns, 2000)
	return items
}
