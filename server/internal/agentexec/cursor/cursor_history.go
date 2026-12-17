package cursor

// Cursor CLI's own conversations on disk (docs/integrations/runtimes.md "Cursor CLI history"), read by the node itself
// once Cursor is switched on for this computer under Settings › discovered tools: the manager says so with
// node.configure cursor_history, and nothing here reads ~/.cursor before it does. The format is the one the opt-in
// companion reads (integrations/cursor-cli/store.mjs): chats/<workspace>/<uuid>/{meta.json,store.db} names a CLI
// conversation and its working directory, and projects/<cwd slug>/agent-transcripts/<uuid>/<uuid>.jsonl (or
// <uuid>.jsonl) holds its committed records. A transcript without CLI metadata is an editor chat and is skipped.
//
// Rows use the companion's ids (cursor-cli-<uuid>), so while the companion runs its runtime rows win: the live list
// skips ids already seen, sessions.history skips ids a runtime answered, and calls go to the runtime that lists the
// session before they reach this reader. The rows are read-only: no send, no terminal, no modes. A conversation a live
// Cursor pane runs is read through the pane's row instead (cursor_pane.go), switch or no switch, and its row here is
// left out. Rows updated in the last cursorIdleWindow read as idle, as Codex desktop threads do; older ones offline.

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"github.com/nwverse/persona/server/internal/agentjson"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"

	"time"

	"github.com/nwverse/persona/server/internal/lazyre"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"

	"github.com/nwverse/persona/server/internal/transcript"
)

const (
	cursorIDPrefix      = "cursor-cli-"
	cursorLabel         = "Cursor CLI"
	cursorScanEvery     = 15 * time.Second // a list this soon after the last scan reuses it
	cursorRecentDays    = 7                // the live list's window, as the companion's rt.recent
	cursorRecentMax     = 80               // and its most rows
	cursorMetaMax       = 8 << 10          // meta.json is a few hundred bytes; a larger one is not Cursor's
	cursorTitleHead     = 32 << 10         // the head read for a title when meta.json has none
	cursorTranscriptMax = 16 << 20         // a larger transcript is listed but not read
	cursorSnapshotsMax  = 12               // parsed transcripts kept
	cursorIdleWindow    = 72 * time.Hour   // a row updated within it reads as idle, as codexDesktopRecent
	// cursorHistoryGen names the projection: v2 has tool_use items (as the companion's prompt-v4), so the apps reload
	// pages read before.
	cursorHistoryGen = "cursor-v2"
)

var cursorWatchEvery = 2 * time.Second

// WatchInterval is the history watch poll interval. Read through an accessor so
// test overrides of the package global reach the node-side watch ticker instead
// of a copied alias.
func WatchInterval() time.Duration { return cursorWatchEvery }

var cursorUUID = lazyre.New(`(?i)^[0-9a-f]{8}-(?:[0-9a-f]{4}-){3}[0-9a-f]{12}$`)

func cursorRoot(home string) string {
	if d := strings.TrimSpace(os.Getenv("PERSONA_CURSOR_HOME")); d != "" {
		return d
	}
	return filepath.Join(home, ".cursor")
}

func cursorSessionID(native string) string {
	if !cursorUUID.MatchString(native) {
		return ""
	}
	return cursorIDPrefix + native
}

type cursorChat struct {
	ID       string // cursor-cli-<uuid>
	Path     string // the transcript
	Cwd      string
	Title    string
	Modified time.Time // the transcript's mtime: when it was last written
}

type cursorTitleEntry struct {
	mtime time.Time
	size  int64
	title string
}

type cursorSnapshot struct {
	path    string
	mtime   time.Time
	size    int64
	length  int      // committed bytes read
	digest  [32]byte // of those bytes
	history string
	toSeq   int
	items   []proto.Item
}

// newest first

type cursorWatchHandle struct {
	cancel context.CancelFunc
	stored bool
}

type cursorMeta struct {
	HasConversation bool   `json:"hasConversation"`
	Cwd             string `json:"cwd"`
	Title           string `json:"title"`
}

