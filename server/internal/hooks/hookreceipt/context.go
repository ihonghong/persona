package hookreceipt

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/hooks/hookwire"
	"github.com/nwverse/persona/server/internal/hooks/reportindex"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/wireids"
)

type scope struct {
	session wireids.SessionID
	agent   hookwire.AgentID
}
type document struct {
	Source string          `json:"source"`
	Index  json.RawMessage `json:"MANIFEST.json,omitempty"`
	File   string          `json:"index_path,omitempty"`
}
type handle struct {
	Digest string             `json:"sha256_prefix"`
	Tool   string             `json:"tool"`
	Bytes  int                `json:"bytes"`
	Path   string             `json:"path"`
	Offset int                `json:"offset,omitempty"`
	Result hookwire.ToolUseID `json:"tool_use_id,omitempty"`
}
type handoff struct {
	Reports []document `json:"reports"`
	Read    string     `json:"read"`
}

type pressureNotice struct {
	Total   int      `json:"turn_output_bytes,omitempty"`
	Budget  int      `json:"budget_bytes,omitempty"`
	Limit   int      `json:"next_read_limit_lines,omitempty"`
	Percent int      `json:"context_percent_at_least,omitempty"`
	Handles []handle `json:"replace_prior_outputs_with,omitempty"`
	Reread  string   `json:"reread,omitempty"`
}

type history struct {
	touched        time.Time
	docs           []document
	ready          []document
	background     bool
	parent         hookwire.AgentID
	handles        []handle
	seen           []hookwire.ToolUseID
	total          int
	warned, folded bool
}

// Observe adds local context before Attach calculates remaining delivery space.
// Keep only compact indexes and pointers to existing files, never tool bodies.
func (q *Queue) Observe(in hookwire.Input, rows []proto.Session, out any) any {
	if in.SessionID == "" {
		return out
	}
	key := scope{in.SessionID, in.AgentID}
	switch in.HookEventName {
	case "SubagentStop":
		q.finish(key)
		return out
	case "PostToolUse":
		if in.AgentID != "" && (in.ToolName == "Write" || in.ToolName == "Edit") {
			q.noteDocument(key, in)
		}
		out = q.deliver(key, in, out)
		return q.pressure(key, in, rows, out)
	default:
		return out
	}
}

// SubagentStop additionalContext would restart the child. Stage the index
// here and deliver it only on a result hook in the parent.
func (q *Queue) finish(key scope) {
	if key.agent == "" {
		return
	}
	q.mu.Lock()
	h := q.history[key]
	if h == nil || len(h.docs) == 0 {
		q.mu.Unlock()
		return
	}
	docs := h.docs
	h.docs = nil
	q.mu.Unlock()
	for i := range docs {
		d := &docs[i]
		dir, err := os.MkdirTemp("", "report-*")
		if err != nil {
			continue
		}
		file := filepath.Join(dir, "MANIFEST.json")
		cleanup := func() { _ = os.Remove(file); _ = os.Remove(dir) }
		if os.WriteFile(file, d.Index, 0600) != nil {
			cleanup()
			continue
		}
		d.File = file
		time.AfterFunc(24*time.Hour, cleanup)
	}

	q.mu.Lock()
	defer q.mu.Unlock()
	if q.history[key] == h {
		for _, doc := range docs {
			h.ready = rememberDocument(h.ready, doc)
		}
		h.touched = time.Now()
	}
}

