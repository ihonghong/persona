package node

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/nodeclient"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/sessionhistory/historywire"
)

const (
	cursorPaneConv  = "d347d7ba-2fc0-455e-b4b4-cc1af2b96f96"
	cursorPaneOther = "6c2b8c00-1111-4111-8111-111111111111"
	cursorPaneCwd   = "/work/stargaze"
	cursorPane      = "w5:p1"
)

func cursorToolLine(name string, input map[string]any) string {
	b, _ := json.Marshal(map[string]any{"role": "assistant", "message": map[string]any{"content": []any{
		map[string]any{"type": "tool_use", "name": name, "input": input}}}})
	return string(b)
}

const cursorTurnEnded = `{"type":"turn_ended","status":"success"}`

// writeCursorPaneChat lays out a conversation as cursor-agent does for cwd: chats/<md5(cwd)>/<uuid>/meta.json and
// projects/<slug>/agent-transcripts/<uuid>/<uuid>.jsonl. It returns the transcript.
func writeCursorPaneChat(t *testing.T, root, cwd, native, title string, created time.Time, lines ...string) string {
	t.Helper()
	chat := filepath.Join(cursorWorkspaceDir(root, cwd), native)
	if err := os.MkdirAll(chat, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(chat, "store.db"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	meta, _ := json.Marshal(map[string]any{"schemaVersion": 1, "createdAtMs": created.UnixMilli(), "hasConversation": true,
		"title": title, "cwd": cwd})
	if err := os.WriteFile(filepath.Join(chat, "meta.json"), meta, 0o600); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(root, "projects", "work-stargaze", "agent-transcripts", native)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, native+".jsonl")
	if err := os.WriteFile(path, []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

type cursorHookExtra struct {
	TranscriptPath *string `json:"transcript_path"`
	Command        string  `json:"command,omitempty"`
	Status         string  `json:"status,omitempty"`
}

func cursorHook(t *testing.T, n *Node, pane, event, conv string, extra *cursorHookExtra) {
	t.Helper()
	in := struct {
		Conversation string `json:"conversation_id"`
		Session      string `json:"session_id"`
		Event        string `json:"hook_event_name"`
		*cursorHookExtra
	}{conv, conv, event, extra}
	b, _ := json.Marshal(in)
	body, ok := nodeclient.CursorReportJSON(event, b)
	if !ok {
		t.Fatalf("not a report: %s", b)
	}
	if res := n.cursorHookKind(sockRequest{Kind: nodeclient.CursorHookKind, Input: body, Pane: pane}); res["ok"] != true {
		t.Fatalf("report refused: %v", res)
	}
}

func cursorPaneAgent(status, title string) (string, host.Agent) {
	a := host.Agent{Agent: cursorAgent, PaneID: cursorPane, AgentStatus: status, Cwd: cursorPaneCwd, Title: title}
	return otherSession(a), a
}

func paneItems(t *testing.T, n *Node, id string, a host.Agent) map[string]any {
	t.Helper()
	res, err, handled := n.cursorPaneCall(context.Background(), "session.items", id, a, json.RawMessage(`{"limit":50}`))
	if err != nil || !handled {
		t.Fatalf("items: %v %v", err, handled)
	}
	return res.(map[string]any)
}

// The hooks link the pane to its conversation: its items are the transcript's, text and tool steps, whether or not
// Cursor's history is switched on; the conversation's own row is left out of the list and the history.
func TestCursorPaneReadsTheHookedConversation(t *testing.T) {
	n, home := testNode(t)
	t.Setenv("PERSONA_CURSOR_HOME", "")
	root := filepath.Join(home, ".cursor")
	path := writeCursorPaneChat(t, root, cursorPaneCwd, cursorPaneConv, "Git Status Report", time.Now(),
		cursorLine("user", "<user_query>\nrun git status\n</user_query>"),
		cursorToolLine("Shell", map[string]any{"command": "git status", "working_directory": cursorPaneCwd}),
		cursorLine("assistant", "clean tree"), cursorTurnEnded)
	id, a := cursorPaneAgent(proto.StatusIdle, "Git Status Report")

	page := paneItems(t, n, id, a)
	if items := page["items"].([]proto.Item); len(items) != 1 || items[0].Kind != "notice" || !strings.HasPrefix(page["history"].(string), "cursor-pane:") {
		t.Fatalf("an unlinked pane (started by the person, no hooks) reads as a notice: %+v", page)
	}

	cursorHook(t, n, cursorPane, "sessionStart", cursorPaneConv, &cursorHookExtra{})
	native, got, ok := n.cursorPaneLink(id, a)
	if !ok || native != cursorPaneConv || got != path {
		t.Fatalf("link = %q %q %v, want the transcript found by its id", native, got, ok)
	}
	items := paneItems(t, n, id, a)["items"].([]proto.Item)
	if len(items) != 3 || items[0].Text != "run git status" || items[1].Kind != "tool_use" || items[1].ToolName != "Shell" ||
		!strings.Contains(string(items[1].ToolInput), "git status") || items[2].Text != "clean tree" {
		t.Fatalf("items: %+v", items)
	}

	// The list: the pane's row is the conversation's, its stored row is not listed again, nor in the history.
	n.setCursorHistory(true)
	s := proto.Session{SessionID: id}
	seen, linked := map[string]bool{}, map[string]string{}
	n.decorateCursorPane(&s, id, a, seen, linked)
	n.cursorPanes.setLinked(linked)
	if !seen[cursorIDPrefix+cursorPaneConv] || s.Rev == 0 || s.LastText != "clean tree" || s.UpdatedAt.IsZero() {
		t.Fatalf("row %+v seen %v", s, seen)
	}
	for _, r := range n.cursorOfflineRows(seen) {
		if r.SessionID == cursorIDPrefix+cursorPaneConv {
			t.Fatal("the pane's conversation is listed twice")
		}
	}
	q, _ := historywire.Parse(time.Now().Add(-24*time.Hour).Format(time.RFC3339Nano), "", "", 0, time.Now())
	for _, it := range n.cursorHistory(q, false, nil) {
		if it.V.Session.SessionID == cursorIDPrefix+cursorPaneConv {
			t.Fatal("the pane's conversation is in the history twice")
		}
	}

	// The switch off: the pane still reads its conversation (Persona shows that pane).
	n.setCursorHistory(false)
	if items := paneItems(t, n, id, a)["items"].([]proto.Item); len(items) != 3 {
		t.Fatalf("with the history switch off: %+v", items)
	}

	// /new in the pane: the next sessionStart moves the link.
	writeCursorPaneChat(t, root, cursorPaneCwd, cursorPaneOther, "Another", time.Now(), cursorLine("user", "<user_query>\nnext\n</user_query>"))
	cursorHook(t, n, cursorPane, "sessionStart", cursorPaneOther, nil)
	if native, _, _ := n.cursorPaneLink(id, a); native != cursorPaneOther {
		t.Fatalf("after /new: %q", native)
	}
	// A subagent's tool events do not move it.
	cursorHook(t, n, cursorPane, "beforeShellExecution", cursorPaneConv, &cursorHookExtra{Command: "ls"})
	if native, _, _ := n.cursorPaneLink(id, a); native != cursorPaneOther {
		t.Fatalf("a tool event of another conversation moved the link: %q", native)
	}
}

// A report from before Persona started Cursor again in the pane is an earlier Cursor's.
func TestCursorPaneIgnoresReportsFromBeforeTheLaunch(t *testing.T) {
	n, home := testNode(t)
	t.Setenv("PERSONA_CURSOR_HOME", "")
	writeCursorPaneChat(t, filepath.Join(home, ".cursor"), cursorPaneCwd, cursorPaneConv, "Old", time.Now(), cursorLine("user", "x"))
	cursorHook(t, n, cursorPane, "sessionStart", cursorPaneConv, nil)
	n.noteCursorLaunch(cursorPane, cursorPaneCwd, time.Now().Add(time.Second))
	id, a := cursorPaneAgent(proto.StatusIdle, "Something else")
	if native, _, ok := n.cursorPaneLink(id, a); ok {
		t.Fatalf("linked to the earlier Cursor's conversation %q", native)
	}
}

// Without hooks, a pane Persona started is linked only when exactly one conversation was created in its working
// directory after the start with the pane's title.
func TestCursorPaneGuessMustBeUnique(t *testing.T) {
	n, home := testNode(t)
	t.Setenv("PERSONA_CURSOR_HOME", "")
	root := filepath.Join(home, ".cursor")
	launched := time.Now().Add(-time.Minute)
	n.noteCursorLaunch(cursorPane, cursorPaneCwd, launched)
	// One from before the start with the same title, one after with another title: neither fits.
	writeCursorPaneChat(t, root, cursorPaneCwd, cursorPaneOther, "Go Superagent Review", launched.Add(-time.Hour), cursorLine("user", "old"))
	id, a := cursorPaneAgent(proto.StatusIdle, "Go Superagent Review")
	path := writeCursorPaneChat(t, root, cursorPaneCwd, cursorPaneConv, "Project Review Assistant", launched.Add(time.Second), cursorLine("user", "new"))
	if native, _, ok := n.cursorPaneLink(id, a); ok {
		t.Fatalf("guessed %q though no conversation fits", native)
	}

	// The pane's title now matches the new one: linked.
	n.cursorPanes.mu.Lock()
	delete(n.cursorPanes.guesses, cursorPane)
	n.cursorPanes.mu.Unlock()
	_, a = cursorPaneAgent(proto.StatusIdle, "Project Review Assistant")
	if native, got, ok := n.cursorPaneLink(id, a); !ok || native != cursorPaneConv || got != path {
		t.Fatalf("guess = %q %q %v", native, got, ok)
	}

	// A second fitting conversation makes it ambiguous: none.
	const third = "77777777-7777-4777-8777-777777777777"
	writeCursorPaneChat(t, root, cursorPaneCwd, third, "Project Review Assistant", launched.Add(2*time.Second), cursorLine("user", "twin"))
	n.cursorPanes.mu.Lock()
	delete(n.cursorPanes.guesses, cursorPane)
	n.cursorPanes.mu.Unlock()
	if native, _, ok := n.cursorPaneLink(id, a); ok {
		t.Fatalf("guessed %q among two candidates", native)
	}

	// A Cursor the person started (no start recorded) is never guessed.
	other := host.Agent{Agent: cursorAgent, PaneID: "w9:p1", Cwd: cursorPaneCwd, Title: "Project Review Assistant"}
	if native, _, ok := n.cursorPaneLink(otherSession(other), other); ok {
		t.Fatalf("guessed %q for a pane Persona did not start", native)
	}
}

// The status follows the reported turn: working from the prompt to its end even when the screen reads idle, idle
// after a stop or once the transcript ends the turn, and a blocked screen with no turn running is old words on it.
func TestCursorPaneStatusFollowsTheTurn(t *testing.T) {
	n, home := testNode(t)
	t.Setenv("PERSONA_CURSOR_HOME", "")
	path := writeCursorPaneChat(t, filepath.Join(home, ".cursor"), cursorPaneCwd, cursorPaneConv, "T", time.Now(),
		cursorLine("user", "<user_query>\nq\n</user_query>"))
	id, idle := cursorPaneAgent(proto.StatusIdle, "T")
	_, blocked := cursorPaneAgent(proto.StatusBlocked, "T")
	now := time.Now()

	if got := n.cursorStatus(id, idle, now); got != proto.StatusIdle {
		t.Fatalf("no hooks, an unlinked pane: %s", got)
	}
	cursorHook(t, n, cursorPane, "sessionStart", cursorPaneConv, nil)
	if got := n.cursorStatus(id, blocked, time.Now()); got != proto.StatusIdle {
		t.Fatalf("blocked with no turn running: %s", got)
	}
	cursorHook(t, n, cursorPane, "beforeSubmitPrompt", cursorPaneConv, nil)
	if got := n.cursorStatus(id, idle, time.Now()); got != proto.StatusWorking {
		t.Fatalf("a turn runs: %s", got)
	}
	if got := n.cursorStatus(id, blocked, time.Now()); got != proto.StatusBlocked {
		t.Fatalf("an approval within the turn: %s", got)
	}
	// The transcript ends the turn (an aborted turn has no stop): idle.
	f, _ := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0)
	_, _ = f.WriteString(cursorTurnEnded + "\n")
	_ = f.Close()
	later := time.Now().Add(time.Second)
	_ = os.Chtimes(path, later, later)
	if got := n.cursorStatus(id, idle, time.Now()); got != proto.StatusIdle {
		t.Fatalf("after turn_ended: %s", got)
	}
	cursorHook(t, n, cursorPane, "beforeSubmitPrompt", cursorPaneConv, nil)
	cursorHook(t, n, cursorPane, "stop", cursorPaneConv, &cursorHookExtra{Status: "completed"})
	if got := n.cursorStatus(id, idle, time.Now()); got != proto.StatusIdle {
		t.Fatalf("after stop: %s", got)
	}
}

// Without hooks, a linked transcript written a moment ago that has not ended its turn reads as working.
func TestCursorPaneStatusFromTheTranscriptAlone(t *testing.T) {
	n, home := testNode(t)
	t.Setenv("PERSONA_CURSOR_HOME", "")
	n.noteCursorLaunch(cursorPane, cursorPaneCwd, time.Now().Add(-time.Minute))
	path := writeCursorPaneChat(t, filepath.Join(home, ".cursor"), cursorPaneCwd, cursorPaneConv, "T", time.Now(),
		cursorLine("user", "<user_query>\nq\n</user_query>"))
	id, idle := cursorPaneAgent(proto.StatusIdle, "T")
	if got := n.cursorStatus(id, idle, time.Now()); got != proto.StatusWorking {
		t.Fatalf("fresh unfinished transcript: %s", got)
	}
	f, _ := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0)
	_, _ = f.WriteString(cursorTurnEnded + "\n")
	_ = f.Close()
	if got := n.cursorStatus(id, idle, time.Now()); got != proto.StatusIdle {
		t.Fatalf("ended transcript: %s", got)
	}
}

// Reports with a transcript outside Cursor's directory keep the link but not the path.
func TestCursorHookKindRejectsForeignPaths(t *testing.T) {
	n, _ := testNode(t)
	t.Setenv("PERSONA_CURSOR_HOME", "")
	cursorHook(t, n, cursorPane, "beforeShellExecution", cursorPaneConv, &cursorHookExtra{TranscriptPath: new("/etc/" + cursorPaneConv + ".jsonl"), Command: "git status"})
	r, ok := n.cursorPanes.report(cursorPane)
	if !ok || r.Path() != "" || r.Command() != "git status" {
		t.Fatalf("report = %+v", r)
	}
	if got := n.cursorPaneCommand(cursorPane, time.Now()); got != "git status" {
		t.Fatalf("command = %q", got)
	}
	if res := n.cursorHookKind(sockRequest{Kind: nodeclient.CursorHookKind, Input: json.RawMessage(`{"event":"stop","conversation":"x"}`), Pane: cursorPane}); res["ok"] != false {
		t.Fatal("accepted a report without a conversation id")
	}
	if res := n.cursorHookKind(sockRequest{Kind: nodeclient.CursorHookKind, Input: json.RawMessage(`{"event":"stop","conversation":"` + cursorPaneConv + `"}`)}); res["ok"] != false {
		t.Fatal("accepted a report without a pane")
	}
}

// Recent stored rows read as idle, older ones offline.
func TestCursorRowIdleWhenRecent(t *testing.T) {
	now := time.Now()
	if r := cursorRowAt(cursorChat{ID: cursorIDPrefix + cursorPaneConv, Modified: now.Add(-71 * time.Hour)}, now); r.Status != proto.StatusIdle {
		t.Fatalf("71 hours: %s", r.Status)
	}
	if r := cursorRowAt(cursorChat{ID: cursorIDPrefix + cursorPaneConv, Modified: now.Add(-73 * time.Hour)}, now); r.Status != proto.StatusOffline {
		t.Fatalf("73 hours: %s", r.Status)
	}
}

// A live Cursor pane upgrades from its fallback id (cursor-<pane>) to its canonical single id (cursor-cli-<uuid>) once
// linked, aliases the fallback id so in-flight callers keep working, migrates persisted state, and never lists the
// conversation twice alongside cursorOfflineRows.
func TestCursorPaneSingleIDFromHookAndAlias(t *testing.T) {
	n, home := testNode(t)
	t.Setenv("PERSONA_CURSOR_HOME", "")
	root := filepath.Join(home, ".cursor")
	writeCursorPaneChat(t, root, cursorPaneCwd, cursorPaneConv, "Git Status Report", time.Now(),
		cursorLine("user", "<user_query>\nrun git status\n</user_query>"),
		cursorLine("assistant", "clean tree"), cursorTurnEnded)
	n.setCursorHistory(true)

	fallback, a := cursorPaneAgent(proto.StatusIdle, "cursor-agent")
	n.state.put(fallback, sessionState{Pane: cursorPane, Launcher: cursorAgent, Cwd: cursorPaneCwd, StartedAt: time.Now().UTC()})
	n.setAgents([]host.Agent{a})
	if _, ok := n.agent(fallback); !ok {
		t.Fatalf("unlinked pane not listed under fallback id %q", fallback)
	}

	// Hook names the conversation: the pane upgrades to cursor-cli-<uuid>, aliases cursor-w5-p1, and migrates state.
	cursorHook(t, n, cursorPane, "sessionStart", cursorPaneConv, nil)
	n.setAgents([]host.Agent{a})
	want := cursorIDPrefix + cursorPaneConv
	if _, ok := n.agent(want); !ok {
		t.Fatalf("linked pane not listed under canonical id %q", want)
	}
	if _, ok := n.agent(fallback); ok {
		t.Fatalf("fallback id %q still present after upgrade to %q", fallback, want)
	}
	if got := n.resolveAlias(fallback); got != want {
		t.Fatalf("resolveAlias(%q) = %q, want %q", fallback, got, want)
	}
	if st, ok := n.state.get(want); !ok || st.Pane != cursorPane {
		t.Fatalf("state not migrated to %q: %+v %v", want, st, ok)
	}
	if n.cursorStored("session.send", want) {
		t.Fatalf("cursorStored must yield to the live pane for %q", want)
	}

	// sessionList contains only the single live row (no duplicate offline row, no fallback row).
	rows := n.sessionList(context.Background(), false)
	var cursorRows []proto.Session
	for _, r := range rows {
		if r.Agent == cursorAgent {
			cursorRows = append(cursorRows, r)
		}
	}
	if len(cursorRows) != 1 || cursorRows[0].SessionID != want || cursorRows[0].PaneID != cursorPane ||
		cursorRows[0].Capabilities == nil || !cursorRows[0].Capabilities.Send {
		t.Fatalf("expected single live cursor row %q, got %+v", want, cursorRows)
	}

	// /new switches the pane to another conversation; only the Pane moves, not TaskID/Model/Launcher metadata.
	n.state.update(want, func(v *sessionState) bool {
		v.TaskID, v.Model = "task-123", "gpt-5"
		return true
	})
	writeCursorPaneChat(t, root, cursorPaneCwd, cursorPaneOther, "Next", time.Now(),
		cursorLine("user", "<user_query>\nnext\n</user_query>"), cursorTurnEnded)
	cursorHook(t, n, cursorPane, "sessionStart", cursorPaneOther, nil)
	n.setAgents([]host.Agent{a})
	nextID := cursorIDPrefix + cursorPaneOther
	if _, ok := n.agent(nextID); !ok {
		t.Fatalf("pane did not move to %q after /new", nextID)
	}
	if _, ok := n.agent(want); ok {
		t.Fatalf("old conversation %q still live after /new", want)
	}
	if st, ok := n.state.get(nextID); !ok || st.Pane != cursorPane || st.TaskID != "" || st.Model != "" || st.Launcher != "" {
		t.Fatalf("new conversation %q after /new should only carry Pane, got %+v %v", nextID, st, ok)
	}
	if st, ok := n.state.get(want); !ok || st.Pane != "" || st.TaskID != "task-123" || st.Model != "gpt-5" {
		t.Fatalf("old conversation %q should keep its metadata with Pane cleared, got %+v %v", want, st, ok)
	}
}

// Without hooks or Persona launch state (manual start or node restart), the foreground process's open Cursor files
// identify the pane directly as cursor-cli-<uuid>.
func TestCursorPaneSingleIDFromOpenFiles(t *testing.T) {
	n, home := testNode(t)
	t.Setenv("PERSONA_CURSOR_HOME", "")
	root := filepath.Join(home, ".cursor")
	writeCursorPaneChat(t, root, cursorPaneCwd, cursorPaneConv, "Manual Chat", time.Now(),
		cursorLine("user", "<user_query>\nhi\n</user_query>"), cursorTurnEnded)

	storeDB := filepath.Join(cursorWorkspaceDir(root, cursorPaneCwd), cursorPaneConv, "store.db")
	// The open-files probe runs in the node pane wire, which reads the node
	// cursorOpenFiles alias (a value copy), so override that node var directly.
	origOpenFiles := cursorOpenFiles
	t.Cleanup(func() { cursorOpenFiles = origOpenFiles })
	cursorOpenFiles = func(_ context.Context, pid int) ([]string, bool) {
		switch pid {
		case 4242:
			return []string{"/dev/pts/1", storeDB + " (deleted)"}, true
		case 4243:
			otherDB := filepath.Join(cursorWorkspaceDir(root, cursorPaneCwd), cursorPaneOther, "store.db")
			return []string{storeDB, otherDB}, true // ambiguous: two conversations
		default:
			return nil, false
		}
	}

	_, a := cursorPaneAgent(proto.StatusIdle, "cursor-agent")
	a.ForegroundPID = 4242
	n.setAgents([]host.Agent{a})
	want := cursorIDPrefix + cursorPaneConv
	if _, ok := n.agent(want); !ok {
		t.Fatalf("process open-file probe did not list pane as %q", want)
	}

	// Ambiguous open files (two distinct UUIDs) fall back to cursor-<pane>.
	b := host.Agent{Agent: cursorAgent, PaneID: "w9:p1", AgentStatus: proto.StatusIdle, Cwd: cursorPaneCwd, ForegroundPID: 4243}
	n.setAgents([]host.Agent{b})
	if _, ok := n.agent(otherSession(b)); !ok {
		t.Fatalf("ambiguous open-file probe did not fall back to %q", otherSession(b))
	}
}

// After a node restart, a persisted pane binding in n.panes restores cursor-cli-<uuid> before any new hook fires,
// while a fresh Persona launch on that pane ignores any stale binding.
func TestCursorPaneSingleIDRestoresFromPersistedBinding(t *testing.T) {
	n, home := testNode(t)
	t.Setenv("PERSONA_CURSOR_HOME", "")
	writeCursorPaneChat(t, filepath.Join(home, ".cursor"), cursorPaneCwd, cursorPaneConv, "Restored", time.Now().Add(-time.Minute),
		cursorLine("user", "<user_query>\nhi\n</user_query>"), cursorTurnEnded)

	want := cursorIDPrefix + cursorPaneConv
	n.bindPane(cursorPane, want)

	fallback, a := cursorPaneAgent(proto.StatusIdle, "Restored")
	n.setAgents([]host.Agent{a})
	if _, ok := n.agent(want); !ok {
		t.Fatalf("persisted binding did not restore pane as %q", want)
	}

	// A fresh Persona launch in the same pane must not reuse the stale binding.
	n.noteCursorLaunch(cursorPane, cursorPaneCwd, time.Now())
	n.setAgents([]host.Agent{a})
	if _, ok := n.agent(fallback); !ok {
		t.Fatalf("fresh launch reused stale persisted binding instead of fallback %q", fallback)
	}
}

// A manually started Cursor pane (no prior Persona start record) persists its pane binding when linked by a hook,
// so a fresh Node instance after restart still lists the idle conversation as a single row without marking it
// StartedByPersona.
func TestCursorPaneManualHookPersistsAcrossRestart(t *testing.T) {
	n1, home := testNode(t)
	t.Setenv("PERSONA_CURSOR_HOME", "")
	root := filepath.Join(home, ".cursor")
	writeCursorPaneChat(t, root, cursorPaneCwd, cursorPaneConv, "Manual Restart", time.Now().Add(-time.Minute),
		cursorLine("user", "<user_query>\nhello\n</user_query>"),
		cursorLine("assistant", "world"), cursorTurnEnded)
	n1.setCursorHistory(true)

	// Capture every persisted session state write as the hub would store it.
	saved := map[string]sessionState{}
	n1.state.persist = func(id string, v sessionState) { saved[id] = v }

	_, a := cursorPaneAgent(proto.StatusIdle, "cursor-agent")
	n1.setAgents([]host.Agent{a})
	cursorHook(t, n1, cursorPane, "sessionStart", cursorPaneConv, nil)
	n1.setAgents([]host.Agent{a})

	want := cursorIDPrefix + cursorPaneConv
	if st, ok := saved[want]; !ok || st.Pane != cursorPane || st.Launcher != "" {
		t.Fatalf("manual hook link did not persist pane-only state for %q: %+v %v", want, st, ok)
	}
	if n1.startedByPersona(&proto.Session{SessionID: want}) {
		t.Fatalf("manual cursor session %q was wrongly marked StartedByPersona", want)
	}

	// Simulate a node restart: brand-new Node with empty cursorPanes.reports and no open-file probe (ForegroundPID 0),
	// restoring n.state and n.panes the same way fetchState does.
	n2, _ := testNode(t)
	n2.home = home
	n2.state.merge(saved)
	n2.panes = map[string]string{}
	for pane, id := range n2.state.panes() {
		n2.panes[pane] = id
	}
	n2.setCursorHistory(true)
	n2.setAgents([]host.Agent{a})

	rows := n2.sessionList(context.Background(), false)
	var cursorRows []proto.Session
	for _, r := range rows {
		if r.Agent == cursorAgent {
			cursorRows = append(cursorRows, r)
		}
	}
	if len(cursorRows) != 1 || cursorRows[0].SessionID != want || cursorRows[0].PaneID != cursorPane {
		t.Fatalf("after restart, want single live row %q, got %+v", want, cursorRows)
	}
	if n2.startedByPersona(&cursorRows[0]) {
		t.Fatalf("after restart, manual cursor session %q was wrongly marked StartedByPersona", want)
	}
}

// A client or task still addressing the pre-upgrade fallback id (cursor-<pane>) after the pane upgrades to
// cursor-cli-<uuid> continues to reach the live pane for session.items, session.info, and session.send.
func TestCursorPaneFallbackAliasRoutesRPCs(t *testing.T) {
	n, f, home := herdrNode(t)
	t.Setenv("PERSONA_CURSOR_HOME", "")
	root := filepath.Join(home, ".cursor")
	writeCursorPaneChat(t, root, cursorPaneCwd, cursorPaneConv, "Continue Chat", time.Now(),
		cursorLine("user", "<user_query>\nfirst\n</user_query>"),
		cursorLine("assistant", "done"), cursorTurnEnded)
	n.setCursorHistory(true)

	f.reply("agent.prompt", map[string]any{"ok": true})

	fallback, a := cursorPaneAgent(proto.StatusIdle, "cursor-agent")
	n.setAgents([]host.Agent{a})
	cursorHook(t, n, cursorPane, "sessionStart", cursorPaneConv, nil)
	n.setAgents([]host.Agent{a})

	// session.items using the old fallback id returns the linked transcript.
	itemsRaw, err := nodeCall(t, n, "session.items", map[string]any{"session_id": fallback, "limit": 50})
	if err != nil {
		t.Fatalf("session.items via fallback %q: %v", fallback, err)
	}
	var itemsRes struct {
		Items []proto.Item `json:"items"`
	}
	if err := json.Unmarshal(itemsRaw, &itemsRes); err != nil || len(itemsRes.Items) != 2 || itemsRes.Items[1].Text != "done" {
		t.Fatalf("session.items via fallback = %s (%v)", itemsRaw, err)
	}

	// session.info using the old fallback id resolves to the canonical native conversation.
	infoRaw, err := nodeCall(t, n, "session.info", map[string]any{"session_id": fallback})
	if err != nil {
		t.Fatalf("session.info via fallback %q: %v", fallback, err)
	}
	var infoRes struct {
		SessionID       string `json:"session_id"`
		NativeSessionID string `json:"native_session_id"`
	}
	if err := json.Unmarshal(infoRaw, &infoRes); err != nil || infoRes.SessionID != cursorIDPrefix+cursorPaneConv || infoRes.NativeSessionID != cursorPaneConv {
		t.Fatalf("session.info via fallback = %s (%v)", infoRaw, err)
	}

	// session.send using the old fallback id drives the live herdr pane (not refused as read-only).
	if _, err := nodeCall(t, n, "session.send", map[string]any{"session_id": fallback, "text": "follow up"}); err != nil {
		t.Fatalf("session.send via fallback %q: %v", fallback, err)
	}
	prompts := f.trace("agent.prompt")
	if len(prompts) != 1 || !strings.Contains(prompts[0], cursorPane) {
		t.Fatalf("agent.prompt calls = %v", prompts)
	}
}

// A pane Persona started before a node restart (its start record still under the pane's placeholder id) keeps
// being Persona's once the fresh node links it to cursor-cli-<uuid>: the record moves with the pane instead of
// being replaced by a pane-only one, as the first link before a restart does (the upgrade from cursor-<pane> rows).
func TestCursorPanePersonaStartSurvivesRestartLink(t *testing.T) {
	n1, home := testNode(t)
	t.Setenv("PERSONA_CURSOR_HOME", "")
	writeCursorPaneChat(t, filepath.Join(home, ".cursor"), cursorPaneCwd, cursorPaneConv, "Started", time.Now().Add(-time.Minute),
		cursorLine("user", "<user_query>\nhi\n</user_query>"), cursorLine("assistant", "ok"), cursorTurnEnded)
	fallback, a := cursorPaneAgent(proto.StatusIdle, "Started")
	saved := map[string]sessionState{}
	n1.state.persist = func(id string, v sessionState) { saved[id] = v }
	n1.state.put(fallback, sessionState{Launcher: "cursor", Pane: cursorPane, Cwd: cursorPaneCwd})
	if !n1.startedByPersona(&proto.Session{SessionID: fallback}) {
		t.Fatalf("setup: %q should be Persona's", fallback)
	}

	n2, _ := testNode(t)
	n2.home = home
	n2.state.merge(saved)
	n2.state.persist = func(id string, v sessionState) { saved[id] = v }
	n2.panes = map[string]string{}
	for pane, id := range n2.state.panes() {
		n2.panes[pane] = id
	}
	n2.setCursorHistory(true)
	// The fresh node links the pane on its first listing (as the open-file probe does live), so it was never listed
	// under the placeholder in this process.
	cursorHook(t, n2, cursorPane, "sessionStart", cursorPaneConv, nil)
	n2.setAgents([]host.Agent{a})

	want := cursorIDPrefix + cursorPaneConv
	if _, ok := n2.agent(want); !ok {
		t.Fatalf("pane not listed as %q after restart", want)
	}
	if st := saved[want]; st.Launcher != "cursor" || st.Pane != cursorPane {
		t.Fatalf("start record did not move to %q: %+v", want, st)
	}
	if !n2.startedByPersona(&proto.Session{SessionID: want}) {
		t.Fatalf("Persona-started pane %q lost StartedByPersona across a node restart", want)
	}
}

// Turning Cursor CLI history off stops watches of read-only stored conversations, but keeps watches of live
// linked Cursor panes running even though linked panes also use cursor-cli-<uuid> session ids.
func TestCursorHistoryOffKeepsLinkedPaneWatch(t *testing.T) {
	n, hub := runtimeNode(t)
	t.Setenv("PERSONA_CURSOR_HOME", "")
	root := filepath.Join(n.home, ".cursor")
	panePath := writeCursorPaneChat(t, root, cursorPaneCwd, cursorPaneConv, "Live Pane", time.Now(),
		cursorLine("user", "<user_query>\nhi\n</user_query>"), cursorLine("assistant", "pane initial"))
	storedPath := writeCursorPaneChat(t, root, cursorPaneCwd, cursorPaneOther, "Stored Chat", time.Now(),
		cursorLine("user", "<user_query>\nold\n</user_query>"), cursorLine("assistant", "stored initial"))

	n.setCursorHistory(true)
	_, a := cursorPaneAgent(proto.StatusIdle, "Live Pane")
	cursorHook(t, n, cursorPane, "sessionStart", cursorPaneConv, nil)
	n.setAgents([]host.Agent{a})

	paneID := cursorIDPrefix + cursorPaneConv
	storedID := cursorIDPrefix + cursorPaneOther
	if _, ok := n.agent(paneID); !ok {
		t.Fatalf("linked pane not registered under %q", paneID)
	}

	t.Cleanup(setCursorWatchEveryForTest(20 * time.Millisecond))

	if err := hub.nodePeer.Call(t.Context(), "session.watch", map[string]any{"session_id": paneID}, nil); err != nil {
		t.Fatalf("watch pane: %v", err)
	}
	if err := hub.nodePeer.Call(t.Context(), "session.watch", map[string]any{"session_id": storedID}, nil); err != nil {
		t.Fatalf("watch stored: %v", err)
	}

	n.cursor.wmu.Lock()
	pw, pok := n.cursor.watches[paneID]
	sw, sok := n.cursor.watches[storedID]
	paneStored := pok && pw.stored
	storedFlag := sok && sw.stored
	n.cursor.wmu.Unlock()
	if !pok || paneStored {
		t.Fatalf("pane watch = (%v, stored=%v), want (true, stored=false)", pok, paneStored)
	}
	if !sok || !storedFlag {
		t.Fatalf("stored watch = (%v, stored=%v), want (true, stored=true)", sok, storedFlag)
	}

	n.setCursorHistory(false)

	n.cursor.wmu.Lock()
	_, paneStillWatched := n.cursor.watches[paneID]
	_, storedStillWatched := n.cursor.watches[storedID]
	n.cursor.wmu.Unlock()
	if !paneStillWatched {
		t.Fatalf("setCursorHistory(false) cancelled linked pane watch %q", paneID)
	}
	if storedStillWatched {
		t.Fatalf("setCursorHistory(false) kept stored history watch %q", storedID)
	}

	appendLine := func(path, text string) {
		f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = f.WriteString(cursorLine("assistant", text) + "\n")
		_ = f.Close()
	}
	appendLine(storedPath, "stored after history off")
	appendLine(panePath, "pane after history off")

	waitFor(t, "pane watch still pushes", func() bool {
		hub.mu.Lock()
		defer hub.mu.Unlock()
		for _, p := range hub.items {
			if strings.Contains(string(p), "pane after history off") {
				return true
			}
		}
		return false
	})

	hub.mu.Lock()
	defer hub.mu.Unlock()
	for _, p := range hub.items {
		if strings.Contains(string(p), "stored after history off") {
			t.Fatalf("stopped stored watch still pushed: %s", p)
		}
	}
}

func TestCursorWorkAgentResume(t *testing.T) {
	base := "cursor-agent --model gpt-5.3-codex --trust --force"
	if got := workAgentResume(cursorAgent, base, ""); got != base {
		t.Fatalf("empty id: got %q, want %q", got, base)
	}
	if got := workAgentResume(cursorAgent, base, "cursor-w5-p1"); got != base {
		t.Fatalf("placeholder id: got %q, want %q", got, base)
	}
	if got := workAgentResume(cursorAgent, base, cursorIDPrefix+cursorPaneConv); got != base+" --resume "+cursorPaneConv {
		t.Fatalf("canonical id: got %q, want %q", got, base+" --resume "+cursorPaneConv)
	}
	if got := workAgentResume(cursorAgent, base, strings.ToUpper(cursorPaneConv)); got != base+" --resume "+cursorPaneConv {
		t.Fatalf("raw uppercase uuid: got %q, want %q", got, base+" --resume "+cursorPaneConv)
	}
}

type cursorResumeReport struct {
	PaneID         string   `json:"pane_id"`
	Source         string   `json:"source"`
	Agent          string   `json:"agent"`
	AgentSessionID string   `json:"agent_session_id"`
	ResumeArgv     []string `json:"resume_argv"`
}

func parseCursorResumeReport(t *testing.T, raw string) cursorResumeReport {
	t.Helper()
	var rep cursorResumeReport
	body := strings.TrimPrefix(raw, "pane.report_agent_session ")
	if err := json.Unmarshal([]byte(body), &rep); err != nil {
		t.Fatalf("unmarshal report %q: %v", raw, err)
	}
	return rep
}

// A Persona-started Cursor pane initially reports a placeholder resume command without --resume. Once the pane links
// to a native conversation (cursor-cli-<uuid>), the node updates n.launches and re-reports pane.report_agent_session
// with --resume <uuid> (keeping launcher, model, --trust and mode). Moving to another conversation (/new) updates it
// again to the new UUID.
func TestCursorHoldResumeUpdatesOnLinkAndSwitch(t *testing.T) {
	n, f, home := herdrNode(t)
	t.Setenv("PERSONA_CURSOR_HOME", "")
	root := filepath.Join(home, ".cursor")
	cwd := filepath.Join(home, "proj")
	if err := os.MkdirAll(cwd, 0o755); err != nil {
		t.Fatal(err)
	}
	writeCursorPaneChat(t, root, cwd, cursorPaneConv, "Initial Chat", time.Now(),
		cursorLine("user", "<user_query>\nhello\n</user_query>"), cursorTurnEnded)
	writeCursorPaneChat(t, root, cwd, cursorPaneOther, "Switched Chat", time.Now(),
		cursorLine("user", "<user_query>\nnext\n</user_query>"), cursorTurnEnded)

	const pane = "w1:p11"
	fallback := otherSession(host.Agent{Agent: cursorAgent, PaneID: pane})
	n.state.put(fallback, sessionState{
		Pane:      pane,
		Launcher:  cursorAgent,
		Cwd:       cwd,
		Model:     "gpt-5.3-codex",
		AppMode:   proto.ModeBypass,
		StartedAt: time.Now().UTC(),
	})

	// Initial holdResume registers the placeholder ID and reports without --resume.
	n.holdResume(t.Context(), n.hosts.Get(host.Herdr).(host.Launcher), pane, fallback, agentLaunch{
		Agent:    cursorAgent,
		Launcher: cursorAgent,
		Model:    "gpt-5.3-codex",
		Mode:     proto.ModeBypass,
	})
	waitFor(t, "initial placeholder cursor resume report", func() bool {
		return len(f.trace("pane.report_agent_session")) >= 1
	})
	first := parseCursorResumeReport(t, f.trace("pane.report_agent_session")[0])
	if first.PaneID != pane || first.Agent != cursorAgent || first.AgentSessionID != fallback {
		t.Fatalf("initial report metadata = %+v, want pane %s agent cursor id %s", first, pane, fallback)
	}
	if len(first.ResumeArgv) != 2 || strings.Contains(first.ResumeArgv[1], "--resume") {
		t.Fatalf("unlinked cursor resume must not include --resume: %+v", first.ResumeArgv)
	}

	a := host.Agent{
		Agent:       cursorAgent,
		PaneID:      pane,
		Cwd:         cwd,
		AgentStatus: proto.StatusIdle,
		Title:       "cursor-agent",
	}
	n.setAgents([]host.Agent{a})

	// Hook links the pane to cursor-cli-<cursorPaneConv>: n.launches updates and herdr gets --resume <uuid>.
	cursorHook(t, n, pane, "sessionStart", cursorPaneConv, nil)
	n.setAgents([]host.Agent{a})
	linkedID := cursorIDPrefix + cursorPaneConv
	waitFor(t, "linked cursor resume report", func() bool {
		return len(f.trace("pane.report_agent_session")) >= 2
	})
	n.mu.Lock()
	launchAfterLink := n.launches[pane]
	n.mu.Unlock()
	if launchAfterLink.ID != linkedID {
		t.Fatalf("n.launches[%q].ID = %q, want %q", pane, launchAfterLink.ID, linkedID)
	}
	second := parseCursorResumeReport(t, f.trace("pane.report_agent_session")[1])
	wantCmd1 := withHerdrAgent(resumeHerdrAgent(cursorAgent), "cursor-agent --model gpt-5.3-codex --trust --force --resume "+cursorPaneConv)
	wantArgv1 := inAgentEnv(n.dir, wantCmd1, dquote)
	if second.PaneID != pane || second.Agent != cursorAgent || second.AgentSessionID != linkedID ||
		len(second.ResumeArgv) != 2 || second.ResumeArgv[0] != "eval" || second.ResumeArgv[1] != wantArgv1 {
		t.Fatalf("linked resume report:\ngot:  %+v\nwant: %s", second, wantArgv1)
	}

	// Switching conversation (/new) updates n.launches and reports --resume <cursorPaneOther>.
	cursorHook(t, n, pane, "sessionStart", cursorPaneOther, nil)
	n.setAgents([]host.Agent{a})
	switchedID := cursorIDPrefix + cursorPaneOther
	waitFor(t, "switched cursor resume report", func() bool {
		return len(f.trace("pane.report_agent_session")) >= 3
	})
	n.mu.Lock()
	launchAfterSwitch := n.launches[pane]
	n.mu.Unlock()
	if launchAfterSwitch.ID != switchedID {
		t.Fatalf("n.launches[%q].ID after switch = %q, want %q", pane, launchAfterSwitch.ID, switchedID)
	}
	third := parseCursorResumeReport(t, f.trace("pane.report_agent_session")[2])
	wantCmd2 := withHerdrAgent(resumeHerdrAgent(cursorAgent), "cursor-agent --model gpt-5.3-codex --trust --force --resume "+cursorPaneOther)
	wantArgv2 := inAgentEnv(n.dir, wantCmd2, dquote)
	if third.AgentSessionID != switchedID || len(third.ResumeArgv) != 2 || third.ResumeArgv[1] != wantArgv2 {
		t.Fatalf("switched resume report:\ngot:  %+v\nwant: %s", third, wantArgv2)
	}
}

// After a node restart (n.launches empty), backfillResume reports --resume <uuid> (preserving model and mode) for a
// Persona-started Cursor pane, while leaving a manually started Cursor pane (no persisted Launcher) untouched.
func TestCursorBackfillResumeAfterRestart(t *testing.T) {
	n, f, home := herdrNode(t)
	t.Setenv("PERSONA_CURSOR_HOME", "")
	root := filepath.Join(home, ".cursor")
	cwd := filepath.Join(home, "proj")
	if err := os.MkdirAll(cwd, 0o755); err != nil {
		t.Fatal(err)
	}
	writeCursorPaneChat(t, root, cwd, cursorPaneConv, "Persona Started", time.Now(),
		cursorLine("user", "<user_query>\nhi\n</user_query>"), cursorTurnEnded)
	writeCursorPaneChat(t, root, cwd, cursorPaneOther, "Manual Started", time.Now(),
		cursorLine("user", "<user_query>\nmanual\n</user_query>"), cursorTurnEnded)

	const (
		personaPane = "w1:p21"
		manualPane  = "w1:p22"
	)
	personaID := cursorIDPrefix + cursorPaneConv
	manualID := cursorIDPrefix + cursorPaneOther

	n.state.put(personaID, sessionState{
		Pane:      personaPane,
		Launcher:  cursorAgent,
		Cwd:       cwd,
		Model:     "gpt-5.3-codex",
		AppMode:   proto.ModeBypass,
		StartedAt: time.Now().UTC(),
	})
	// Manual pane has no Launcher in state (only Pane binding).
	n.state.put(manualID, sessionState{
		Pane:      manualPane,
		Cwd:       cwd,
		StartedAt: time.Now().UTC(),
	})

	cursorHook(t, n, personaPane, "sessionStart", cursorPaneConv, nil)
	cursorHook(t, n, manualPane, "sessionStart", cursorPaneOther, nil)

	f.reply("session.snapshot", snapshot(nil, nil, []any{
		agentOf(cursorAgent, "", proto.StatusIdle, personaPane, "w1:t1", "w1", cwd, "cursor-agent"),
		agentOf(cursorAgent, "", proto.StatusIdle, manualPane, "w1:t1", "w1", cwd, "cursor-agent"),
	}, nil))
	listSessions(t, n)

	waitFor(t, "cursor backfill resume report", func() bool {
		return len(f.trace("pane.report_agent_session")) > 0
	})
	n.resumeWait.Wait()

	got := f.trace("pane.report_agent_session")
	if len(got) != 1 {
		t.Fatalf("backfill reports = %v, want 1 (Persona-started only)", got)
	}
	rep := parseCursorResumeReport(t, got[0])
	wantCmd := withHerdrAgent(resumeHerdrAgent(cursorAgent), "cursor-agent --model gpt-5.3-codex --trust --force --resume "+cursorPaneConv)
	wantArgv := inAgentEnv(n.dir, wantCmd, dquote)
	if rep.PaneID != personaPane || rep.Source != resumeSource || rep.Agent != cursorAgent || rep.AgentSessionID != personaID ||
		len(rep.ResumeArgv) != 2 || rep.ResumeArgv[0] != "eval" || rep.ResumeArgv[1] != wantArgv {
		t.Fatalf("backfill report:\ngot:  %+v\nwant: %s", rep, wantArgv)
	}
}
