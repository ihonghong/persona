package transcript

import (
	"slices"
	"strings"
	"testing"
)

// longReport is a report the agent writes before a tool call: words for the user, not narration.
var longReport = "今天的进展：\n\n" + strings.Repeat("第一项已经合并，第二项在等 CI，第三项需要你决定是否上线。", 4)

const longProgress = "I found the report builder in `internal/example/status_report_builder.go`. I'll compare `BuildStatusReport` with the output from the last run."

func TestNarrationIsAPassingLine(t *testing.T) {
	for _, c := range []struct {
		text string
		want bool
	}{
		{"我先查一下。", true},
		{"Let me check the calendar.", true},
		{"先看看日历，再看看待办。", true},
		{"Checking v1.2 on example.com now", true},
		{longReport, false},
		{"第一句。第二句。第三句。", false},
		{"One. Two. Three.", false},
		{"- 合并了 A\n- 合并了 B", false},
		{"## 结论", false},
		{"1. 先做这个", false},
		{"| a | b |", false},
		{"**结论**：可以上线。", false},
		{"（1）先合并 A。", false},
		{"第一段。\n\n第二段。", false},
		{strings.Repeat("长", narrationMost+1), false},
		{"  ", false},
	} {
		if got := Narration(c.text); got != c.want {
			t.Errorf("Narration(%q) = %v, want %v", c.text, got, c.want)
		}
	}
}

func TestAnswerPartsKeepWordsForTheUser(t *testing.T) {
	parts := []AnswerPart{
		{Text: "我先查一下。", BeforeTool: true},
		{Text: longReport, BeforeTool: true},
		{Text: "已经发给它了。"},
	}
	if got := AnswerParts(parts); len(got) != 2 || got[0] != 1 || got[1] != 2 {
		t.Fatalf("AnswerParts = %v, want [1 2]", got)
	}
	// The last part stays even when it is a passing line before a call (the turn is still running).
	if got := AnswerParts(parts[:1]); len(got) != 1 || got[0] != 0 {
		t.Fatalf("AnswerParts(last only) = %v, want [0]", got)
	}
	// Words not followed by a tool call are kept however short.
	if got := AnswerParts([]AnswerPart{{Text: "好。"}, {Text: "完成。"}}); len(got) != 2 {
		t.Fatalf("AnswerParts(no tools) = %v, want both", got)
	}
}

