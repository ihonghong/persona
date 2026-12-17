package hookreceipt

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/hooks/hookwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/wireids"
)

func TestScopedReport(t *testing.T) {
	t.Setenv("TMPDIR", t.TempDir())
	var q Queue
	in := hookwire.Input{SessionID: "parent", AgentID: "child", HookEventName: "PostToolUse", ToolName: "Write", ToolInput: hookwire.Payload(`{"file_path":"research.md","content":"## Findings\n42%"}`)}
	if q.Observe(in, nil, nil) != nil {
		t.Fatal("early delivery")
	}
	in.ToolName = "Edit"
	in.ToolInput = hookwire.Payload(`{"file_path":"research.md","old_string":"42%","new_string":"51%"}`)
	in.ToolResponse = hookwire.Payload(`{"originalFile":"## Findings\n42%"}`)
	q.Observe(in, nil, nil)
	in.HookEventName = "SubagentStop"
	in.SessionID = "other"
	if q.Observe(in, nil, nil) != nil {
		t.Fatal("cross-session delivery")
	}
	in.SessionID = "parent"
	if q.Observe(in, nil, nil) != nil {
		t.Fatal("stop must not restart the child")
	}
	in = hookwire.Input{SessionID: "parent", HookEventName: "PostToolUse", ToolName: "Agent", ToolResponse: hookwire.Payload(`{"agentId":"other"}`)}
	if q.Observe(in, nil, nil) != nil {
		t.Fatal("wrong child")
	}
	in.ToolResponse = hookwire.Payload(`{"agentId":"child","status":"completed"}`)
	in.SessionID = "other"
	if q.Observe(in, nil, nil) != nil {
		t.Fatal("wrong parent session")
	}
	in.SessionID = "parent"
	got := q.Observe(in, nil, nil).(result).Output
	var v struct{ Reports []document }
	if got.Event != in.HookEventName || json.Unmarshal([]byte(got.Text), &v) != nil || len(v.Reports) != 1 {
		t.Fatal(got)
	}
	d := v.Reports[0]
	b, err := os.ReadFile(d.File)
	if err != nil || filepath.Base(d.File) != "MANIFEST.json" || len(b) > 1024 || string(b) != string(d.Index) || !strings.Contains(string(b), "51%") {
		t.Fatal(err, string(b))
	}
	if q.Observe(in, nil, nil) != nil {
		t.Fatal("repeated delivery")
	}
}

func TestToolVolumeAndInTurn(t *testing.T) {
	var q Queue
	in := hookwire.Input{SessionID: "chat", HookEventName: "PostToolUse", ToolName: "Read", ToolUseID: "one", ToolInput: hookwire.Payload(`{"file_path":"notes.md"}`), ToolResponse: hookwire.Payload(`"` + strings.Repeat("x", (64<<10)-2) + `"`)}
	rows := []proto.Session{{SessionID: "chat", ContextTokens: 59, ContextWindow: 100}}
	if q.Observe(in, rows, nil) != nil || q.Observe(in, rows, nil) != nil {
		t.Fatal("threshold or duplicate")
	}
	rows[0].ContextTokens = 60
	in.ToolName, in.ToolUseID, in.ToolResponse = "Bash", "two", hookwire.Payload(`{}`)
	out := q.Observe(in, rows, result{contextText{Event: "PostToolUse", Text: "receipt"}})
	msg := out.(result).Output.Text
	for _, want := range []string{"receipt", "notes.md", "turn_output_bytes", "context_percent_at_least"} {
		if !strings.Contains(msg, want) {
			t.Fatal(msg)
		}
	}
	q.mark("chat", true)
	out, done := q.Attach(t.Context(), "chat", "Bash", out, func(string) bool { return true }, func(_ context.Context, _ string, p, r any) error {
		req := p.(assistantwire.InTurnQuery)
		if req.Used != len(msg)+2 {
			t.Fatal(req)
		}
		if req.Receipt == "" {
			*r.(*assistantwire.InTurnReply) = assistantwire.InTurnReply{Block: "update", Receipt: "ok"}
		}
		return nil
	})
	if done == nil || out.(result).Output.Text != msg+"\n\nupdate" {
		t.Fatal(out)
	}
	done()
	in.ToolUseID = "three"
	if q.Observe(in, rows, nil) != nil {
		t.Fatal("repeated warning")
	}
	q.Boundary("Stop", "chat", "", "", false)
	in.ToolResponse = hookwire.Payload(`"` + strings.Repeat("x", 65535) + `"`)
	if q.Observe(in, rows, nil) == nil {
		t.Fatal("missing new turn signal")
	}
}

