// Package scheduletest contains transcript fixtures shared by the scheduler's component tests and the assistant's
// remaining end-to-end tests. It deliberately has no scheduler or assistant-root dependency.
//
//persona:layer testkit
package scheduletest

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/transcript"
)

// RunChat is a conversation transcript in Claude Code (codex false) or Codex format. Page reads it through the real
// transcript.File, so fixtures exercise the same turn paging as a node.
type RunChat struct {
	codex bool
	lines []string
}

// NewRunChat starts an empty transcript in the selected runtime format.
func NewRunChat(codex bool) *RunChat {
	c := &RunChat{codex: codex}
	if codex {
		c.lines = append(c.lines, `{"timestamp":"2026-11-16T08:00:00.000Z","ordinal":0,"type":"session_meta","payload":{"session_id":"01a1","id":"01a1","cwd":"/r/fake","originator":"traex-tui","cli_version":"0.210.1"}}`)
	}
	return c
}

func (c *RunChat) quote(text string) string {
	b, _ := json.Marshal(text)
	return string(b)
}

// User appends a user message, with a live-snapshot block before its text when snapshot is true.
func (c *RunChat) User(text string, snapshot bool) {
	n := len(c.lines) + 1
	var blocks []string
	if snapshot {
		blocks = append(blocks, "<persona-context>\nThe owner's day so far.\n</persona-context>")
	}
	blocks = append(blocks, text)
	if c.codex {
		var content []string
		for _, b := range blocks {
			content = append(content, fmt.Sprintf(`{"type":"text","text":%s,"text_elements":[]}`, c.quote(b)))
		}
		c.lines = append(c.lines, fmt.Sprintf(`{"timestamp":"2026-11-16T08:00:%02d.000Z","ordinal":%d,"type":"history_mutation","payload":{"display_completions":[{"turn_id":"t%d","item":{"type":"UserMessage","id":"u%d","content":[%s]}}],"version":1,"operation":"append","items":[]}}`, n, n, n, n, strings.Join(content, ",")))
		return
	}
	var content []string
	for _, b := range blocks {
		content = append(content, fmt.Sprintf(`{"type":"text","text":%s}`, c.quote(b)))
	}
	c.lines = append(c.lines, fmt.Sprintf(`{"type":"user","uuid":"u%d","message":{"role":"user","content":[%s]}}`, n, strings.Join(content, ",")))
}

// Reply appends an assistant reply.
func (c *RunChat) Reply(text string) {
	n := len(c.lines) + 1
	if c.codex {
		c.lines = append(c.lines, fmt.Sprintf(`{"timestamp":"2026-11-16T08:00:%02d.000Z","ordinal":%d,"type":"history_mutation","payload":{"display_completions":[{"turn_id":"t%d","item":{"type":"AgentMessage","id":"a%d","content":[{"type":"Text","text":%s}],"phase":"final_answer"}}]}}`, n, n, n, n, c.quote(text)))
		return
	}
	c.lines = append(c.lines, fmt.Sprintf(`{"type":"assistant","uuid":"a%d","message":{"role":"assistant","content":[{"type":"text","text":%s}]}}`, n, c.quote(text)))
}

// Queued appends a message queued while the agent worked. Claude Code records it; Codex has no equivalent record.
func (c *RunChat) Queued(text string) {
	c.lines = append(c.lines, fmt.Sprintf(`{"type":"attachment","uuid":"q%d","attachment":{"type":"queued_command","prompt":%s,"commandMode":"prompt","origin":{"kind":"human"}}}`, len(c.lines)+1, c.quote(text)))
}

// Page returns up to turns turns of the real transcript, using the same paging as a node.
func (c *RunChat) Page(t *testing.T, turns int) []proto.Item {
	t.Helper()
	p := filepath.Join(t.TempDir(), "chat.jsonl")
	if err := os.WriteFile(p, []byte(strings.Join(c.lines, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	f := transcript.NewFile(p)
	if _, err := f.Refresh(); err != nil {
		t.Fatal(err)
	}
	items, _, _ := f.PageTurns(0, turns, 2000)
	return items
}
