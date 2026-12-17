// Package hookreceipt joins Claude permission decisions to their synchronous tool results.
//
//persona:layer library
package hookreceipt

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"slices"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/hooks/hookwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/wireids"
)

const maxPending = 512

// Queue is local to a node. Its zero value is ready for use. PermissionRequest
// normally omits tool_use_id, so retain a digest of the original invocation,
// never its arguments. Identical calls without IDs consume one receipt each.
type Queue struct {
	mu      sync.Mutex
	pending []entry
	signals map[string]*signal
	history map[scope]*history
}

type entry struct {
	session, agent, scope, call, card, text string
	plan                                    bool
	digest                                  [32]byte
	until                                   time.Time
}

// Save runs only after the card wins and immediately before returning allow.
func (q *Queue) Save(ix proto.Interaction, r proto.Resolution, scope, key string) {
	if !ix.CanAttachReceipt || !r.AttachReceipt || r.AnsweredBy != proto.AnsweredByAssistant || r.ReceiptMessage == "" {
		return
	}
	q.mu.Lock()
	defer q.mu.Unlock()
	now := time.Now()
	q.expire(now)
	for _, e := range q.pending {
		if e.session == ix.SessionID && e.agent == ix.AgentID && e.card == ix.ID {
			return
		}
	}
	if len(q.pending) >= maxPending {
		q.pending = slices.Delete(q.pending, 0, 1)
	}
	q.pending = append(q.pending, entry{
		session: ix.SessionID, agent: ix.AgentID, scope: scope, call: ix.ToolUseID, card: ix.ID, text: r.ReceiptMessage,
		plan: ix.ToolName == "ExitPlanMode", digest: sha256.Sum256([]byte(key)), until: now.Add(time.Hour),
	})
}

func (q *Queue) expire(now time.Time) {
	q.pending = slices.DeleteFunc(q.pending, func(e entry) bool { return !e.until.After(now) })
}

// Boundary ignores replayed events and queued prompts. Only a fresh main
// session invalidates all agents. A stop belongs to the agent that emitted it.
func (q *Queue) Boundary(event, session, agent, source string, resume bool) {
	if !resume {
		q.resetHistory(scope{wireids.SessionID(session), hookwire.AgentID(agent)}, event, source)
	}
	reset := event == "SessionStart" && agent == ""
	if resume || (!reset && event != "Stop") {
		return
	}
	q.mu.Lock()
	defer q.mu.Unlock()
	q.pending = slices.DeleteFunc(q.pending, func(e entry) bool {
		return e.session == session && (reset || e.agent == agent)
	})
}

type contextText struct {
	Event   string          `json:"hookEventName"`
	Text    string          `json:"additionalContext,omitempty"`
	Updated json.RawMessage `json:"updatedToolOutput,omitempty"`
}
type result struct {
	Output contextText `json:"hookSpecificOutput"`
}

// Result returns context next to the result, before the next model request.
// An exact question ID survives a changed or omitted question payload.
func (q *Queue) Result(event, scope, call, key string) any {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.expire(time.Now())
	digest := sha256.Sum256([]byte(key))
	for i, e := range q.pending {
		// Claude can add plan text and a file path after approval. Only one
		// plan can await approval in a session and agent scope at a time.
		if e.scope != scope || (e.call != "" && e.call != call) || (e.call == "" && !e.plan && e.digest != digest) {
			continue
		}
		q.pending = slices.Delete(q.pending, i, i+1)
		return result{contextText{Event: event, Text: e.text}}
	}
	return nil
}

// Input canonicalizes the original arguments for both hook decisions and result matching.
func Input(raw json.RawMessage, question bool) string {
	if len(bytes.TrimSpace(raw)) == 0 {
		return "{}\n"
	}
	input := string(raw)
	if question {
		var fields map[string]json.RawMessage
		if json.Unmarshal(raw, &fields) == nil {
			q, ok := fields["questions"]
			if !ok {
				return "{}\n"
			}
			raw = append(append([]byte(`{"questions":`), q...), '}')
		}
	}
	var v any
	if json.Unmarshal(raw, &v) == nil {
		if v == nil {
			return "{}\n"
		}
		var b bytes.Buffer
		enc := json.NewEncoder(&b)
		enc.SetEscapeHTML(false)
		if enc.Encode(v) == nil {
			input = b.String()
		}
	}
	return input
}
