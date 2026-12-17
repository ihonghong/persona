package agentnaming

import (
	"context"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/titleguard"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/textfmt"
)

// CodexTitle follows a new Assistant conversation while the creating manager is running.
// A single worker coalesces pending names so a slow first write cannot overtake a later rename.
type CodexTitle struct {
	component   *Component
	machine, id string
	blocked     func() bool
	mu          sync.Mutex
	next        string
	running     bool
}

// A first-message fallback can contain a truncated context tag, URL or path.
func codexTitleFragment(text string) bool {
	return strings.ContainsAny(text, "<>\\") || strings.Contains(text, "://") ||
		strings.HasPrefix(text, "/") || strings.Contains(text, " /") || strings.Contains(text, "~/")
}

func codexTopic(text string) string {
	topic := titleguard.Topic(text)
	if topic == "" || codexTitleFragment(topic) {
		return "Persona"
	}
	return topic
}

// NewCodexTitle takes the user's own words, stripped of automatic context. The caller starts
// the worker only if it accepts this new conversation into the title book.
func (c *Component) NewCodexTitle(sess proto.Session, text string, images, public bool, blocked func() bool) *CodexTitle {
	q := &CodexTitle{component: c, machine: sess.MachineID, id: sess.SessionID, blocked: blocked}
	if public || blocked() {
		q.next, q.blocked = "Persona", nil // never follow the private title
	} else if strings.TrimSpace(text) != "" || images {
		q.next = codexTopic(text)
	}
	return q
}

// Start enqueues the provisional name before the title book can accept updates.
func (q *CodexTitle) Start() {
	if q != nil {
		q.enqueue(q.next)
	}
}

// Update follows a saved title. Explicit names may include paths or links.
func (q *CodexTitle) Update(title string, automatic bool) {
	if q == nil || q.blocked == nil || automatic && codexTitleFragment(title) {
		return
	}
	q.enqueue(title)
}

func (q *CodexTitle) enqueue(title string) {
	if title == "" {
		return
	}
	q.mu.Lock()
	defer q.mu.Unlock()
	q.next = title
	if !q.running {
		q.running = true
		q.component.Go(q.drain)
	}
}

func (q *CodexTitle) drain() {
	for {
		q.mu.Lock()
		name := q.next
		q.next = ""
		if name == "" {
			q.running = false
			q.mu.Unlock()
			return
		}
		q.mu.Unlock()
		if q.blocked == nil || !q.blocked() {
			q.component.writeCodexTitle(q.machine, q.id, name)
		}
	}
}

// NameCodexTask uses the task label even for a start without a first message. An unnamed
// task's label can come from the prompt, so apply the same guard as for ordinary chats.
func (c *Component) NameCodexTask(sess proto.Session, label string, explicit, blocked bool) {
	name := "Persona"
	if !blocked && strings.TrimSpace(label) != "" {
		if explicit {
			name = titleguard.CutRunes(textfmt.OneLine(label), 80)
		} else {
			name = codexTopic(label)
		}
	}
	c.NameCodex(sess, name)
}

// NameCodex sets a fixed name without waiting for the native client.
func (c *Component) NameCodex(sess proto.Session, name string) {
	c.Go(func() { c.writeCodexTitle(sess.MachineID, sess.SessionID, name) })
}

func (c *Component) writeCodexTitle(machine, id, title string) {
	ctx, cancel := context.WithTimeout(c.host.RunCtx(), 5*time.Second)
	defer cancel()
	if err := c.host.Call(ctx, machine, assistantwire.DeviceAssistantCodexTitle, map[string]any{"session_id": id, "title": title}, nil); err != nil && ctx.Err() == nil {
		c.host.Logf("could not name Codex conversation %s", id)
	}
}
