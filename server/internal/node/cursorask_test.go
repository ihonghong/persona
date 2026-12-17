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
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/screen"
)

func cursorApprovalScreen(t *testing.T) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("..", "screen", "testdata", "cursor-2026.12.04-shell-approval.txt"))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// A blocked Cursor pane with its approval box on screen is a permission card; answering it re-reads the screen,
// presses the option's key and counts once the box is gone.
func TestCursorApprovalCardAndAnswer(t *testing.T) {
	n, f, home := herdrNode(t)
	const pane = "w1:p1"
	agent := agentOf(cursorAgent, "", proto.StatusBlocked, pane, "w1:t1", "w1", home, "Git Status Report")
	seedAgents(t, n, f, agent)
	id := otherSession(host.Agent{Agent: cursorAgent, PaneID: pane})
	approval := cursorApprovalScreen(t)
	f.screenSteps(pane, func(c herdrCall) bool { return c.Method == "pane.send_keys" }, approval, "  → Add a follow-up\n")
	t.Cleanup(setCursorApprovalWaitForTest(2 * time.Second))

	// The hook said which command; the card carries it.
	cursorHook(t, n, pane, "beforeShellExecution", cursorPaneConv, &cursorHookExtra{Command: "git status"})
	cards := n.cursorApprovalCards(context.Background())
	if len(cards) != 1 {
		t.Fatalf("cards = %+v", cards)
	}
	ix := cards[0]
	if !strings.HasPrefix(ix.ID, cursorApprovalPrefix) || ix.SessionID != id || ix.Kind != proto.IxPermission ||
		ix.ToolName != "Bash" || ix.Summary != "git status" || ix.Reason != "Not in allowlist: git status" ||
		ix.AlwaysLabel == "" || ix.Agent != cursorAgent {
		t.Fatalf("card = %+v", ix)
	}
	var input map[string]string
	if json.Unmarshal(ix.ToolInput, &input) != nil || input["command"] != "git status" {
		t.Fatalf("input = %s", ix.ToolInput)
	}
	if again := n.cursorApprovalCards(context.Background()); len(again) != 1 || again[0].ID != ix.ID || !again[0].CreatedAt.Equal(ix.CreatedAt) {
		t.Fatalf("the same box is the same card: %+v", again)
	}

	// An answer pinned to another occurrence presses nothing.
	allow := true
	if err := n.cursorAnswer(context.Background(), id, ix.ID, ix.CreatedAt.Add(time.Second), proto.Resolution{Allow: &allow}); refusalCode(err) != screen.PromptChanged {
		t.Fatalf("stale occurrence: %v", err)
	}
	if got := f.trace("pane.send_keys"); len(got) != 0 {
		t.Fatalf("pressed %v for a stale answer", got)
	}

	if _, err := request(t, n, "codex.answer", map[string]any{"session_id": id, "id": ix.ID, "created_at": ix.CreatedAt,
		"resolution": proto.Resolution{Allow: &allow}}); err != nil {
		t.Fatalf("answer: %v", err)
	}
	assertTrace(t, f.trace("pane.send_keys"), []string{sendKeys(pane, "y")})

	// The box is gone: another answer to it presses nothing.
	if err := n.cursorAnswer(context.Background(), id, ix.ID, time.Time{}, proto.Resolution{Allow: &allow}); refusalCode(err) != screen.PromptChanged {
		t.Fatalf("answer after the box went: %v", err)
	}
	if got := f.trace("pane.send_keys"); len(got) != 1 {
		t.Fatalf("pressed again: %v", got)
	}
}

// Always picks the allowlist option (tab); a decline picks skip (n). A screen with no box lists no card.
func TestCursorApprovalKeys(t *testing.T) {
	for _, tc := range []struct {
		name   string
		allow  bool
		always bool
		key    string
	}{{"always", true, true, "tab"}, {"deny", false, false, "n"}} {
		t.Run(tc.name, func(t *testing.T) {
			n, f, home := herdrNode(t)
			const pane = "w1:p1"
			seedAgents(t, n, f, agentOf(cursorAgent, "", proto.StatusBlocked, pane, "w1:t1", "w1", home, "T"))
			id := otherSession(host.Agent{Agent: cursorAgent, PaneID: pane})
			f.screenSteps(pane, func(c herdrCall) bool { return c.Method == "pane.send_keys" }, cursorApprovalScreen(t), "  → Add a follow-up\n")
			cards := n.cursorApprovalCards(context.Background())
			if len(cards) != 1 {
				t.Fatalf("cards = %+v", cards)
			}
			allow := tc.allow
			if err := n.cursorAnswer(context.Background(), id, cards[0].ID, cards[0].CreatedAt, proto.Resolution{Allow: &allow, Always: tc.always}); err != nil {
				t.Fatal(err)
			}
			assertTrace(t, f.trace("pane.send_keys"), []string{sendKeys(pane, tc.key)})
			if cards := n.cursorApprovalCards(context.Background()); len(cards) != 0 {
				t.Fatalf("cards after the answer: %+v", cards)
			}
		})
	}
}