func TestHistoricalBashReference(t *testing.T) {
	var q Queue
	in := hookwire.Input{SessionID: "chat", HookEventName: "PostToolUse", ToolName: "Bash", ToolUseID: "first", TranscriptPath: "history.jsonl", ToolResponse: hookwire.Payload(`"` + strings.Repeat("z", 12000) + `"`)}
	if q.Observe(in, nil, nil) != nil {
		t.Fatal("missing water level")
	}
	q.Boundary("Stop", "chat", "", "", false)
	in.ToolName = "Grep"
	rows := []proto.Session{{SessionID: "chat", ContextTokens: 60, ContextWindow: 100}}
	msg := q.Observe(in, rows, nil).(result).Output.Text
	if !strings.Contains(msg, "history.jsonl") || !strings.Contains(msg, "first") || !strings.Contains(msg, "sha256_prefix") || strings.Contains(msg, "zzzz") {
		t.Fatal(msg)
	}
	if q.Observe(in, nil, nil) != nil || q.Observe(in, rows, nil) != nil {
		t.Fatal("stale inventory reset the signal")
	}
	q.Boundary("SessionStart", "chat", "", "", false)
	if q.Observe(in, rows, nil) != nil {
		t.Fatal("stale handle after restart")
	}
}

func TestBackgroundReportParent(t *testing.T) {
	t.Setenv("TMPDIR", t.TempDir())
	var q Queue
	parent := hookwire.Input{SessionID: "session", HookEventName: "PostToolUse", ToolName: "Agent", ToolResponse: hookwire.Payload(`{"agentId":"worker","status":"async_launched"}`)}
	if q.Observe(parent, nil, nil) != nil {
		t.Fatal("early delivery")
	}
	child := hookwire.Input{SessionID: "session", AgentID: "worker", HookEventName: "PostToolUse", ToolName: "Write", ToolInput: hookwire.Payload(`{"file_path":"result.md","content":"## Result"}`)}
	q.Observe(child, nil, nil)
	child.HookEventName = "SubagentStop"
	if q.Observe(child, nil, nil) != nil {
		t.Fatal("restarted child")
	}
	q.Boundary("SessionStart", "session", "", "compact", false)
	parent.ToolName = "Grep"
	parent.AgentID = "sibling"
	if q.Observe(parent, nil, nil) != nil {
		t.Fatal("sibling received another report")
	}
	parent.AgentID = ""
	if !strings.Contains(q.Observe(parent, nil, nil).(result).Output.Text, "result.md") {
		t.Fatal("missing report")
	}
	if q.Observe(parent, nil, nil) != nil {
		t.Fatal("duplicate report")
	}
}

func TestFoldAtWatermark(t *testing.T) {
	var q Queue
	large := strings.Repeat("z", 70000)
	in := hookwire.Input{SessionID: "chat", HookEventName: "PostToolUse", ToolName: "Read", ToolInput: hookwire.Payload(`{"file_path":"notes.md","offset":5}`),
		ToolResponse: hookwire.Payload(`{"type":"text","file":{"filePath":"notes.md","startLine":5,"numLines":200,"totalLines":500,"content":"` + large + `"}}`)}
	rows := []proto.Session{{SessionID: "chat", ContextTokens: 59, ContextWindow: 100}}
	if got := q.Observe(in, rows, nil).(result).Output; len(got.Updated) != 0 {
		t.Fatal("early fold")
	}
	q.Boundary("Stop", "chat", "", "", false)
	rows[0].ContextTokens = 60
	out := q.Observe(in, rows, result{contextText{Event: "PostToolUse", Text: "receipt"}})
	q.mark("chat", true)
	out, done := q.Attach(t.Context(), "chat", "Read", out, func(string) bool { return true }, func(_ context.Context, _ string, p, r any) error {
		if p.(assistantwire.InTurnQuery).Receipt == "" {
			*r.(*assistantwire.InTurnReply) = assistantwire.InTurnReply{Block: "update", Receipt: "ok"}
		}
		return nil
	})
	if done == nil {
		t.Fatal("missing receipt callback")
	}
	done()
	got := out.(result).Output
	if !strings.Contains(got.Text, "receipt") || !strings.Contains(got.Text, "turn_output_bytes") || !strings.Contains(got.Text, "update") {
		t.Fatal(got.Text)
	}
	var read struct {
		File struct {
			Content               string
			StartLine, TotalLines int
		}
	}
	if len(got.Updated) > 4096 || json.Unmarshal(got.Updated, &read) != nil || read.File.StartLine != 5 || read.File.TotalLines != 500 || !strings.Contains(read.File.Content, "notes.md") || !strings.Contains(read.File.Content, "limit=100") {
		t.Fatal("bad read handle")
	}
	in.ToolInput = hookwire.Payload(`{"file_path":"notes.md","limit":100}`)
	if q.Observe(in, rows, nil) != nil {
		t.Fatal("bounded reread folded again")
	}
	in.ToolName = "Bash"
	in.TranscriptPath = "history.jsonl"
	in.ToolUseID = "command"
	path := filepath.Join(t.TempDir(), "output.txt")
	if err := os.WriteFile(path, []byte(large), 0600); err != nil {
		t.Fatal(err)
	}
	name, _ := json.Marshal(path)
	in.ToolResponse = hookwire.Payload(`{"stdout":"` + large + `","stderr":"warning","interrupted":false,"isImage":false,"persistedOutputPath":` + string(name) + `}`)
	got = q.Observe(in, rows, nil).(result).Output
	var bash struct{ Stdout, Stderr, PersistedOutputPath string }
	if len(got.Updated) > 4096 || json.Unmarshal(got.Updated, &bash) != nil || bash.Stderr != "warning" || bash.PersistedOutputPath != path || !strings.Contains(bash.Stdout, "output.txt") {
		t.Fatal("bad bash handle")
	}
	if b, err := os.ReadFile(bash.PersistedOutputPath); err != nil || string(b) != large {
		t.Fatal("lost output")
	}
	in.ToolUseID = "volatile"
	in.ToolResponse = hookwire.Payload(`{"stdout":"` + large + `","stderr":"","interrupted":false,"isImage":false}`)
	if q.Observe(in, rows, nil) != nil {
		t.Fatal("replaced volatile output")
	}
}