// A foreground Agent result identifies the child directly. Background
// launches return first, so retain their parent until its next tool result
// after completion. Do not guess a parent from the most recent write.
func (q *Queue) deliver(parent scope, in hookwire.Input, out any) any {
	var agent struct {
		ID     hookwire.AgentID `json:"agentId"`
		Async  bool             `json:"isAsync"`
		Status string           `json:"status"`
	}
	launch := in.ToolName == "Agent" || in.ToolName == "Task"
	if launch && (json.Unmarshal(in.ToolResponse, &agent) != nil || agent.ID == "" || agent.ID == parent.agent) {
		return out
	}
	q.mu.Lock()
	defer q.mu.Unlock()
	child := scope{parent.session, agent.ID}
	if launch && (agent.Async || agent.Status == "async_launched") {
		h := q.entryFor(child)
		h.background, h.parent = true, parent.agent
	}
	if !launch {
		var oldest time.Time
		for id, h := range q.history {
			if id.session == parent.session && h.background && h.parent == parent.agent && len(h.ready) > 0 && (oldest.IsZero() || h.touched.Before(oldest)) {
				child, oldest = id, h.touched
			}
		}
	}
	if child.agent == "" {
		return out
	}
	h := q.history[child]
	if h == nil || len(h.ready) == 0 || h.background && h.parent != parent.agent {
		return out
	}
	msg := handoff{Reports: h.ready, Read: "Read(source, offset=from, limit=to-from+1)"}
	next, fits := extend(out, in.HookEventName, msg)
	if !fits {
		for i, d := range msg.Reports {
			if d.File != "" {
				msg.Reports[i].Index = nil
			}
		}
		next, fits = extend(out, in.HookEventName, msg)
	}
	if fits {
		delete(q.history, child)
	} else {
		h.background, h.parent = true, parent.agent
	}
	return next
}

// Successful writes carry the actual content. An edit without its original
// text invalidates the old line numbers. Never open an input-supplied path.
func (q *Queue) noteDocument(key scope, in hookwire.Input) {
	var w struct {
		Path    string  `json:"file_path"`
		Content *string `json:"content"`
		Old     string  `json:"old_string"`
		New     string  `json:"new_string"`
		All     bool    `json:"replace_all"`
	}
	if json.Unmarshal(in.ToolInput, &w) != nil || len(w.Path) > 512 || !strings.EqualFold(filepath.Ext(w.Path), ".md") {
		return
	}
	if in.ToolName == "Edit" {
		var response struct {
			Original *string `json:"originalFile"`
		}
		w.Content = nil
		if json.Unmarshal(in.ToolResponse, &response) == nil && response.Original != nil && w.Old != "" && strings.Contains(*response.Original, w.Old) {
			count := 1
			if w.All {
				count = -1
			}
			body := strings.Replace(*response.Original, w.Old, w.New, count)
			w.Content = &body
		}
	}
	doc := document{Source: w.Path}
	if w.Content != nil {
		doc.Index = reportindex.Build(*w.Content)
	}
	q.mu.Lock()
	defer q.mu.Unlock()
	h := q.entryFor(key)
	h.docs = rememberDocument(h.docs, doc)
}

func rememberDocument(docs []document, doc document) []document {
	docs = slices.DeleteFunc(docs, func(d document) bool { return d.Source == doc.Source })
	if doc.Index != nil {
		docs = append(docs, doc)
	}
	if len(docs) > 4 {
		docs = docs[1:]
	}
	return docs
}

func reference(in hookwire.Input) handle {
	size := len(in.ToolResponse)
	if size < 8<<10 {
		return handle{}
	}
	digest := sha256.Sum256(in.ToolResponse)
	ref := handle{Tool: in.ToolName, Bytes: size, Path: in.TranscriptPath, Result: in.ToolUseID}
	if in.ToolName == "Read" {
		var r struct {
			Path   string `json:"file_path"`
			Offset int    `json:"offset"`
		}
		if json.Unmarshal(in.ToolInput, &r) == nil && r.Path != "" {
			ref.Path = r.Path
			ref.Offset = max(1, r.Offset)
			ref.Result = ""
		}
	} else if in.ToolName == "Bash" {
		var b struct {
			Path string `json:"persistedOutputPath"`
		}
		if json.Unmarshal(in.ToolResponse, &b) == nil && filepath.IsAbs(b.Path) {
			ref.Path, ref.Offset, ref.Result = b.Path, 1, ""
		}
	}

	if len(ref.Path) == 0 || len(ref.Path) > 512 || len(ref.Result) > 128 || ref.Result == "" && ref.Offset == 0 {
		return handle{}
	}
	ref.Digest = hex.EncodeToString(digest[:8])
	return ref
}