func scanCursor(root string, titles map[string]cursorTitleEntry) ([]cursorChat, map[string]cursorTitleEntry) {
	metas := map[string]cursorMeta{}
	chats := filepath.Join(root, "chats")
	for _, ws := range cursorDirs(chats) {
		for _, native := range cursorDirs(filepath.Join(chats, ws)) {
			if !cursorUUID.MatchString(native) {
				continue
			}
			lower := strings.ToLower(native)
			if _, seen := metas[lower]; seen {
				continue
			}
			dir := filepath.Join(chats, ws, native)
			if st, err := os.Lstat(filepath.Join(dir, "store.db")); err != nil || !st.Mode().IsRegular() {
				continue
			}
			m, ok := readCursorMeta(filepath.Join(dir, "meta.json"))
			if !ok || !m.HasConversation || !filepath.IsAbs(m.Cwd) {
				continue
			}
			metas[lower] = m
		}
	}
	kept := map[string]cursorTitleEntry{}
	byID := map[string]cursorChat{}
	consider := func(native, path string) {
		lower := strings.ToLower(native)
		m, ok := metas[lower]
		if !ok {
			return
		}
		st, err := os.Lstat(path)
		if err != nil || !st.Mode().IsRegular() || st.Size() > cursorTranscriptMax {
			return
		}
		id := cursorIDPrefix + lower
		if prev, ok := byID[id]; ok && !st.ModTime().After(prev.Modified) {
			return
		}
		title := strings.TrimSpace(m.Title)
		if title == "" {
			if e, ok := titles[path]; ok && e.mtime.Equal(st.ModTime()) && e.size == st.Size() {
				title = e.title
			} else {
				title = cursorTranscriptTitle(path)
			}
			kept[path] = cursorTitleEntry{mtime: st.ModTime(), size: st.Size(), title: title}
		}
		byID[id] = cursorChat{ID: id, Path: path, Cwd: m.Cwd, Title: title, Modified: st.ModTime()}
	}
	projects := filepath.Join(root, "projects")
	for _, project := range cursorDirs(projects) {
		folder := filepath.Join(projects, project, "agent-transcripts")
		entries, _ := os.ReadDir(folder)
		for _, e := range entries {
			switch name := e.Name(); {
			case e.IsDir():
				consider(name, filepath.Join(folder, name, name+".jsonl"))
			case e.Type().IsRegular() && strings.HasSuffix(name, ".jsonl"):
				consider(strings.TrimSuffix(name, ".jsonl"), filepath.Join(folder, name))
			}
		}
	}
	out := make([]cursorChat, 0, len(byID))
	for _, ch := range byID {
		out = append(out, ch)
	}
	sort.Slice(out, func(i, j int) bool {
		if !out[i].Modified.Equal(out[j].Modified) {
			return out[i].Modified.After(out[j].Modified)
		}
		return out[i].ID < out[j].ID
	})
	return out, kept
}

func cursorDirs(dir string) []string {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	var out []string
	for _, e := range entries {
		if e.IsDir() {
			out = append(out, e.Name())
		}
	}
	return out
}

func readCursorMeta(path string) (cursorMeta, bool) {
	var m cursorMeta
	st, err := os.Lstat(path)
	if err != nil || !st.Mode().IsRegular() || st.Size() == 0 || st.Size() > cursorMetaMax {
		return m, false
	}
	b, err := os.ReadFile(path)
	if err != nil || json.Unmarshal(b, &m) != nil {
		return m, false // Cursor may be replacing it: the next scan reads it again
	}
	return m, true
}

func cursorTranscriptTitle(path string) string {
	f, err := os.Open(path)
	if err != nil {
		return cursorLabel
	}
	defer f.Close()
	head := make([]byte, cursorTitleHead)
	n, _ := io.ReadFull(f, head)
	head = head[:n]
	if i := bytes.LastIndexByte(head, '\n'); i >= 0 {
		head = head[:i+1]
	} else {
		head = nil
	}
	for _, line := range bytes.Split(head, []byte{'\n'}) {
		rec, ok := parseCursorRecord(line)
		if !ok || rec.Role != "user" {
			continue
		}
		for _, text := range rec.texts() {
			if body, _ := cursorPrompt(text); strings.TrimSpace(body) != "" {
				return snippet(body)
			}
		}
	}
	return cursorLabel
}

type cursorRecord struct {
	Role    string `json:"role"`
	Message struct {
		Content json.RawMessage `json:"content"`
	} `json:"message"`
	Timestamp   json.RawMessage `json:"timestamp"`
	TS          json.RawMessage `json:"ts"`
	CreatedAt   json.RawMessage `json:"created_at"`
	CreatedAtJS json.RawMessage `json:"createdAt"`
	CreatedAtMs json.RawMessage `json:"createdAtMs"`
}

func parseCursorRecord(line []byte) (cursorRecord, bool) {
	var r cursorRecord
	if len(bytes.TrimSpace(line)) == 0 || json.Unmarshal(line, &r) != nil {
		return r, false // an invalid or partial record while Cursor writes
	}
	return r, true
}

