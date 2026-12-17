package node

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/sessionhistory/historywire"
)

const (
	cursorTestCLI    = "11111111-1111-4111-8111-111111111111"
	cursorTestEditor = "22222222-2222-4222-8222-222222222222"
	cursorTestNoConv = "33333333-3333-4333-8333-333333333333"
	cursorTestOld    = "44444444-4444-4444-8444-444444444444"
)

func cursorLine(role, text string) string {
	b, _ := json.Marshal(map[string]any{"role": role, "message": map[string]any{"content": []any{map[string]any{"type": "text", "text": text}}}})
	return string(b)
}

// writeCursorChat lays out one Cursor CLI conversation the way cursor-agent does: chat metadata (with its store.db)
// and the project's transcript in its own directory. It returns the transcript's path.
func writeCursorChat(t *testing.T, root, native string, meta map[string]any, lines ...string) string {
	t.Helper()
	chat := filepath.Join(root, "chats", "0123abcd", native)
	if err := os.MkdirAll(chat, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(chat, "store.db"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(meta)
	if err := os.WriteFile(filepath.Join(chat, "meta.json"), b, 0o600); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(root, "projects", "src-app", "agent-transcripts", native)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, native+".jsonl")
	body := ""
	for _, l := range lines {
		body += l + "\n"
	}
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

// cursorFixture is a Cursor data directory with one CLI conversation, an editor-only transcript (no CLI metadata), a
// chat Cursor never started a conversation in, and a CLI conversation last written 30 days ago.
func cursorFixture(t *testing.T, home string) (root, cli string) {
	t.Helper()
	t.Setenv("PERSONA_CURSOR_HOME", "")
	root = filepath.Join(home, ".cursor")
	wrapped := "<timestamp>Wednesday, Dec 2, 2026, 5:47 PM (UTC+8)</timestamp>\n<user_query>\nCLI prompt\n</user_query>"
	cli = writeCursorChat(t, root, cursorTestCLI, map[string]any{"cwd": "/src/app", "hasConversation": true, "createdAtMs": 1000, "title": "Project Review"},
		cursorLine("user", wrapped), cursorLine("assistant", "first answer"))
	_ = os.Chtimes(cli, time.Now().Add(-time.Second), time.Now().Add(-time.Second))
	editor := filepath.Join(root, "projects", "src-app", "agent-transcripts", cursorTestEditor+".jsonl")
	if err := os.WriteFile(editor, []byte(cursorLine("user", "editor only")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	writeCursorChat(t, root, cursorTestNoConv, map[string]any{"cwd": "/src/app", "hasConversation": false}, cursorLine("user", "nothing"))
	old := writeCursorChat(t, root, cursorTestOld, map[string]any{"cwd": "/src/old", "hasConversation": true},
		cursorLine("user", "<user_query>\nan old question\n</user_query>"))
	at := time.Now().Add(-30 * 24 * time.Hour)
	if err := os.Chtimes(old, at, at); err != nil {
		t.Fatal(err)
	}
	return root, cli
}

func rowsByID(rows []proto.Session) map[string]proto.Session {
	out := map[string]proto.Session{}
	for _, r := range rows {
		out[r.SessionID] = r
	}
	return out
}

// Off (no node.configure cursor_history, the default), nothing under ~/.cursor is read: no rows, no history source,
// and calls about the ids are not this reader's.
func TestCursorHistoryOffListsNothing(t *testing.T) {
	n, home := testNode(t)
	cursorFixture(t, home)
	if rows := n.cursorOfflineRows(map[string]bool{}); len(rows) != 0 {
		t.Fatalf("off: no rows, got %+v", rows)
	}
	if n.cursorStored("session.items", cursorIDPrefix+cursorTestCLI) {
		t.Fatal("off: the reader answers no call")
	}
	q, err := historywire.Parse(time.Now().Add(-90*24*time.Hour).Format(time.RFC3339Nano), "", "", 0, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if items := n.cursorHistory(q, false, nil); len(items) != 0 {
		t.Fatalf("off: no history, got %d", len(items))
	}
}

// On, the CLI's conversations are listed read-only under the companion's ids: the metadata's title, its working
// directory, the transcript's time. Editor-only transcripts, chats without a conversation and (in the live list)
// conversations older than a week are not; history lists the old one too.
func TestCursorHistoryListsCLIConversations(t *testing.T) {
	n, home := testNode(t)
	_, cli := cursorFixture(t, home)
	n.setCursorHistory(true)

	rows := rowsByID(n.cursorOfflineRows(map[string]bool{}))
	id := cursorIDPrefix + cursorTestCLI
	if len(rows) != 1 {
		t.Fatalf("one recent CLI conversation, got %+v", rows)
	}
	r, ok := rows[id]
	if !ok {
		t.Fatalf("row id is the companion's: %+v", rows)
	}
	st, _ := os.Stat(cli)
	if r.Agent != cursorAgent || r.Title != "Project Review" || r.Cwd != "/src/app" || r.Status != proto.StatusIdle ||
		!r.UpdatedAt.Equal(st.ModTime()) || r.Capabilities == nil || !r.Capabilities.Read || r.Capabilities.Send {
		t.Fatalf("row: %+v caps %+v", r, r.Capabilities)
	}
	if n.cursorOfflineRows(map[string]bool{id: true}) != nil {
		t.Fatal("a row the live list has already (a running companion's) is not listed again")
	}

	q, err := historywire.Parse(time.Now().Add(-90*24*time.Hour).Format(time.RFC3339Nano), "", "", 0, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	var ids []string
	for _, it := range n.cursorHistory(q, false, nil) {
		ids = append(ids, it.V.Session.SessionID)
		if it.V.Source != historySourceCursor {
			t.Fatalf("source %q", it.V.Source)
		}
	}
	if strings.Join(ids, ",") != id+","+cursorIDPrefix+cursorTestOld {
		t.Fatalf("history lists every CLI conversation in the window, newest first: %v", ids)
	}
	if got := n.cursorHistory(q, false, map[string]bool{id: true}); len(got) != 1 {
		t.Fatalf("an id a runtime answered for is left to it: %d rows", len(got))
	}
	if got := n.cursorHistory(q, true, nil); len(got) != 0 {
		t.Fatal("Persona started none of them: a node listing only Persona's own lists none")
	}

	// Without a title in the metadata, the first prompt is the title, without Cursor's envelope.
	if err := os.WriteFile(filepath.Join(home, ".cursor", "chats", "0123abcd", cursorTestCLI, "meta.json"),
		[]byte(`{"cwd":"/src/app","hasConversation":true}`), 0o600); err != nil {
		t.Fatal(err)
	}
	n.cursor.mu.Lock()
	n.cursor.at = time.Time{}
	n.cursor.mu.Unlock()
	if r := rowsByID(n.cursorOfflineRows(nil))[id]; r.Title != "CLI prompt" {
		t.Fatalf("title from the first prompt: %q", r.Title)
	}

	n.setCursorHistory(false)
	if rows := n.cursorOfflineRows(nil); len(rows) != 0 {
		t.Fatal("turned off again: nothing listed")
	}
}

// Items are the committed text records: the prompt without its envelope and with the envelope's time, a partial line
// not shown until its newline, appended records continuing the same history, a rewrite replacing it.
func TestCursorHistoryItems(t *testing.T) {
	n, home := testNode(t)
	_, cli := cursorFixture(t, home)
	n.setCursorHistory(true)
	id := cursorIDPrefix + cursorTestCLI

	first, err := n.cursorItems(id, json.RawMessage(`{"limit":10}`))
	if err != nil {
		t.Fatal(err)
	}
	items := first["items"].([]proto.Item)
	if len(items) != 2 || items[0].Text != "CLI prompt" || items[0].Role != "user" || items[1].Text != "first answer" || items[1].Role != "assistant" {
		t.Fatalf("items: %+v", items)
	}
	if want := time.Date(2026, 12, 2, 9, 47, 0, 0, time.UTC); !items[0].TS.Equal(want) {
		t.Fatalf("the envelope's time: %v, want %v", items[0].TS, want)
	}
	if items[1].TS.IsZero() {
		t.Fatal("a record without a time keeps the file's time")
	}
	history := first["history"].(string)
	if first["to_seq"] != 2 || !strings.HasPrefix(history, "cursor-") {
		t.Fatalf("page: %+v", first)
	}

	f, err := os.OpenFile(cli, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = f.WriteString(cursorLine("assistant", "partial"))
	_ = f.Close()
	if page, _ := n.cursorItems(id, json.RawMessage(`{"after_seq":2}`)); len(page["items"].([]proto.Item)) != 0 || page["to_seq"] != 2 {
		t.Fatalf("a record without its newline is not shown: %+v", page)
	}
	f, _ = os.OpenFile(cli, os.O_APPEND|os.O_WRONLY, 0)
	_, _ = f.WriteString("\n" + `{"type":"turn_ended","status":"success"}` + "\n")
	_ = f.Close()
	delta, _ := n.cursorItems(id, json.RawMessage(`{"after_seq":2}`))
	if got := delta["items"].([]proto.Item); len(got) != 1 || got[0].Text != "partial" || got[0].Seq != 3 ||
		delta["history"] != history || delta["from_seq"] != 2 || delta["to_seq"] != 3 {
		t.Fatalf("appended: %+v", delta)
	}
	if rng, _ := n.cursorItems(id, json.RawMessage(`{"from_seq":2,"through_seq":4}`)); len(rng["items"].([]proto.Item)) != 2 || rng["more"] != false || rng["to_seq"] != 4 {
		t.Fatalf("a seq range for chat navigation: %+v", rng)
	}

	if err := os.WriteFile(cli, []byte(cursorLine("user", "replacement")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	replaced, _ := n.cursorItems(id, json.RawMessage(`{}`))
	if replaced["history"] == history || replaced["to_seq"] != 1 || replaced["items"].([]proto.Item)[0].Text != "replacement" {
		t.Fatalf("a rewrite is a new history: %+v", replaced)
	}

	if err := os.Remove(cli); err != nil {
		t.Fatal(err)
	}
	if _, err := n.cursorItems(id, nil); rpcCode(err) != codeNotFound {
		t.Fatalf("a deleted transcript: %v", err)
	}
}

func TestCursorPrompt(t *testing.T) {
	for _, c := range []struct {
		in, text string
		ts       time.Time
	}{
		{"plain", "plain", time.Time{}},
		{"<user_query>\nhello\n</user_query>", "hello", time.Time{}},
		{"<timestamp>Monday, Dec 7, 2026, 6:37 AM (UTC-5)</timestamp>\n<user_query>\nhi\nthere\n</user_query>", "hi\nthere",
			time.Date(2026, 12, 7, 11, 37, 0, 0, time.UTC)},
		{"<timestamp>Monday, Dec 7, 2026, 6:37 AM (UTC+5:30)</timestamp>\n<user_query>x</user_query>", "x",
			time.Date(2026, 12, 7, 1, 7, 0, 0, time.UTC)},
		{"<timestamp>Monday, Dec 7, 2026, 6:37 AM (UTC)</timestamp><user_query>x</user_query>", "x",
			time.Date(2026, 12, 7, 6, 37, 0, 0, time.UTC)},
	} {
		text, ts := cursorPrompt(c.in)
		if text != c.text || !ts.Equal(c.ts) {
			t.Errorf("cursorPrompt(%q) = %q, %v; want %q, %v", c.in, text, ts, c.text, c.ts)
		}
	}
}

// node.configure cursor_history turns the reader on and off; a partial update that says nothing of it leaves it, and a
// new connection's full configuration without it (an older manager) turns it off.
func TestCursorHistoryNodeConfigure(t *testing.T) {
	n, home := runtimeNode(t)
	cursorFixture(t, n.home)
	_ = home
	id := cursorIDPrefix + cursorTestCLI
	if _, ok := listed(t, n)[id]; ok {
		t.Fatal("off by default")
	}
	if _, err := nodeCall(t, n, "node.configure", map[string]any{"cursor_history": true}); err != nil {
		t.Fatal(err)
	}
	if r, ok := listed(t, n)[id]; !ok || r.Agent != "cursor" || r.Capabilities == nil || r.Capabilities.Send {
		t.Fatalf("on: listed read-only, got %+v", r)
	}
	if _, err := nodeCall(t, n, "node.configure", map[string]any{"usage_windows": true}); err != nil {
		t.Fatal(err)
	}
	if !n.cursor.on.Load() {
		t.Fatal("a partial update without the field leaves it on")
	}
	if _, err := nodeCall(t, n, "node.configure", map[string]any{"machine_id": "m1"}); err != nil {
		t.Fatal(err)
	}
	if n.cursor.on.Load() {
		t.Fatal("a full configuration without the field turns it off")
	}
	if _, ok := listed(t, n)[id]; ok {
		t.Fatal("off again: not listed")
	}
}

// Through the node's calls: history and items answer, a send is refused (read-only), and a watch pushes the records
// Cursor commits afterwards.
func TestCursorHistoryCalls(t *testing.T) {
	n, hub := runtimeNode(t)
	_, cli := cursorFixture(t, n.home)
	n.setCursorHistory(true)
	id := cursorIDPrefix + cursorTestCLI

	ans := historyCall(t, n, map[string]any{"since": time.Now().Add(-90 * 24 * time.Hour).UTC().Format(time.RFC3339Nano), "source": "cursor"})
	if len(ans.Rows) != 2 || ans.Rows[0].Session.SessionID != id || ans.Rows[0].Session.Agent != "cursor" {
		t.Fatalf("history: %+v", ans.Rows)
	}
	raw, err := nodeCall(t, n, "session.items", map[string]any{"session_id": id, "limit": 10})
	if err != nil || !strings.Contains(string(raw), "CLI prompt") {
		t.Fatalf("items: %s %v", raw, err)
	}
	raw, err = nodeCall(t, n, "session.item", map[string]any{"session_id": id, "item_id": "2#0"})
	if err != nil || !strings.Contains(string(raw), "first answer") {
		t.Fatalf("item: %s %v", raw, err)
	}
	if _, err := nodeCall(t, n, "session.send", map[string]any{"session_id": id, "text": "hello"}); err == nil || rpcCode(err) != "unsupported" {
		t.Fatalf("a send is refused: %v", err)
	}

	t.Cleanup(setCursorWatchEveryForTest(20 * time.Millisecond))
	// Over the hub connection: the watch lasts as long as it does (rpc.ConnContext), not as long as the request.
	if err := hub.nodePeer.Call(t.Context(), "session.watch", map[string]any{"session_id": id}, nil); err != nil {
		t.Fatal(err)
	}
	f, _ := os.OpenFile(cli, os.O_APPEND|os.O_WRONLY, 0)
	_, _ = f.WriteString(cursorLine("assistant", "streamed later") + "\n")
	_ = f.Close()
	waitFor(t, "pushed", func() bool {
		hub.mu.Lock()
		defer hub.mu.Unlock()
		for _, p := range hub.items {
			if strings.Contains(string(p), "streamed later") && strings.Contains(string(p), `"from_seq":2`) {
				return true
			}
		}
		return false
	})
	if _, err := nodeCall(t, n, "session.unwatch", map[string]any{"session_id": id}); err != nil {
		t.Fatal(err)
	}
	n.cursor.wmu.Lock()
	left := len(n.cursor.watches)
	n.cursor.wmu.Unlock()
	if left != 0 {
		t.Fatalf("unwatch stops the watch: %d left", left)
	}
}

// With the companion (the cursor-cli runtime) running, its rows win: the live list and history have each
// conversation once, and calls about it go to the runtime.
func TestCursorHistoryDefersToTheCompanion(t *testing.T) {
	n, _ := runtimeNode(t)
	cursorFixture(t, n.home)
	n.setCursorHistory(true)
	id := cursorIDPrefix + cursorTestCLI
	at := time.Now().Add(-time.Minute).UTC().Format(time.RFC3339Nano)
	row := map[string]any{"session_id": id, "agent": "cursor", "cwd": "/src/app", "title": "from the companion", "status": "unknown", "updated_at": at}
	hello := map[string]any{"runtime": "cursor-cli", "name": "Cursor CLI", "agent": "cursor", "version": "test",
		"caps": map[string]any{"history": true}}
	companion := dialRuntime(t, n, hello)
	list := historyRuntime([]map[string]any{row})
	companion.mu.Lock()
	companion.answer = func(method string, params json.RawMessage) (any, error) {
		switch method {
		case "sessions.history":
			return list(method, params)
		case "session.items":
			return map[string]any{"items": []any{map[string]any{"id": "1#0", "seq": 1, "kind": "text", "role": "user", "text": "companion page"}}, "to_seq": 1, "history": "h"}, nil
		}
		return map[string]any{"ok": true}, nil
	}
	companion.mu.Unlock()
	_ = companion.peer.Notify("runtime.sessions", map[string]any{"sessions": []any{row}})
	waitFor(t, "companion row", func() bool { return listed(t, n)[id].Title == "from the companion" })

	count := 0
	for _, s := range listedSessions(t, n) {
		if s.SessionID == id {
			count++
		}
	}
	if count != 1 {
		t.Fatalf("live list has the conversation %d times", count)
	}
	ans := historyCall(t, n, map[string]any{"since": time.Now().Add(-90 * 24 * time.Hour).UTC().Format(time.RFC3339Nano)})
	count = 0
	for _, r := range ans.Rows {
		if r.Session.SessionID == id {
			count++
			if r.Source != historywire.SourceRuntime {
				t.Fatalf("the companion's row is kept: %+v", r)
			}
		}
	}
	if count != 1 {
		t.Fatalf("history has the conversation %d times", count)
	}
	raw, err := nodeCall(t, n, "session.items", map[string]any{"session_id": id, "limit": 10})
	if err != nil || !strings.Contains(string(raw), "companion page") {
		t.Fatalf("items go to the companion: %s %v", raw, err)
	}
}
