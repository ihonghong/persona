package scheduledrun

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/transcript"
)

func TestSilentRun(t *testing.T) {
	prompt := proto.Item{ID: "u1", Role: "user", Kind: proto.KindText, Text: "⏰ 早报（定时任务）\n\n给我今天的早报"}
	empty := proto.Item{ID: "a1", Role: "assistant", Kind: proto.KindText, Text: ""}
	end := proto.Item{ID: "e1", Role: "system", Kind: "turn_duration", TurnDuration: &proto.TurnDuration{DurationMS: 900}}
	other := proto.Item{ID: "u2", Role: "user", Kind: proto.KindText, Text: "顺便看下明天的会"}
	reply := proto.Item{ID: "a2", Role: "assistant", Kind: proto.KindText, Text: "今天三个会"}
	for _, tc := range []struct {
		name  string
		items []proto.Item
		want  bool
	}{
		{"seen working then no output is unknown", []proto.Item{prompt}, false},
		{"empty assistant item without working or end", []proto.Item{prompt, empty}, false},
		{"thinking", []proto.Item{prompt, {ID: "t1", Role: "assistant", Kind: proto.KindThinking, Text: "想一想"}}, false},
		{"empty assistant item after working without end", []proto.Item{prompt, empty}, false},
		{"empty assistant item with current end", []proto.Item{prompt, empty, end}, true},
		{"user mentions task", []proto.Item{{ID: "u3", Role: "user", Kind: proto.KindText, Text: "给我今天的早报呢？"}, end}, false},
		{"end marker", []proto.Item{prompt, end}, true},
		{"prompt alone", []proto.Item{prompt}, false},
		{"user next turn", []proto.Item{other, empty, end}, false},
		{"answered", []proto.Item{prompt, reply, end}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := SilentRun(tc.items, "", "给我今天的早报"); got != tc.want {
				t.Fatalf("SilentRun = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestCurrentRunSettledSupportsNormalReplyWithoutDuration(t *testing.T) {
	prompt := proto.Item{ID: "u1", Role: "user", Kind: proto.KindText, Text: "Scheduled task\n\nCheck status"}
	reply := proto.Item{ID: "a1", Role: "assistant", Kind: proto.KindText, Text: "Done"}
	empty := proto.Item{ID: "a2", Role: "assistant", Kind: proto.KindText}
	toolResult := proto.Item{ID: "tr1", Role: "user", Kind: proto.KindToolResult, ToolUseID: "c1", Text: "ok"}
	end := proto.Item{ID: "e1", Role: "system", Kind: "turn_duration", TurnDuration: &proto.TurnDuration{DurationMS: 100}}
	for _, tc := range []struct {
		name  string
		items []proto.Item
		want  bool
	}{
		{name: "normal reply without duration", items: []proto.Item{prompt, reply}, want: true},
		{name: "prompt only", items: []proto.Item{prompt}},
		{name: "empty assistant text", items: []proto.Item{prompt, empty}},
		{name: "tool result awaiting follow-up", items: []proto.Item{prompt, toolResult}},
		{name: "empty terminal response", items: []proto.Item{prompt, empty, end}, want: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := CurrentRunSettled(tc.items, "", "Check status"); got != tc.want {
				t.Fatalf("CurrentRunSettled = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestCurrentRunEndedRequiresCurrentTerminalMarker(t *testing.T) {
	prompt := proto.Item{ID: "u1", Role: "user", Kind: proto.KindText, Text: "Scheduled task\n\nCheck status"}
	reply := proto.Item{ID: "a1", Role: "assistant", Kind: proto.KindText, Text: "Done"}
	end := proto.Item{ID: "e1", Role: "system", Kind: "turn_duration", TurnDuration: &proto.TurnDuration{DurationMS: 100}}
	tool := proto.Item{ID: "tu1", Role: "assistant", Kind: proto.KindToolUse, ToolUseID: "c1"}
	compacted := proto.Item{ID: "n1", Role: "system", Kind: proto.KindNotice, Text: transcript.CompactedNotice}
	for _, tc := range []struct {
		name  string
		items []proto.Item
		want  bool
	}{
		{name: "current terminal answer", items: []proto.Item{prompt, reply, end}, want: true},
		{name: "answer is not a terminal boundary", items: []proto.Item{prompt, reply}},
		{name: "old end followed by new work", items: []proto.Item{prompt, end, tool}},
		{name: "post-turn compaction", items: []proto.Item{prompt, reply, end, compacted}, want: true},
		{name: "different prompt", items: []proto.Item{{ID: "u2", Role: "user", Kind: proto.KindText, Text: "Another ask"}, end}},
		{name: "unreadable empty page"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := CurrentRunEnded(tc.items, "", "Check status"); got != tc.want {
				t.Fatalf("CurrentRunEnded = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestSilentRunWithSelectedPrompt(t *testing.T) {
	const reference = `<persona-context kind="skill" ref="review">Review</persona-context>`
	body := reference + "\n\nReview notes"
	user := proto.Item{ID: "u1", Role: "user", Kind: proto.KindText, Text: "Scheduled task\n\n" + body}
	empty := proto.Item{ID: "a1", Role: "assistant", Kind: proto.KindText}
	end := proto.Item{ID: "e1", Role: "system", Kind: "turn_duration", TurnDuration: &proto.TurnDuration{DurationMS: 100}}
	if SilentRun([]proto.Item{user, empty}, "", body) {
		t.Fatal("a selected prompt without its own terminal marker was marked silent")
	}
	if !SilentRun([]proto.Item{user, empty, end}, "", body) {
		t.Fatal("the completed selected prompt with no response was not recognized")
	}
	empty.Text = "The example looks good."
	if SilentRun([]proto.Item{user, empty, end}, "", body) {
		t.Fatal("a selected prompt with a response was marked silent")
	}
}

func TestSilentRunLegacyPlainPromptWithPreassignedRunID(t *testing.T) {
	end := proto.Item{ID: "end", Role: "system", Kind: "turn_duration", TurnDuration: &proto.TurnDuration{DurationMS: 100}}
	plain := proto.Item{ID: "prompt", Role: "user", Kind: proto.KindText, Text: "Check status"}
	if !SilentRun([]proto.Item{plain, end}, "run_current", "Check status") {
		t.Fatal("an older node's exact plain prompt did not match its preassigned run")
	}
	wrong := proto.Item{ID: "prompt", Role: "user", Kind: proto.KindText, Text: prompts.MessageSourceText("Check status", &proto.MessageSource{Kind: proto.SourcePatrol, ScheduleRunID: "run_other"})}
	if SilentRun([]proto.Item{wrong, end}, "run_current", "Check status") {
		t.Fatal("a different structured run fell back to plain prompt matching")
	}
}

func latestTurn(items []proto.Item) []proto.Item {
	for i := len(items) - 1; i > 0; i-- {
		if items[i].Role == "user" && items[i].Kind == proto.KindText && !items[i].Queued {
			return items[i:]
		}
	}
	return items
}

func TestReferenceOnlySilentRunMatchesItsOwnTurn(t *testing.T) {
	file := `<persona-context kind="file" path="notes.txt" machine="fixture" cwd="/work" launcher="claude">Notes</persona-context>`
	render := func(runID string) string {
		return prompts.MessageSourceText(file, &proto.MessageSource{Kind: proto.SourceFollowup, ScheduleRunID: runID})
	}
	sent := render("run_current") + "\n\n" + prompts.RenderAssistantSelectedFiles([]prompts.AssistantSelectedFile{{Name: "notes.txt", Path: "/work/notes.txt"}}, "")
	line := fmt.Sprintf(`{"uuid":"u1","parentUuid":null,"type":"user","message":{"role":"user","content":%q}}`, sent)
	log := filepath.Join(t.TempDir(), "s.jsonl")
	if err := os.WriteFile(log, []byte(line+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	reader := transcript.NewFile(log)
	if _, err := reader.Refresh(); err != nil {
		t.Fatal(err)
	}
	items, _, _ := reader.PageTurns(0, 1, 2000)
	if len(items) != 1 {
		t.Fatalf("node transcript did not retain the scheduled prompt: %+v", items)
	}
	current := items[0]
	another := proto.Item{ID: "other", Role: "user", Kind: proto.KindText, Text: render("run_previous")}
	user := proto.Item{ID: "user", Role: "user", Kind: proto.KindText, Text: "Did the notes get reviewed?"}
	end := proto.Item{ID: "end", Role: "system", Kind: "turn_duration", TurnDuration: &proto.TurnDuration{DurationMS: 300}}
	for _, tc := range []struct {
		name  string
		items []proto.Item
		want  bool
	}{
		{"ended", []proto.Item{current, end}, true},
		{"seen working then idle is unknown", []proto.Item{current}, false},
		{"prompt only with no end evidence", []proto.Item{current}, false},
		{"different scheduled run", []proto.Item{current, end, another, end}, false},
		{"user follow-up", []proto.Item{current, end, user, end}, false},
		{"nonempty reply", []proto.Item{current, {Role: "assistant", Kind: proto.KindText, Text: "Reviewed."}, end}, false},
		{"tool call", []proto.Item{current, {Role: "assistant", Kind: proto.KindToolUse, ToolName: "Read"}, end}, false},
		{"user interrupted", []proto.Item{current, {Role: "system", Kind: proto.KindNotice, Text: transcript.InterruptedNotice}, end}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := SilentRun(latestTurn(tc.items), "run_current", file); got != tc.want {
				t.Fatalf("SilentRun = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestSilentRunInAReusedChat(t *testing.T) {
	at := time.Date(2026, 11, 16, 8, 0, 0, 0, time.UTC)
	run := prompts.RenderTaskRun(prompts.TaskRun{Label: "早报", Prompt: "给我今天的早报", Due: at, Continued: true})
	if prompts.ParseInjected(run) == nil {
		t.Fatal("the run's prompt is not injected: the page would stop at it")
	}
	n := 0
	line := func(b *strings.Builder, format string, args ...any) {
		parent := "null"
		if n > 0 {
			parent = fmt.Sprintf(`"l%d"`, n)
		}
		n++
		fmt.Fprintf(b, `{"uuid":"l%d","parentUuid":%s,"timestamp":"2026-11-16T08:%02d:00Z",`+format+"}\n", append([]any{n, parent, n}, args...)...)
	}
	user := func(b *strings.Builder, text string) {
		line(b, `"type":"user","message":{"role":"user","content":%q}`, text)
	}
	reply := func(b *strings.Builder, text string) {
		line(b, `"type":"assistant","message":{"role":"assistant","id":"m%d","content":[{"type":"text","text":%q}]}`, n+1, text)
	}
	tool := func(b *strings.Builder) {
		line(b, `"type":"assistant","message":{"role":"assistant","id":"m%d","content":[{"type":"tool_use","id":"tu%d","name":"Read","input":{"file_path":"a.md"}}]}`, n+1, n+1)
	}
	end := func(b *strings.Builder) { line(b, `"type":"system","subtype":"turn_duration","durationMs":900`) }
	page := func(build func(b *strings.Builder)) []proto.Item {
		var b strings.Builder
		build(&b)
		p := filepath.Join(t.TempDir(), "s.jsonl")
		if err := os.WriteFile(p, []byte(b.String()), 0o600); err != nil {
			t.Fatal(err)
		}
		f := transcript.NewFile(p)
		if _, err := f.Refresh(); err != nil {
			t.Fatal(err)
		}
		items, _, _ := f.PageTurns(0, 1, 2000)
		return items
	}
	previous := func(b *strings.Builder) { user(b, run); reply(b, "今天三个会"); end(b) }
	for _, tc := range []struct {
		name  string
		build func(b *strings.Builder)
		want  bool
	}{
		{"a fresh chat", func(b *strings.Builder) { user(b, run); end(b) }, true},
		{"after a run that replied", func(b *strings.Builder) { previous(b); user(b, run); end(b) }, true},
		{"after a run that replied, working only is unknown", func(b *strings.Builder) { previous(b); user(b, run) }, false},
		{"this run replied", func(b *strings.Builder) { previous(b); user(b, run); reply(b, "今天两个会"); end(b) }, false},
		{"this run called a tool", func(b *strings.Builder) { previous(b); user(b, run); tool(b); end(b) }, false},
		{"the user wrote since", func(b *strings.Builder) {
			previous(b)
			user(b, run)
			end(b)
			user(b, "顺便看下明天的会")
			end(b)
		}, false},
	} {
		items := page(tc.build)
		if got := SilentRun(latestTurn(items), "", "给我今天的早报"); got != tc.want {
			t.Errorf("%s: SilentRun = %v, want %v (page %+v)", tc.name, got, tc.want, items)
		}
	}
	if items := page(func(b *strings.Builder) { previous(b); user(b, run); end(b) }); !slices.ContainsFunc(items, func(it proto.Item) bool {
		return it.Text == "今天三个会"
	}) {
		t.Fatalf("the page did not reach the previous run: %+v", items)
	}
}

func TestRunAsk(t *testing.T) {
	for _, tc := range []struct {
		ask, prompt string
		want        bool
	}{
		{"Check status", "Check status", true},
		{"Header\n\nCheck status", "Check status", true},
		{"Header\n\nCheck status\n\nKB hint", "Check status", true},
		{"Where is the briefing?", "briefing", false},
		{"Check status", "", false},
	} {
		if got := RunAsk(tc.ask, tc.prompt); got != tc.want {
			t.Errorf("RunAsk(%q, %q) = %v, want %v", tc.ask, tc.prompt, got, tc.want)
		}
	}
}