func (r cursorRecord) texts() []string {
	var out []string
	for _, p := range r.parts() {
		if p.Type == "text" {
			out = append(out, p.Text)
		}
	}
	return out
}

type cursorPart struct {
	Type  string          `json:"type"`
	Text  string          `json:"text"`
	Name  string          `json:"name"`
	Input json.RawMessage `json:"input"`
}

func (r cursorRecord) parts() []cursorPart {
	var all []cursorPart
	if json.Unmarshal(r.Message.Content, &all) != nil {
		return nil
	}
	out := all[:0]
	for _, p := range all {
		switch {
		case p.Type == "text" && strings.TrimSpace(p.Text) != "":
			out = append(out, p)
		case p.Type == "tool_use" && r.Role == "assistant" && p.Name != "":
			out = append(out, p)
		}
	}
	return out
}

var cursorAppTools = map[string]string{"bash": "Bash", "read": "Read", "write": "Write", "edit": "Edit",
	"multi_edit": "MultiEdit", "grep": "Grep", "glob": "Glob", "ls": "LS", "web_fetch": "WebFetch",
	"web_search": "WebSearch", "todo_write": "TodoWrite"}

func cursorToolName(name string) string { return cmpOr(cursorAppTools[name], name) }

func cursorToolInput(raw json.RawMessage) json.RawMessage {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 || raw[0] != '{' || !json.Valid(raw) {
		return nil
	}
	return transcript.ClipToolInput(raw)
}

var (
	cursorPromptRe = lazyre.New(`(?s)^(?:<timestamp>([^<\r\n]+)</timestamp>\s*)?<user_query>(?:\r?\n)?(.*?)(?:\r?\n)?</user_query>\s*$`)
	cursorStampRe  = lazyre.New(`^(.*?) \(UTC(?:([+-])(\d{1,2})(?::(\d{2}))?)?\)$`)
)

func cursorPrompt(text string) (string, time.Time) {
	m := cursorPromptRe.FindStringSubmatch(text)
	if m == nil {
		return text, time.Time{}
	}
	stamp, body := m[1], m[2]
	if stamp == "" {
		return body, time.Time{}
	}
	z := cursorStampRe.FindStringSubmatch(stamp)
	if z == nil {
		return body, cursorTime(json.RawMessage(strconv.Quote(stamp)))
	}
	hours, _ := strconv.Atoi(cmpOr(z[3], "0"))
	minutes, _ := strconv.Atoi(cmpOr(z[4], "0"))
	if hours >= 24 || minutes >= 60 {
		return body, time.Time{}
	}
	offset := hours*3600 + minutes*60
	if z[2] == "-" {
		offset = -offset
	}
	loc := time.FixedZone("", offset)
	for _, layout := range []string{"Monday, Jan 2, 2006, 3:04 PM", "Mon, Jan 2, 2006, 3:04 PM", "Monday, January 2, 2006, 3:04 PM"} {
		if t, err := time.ParseInLocation(layout, z[1], loc); err == nil {
			return body, t.UTC()
		}
	}
	return body, time.Time{}
}

func cursorTime(raw json.RawMessage) time.Time {
	if len(raw) == 0 {
		return time.Time{}
	}
	var s string
	if json.Unmarshal(raw, &s) == nil {
		for _, layout := range []string{time.RFC3339Nano, "2006-01-02T15:04:05.000Z0700", "2006-01-02 15:04:05Z07:00"} {
			if t, err := time.Parse(layout, s); err == nil && t.Unix() > 0 {
				return t.UTC()
			}
		}
		return time.Time{}
	}
	var f float64
	if json.Unmarshal(raw, &f) != nil || f <= 0 {
		return time.Time{}
	}
	if f < 1e11 {
		f *= 1000
	}
	return time.UnixMilli(int64(f)).UTC()
}

func cursorDigest(b []byte) [32]byte { return sha256.Sum256(b) }

