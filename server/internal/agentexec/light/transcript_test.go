package light

import (
	"strings"
	"testing"
	"time"
)

func TestLineItemsMapsMessageAndTool(t *testing.T) {
	fallback := time.Date(2026, 11, 9, 12, 0, 0, 0, time.UTC)
	line := []byte(`{"type":"message","message":{"role":"assistant","content":[{"type":"text","text":"hello"},` +
		`{"type":"toolCall","id":"call-1","name":"bash","arguments":{"command":"ls"}}]}}`)
	items := LineItems(line, 3, fallback)
	if len(items) != 2 {
		t.Fatalf("want 2 items, got %d: %+v", len(items), items)
	}
	if items[0].Role != "assistant" || items[0].Kind != "text" || items[0].Text != "hello" {
		t.Fatalf("text item wrong: %+v", items[0])
	}
	if items[0].ID != "3#0" || items[0].Seq != 3 {
		t.Fatalf("id/seq wrong: %+v", items[0])
	}
	tool := items[1]
	if tool.Kind != "tool_use" || tool.ToolName != "Bash" || tool.ToolUseID != "call-1" {
		t.Fatalf("tool item wrong: %+v", tool)
	}
	if !strings.Contains(string(tool.ToolInput), `"command":"ls"`) {
		t.Fatalf("tool input not preserved: %s", tool.ToolInput)
	}
}

func TestLineItemsTimestampForms(t *testing.T) {
	fallback := time.Date(2026, 11, 9, 12, 0, 0, 0, time.UTC)
	cases := []struct {
		raw  string
		want string
	}{
		{`1762704000000`, "2025-11-09T16:00:00Z"}, // millis
		{`1762704000`, "2025-11-09T16:00:00Z"},    // seconds
		{`"1762704000"`, "2025-11-09T16:00:00Z"},  // numeric string seconds
		{`"2026-11-09T12:00:00Z"`, "2026-11-09T12:00:00Z"},
		{`null`, fallback.Format(time.RFC3339)},
	}
	for _, c := range cases {
		got := Timestamp([]byte(c.raw), fallback)
		if got.Format(time.RFC3339) != c.want {
			t.Errorf("Timestamp(%s) = %s, want %s", c.raw, got.Format(time.RFC3339), c.want)
		}
	}
}

func TestToolNameTable(t *testing.T) {
	if ToolName("execute_command") != "Bash" || ToolName("read_file") != "Read" {
		t.Fatal("tool aliases not mapped")
	}
	if ToolName("my_custom_tool") != "my_custom_tool" {
		t.Fatal("unknown tool should pass through")
	}
}

func TestResumePathGuard(t *testing.T) {
	home := t.TempDir()
	root := AgentDir(home) + "/sessions"
	good := root + "/-w/x_uuid.jsonl"
	if !ResumePath(home, good) {
		t.Fatal("expected a session file under the sessions root to be allowed")
	}
	if ResumePath(home, root+"/-w/x'quote.jsonl") {
		t.Fatal("apostrophe paths must be refused")
	}
	if ResumePath(home, root+"/-w/x.txt") {
		t.Fatal("non-jsonl must be refused")
	}
	if ResumePath(home, home+"/other/x.jsonl") {
		t.Fatal("files outside the sessions root must be refused")
	}
}

func TestBuildResumeParamsTyped(t *testing.T) {
	if got := BuildResumeParams("id", "", ResumeSend{}); got != nil {
		t.Fatalf("empty prompt without extras should be nil: %s", got)
	}
	got := BuildResumeParams("id", "go", ResumeSend{ClientMsgID: "m-1"})
	s := string(got)
	for _, want := range []string{`"session_id":"id"`, `"text":"go"`, `"client_msg_id":"m-1"`} {
		if !strings.Contains(s, want) {
			t.Fatalf("payload %s missing %s", s, want)
		}
	}
}