func (q *Queue) pressure(key scope, in hookwire.Input, rows []proto.Session, out any) any {
	count := in.ToolName == "Read" || in.ToolName == "Bash"
	size := len(in.ToolResponse)
	if size == 0 || string(in.ToolResponse) == "null" || len(in.ToolUseID) > 128 {
		count = false
	}
	var ref handle
	if count && in.AgentID == "" {
		ref = reference(in)
	}
	known, high := false, false
	for i := range rows {
		row := &rows[i]
		if row.SessionID == string(in.SessionID) {
			known = row.ContextWindow > 0
			// Child hooks share the parent session ID, not its context window.
			high = in.AgentID == "" && known && int64(row.ContextTokens)*5 >= int64(row.ContextWindow)*3
			break
		}
	}
	// Keep potentially large JSON parsing outside the receipt lock.
	if high && ref.Offset > 0 {
		out = foldResult(in, ref, out)
	}
	q.mu.Lock()
	defer q.mu.Unlock()
	h := q.history[key]
	if count {
		h = q.entryFor(key)
	} else if h == nil {
		return out
	}

	if count {
		if in.ToolUseID != "" {
			if slices.Contains(h.seen, in.ToolUseID) {
				return out
			}
			h.seen = append(h.seen, in.ToolUseID)
			if len(h.seen) > 128 {
				h.seen = h.seen[1:]
			}
		}

		h.total += size
		if ref.Path != "" {
			h.handles = append(h.handles, ref)
			if len(h.handles) > 4 {
				h.handles = h.handles[1:]
			}
		}
	}
	var notice pressureNotice
	if !h.warned && h.total > 64<<10 {
		notice.Total = h.total
		notice.Budget = 64 << 10
		notice.Limit = 100
	}
	if known && !high {
		h.folded = false
	}
	if high && !h.folded && len(h.handles) > 0 {
		notice.Percent = 60
		notice.Handles = h.handles
		notice.Reread = "Read(path,offset,limit=100) or filter transcript tool_result by tool_use_id"
	}
	if notice.Total == 0 && notice.Percent == 0 {
		return out
	}
	next, fits := extend(out, in.HookEventName, notice)
	if fits {
		h.warned = h.warned || notice.Total != 0
		h.folded = h.folded || notice.Percent != 0
	}
	return next
}

func (q *Queue) entryFor(k scope) *history {
	if q.history == nil {
		q.history = make(map[scope]*history)
	}
	h := q.history[k]
	if h == nil {
		if len(q.history) >= maxPending {
			var oldest scope
			var candidate *history
			for id, v := range q.history {
				if candidate == nil || lessProtected(v, candidate) {
					oldest, candidate = id, v
				}
			}
			delete(q.history, oldest)
		}
		h = &history{}
		q.history[k] = h
	}
	h.touched = time.Now()
	return h
}

func lessProtected(a, b *history) bool {
	if (len(a.ready) == 0) != (len(b.ready) == 0) {
		return len(a.ready) == 0
	}
	return a.touched.Before(b.touched)
}

func (q *Queue) resetHistory(k scope, event, source string) {
	q.mu.Lock()
	defer q.mu.Unlock()
	if event == "SessionStart" && k.agent == "" {
		for id := range q.history {
			if id.session == k.session && (id.agent == "" || source == "startup" || source == "clear") {
				delete(q.history, id)
			}
		}
	} else if h := q.history[k]; h != nil {
		h.total, h.warned, h.seen = 0, false, nil
	}
}

func extend(out any, event string, value any) (any, bool) {
	r, ok := out.(result)
	if !ok && out != nil {
		return out, false
	}
	raw, _ := json.Marshal(value)
	if len(r.Output.Text)+len(raw)+2 > 6<<10 {
		return out, false
	}
	r.Output.Event = event
	if r.Output.Text != "" {
		r.Output.Text += "\n\n"
	}
	r.Output.Text += string(raw)
	return r, true
}