func TestChildReadDoesNotInheritParentWatermark(t *testing.T) {
	var q Queue
	rows := []proto.Session{{SessionID: "chat", ContextTokens: 75, ContextWindow: 100}}
	in := hookwire.Input{SessionID: "chat", AgentID: "child", HookEventName: "PostToolUse", ToolName: "Read", ToolInput: hookwire.Payload(`{"file_path":"notes.md"}`),
		ToolResponse: hookwire.Payload(`{"type":"text","file":{"filePath":"notes.md","content":"` + strings.Repeat("x", 70000) + `"}}`)}
	got := q.Observe(in, rows, nil).(result).Output
	if len(got.Updated) != 0 || strings.Contains(got.Text, "context_percent_at_least") || strings.Contains(got.Text, "replace_prior_outputs_with") || !strings.Contains(got.Text, "turn_output_bytes") {
		t.Fatal("child inherited parent pressure or missed its turn warning")
	}
	if q.Observe(in, rows, nil) != nil {
		t.Fatal("repeated child warning")
	}
	in.AgentID = ""
	got = q.Observe(in, rows, nil).(result).Output
	if len(got.Updated) == 0 || !strings.Contains(got.Text, "context_percent_at_least") || !strings.Contains(got.Text, "turn_output_bytes") {
		t.Fatal("parent lost its independent signals")
	}
}

func TestRepeatedStopMergesReports(t *testing.T) {
	t.Setenv("TMPDIR", t.TempDir())
	var q Queue
	key := scope{"chat", "worker"}
	for i, name := range []string{"a.md", "b.md", "c.md", "d.md", "e.md", "b.md"} {
		in := hookwire.Input{SessionID: key.session, AgentID: key.agent, HookEventName: "PostToolUse", ToolName: "Write", ToolInput: hookwire.Payload(`{"file_path":"` + name + `","content":"## ` + strings.Repeat("x", i+1) + `"}`)}
		q.Observe(in, nil, nil)
		in.HookEventName = "SubagentStop"
		in.StopHookActive = i > 0
		q.Observe(in, nil, nil)
	}
	docs := q.history[key].ready
	if len(docs) != 4 || docs[0].Source != "c.md" || docs[3].Source != "b.md" || !strings.Contains(string(docs[3].Index), "xxxxxx") {
		t.Fatal(docs)
	}
}

func TestReadyReportsSurviveEvictionAndCompact(t *testing.T) {
	var q Queue
	child := scope{"chat", "child"}
	q.entryFor(child).ready = []document{{Source: "report.md"}}
	q.entryFor(child).background = true
	for i := 0; i < maxPending; i++ {
		q.entryFor(scope{session: wireids.SessionID(string(rune(i + 1)))})
	}
	if len(q.history) != maxPending || q.history[child] == nil {
		t.Fatal("evicted pending report")
	}
	for _, source := range []string{"compact", "resume"} {
		q.Boundary("SessionStart", "chat", "", source, false)
		if q.history[child] == nil || !q.history[child].background || len(q.history[child].ready) != 1 {
			t.Fatal(source)
		}
	}
	for _, source := range []string{"startup", "clear"} {
		q.entryFor(child).background = true
		q.Boundary("SessionStart", "chat", "", source, false)
		if q.history[child] != nil {
			t.Fatal(source)
		}
	}
}

func TestHandoffDefersOversizedWatermark(t *testing.T) {
	var q Queue
	in := hookwire.Input{SessionID: "chat", HookEventName: "PostToolUse", ToolName: "Agent", ToolResponse: hookwire.Payload(`{"agentId":"child"}`)}
	h := q.entryFor(scope{"chat", "child"})
	for range 4 {
		h.ready = append(h.ready, document{Source: strings.Repeat("n", 420), Index: json.RawMessage(`"` + strings.Repeat("x", 995) + `"`), File: "index.json"})
	}
	q.entryFor(scope{session: "chat"}).handles = []handle{{Path: strings.Repeat("p", 500)}}
	rows := []proto.Session{{SessionID: "chat", ContextTokens: 75, ContextWindow: 100}}
	got := q.Observe(in, rows, nil).(result).Output.Text
	if len(got) > 6<<10 || !strings.Contains(got, "reports") || strings.Contains(got, "context_percent_at_least") {
		t.Fatal(len(got))
	}
	in.ToolName = "Grep"
	if !strings.Contains(q.Observe(in, rows, nil).(result).Output.Text, "context_percent_at_least") {
		t.Fatal("lost deferred notice")
	}
}