func TestAnswerPartsFiltersLongProgressWithASubstantiveFinal(t *testing.T) {
	const result = "Both release checks passed. The report is available under today's build, and no follow-up is required."
	for _, tt := range []struct {
		name  string
		final AnswerPart
		want  []int
	}{
		{"plain result under 120 runes", AnswerPart{Text: result}, []int{1}},
		{"short structured result", AnswerPart{Text: "- Build passed\n- Report ready"}, []int{1}},
		{"short closing line", AnswerPart{Text: "I've sent the report to the other agent."}, []int{0, 1}},
		{"no reply after the last tool", AnswerPart{Text: result, BeforeTool: true}, []int{0, 1}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			parts := []AnswerPart{{Text: longProgress, BeforeTool: true}, tt.final, {Text: "\n "}}
			if got := AnswerParts(parts); !slices.Equal(got, tt.want) {
				t.Fatalf("AnswerParts = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestAnswerPartsKeepsReportsEvenWithASubstantiveFinal(t *testing.T) {
	parts := []AnswerPart{
		{Text: "- The morning build passed.\n- The upload is pending.", BeforeTool: true},
		{Text: "The morning build passed.\r\n \r\nThe upload is pending.", BeforeTool: true},
		{Text: "The build passed. The checks are green. The upload is pending.", BeforeTool: true},
		// A dense report can be one paragraph with very few sentence breaks.
		{Text: "This report covers " + strings.Repeat("input coverage, output consistency, and backward compatibility, ", 4) +
			"with the outstanding approvals noted in each section.", BeforeTool: true},
		{Text: "The concise summary came before another assistant block."},
		{Text: "## Result\n\nAll release checks passed and the upload is now ready."},
	}
	want := []int{0, 1, 2, 3, 4, 5}
	if got := AnswerParts(parts); !slices.Equal(got, want) {
		t.Fatalf("AnswerParts = %v, want %v", got, want)
	}
}

// The case reported: a long report, an agent_send call, a short closing line. LastText is the closing line; the
// turn's answer starts with the report.
func TestTurnAnswerLongTextToolShortText(t *testing.T) {
	meta := &Meta{}
	for i, line := range []string{
		`{"type":"user","uuid":"u1","message":{"role":"user","content":"汇报一下"}}`,
		`{"type":"assistant","uuid":"a1","parentUuid":"u1","message":{"role":"assistant","content":[{"type":"text","text":"我先查一下。"},{"type":"tool_use","id":"t0","name":"Bash","input":{}}]}}`,
		`{"type":"user","uuid":"u2","parentUuid":"a1","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"t0","content":"ok"}]}}`,
		`{"type":"assistant","uuid":"a2","parentUuid":"u2","message":{"role":"assistant","content":[{"type":"text","text":` + quote(longReport) + `},{"type":"tool_use","id":"t1","name":"mcp__persona__agent_send","input":{}}]}}`,
		`{"type":"user","uuid":"u3","parentUuid":"a2","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"t1","content":"sent"}]}}`,
		`{"type":"assistant","uuid":"a3","parentUuid":"u3","message":{"role":"assistant","content":[{"type":"text","text":"已经发给它了。"}]}}`,
	} {
		ParseLine(i+1, []byte(line), meta)
	}
	if meta.LastText != "已经发给它了。" {
		t.Fatalf("LastText = %q", meta.LastText)
	}
	want := strings.TrimSpace(longReport) + "\n\n已经发给它了。"
	if got := meta.TurnAnswer(); got != want {
		t.Fatalf("TurnAnswer = %q, want %q", got, want)
	}
	// The next message starts a new turn: the report is the last turn's, not this one's.
	ParseLine(7, []byte(`{"type":"user","uuid":"u4","parentUuid":"a3","message":{"role":"user","content":"好的"}}`), meta)
	ParseLine(8, []byte(`{"type":"assistant","uuid":"a4","parentUuid":"u4","message":{"role":"assistant","content":[{"type":"text","text":"收到。"}]}}`), meta)
	if got := meta.TurnAnswer(); got != "收到。" {
		t.Fatalf("next turn's answer = %q", got)
	}
	// A photo with no caption starts a turn too.
	ParseLine(9, []byte(`{"type":"user","uuid":"u5","parentUuid":"a4","message":{"role":"user","content":[{"type":"image","source":{"type":"base64","media_type":"image/png","data":"iVBORw0KGgo="}}]}}`), meta)
	ParseLine(10, []byte(`{"type":"assistant","uuid":"a5","parentUuid":"u5","message":{"role":"assistant","content":[{"type":"text","text":"是一只猫。"}]}}`), meta)
	if got := meta.TurnAnswer(); got != "是一只猫。" {
		t.Fatalf("answer after a photo = %q", got)
	}
}

func TestTurnAnswerOmitsLongProgressBeforeCompleteReply(t *testing.T) {
	const second = "Next I'll compare the latest published report with the original request, check each reported outcome, and verify the actions that still need an owner."
	const final = "Both release checks passed.\n\n- The report includes both results.\n- No follow-up is required."
	meta := &Meta{}
	for i, line := range []string{
		`{"type":"user","uuid":"u1","message":{"role":"user","content":"Check the report."}}`,
		`{"type":"assistant","uuid":"a1","parentUuid":"u1","message":{"role":"assistant","content":[{"type":"text","text":` + quote(longProgress) + `},{"type":"tool_use","id":"t1","name":"Read","input":{}}]}}`,
		`{"type":"user","uuid":"u2","parentUuid":"a1","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"t1","content":"ok"}]}}`,
		`{"type":"assistant","uuid":"a2","parentUuid":"u2","message":{"role":"assistant","content":[{"type":"text","text":` + quote(second) + `},{"type":"tool_use","id":"t2","name":"Read","input":{}}]}}`,
		`{"type":"user","uuid":"u3","parentUuid":"a2","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"t2","content":"ok"}]}}`,
		`{"type":"assistant","uuid":"a3","parentUuid":"u3","message":{"role":"assistant","content":[{"type":"text","text":` + quote(final) + `}]}}`,
	} {
		ParseLine(i+1, []byte(line), meta)
	}
	if got := meta.TurnAnswer(); got != final {
		t.Fatalf("TurnAnswer = %q, want %q", got, final)
	}
}

// With none of the turn's words read, or words that disagree with LastText, TurnAnswer is LastText.
func TestTurnAnswerFallsBackToLastText(t *testing.T) {
	m := &Meta{LastText: "earlier words"}
	if got := m.TurnAnswer(); got != "earlier words" {
		t.Fatalf("no parts: %q", got)
	}
	m.turnParts = []AnswerPart{{Text: "a rewound reply"}}
	if got := m.TurnAnswer(); got != "earlier words" {
		t.Fatalf("disagreeing parts: %q", got)
	}
}

func TestTurnAnswerPreservesEarlierReportAcrossToolResultImages(t *testing.T) {
	want := strings.TrimSpace(longReport) + "\n\n已经发给它了。"

	t.Run("claude tool_result image", func(t *testing.T) {
		meta := &Meta{}
		for i, line := range []string{
			`{"type":"user","uuid":"u1","message":{"role":"user","content":"汇报一下"}}`,
			`{"type":"assistant","uuid":"a1","parentUuid":"u1","message":{"role":"assistant","content":[{"type":"text","text":` + quote(longReport) + `},{"type":"tool_use","id":"t1","name":"Read","input":{"file_path":"screen.png"}}]}}`,
			`{"type":"user","uuid":"u2","parentUuid":"a1","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"t1","content":[{"type":"image","source":{"type":"base64","media_type":"image/png","data":"iVBORw0KGgo="}}]}]}}`,
			`{"type":"assistant","uuid":"a2","parentUuid":"u2","message":{"role":"assistant","content":[{"type":"text","text":"已经发给它了。"}]}}`,
		} {
			ParseLine(i+1, []byte(line), meta)
		}
		if got := meta.TurnAnswer(); got != want {
			t.Fatalf("TurnAnswer = %q, want %q", got, want)
		}
		// A real user photo with no caption still starts a new turn and clears earlier turnParts.
		ParseLine(5, []byte(`{"type":"user","uuid":"u3","parentUuid":"a2","message":{"role":"user","content":[{"type":"image","source":{"type":"base64","media_type":"image/png","data":"iVBORw0KGgo="}}]}}`), meta)
		ParseLine(6, []byte(`{"type":"assistant","uuid":"a3","parentUuid":"u3","message":{"role":"assistant","content":[{"type":"text","text":"是一只猫。"}]}}`), meta)
		if got := meta.TurnAnswer(); got != "是一只猫。" {
			t.Fatalf("answer after user photo = %q, want %q", got, "是一只猫。")
		}
	})

	t.Run("codex mcp tool_result image", func(t *testing.T) {
		meta := &Meta{}
		for i, line := range []string{
			`{"timestamp":"2026-10-26T05:05:58.393Z","type":"session_meta","payload":{"id":"01a1","cwd":"/r/dots","cli_version":"0.159.3"}}`,
			`{"timestamp":"2026-10-26T05:05:59.515Z","type":"event_msg","payload":{"type":"item_completed","item":{"type":"UserMessage","id":"u1","content":[{"type":"text","text":"汇报一下"}]}}}`,
			`{"timestamp":"2026-10-26T05:06:01.000Z","type":"event_msg","payload":{"type":"item_completed","item":{"type":"AgentMessage","id":"m1","phase":"commentary","content":[{"type":"Text","text":` + quote(longReport) + `}]}}}`,
			`{"timestamp":"2026-10-26T05:06:05.000Z","type":"event_msg","payload":{"type":"item_completed","item":{"type":"McpToolCall","id":"c1","server":"browser","tool":"screenshot","arguments":{},"status":"completed","result":{"content":[{"type":"image","mimeType":"image/png","data":"iVBORw0KGgo="}],"isError":false}}}}`,
			`{"timestamp":"2026-10-26T05:06:07.000Z","type":"event_msg","payload":{"type":"item_completed","item":{"type":"AgentMessage","id":"m2","phase":"final_answer","content":[{"type":"Text","text":"已经发给它了。"}]}}}`,
		} {
			ParseLine(i+1, []byte(line), meta)
		}
		if got := meta.TurnAnswer(); got != want {
			t.Fatalf("TurnAnswer = %q, want %q", got, want)
		}
	})
}