func readCursorSnapshot(id, path string, prev *cursorSnapshot) (*cursorSnapshot, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, &rpc.Error{Code: codeNotFound, Message: "Cursor CLI transcript not found"}
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil || !st.Mode().IsRegular() {
		return nil, &rpc.Error{Code: codeNotFound, Message: "Cursor CLI transcript not found"}
	}
	if st.Size() > cursorTranscriptMax {
		return nil, &rpc.Error{Code: "transcript_too_large", Message: "Cursor CLI transcript exceeds the supported read size"}
	}
	if prev != nil && prev.path == path && prev.size == st.Size() && prev.mtime.Equal(st.ModTime()) {
		return prev, nil
	}
	data, err := io.ReadAll(io.LimitReader(f, cursorTranscriptMax+1))
	if err != nil {
		return nil, err
	}
	data = data[:bytes.LastIndexByte(data, '\n')+1]
	same := prev != nil && prev.path == path && len(data) >= prev.length && cursorDigest(data[:prev.length]) == prev.digest
	s := &cursorSnapshot{path: path, mtime: st.ModTime(), size: st.Size(), length: len(data), digest: cursorDigest(data)}
	content := data
	if same {
		content = data[prev.length:]
		s.items = append([]proto.Item(nil), prev.items...)
		s.toSeq = prev.toSeq
		s.history = prev.history
	} else {
		first := data[:bytes.IndexByte(data, '\n')+1]
		sum := sha256.Sum256(first)
		base := sha256.Sum256([]byte(cursorHistoryGen + ":" + id + ":" + hex.EncodeToString(sum[:])))
		s.history = "cursor-" + hex.EncodeToString(base[:])[:24]
		if prev != nil {
			s.history += "-" + hex.EncodeToString(s.digest[:])[:12]
		}
	}
	fallback := st.ModTime().UTC()
	lines := bytes.Split(content, []byte{'\n'})
	lines = lines[:len(lines)-1] // the empty piece after the last newline
	for _, line := range lines {
		s.toSeq++
		rec, ok := parseCursorRecord(line)
		if !ok || (rec.Role != "user" && rec.Role != "assistant") {
			continue
		}
		for i, part := range rec.parts() {
			text := part.Text
			var envelope time.Time
			if rec.Role == "user" && part.Type == "text" {
				text, envelope = cursorPrompt(text)
			}
			ts := fallback
			for _, t := range []time.Time{cursorTime(rec.Timestamp), cursorTime(rec.TS), envelope,
				cursorTime(rec.CreatedAt), cursorTime(rec.CreatedAtJS), cursorTime(rec.CreatedAtMs)} {
				if !t.IsZero() {
					ts = t
					break
				}
			}
			it := proto.Item{ID: fmt.Sprintf("%d#%d", s.toSeq, i), Seq: s.toSeq, TS: ts, Role: rec.Role, Kind: "text", Text: text}
			if part.Type == "tool_use" {
				it.Kind, it.Text, it.ToolName, it.ToolInput = "tool_use", "", cursorToolName(part.Name), cursorToolInput(part.Input)
			}
			s.items = append(s.items, it)
		}
	}
	return s, nil
}

func cursorRow(ch cursorChat) proto.Session {
	return cursorRowAt(ch, time.Now())
}

func cursorRowAt(ch cursorChat, now time.Time) proto.Session {
	status := proto.StatusOffline
	if now.Sub(ch.Modified) < cursorIdleWindow {
		status = proto.StatusIdle
	}
	return proto.Session{
		SessionID: ch.ID, Agent: cursorAgent, Status: status,
		Title: ch.Title, Cwd: ch.Cwd, UpdatedAt: ch.Modified, Rev: ch.Modified.UnixMilli(),
		Capabilities: &proto.SessionCapabilities{Read: true},
	}
}

type cursorItemsParams struct {
	SessionID         string   `json:"session_id"`
	FromSeq           int      `json:"from_seq"`
	ThroughSeq        int      `json:"through_seq"`
	BeforeSeq         int      `json:"before_seq"`
	UserInputs        bool     `json:"user_inputs"`
	MetaOnly          bool     `json:"meta_only"`
	Highlights        bool     `json:"highlights"`
	PendingToolUseIDs []string `json:"pending_tool_use_ids"`
	StarredItemIDs    []string `json:"starred_item_ids"`
	ItemID            string   `json:"item_id"`
	ID                string   `json:"id"`
	SinceSeq          int      `json:"since_seq"`
}

func cursorItemsOf(s *cursorSnapshot, raw json.RawMessage) agentjson.Object {
	var p cursorItemsParams
	_ = json.Unmarshal(raw, &p)
	if p.ThroughSeq > 0 {
		page := []proto.Item{}
		for _, it := range s.items {
			if it.Seq >= p.FromSeq && it.Seq <= p.ThroughSeq {
				page = append(page, it)
			}
		}
		return agentjson.Object{"items": page, "more": false, "history": s.history, "to_seq": min(p.ThroughSeq, s.toSeq)}
	}
	page := diskItemsPage(s.items, s.toSeq, s.history, raw)
	if items, _ := page["items"].([]proto.Item); items == nil {
		page["items"] = []proto.Item{}
	}
	return page
}
