package agysubagent

import (
	"encoding/json"
	"testing"
	"time"
)

func TestExtractLifecycleAndAuthorization(t *testing.T) {
	parent := "11111111-1111-4111-8111-111111111111"
	sub1 := "22222222-2222-4222-8222-222222222222"
	sub2 := "33333333-3333-4333-8333-333333333333"
	subOld := "44444444-4444-4444-8444-444444444444"
	now := time.Date(2026, 12, 15, 19, 0, 0, 0, time.UTC)
	idx := func(n int) *int { return &n }

	steps := []Step{
		// Old finished subagent > 24h ago: still in Children (authorized for deep link) but omitted from live Subagents list.
		{
			seq: 1, index: idx(0), typ: "PLANNER_RESPONSE", createdAt: now.Add(-30 * time.Hour).Format(time.RFC3339), key: "1",
			toolCalls: []*ToolCall{NewToolCall("invoke_subagent", json.RawMessage(`{"Role":"Old Worker","TypeName":"research"}`))},
		},
		{
			seq: 2, index: idx(1), typ: "GENERIC", status: "DONE", createdAt: now.Add(-30 * time.Hour).Format(time.RFC3339),
			content: `{"conversationId":"` + subOld + `"}`,
		},
		// Recent parallel subagents: sub1 finishes via idle notice, sub2 stays running.
		{
			seq: 3, index: idx(2), typ: "PLANNER_RESPONSE", createdAt: now.Add(-5 * time.Minute).Format(time.RFC3339), key: "3",
			toolCalls: []*ToolCall{
				NewToolCall("invoke_subagent", json.RawMessage(`{"Role":"Codebase Researcher","TypeName":"research"}`)),
				NewToolCall("default_api:invoke_subagent", json.RawMessage(`{"Role":"Test Runner","TypeName":"self"}`)),
			},
		},
		{
			seq: 4, index: idx(3), typ: "GENERIC", status: "DONE", createdAt: now.Add(-5 * time.Minute).Format(time.RFC3339),
			content: "Created At: 2026-12-15T18:55:00Z\nOutput:\nconversationId=" + sub1 + " parent=" + parent,
		},
		{
			seq: 5, index: idx(4), typ: "GENERIC", status: "DONE", createdAt: now.Add(-4 * time.Minute).Format(time.RFC3339),
			content: "conversationId=" + sub2,
		},
		{
			seq: 6, index: idx(5), typ: "SYSTEM_MESSAGE", createdAt: now.Add(-2 * time.Minute).Format(time.RFC3339),
			content: "<SYSTEM_MESSAGE>\nSubagent " + sub1 + " has gone idle. This was the subagent's most recent response:\nFound 3 root causes.\n</SYSTEM_MESSAGE>",
		},
	}

	res := Extract(parent, steps, nil, now)
	if !res.HasInvoke() {
		t.Fatal("HasInvoke = false, want true")
	}
	children := res.Children()
	if !children[sub1] || !children[sub2] || !children[subOld] || children[parent] {
		t.Fatalf("unexpected Children set: %+v", children)
	}
	subs := res.Subagents()
	if len(subs) != 2 {
		t.Fatalf("Subagents len = %d, want 2 (subOld pruned): %+v", len(subs), subs)
	}
	// Running sub2 sorts first, then finished sub1 with idle preview.
	if subs[0].ID != sub2 || !subs[0].Running || subs[0].Description != "Test Runner" || subs[0].ToolUseID != "call_3_1" {
		t.Fatalf("Subagents[0] = %+v, want running sub2", subs[0])
	}
	if subs[1].ID != sub1 || subs[1].Running || subs[1].Description != "Codebase Researcher" || subs[1].LastText != "Found 3 root causes." {
		t.Fatalf("Subagents[1] = %+v, want idle sub1 with preview", subs[1])
	}

	applied := Apply("agy-w1-p2", false, subs, now)
	if len(applied) != 2 || applied[0].SessionID != "agy-w1-p2@"+sub2 || !applied[0].Running {
		t.Fatalf("Apply(working) = %+v", applied)
	}
	stopped := Apply("agy-w1-p2", true, subs, now)
	if len(stopped) != 2 || stopped[0].Running || stopped[1].Running {
		t.Fatalf("Apply(offline) left running subagent: %+v", stopped)
	}
	// Cached entry ages out dynamically past 20m (running->false) and 24h (pruned).
	aged := Apply("agy-w1-p2", false, subs, now.Add(30*time.Minute))
	if len(aged) != 2 || aged[0].Running || aged[1].Running {
		t.Fatalf("Apply(+30m) left stale running subagent: %+v", aged)
	}
	if expired := Apply("agy-w1-p2", false, subs, now.Add(25*time.Hour)); len(expired) != 0 {
		t.Fatalf("Apply(+25h) = %+v, want empty", expired)
	}
}

func TestExtractManageSubagentsAndStaleCutoff(t *testing.T) {
	parent := "11111111-1111-4111-8111-111111111111"
	sub1 := "22222222-2222-4222-8222-222222222222"
	now := time.Date(2026, 12, 15, 19, 0, 0, 0, time.UTC)
	idx := func(n int) *int { return &n }

	// Explicit kill marks sub1 not running.
	killed := Extract(parent, []Step{
		{seq: 1, index: idx(0), typ: "PLANNER_RESPONSE", createdAt: now.Add(-2 * time.Minute).Format(time.RFC3339),
			toolCalls: []*ToolCall{NewToolCall("invoke_subagent", json.RawMessage(`{"Role":"Worker"}`))}},
		{seq: 2, index: idx(1), typ: "GENERIC", status: "DONE", createdAt: now.Add(-2 * time.Minute).Format(time.RFC3339), content: sub1},
		{seq: 3, index: idx(2), typ: "PLANNER_RESPONSE", createdAt: now.Add(-1 * time.Minute).Format(time.RFC3339),
			toolCalls: []*ToolCall{NewToolCall("manage_subagents", json.RawMessage(`{"Action":"kill","ConversationIds":["`+sub1+`"]}`))}},
		{seq: 4, index: idx(3), typ: "GENERIC", status: "DONE", createdAt: now.Add(-1 * time.Minute).Format(time.RFC3339), content: "Killed"},
	}, nil, now)
	if len(killed.Subagents()) != 1 || killed.Subagents()[0].Running {
		t.Fatalf("killed subagent still running: %+v", killed.Subagents())
	}

	// Running subagent silent for >20m is marked not running.
	stale := Extract(parent, []Step{
		{seq: 1, index: idx(0), typ: "PLANNER_RESPONSE", createdAt: now.Add(-25 * time.Minute).Format(time.RFC3339),
			toolCalls: []*ToolCall{NewToolCall("invoke_subagent", json.RawMessage(`{"Role":"Stale"}`))}},
		{seq: 2, index: idx(1), typ: "GENERIC", status: "DONE", createdAt: now.Add(-25 * time.Minute).Format(time.RFC3339), content: sub1},
	}, nil, now)
	if len(stale.Subagents()) != 1 || stale.Subagents()[0].Running {
		t.Fatalf("stale subagent still running: %+v", stale.Subagents())
	}
}

func TestSplitID(t *testing.T) {
	p, sub, ok := SplitID("agy-w1-p2@22222222-2222-4222-8222-222222222222")
	if !ok || p != "agy-w1-p2" || sub != "22222222-2222-4222-8222-222222222222" {
		t.Fatalf("SplitID valid = (%q, %q, %v)", p, sub, ok)
	}
	if _, _, ok := SplitID("11111111-1111-4111-8111-111111111111@agent-abc"); ok {
		t.Fatal("non-UUID Claude subagent ID must not match AGY SplitID")
	}
	if _, _, ok := SplitID("@22222222-2222-4222-8222-222222222222"); ok {
		t.Fatal("empty parent must fail SplitID")
	}
}

func TestExtractOutOfOrderTruncatedAndReferences(t *testing.T) {
	const (
		parentID    = "11111111-2222-4333-8444-555555555555"
		refInvoke   = "eeeeeeee-1111-4222-8333-444444444441"
		refOutOrder = "eeeeeeee-1111-4222-8333-444444444442"
		refTrunc    = "eeeeeeee-1111-4222-8333-444444444443"
		refSendMsg  = "eeeeeeee-1111-4222-8333-444444444444"
		refManage   = "eeeeeeee-1111-4222-8333-444444444445"
		mentioned   = "ffffffff-1111-4222-8333-444444444441"
		viewedFile  = "ffffffff-1111-4222-8333-444444444442"
	)
	idx := func(n int) *int { return &n }
	now := time.Date(2026, 12, 15, 19, 0, 0, 0, time.UTC)
	steps := []Step{
		{seq: 1, index: idx(0), typ: "USER_INPUT", content: "Investigate " + mentioned},
		{seq: 2, index: idx(1), typ: "PLANNER_RESPONSE", toolCalls: []*ToolCall{
			NewToolCall("view_file", json.RawMessage(`{"AbsolutePath":"notes.txt"}`)),
			NewToolCall("invoke_subagent", json.RawMessage(`{"Prompt":"check"}`)),
		}},
		{seq: 3, index: idx(2), typ: "GENERIC", content: "contains " + viewedFile},
		{seq: 4, index: idx(3), typ: "GENERIC", content: "Subagent started: conversationId=" + refInvoke},
		{seq: 5, index: idx(4), typ: "PLANNER_RESPONSE", toolCalls: []*ToolCall{
			NewToolCall("run_command", json.RawMessage(`{"CommandLine":"sleep 5"}`)),
			NewToolCall("invoke_subagent", json.RawMessage(`{"Prompt":"parallel"}`)),
		}},
		{seq: 6, index: idx(6), typ: "GENERIC", content: "conversationId: " + refOutOrder},
		{seq: 7, index: idx(7), typ: "PLANNER_RESPONSE", toolCalls: []*ToolCall{
			NewToolCall("invoke_subagent", json.RawMessage(`{"Prompt":"truncated"}`)),
		}},
		{seq: 8, index: idx(8), typ: "GENERIC", content: "truncated preview", truncatedContent: true},
		{seq: 9, index: idx(9), typ: "PLANNER_RESPONSE", toolCalls: []*ToolCall{
			NewToolCall("send_message", json.RawMessage(`{"Recipient":"`+refSendMsg+`","Message":"hi"}`)),
			NewToolCall("manage_subagents", json.RawMessage(`{"Action":"kill","ConversationIds":["`+refManage+`"]}`)),
		}},
	}
	res := Extract(parentID, steps, func(step int) string {
		if step == 8 {
			return "Created At: 2026-11-01\nOutput:\nconversationId: " + refTrunc + "\n"
		}
		return ""
	}, now)
	if !res.HasInvoke() {
		t.Fatal("expected HasInvoke=true")
	}
	for _, want := range []string{refInvoke, refOutOrder, refTrunc, refSendMsg, refManage} {
		if !res.Children()[want] {
			t.Errorf("missing child %s in %v", want, res.Children())
		}
	}
	for _, reject := range []string{mentioned, viewedFile} {
		if res.Children()[reject] {
			t.Errorf("unexpected non-subagent UUID %s in %v", reject, res.Children())
		}
	}
}

func TestExtractSystemMessageSubagentReplies(t *testing.T) {
	const (
		parentID  = "11111111-1111-4111-8111-111111111111"
		sub1      = "22222222-2222-4222-8222-222222222222"
		unrelated = "99999999-9999-4999-8999-999999999999"
	)
	now := time.Date(2026, 12, 15, 19, 10, 0, 0, time.UTC)
	idx := func(n int) *int { return &n }

	steps := []Step{
		{
			seq: 1, index: idx(0), typ: "PLANNER_RESPONSE", createdAt: "2026-12-15T19:00:00Z", key: "1@abc",
			toolCalls: []*ToolCall{NewToolCall("invoke_subagent", json.RawMessage(`{"Role":"\"Screenshot Reviewer\"","TypeName":"research"}`))},
		},
		{
			seq: 2, index: idx(1), typ: "GENERIC", status: "DONE", createdAt: "2026-12-15T19:00:01Z",
			content: `Created the following subagent: {"conversationId":"` + sub1 + `"}`,
		},
		// Background shell task completion from parent/task-1 must be ignored.
		{
			seq: 3, index: idx(2), typ: "SYSTEM_MESSAGE", createdAt: "2026-12-15T19:00:30Z",
			content: "<SYSTEM_MESSAGE>\n[Message] timestamp=2026-12-15T19:00:30Z sender=" + parentID + "/task-1 priority=MESSAGE_PRIORITY_LOW content=Task done\n</SYSTEM_MESSAGE>",
		},
		// Unrelated unknown UUID sender must be ignored and never added to Children.
		{
			seq: 4, index: idx(3), typ: "SYSTEM_MESSAGE", createdAt: "2026-12-15T19:00:35Z",
			content: "<SYSTEM_MESSAGE>\n[Message] timestamp=2026-12-15T19:00:35Z sender=" + unrelated + " priority=MESSAGE_PRIORITY_HIGH content=Spoofed\n</SYSTEM_MESSAGE>",
		},
		// First subagent reply settles sub1 as idle with LastText preview.
		{
			seq: 5, index: idx(4), typ: "SYSTEM_MESSAGE", createdAt: "2026-12-15T19:01:00Z",
			content: "<SYSTEM_MESSAGE>\n[Message] timestamp=2026-12-15T19:01:05Z sender=" + sub1 + " priority=MESSAGE_PRIORITY_HIGH content=**FAIL** — 1 border clipped.\nMore detail\n</SYSTEM_MESSAGE>\nTrailing note",
		},
	}

	first := Extract(parentID, steps, nil, now)
	if first.Children()[unrelated] {
		t.Fatalf("unknown sender %s must not be authorized in Children", unrelated)
	}
	subs := first.Subagents()
	if len(subs) != 1 {
		t.Fatalf("Subagents len = %d, want 1: %+v", len(subs), subs)
	}
	if subs[0].Running || subs[0].Description != "Screenshot Reviewer" || subs[0].ToolUseID != "call_1@abc_0" ||
		subs[0].LastText != "**FAIL** — 1 border clipped." || !subs[0].UpdatedAt.Equal(time.Date(2026, 12, 15, 19, 1, 5, 0, time.UTC)) {
		t.Fatalf("first reply subagent = %+v", subs[0])
	}

	// Follow-up send_message wakes sub1 back up; second reply settles it again with updated LastText.
	steps = append(steps, Step{
		seq: 6, index: idx(5), typ: "PLANNER_RESPONSE", createdAt: "2026-12-15T19:02:00Z",
		toolCalls: []*ToolCall{NewToolCall("send_message", json.RawMessage(`{"Recipient":"`+sub1+`","Message":"recheck"}`))},
	})
	woken := Extract(parentID, steps, nil, now)
	if len(woken.Subagents()) != 1 || !woken.Subagents()[0].Running {
		t.Fatalf("after send_message subagent = %+v, want running", woken.Subagents())
	}

	steps = append(steps, Step{
		seq: 7, index: idx(6), typ: "SYSTEM_MESSAGE", createdAt: "2026-12-15T19:03:00Z",
		content: "<SYSTEM_MESSAGE>\n[Message] timestamp=2026-12-15T19:03:02Z sender=" + sub1 + " priority=MESSAGE_PRIORITY_HIGH content=**PASS** — All checks clean.\n</SYSTEM_MESSAGE>",
	})
	second := Extract(parentID, steps, nil, now)
	if s := second.Subagents()[0]; s.Running || s.LastText != "**PASS** — All checks clean." || !s.UpdatedAt.Equal(time.Date(2026, 12, 15, 19, 3, 2, 0, time.UTC)) {
		t.Fatalf("second reply subagent = %+v", s)
	}
}

func TestExtractBatchedSystemMessagesAndMixedNotices(t *testing.T) {
	const (
		parentID  = "11111111-1111-4111-8111-111111111111"
		sub1      = "22222222-2222-4222-8222-222222222222"
		sub2      = "33333333-3333-4333-8333-333333333333"
		sub3      = "44444444-4444-4444-8444-444444444444"
		unrelated = "99999999-9999-4999-8999-999999999999"
	)
	now := time.Date(2026, 12, 15, 19, 10, 0, 0, time.UTC)
	idx := func(n int) *int { return &n }

	baseSteps := []Step{
		{
			seq: 1, index: idx(0), typ: "PLANNER_RESPONSE", createdAt: "2026-12-15T19:00:00Z", key: "1",
			toolCalls: []*ToolCall{
				NewToolCall("invoke_subagent", json.RawMessage(`{"Role":"Worker 1","TypeName":"research"}`)),
				NewToolCall("invoke_subagent", json.RawMessage(`{"Role":"Worker 2","TypeName":"research"}`)),
				NewToolCall("invoke_subagent", json.RawMessage(`{"Role":"Worker 3","TypeName":"self"}`)),
			},
		},
		{seq: 2, index: idx(1), typ: "GENERIC", status: "DONE", createdAt: "2026-12-15T19:00:01Z", content: `{"conversationId":"` + sub1 + `"}`},
		{seq: 3, index: idx(2), typ: "GENERIC", status: "DONE", createdAt: "2026-12-15T19:00:02Z", content: `{"conversationId":"` + sub2 + `"}`},
		{seq: 4, index: idx(3), typ: "GENERIC", status: "DONE", createdAt: "2026-12-15T19:00:03Z", content: `{"conversationId":"` + sub3 + `"}`},
	}

	// Batched [Message] blocks with a background task and an unknown UUID sender ahead of sub1/sub2,
	// plus an empty-content sub1 message that must not bleed into sub2's [Message] header.
	msgSteps := append(append([]Step(nil), baseSteps...), Step{
		seq: 5, index: idx(4), typ: "SYSTEM_MESSAGE", createdAt: "2026-12-15T19:01:00Z",
		content: "<SYSTEM_MESSAGE>\n" +
			"[Message] timestamp=2026-12-15T19:01:00Z sender=" + parentID + "/task-1 priority=MESSAGE_PRIORITY_LOW content=Task done\n" +
			"[Message] timestamp=2026-12-15T19:01:01Z sender=" + unrelated + " priority=MESSAGE_PRIORITY_HIGH content=Spoofed\n" +
			"[Message] timestamp=2026-12-15T19:01:05Z sender=" + sub1 + " priority=MESSAGE_PRIORITY_HIGH content=\n" +
			"[Message] timestamp=2026-12-15T19:01:06Z sender=" + sub2 + " priority=MESSAGE_PRIORITY_HIGH content=Worker 2 finished.\n" +
			"Subagent " + sub3 + " has gone idle.\n" +
			"</SYSTEM_MESSAGE>",
	})
	res := Extract(parentID, msgSteps, nil, now)
	if res.Children()[unrelated] {
		t.Fatalf("unknown sender %s must not be authorized in Children", unrelated)
	}
	byID := make(map[string]struct {
		running  bool
		lastText string
		updated  time.Time
	})
	for _, s := range res.Subagents() {
		byID[s.ID] = struct {
			running  bool
			lastText string
			updated  time.Time
		}{s.Running, s.LastText, s.UpdatedAt}
	}
	if byID[sub1].running || byID[sub1].lastText != "" {
		t.Fatalf("sub1 = %+v, want idle with empty LastText (no bleed from next [Message])", byID[sub1])
	}
	if byID[sub2].running || byID[sub2].lastText != "Worker 2 finished." || !byID[sub2].updated.Equal(time.Date(2026, 12, 15, 19, 1, 6, 0, time.UTC)) {
		t.Fatalf("sub2 = %+v, want idle with own preview and timestamp", byID[sub2])
	}
	if byID[sub3].running || byID[sub3].lastText != "" {
		t.Fatalf("sub3 = %+v, want idle with empty LastText (not bare '.')", byID[sub3])
	}

	// Multiple Subagent ... has gone idle notices in a single SYSTEM_MESSAGE.
	idleSteps := append(append([]Step(nil), baseSteps...), Step{
		seq: 5, index: idx(4), typ: "SYSTEM_MESSAGE", createdAt: "2026-12-15T19:02:00Z",
		content: "<SYSTEM_MESSAGE>\n" +
			"Subagent " + sub1 + " has gone idle.\n" +
			"Subagent " + sub2 + " has gone idle. This was the subagent's most recent response:\nSecond idle summary.\n" +
			"</SYSTEM_MESSAGE>",
	})
	idleRes := Extract(parentID, idleSteps, nil, now)
	idleByID := make(map[string]struct {
		running  bool
		lastText string
	})
	for _, s := range idleRes.Subagents() {
		idleByID[s.ID] = struct {
			running  bool
			lastText string
		}{s.Running, s.LastText}
	}
	if idleByID[sub1].running || idleByID[sub1].lastText != "" {
		t.Fatalf("batched idle sub1 = %+v, want idle with empty LastText", idleByID[sub1])
	}
	if idleByID[sub2].running || idleByID[sub2].lastText != "Second idle summary." {
		t.Fatalf("batched idle sub2 = %+v, want idle with own preview", idleByID[sub2])
	}
	if !idleByID[sub3].running {
		t.Fatalf("batched idle sub3 = %+v, want still running", idleByID[sub3])
	}
}

func TestExtractFailedSendMessageRestoresRunningState(t *testing.T) {
	const (
		parentID = "11111111-1111-4111-8111-111111111111"
		subIdle  = "22222222-2222-4222-8222-222222222222"
		subBusy  = "33333333-3333-4333-8333-333333333333"
	)
	now := time.Date(2026, 12, 15, 19, 10, 0, 0, time.UTC)
	idx := func(n int) *int { return &n }

	steps := []Step{
		{
			seq: 1, index: idx(0), typ: "PLANNER_RESPONSE", createdAt: "2026-12-15T19:00:00Z", key: "1",
			toolCalls: []*ToolCall{
				NewToolCall("invoke_subagent", json.RawMessage(`{"Role":"Idle Worker"}`)),
				NewToolCall("invoke_subagent", json.RawMessage(`{"Role":"Busy Worker"}`)),
			},
		},
		{seq: 2, index: idx(1), typ: "GENERIC", status: "DONE", createdAt: "2026-12-15T19:00:01Z", content: `{"conversationId":"` + subIdle + `"}`},
		{seq: 3, index: idx(2), typ: "GENERIC", status: "DONE", createdAt: "2026-12-15T19:00:02Z", content: `{"conversationId":"` + subBusy + `"}`},
		{
			seq: 4, index: idx(3), typ: "SYSTEM_MESSAGE", createdAt: "2026-12-15T19:01:00Z",
			content: "<SYSTEM_MESSAGE>\nSubagent " + subIdle + " has gone idle. This was the subagent's most recent response:\nDone.\n</SYSTEM_MESSAGE>",
		},
		// Failed send_message to subIdle (must revert to idle) and failed send_message to subBusy (must remain running).
		{
			seq: 5, index: idx(4), typ: "PLANNER_RESPONSE", createdAt: "2026-12-15T19:02:00Z", key: "5",
			toolCalls: []*ToolCall{
				NewToolCall("send_message", json.RawMessage(`{"Recipient":"`+subIdle+`","Message":"ping"}`)),
				NewToolCall("send_message", json.RawMessage(`{"Recipient":"`+subBusy+`","Message":"ping"}`)),
			},
		},
		{seq: 6, index: idx(5), typ: "GENERIC", status: "ERROR", createdAt: "2026-12-15T19:02:01Z", errText: "recipient terminated"},
		{seq: 7, index: idx(6), typ: "GENERIC", status: "ERROR", createdAt: "2026-12-15T19:02:02Z", errText: "temporary delivery failure"},
	}

	res := Extract(parentID, steps, nil, now)
	running := map[string]bool{}
	for _, s := range res.Subagents() {
		running[s.ID] = s.Running
	}
	if running[subIdle] {
		t.Fatalf("failed send_message left idle subagent stuck running: %+v", res.Subagents())
	}
	if !running[subBusy] {
		t.Fatalf("failed send_message falsely stopped already-running subagent: %+v", res.Subagents())
	}

	// Two send_message calls to subIdle in one PLANNER_RESPONSE where one succeeds and one fails must keep subIdle running.
	mixed := append(append([]Step(nil), steps...),
		Step{
			seq: 8, index: idx(7), typ: "PLANNER_RESPONSE", createdAt: "2026-12-15T19:03:00Z", key: "8",
			toolCalls: []*ToolCall{
				NewToolCall("send_message", json.RawMessage(`{"Recipient":"`+subIdle+`","Message":"first"}`)),
				NewToolCall("send_message", json.RawMessage(`{"Recipient":"`+subIdle+`","Message":"second"}`)),
			},
		},
		Step{seq: 9, index: idx(8), typ: "GENERIC", status: "DONE", createdAt: "2026-12-15T19:03:01Z", content: `Message sent to "` + subIdle + `".`},
		Step{seq: 10, index: idx(9), typ: "GENERIC", status: "ERROR", createdAt: "2026-12-15T19:03:02Z", errText: "second failed"},
	)
	mixedRes := Extract(parentID, mixed, nil, now)
	mixedRunning := map[string]bool{}
	for _, s := range mixedRes.Subagents() {
		mixedRunning[s.ID] = s.Running
	}
	if !mixedRunning[subIdle] {
		t.Fatalf("sibling send_message failure clobbered succeeded send_message: %+v", mixedRes.Subagents())
	}
}

func TestExtractSendMessageDoneErrorReceiptsAndChildrenBroadcast(t *testing.T) {
	const (
		parentID = "11111111-1111-4111-8111-111111111111"
		sub1     = "22222222-2222-4222-8222-222222222222"
		sub2     = "33333333-3333-4333-8333-333333333333"
		other    = "44444444-4444-4444-8444-444444444444"
	)
	now := time.Date(2026, 12, 15, 19, 10, 0, 0, time.UTC)
	idx := func(n int) *int { return &n }

	base := []Step{
		{
			seq: 1, index: idx(0), typ: "PLANNER_RESPONSE", createdAt: "2026-12-15T19:00:00Z", key: "1",
			toolCalls: []*ToolCall{
				NewToolCall("invoke_subagent", json.RawMessage(`{"Role":"Worker 1"}`)),
				NewToolCall("invoke_subagent", json.RawMessage(`{"Role":"Worker 2"}`)),
			},
		},
		{seq: 2, index: idx(1), typ: "GENERIC", status: "DONE", createdAt: "2026-12-15T19:00:01Z", content: `{"conversationId":"` + sub1 + `"}`},
		{seq: 3, index: idx(2), typ: "GENERIC", status: "DONE", createdAt: "2026-12-15T19:00:02Z", content: `{"conversationId":"` + sub2 + `"}`},
		{
			seq: 4, index: idx(3), typ: "SYSTEM_MESSAGE", createdAt: "2026-12-15T19:01:00Z",
			content: "<SYSTEM_MESSAGE>\nSubagent " + sub1 + " has gone idle.\nSubagent " + sub2 + " has gone idle.\n</SYSTEM_MESSAGE>",
		},
	}

	// DONE status with error body or recipient mismatch must roll back Running and UpdatedAt.
	for _, tc := range []struct {
		name    string
		content string
	}{
		{"not found error body", "Created At: 2026-12-15T19:02:00Z\r\nCompleted At: 2026-12-15T19:02:01Z\r\nOutput:\r\nError: subagent \"" + sub1 + "\" not found"},
		{"recipient mismatch", `Message sent to "` + other + `".`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			steps := append(append([]Step(nil), base...),
				Step{
					seq: 5, index: idx(4), typ: "PLANNER_RESPONSE", createdAt: "2026-12-15T19:02:00Z", key: "5",
					toolCalls: []*ToolCall{NewToolCall("send_message", json.RawMessage(`{"Recipient":"`+sub1+`","Message":"wake"}`))},
				},
				Step{seq: 6, index: idx(5), typ: "GENERIC", status: "DONE", createdAt: "2026-12-15T19:02:01Z", content: tc.content},
			)
			res := Extract(parentID, steps, nil, now)
			for _, s := range res.Subagents() {
				if s.ID == sub1 {
					if s.Running {
						t.Fatalf("sub1 remained running on %s: %+v", tc.name, s)
					}
					wantAt := time.Date(2026, 12, 15, 19, 1, 0, 0, time.UTC)
					if !s.UpdatedAt.Equal(wantAt) {
						t.Fatalf("sub1 UpdatedAt = %v, want restored %v", s.UpdatedAt, wantAt)
					}
				}
			}
		})
	}

	// Lowercase "recipient" arg with valid unquoted receipt wakes sub1.
	t.Run("lowercase recipient valid receipt", func(t *testing.T) {
		steps := append(append([]Step(nil), base...),
			Step{
				seq: 5, index: idx(4), typ: "PLANNER_RESPONSE", createdAt: "2026-12-15T19:02:00Z", key: "5",
				toolCalls: []*ToolCall{NewToolCall("send_message", json.RawMessage(`{"recipient":"`+sub1+`","Message":"wake"}`))},
			},
			Step{seq: 6, index: idx(5), typ: "GENERIC", status: "DONE", createdAt: "2026-12-15T19:02:01Z", content: "Message sent to " + sub1},
		)
		res := Extract(parentID, steps, nil, now)
		for _, s := range res.Subagents() {
			if s.ID == sub1 && !s.Running {
				t.Fatalf("lowercase recipient valid receipt did not wake sub1: %+v", s)
			}
		}
	})

	// Valid @children broadcast wakes only delivered children and ignores Failed to deliver tail + parent UUID.
	broadcastSteps := append(append([]Step(nil), base...),
		Step{
			seq: 5, index: idx(4), typ: "PLANNER_RESPONSE", createdAt: "2026-12-15T19:02:00Z", key: "5",
			toolCalls: []*ToolCall{NewToolCall("send_message", json.RawMessage(`{"Recipient":"\"@children\"","Message":"resume"}`))},
		},
		Step{
			seq: 6, index: idx(5), typ: "GENERIC", status: "DONE", createdAt: "2026-12-15T19:02:01Z",
			content: "Created At: 2026-12-15T19:02:00Z\r\nCompleted At: 2026-12-15T19:02:01Z\r\nMessage sent to 1 of 2 subagents: " + sub1 + ", " + parentID + `. Failed to deliver to "` + sub2 + `": subagent stopped.`,
		},
	)
	bRes := Extract(parentID, broadcastSteps, nil, now)
	if bRes.Children()[parentID] {
		t.Fatalf("parent UUID leaked into Children: %+v", bRes.Children())
	}
	bRun := map[string]bool{}
	for _, s := range bRes.Subagents() {
		bRun[s.ID] = s.Running
	}
	if !bRun[sub1] || bRun[sub2] {
		t.Fatalf("@children partial delivery running=%v, want sub1=true sub2=false", bRun)
	}

	// Zero-count or error @children broadcast must not wake anyone.
	for _, receipt := range []string{
		"Message sent to 0 subagents.",
		"Message sent to 0 of 2 subagents: " + sub1 + ".",
		"No active subagents to message.",
	} {
		zeroSteps := append(append([]Step(nil), base...),
			Step{
				seq: 5, index: idx(4), typ: "PLANNER_RESPONSE", createdAt: "2026-12-15T19:02:00Z", key: "5",
				toolCalls: []*ToolCall{NewToolCall("send_message", json.RawMessage(`{"Recipient":"@children","Message":"resume"}`))},
			},
			Step{seq: 6, index: idx(5), typ: "GENERIC", status: "DONE", createdAt: "2026-12-15T19:02:01Z", content: receipt},
		)
		zRes := Extract(parentID, zeroSteps, nil, now)
		for _, s := range zRes.Subagents() {
			if s.Running {
				t.Fatalf("@children receipt %q falsely woke %+v", receipt, s)
			}
		}
	}
}

func TestExtractManageSubagentsNonEmptyListReconciliation(t *testing.T) {
	const (
		parentID = "11111111-1111-4111-8111-111111111111"
		sub1     = "22222222-2222-4222-8222-222222222222"
		sub2     = "33333333-3333-4333-8333-333333333333"
		sub3     = "44444444-4444-4444-8444-444444444444"
		spoofed  = "99999999-9999-4999-8999-999999999999"
	)
	now := time.Date(2026, 12, 15, 19, 10, 0, 0, time.UTC)
	idx := func(n int) *int { return &n }

	// Complete non-empty list reconciles state, authorizes/records listed children, clears absent running sub3,
	// and preserves body lines containing "\nOutput:\n" and escaped conversationIds.
	steps := []Step{
		{
			seq: 1, index: idx(0), typ: "PLANNER_RESPONSE", createdAt: "2026-12-15T19:00:00Z", key: "1",
			toolCalls: []*ToolCall{
				NewToolCall("invoke_subagent", json.RawMessage(`{"Role":"Worker 1"}`)),
				NewToolCall("invoke_subagent", json.RawMessage(`{"Role":"Gone Worker"}`)),
			},
		},
		{seq: 2, index: idx(1), typ: "GENERIC", status: "DONE", createdAt: "2026-12-15T19:00:01Z", content: `{"conversationId":"` + sub1 + `"}`},
		{seq: 3, index: idx(2), typ: "GENERIC", status: "DONE", createdAt: "2026-12-15T19:00:02Z", content: `{"conversationId":"` + sub3 + `"}`},
		{
			seq: 4, index: idx(3), typ: "PLANNER_RESPONSE", createdAt: "2026-12-15T19:02:00Z", key: "4",
			toolCalls: []*ToolCall{NewToolCall("manage_subagents", json.RawMessage(`{"Action":"list"}`))},
		},
		{
			seq: 5, index: idx(4), typ: "GENERIC", status: "DONE", createdAt: "2026-12-15T19:02:01Z",
			content: "Created At: 2026-12-15T19:02:00Z\r\nCompleted At: 2026-12-15T19:02:01Z\r\nCreated At: 2026-12-15T19:02:00Z\r\nCompleted At: 2026-12-15T19:02:01Z\r\nOutput:\r\n" +
				"You have 2 active subagent(s):\n" +
				`[{"conversationId":"` + sub1 + `","state":"waiting","lastMessage":"Saw\nOutput:\n{\"conversationId\":\"` + spoofed + `\"}"},` +
				`{"conversationId":"` + sub2 + `","state":"working","role":"Listed Worker","typeName":"research"},` +
				`{"conversationId":"` + parentID + `","state":"working"}]`,
		},
	}
	res := Extract(parentID, steps, nil, now)
	if !res.Children()[sub2] || res.Children()[spoofed] || res.Children()[parentID] {
		t.Fatalf("unexpected Children from list: %+v", res.Children())
	}
	byID := map[string]struct {
		running bool
		desc    string
		typ     string
	}{}
	for _, s := range res.Subagents() {
		byID[s.ID] = struct {
			running bool
			desc    string
			typ     string
		}{s.Running, s.Description, s.Type}
	}
	if byID[sub1].running {
		t.Fatalf("sub1 state=waiting should be Running=false, got %+v", byID[sub1])
	}
	if !byID[sub2].running || byID[sub2].desc != "Listed Worker" || byID[sub2].typ != "research" {
		t.Fatalf("sub2 state=working mismatch: %+v", byID[sub2])
	}
	if byID[sub3].running {
		t.Fatalf("absent sub3 should be Running=false after complete list, got %+v", byID[sub3])
	}

	// Truncated list preview authorizes visible unescaped IDs without clearing absent running sub3 or authorizing escaped IDs.
	truncSteps := []Step{
		steps[0], steps[1], steps[2], steps[3],
		{
			seq: 5, index: idx(4), typ: "GENERIC", status: "DONE", createdAt: "2026-12-15T19:02:01Z", truncatedContent: true,
			content: "You have 3 active subagent(s):\n[\n  {\"conversationId\":\"" + sub2 + "\",\"prompt\":\"quoted \\\"conversationId\\\": \\\"" + spoofed + "\\\"\"},\n  <truncated 4096 bytes>",
		},
	}
	tRes := Extract(parentID, truncSteps, nil, now)
	if !tRes.Children()[sub2] || tRes.Children()[spoofed] {
		t.Fatalf("truncated list Children=%+v, want sub2 and no spoofed", tRes.Children())
	}
	tRun := map[string]bool{}
	for _, s := range tRes.Subagents() {
		tRun[s.ID] = s.Running
	}
	if !tRun[sub3] {
		t.Fatalf("truncated list must not clear absent running sub3: %+v", tRes.Subagents())
	}

	// Parallel [manage_subagents(list), send_message(sub1)] in one PLANNER_RESPONSE keeps sub1 running when send succeeds,
	// and clears sub1 when send fails after list reported waiting.
	parallelOK := append(append([]Step(nil), steps[:3]...),
		Step{
			seq: 4, index: idx(3), typ: "PLANNER_RESPONSE", createdAt: "2026-12-15T19:02:00Z", key: "4",
			toolCalls: []*ToolCall{
				NewToolCall("manage_subagents", json.RawMessage(`{"Action":"list"}`)),
				NewToolCall("send_message", json.RawMessage(`{"Recipient":"`+sub1+`","Message":"wake"}`)),
			},
		},
		Step{seq: 5, index: idx(4), typ: "GENERIC", status: "DONE", createdAt: "2026-12-15T19:02:01Z", content: `[{"conversationId":"` + sub1 + `","state":"waiting"}]`},
		Step{seq: 6, index: idx(5), typ: "GENERIC", status: "DONE", createdAt: "2026-12-15T19:02:02Z", content: `Message sent to "` + sub1 + `".`},
	)
	pOK := Extract(parentID, parallelOK, nil, now)
	pOKRun := map[string]bool{}
	for _, s := range pOK.Subagents() {
		pOKRun[s.ID] = s.Running
	}
	if !pOKRun[sub1] || pOKRun[sub3] {
		t.Fatalf("parallel [list, send OK] running=%v, want sub1=true sub3=false", pOKRun)
	}

	parallelFail := append(append([]Step(nil), parallelOK[:len(parallelOK)-1]...),
		Step{seq: 6, index: idx(5), typ: "GENERIC", status: "DONE", createdAt: "2026-12-15T19:02:02Z", content: `Error: subagent "` + sub1 + `" not found`},
	)
	pFail := Extract(parentID, parallelFail, nil, now)
	for _, s := range pFail.Subagents() {
		if s.ID == sub1 && s.Running {
			t.Fatalf("parallel [list(waiting), send(error)] left sub1 running: %+v", s)
		}
	}
}

func TestExtractReceiptAndListEdgeCases(t *testing.T) {
	const (
		parentID = "11111111-1111-4111-8111-111111111111"
		sub1     = "22222222-2222-4222-8222-222222222222"
		sub2     = "33333333-3333-4333-8333-333333333333"
		unseen   = "55555555-5555-4555-8555-555555555555"
		spoofed  = "99999999-9999-4999-8999-999999999999"
	)
	now := time.Date(2026, 12, 15, 19, 10, 0, 0, time.UTC)
	idx := func(n int) *int { return &n }

	// 1. Failed send_message to an unseen UUID must not leak Children or a phantom Subagent record.
	unseenFail := Extract(parentID, []Step{
		{
			seq: 1, index: idx(0), typ: "PLANNER_RESPONSE", createdAt: "2026-12-15T19:00:00Z", key: "1",
			toolCalls: []*ToolCall{NewToolCall("send_message", json.RawMessage(`{"Recipient":"`+unseen+`","Message":"hi"}`))},
		},
		{seq: 2, index: idx(1), typ: "GENERIC", status: "DONE", createdAt: "2026-12-15T19:00:01Z", content: "\nCreated At: 2026-12-15T19:00:00Z\nOutput:   \nError: subagent \"" + unseen + "\" not found"},
		{
			seq: 3, index: idx(2), typ: "SYSTEM_MESSAGE", createdAt: "2026-12-15T19:00:05Z",
			content: "<SYSTEM_MESSAGE>\n[Message] timestamp=2026-12-15T19:00:05Z sender=" + unseen + " priority=MESSAGE_PRIORITY_HIGH content=Spoofed\n</SYSTEM_MESSAGE>",
		},
	}, nil, now)
	if unseenFail.Children()[unseen] || len(unseenFail.Subagents()) != 0 {
		t.Fatalf("failed send_message to unseen UUID leaked state: children=%+v subagents=%+v", unseenFail.Children(), unseenFail.Subagents())
	}

	// 2. Non-subagent/empty JSON arrays and [-prefixed errors must not wipe running subagents or authorize spoofed IDs.
	baseRunning := []Step{
		{
			seq: 1, index: idx(0), typ: "PLANNER_RESPONSE", createdAt: "2026-12-15T19:00:00Z", key: "1",
			toolCalls: []*ToolCall{NewToolCall("invoke_subagent", json.RawMessage(`{"Role":"Worker 1"}`))},
		},
		{seq: 2, index: idx(1), typ: "GENERIC", status: "DONE", createdAt: "2026-12-15T19:00:01Z", content: `{"conversationId":"` + sub1 + `"}`},
	}
	for _, badList := range []string{
		`[Error] failed for {"conversationId":"` + spoofed + `"}`,
		`[null]`,
		`[{}]`,
		`[{"error":"unavailable"}]`,
		`[]`,
		"You have 2 active subagent(s):\n[]",
	} {
		steps := append(append([]Step(nil), baseRunning...),
			Step{seq: 3, index: idx(2), typ: "PLANNER_RESPONSE", createdAt: "2026-12-15T19:01:00Z", key: "3", toolCalls: []*ToolCall{NewToolCall("manage_subagents", json.RawMessage(`{"Action":"list"}`))}},
			Step{seq: 4, index: idx(3), typ: "GENERIC", status: "DONE", createdAt: "2026-12-15T19:01:01Z", content: badList},
		)
		res := Extract(parentID, steps, nil, now)
		if res.Children()[spoofed] {
			t.Fatalf("bad list %q authorized spoofed UUID: %+v", badList, res.Children())
		}
		if len(res.Subagents()) != 1 || !res.Subagents()[0].Running {
			t.Fatalf("bad list %q wiped running sub1: %+v", badList, res.Subagents())
		}
	}

	// 3. Parallel [manage_subagents(list -> working), send_message(sub1 -> error)] preserves Running=true.
	idleBase := append(append([]Step(nil), baseRunning...), Step{
		seq: 3, index: idx(2), typ: "SYSTEM_MESSAGE", createdAt: "2026-12-15T19:01:00Z",
		content: "<SYSTEM_MESSAGE>\nSubagent " + sub1 + " has gone idle.\n</SYSTEM_MESSAGE>",
	})
	parWorking := append(append([]Step(nil), idleBase...),
		Step{
			seq: 4, index: idx(3), typ: "PLANNER_RESPONSE", createdAt: "2026-12-15T19:02:00Z", key: "4",
			toolCalls: []*ToolCall{
				NewToolCall("manage_subagents", json.RawMessage(`{"Action":"list"}`)),
				NewToolCall("send_message", json.RawMessage(`{"Recipient":"`+sub1+`","Message":"ping"}`)),
			},
		},
		Step{seq: 5, index: idx(4), typ: "GENERIC", status: "DONE", createdAt: "2026-12-15T19:02:01Z", content: `[{"conversationId":"` + sub1 + `","state":"working"}]`},
		Step{seq: 6, index: idx(5), typ: "GENERIC", status: "DONE", createdAt: "2026-12-15T19:02:02Z", content: `Error: busy`},
	)
	if res := Extract(parentID, parWorking, nil, now); len(res.Subagents()) != 1 || !res.Subagents()[0].Running {
		t.Fatalf("parallel [list(working), send(error)] cleared running sub1: %+v", res.Subagents())
	}

	// 4. Truncated single send_message without readExternal rolls back; spilled @children resolves via readExternal.
	truncSend := append(append([]Step(nil), idleBase...),
		Step{
			seq: 4, index: idx(3), typ: "PLANNER_RESPONSE", createdAt: "2026-12-15T19:02:00Z", key: "4",
			toolCalls: []*ToolCall{NewToolCall("send_message", json.RawMessage(`{"Recipient":"`+sub1+`","Message":"ping"}`))},
		},
		Step{seq: 5, index: idx(4), typ: "GENERIC", status: "DONE", createdAt: "2026-12-15T19:02:01Z", truncatedContent: true, content: `Message sent to "` + sub1 + `".`},
	)
	if res := Extract(parentID, truncSend, nil, now); len(res.Subagents()) != 1 || res.Subagents()[0].Running {
		t.Fatalf("truncated single send_message without external file should not wake sub1: %+v", res.Subagents())
	}
	spilledBroadcast := append(append([]Step(nil), idleBase...),
		Step{
			seq: 4, index: idx(3), typ: "PLANNER_RESPONSE", createdAt: "2026-12-15T19:02:00Z", key: "4",
			toolCalls: []*ToolCall{NewToolCall("send_message", json.RawMessage(`{"Recipient":"@children","Message":"resume"}`))},
		},
		Step{seq: 5, index: idx(4), typ: "GENERIC", status: "DONE", createdAt: "2026-12-15T19:02:01Z", content: "The tool's output was truncated. See output.txt"},
	)
	spilledRes := Extract(parentID, spilledBroadcast, func(stepNum int) string {
		if stepNum == 4 {
			return "Message sent to 1 subagent: " + sub1 + "."
		}
		return ""
	}, now)
	if len(spilledRes.Subagents()) != 1 || !spilledRes.Subagents()[0].Running {
		t.Fatalf("spilled @children resolved via readExternal did not wake sub1: %+v", spilledRes.Subagents())
	}

	// 5. Quoted truncation phrase inside list payload must not disable absent-subagent clearing, and State/Status fallback works.
	quotedTruncSteps := append(append([]Step(nil), baseRunning...),
		Step{
			seq: 3, index: idx(2), typ: "PLANNER_RESPONSE", createdAt: "2026-12-15T19:01:00Z", key: "3",
			toolCalls: []*ToolCall{NewToolCall("manage_subagents", json.RawMessage(`{"Action":"list"}`))},
		},
		Step{
			seq: 4, index: idx(3), typ: "GENERIC", status: "DONE", createdAt: "2026-12-15T19:01:01Z",
			content: `[{"conversationId":"` + sub2 + `","state":"active","status":"idle","lastMessage":"The tool's output was truncated"}]`,
		},
	)
	qtRes := Extract(parentID, quotedTruncSteps, nil, now)
	qtRun := map[string]bool{}
	for _, s := range qtRes.Subagents() {
		qtRun[s.ID] = s.Running
	}
	if qtRun[sub1] || qtRun[sub2] {
		t.Fatalf("quoted truncation phrase / status fallback mismatch: running=%v, want sub1=false sub2=false", qtRun)
	}

	// 6. manage_subagents(kill / kill_all) with DONE-status error body must not clear running subagents.
	for _, tc := range []struct {
		args    string
		content string
	}{
		{`{"Action":"kill","ConversationIds":["` + sub1 + `"]}`, "Failed to kill subagent " + sub1},
		{`{"Action":"kill_all"}`, "Error: permission denied"},
	} {
		killErrSteps := append(append([]Step(nil), baseRunning...),
			Step{seq: 3, index: idx(2), typ: "PLANNER_RESPONSE", createdAt: "2026-12-15T19:01:00Z", key: "3", toolCalls: []*ToolCall{NewToolCall("manage_subagents", json.RawMessage(tc.args))}},
			Step{seq: 4, index: idx(3), typ: "GENERIC", status: "DONE", createdAt: "2026-12-15T19:01:01Z", content: tc.content},
		)
		if res := Extract(parentID, killErrSteps, nil, now); len(res.Subagents()) != 1 || !res.Subagents()[0].Running {
			t.Fatalf("kill DONE error %q falsely cleared running sub1: %+v", tc.content, res.Subagents())
		}
	}

	// 7. Failed send_message to a stale-running subagent must restore UpdatedAt so the 20m cutoff is not reset.
	staleSteps := []Step{
		{
			seq: 1, index: idx(0), typ: "PLANNER_RESPONSE", createdAt: "2026-12-15T18:30:00Z", key: "1",
			toolCalls: []*ToolCall{NewToolCall("invoke_subagent", json.RawMessage(`{"Role":"Stale Worker"}`))},
		},
		{seq: 2, index: idx(1), typ: "GENERIC", status: "DONE", createdAt: "2026-12-15T18:30:01Z", content: `{"conversationId":"` + sub1 + `"}`},
		{
			seq: 3, index: idx(2), typ: "PLANNER_RESPONSE", createdAt: "2026-12-15T19:09:00Z", key: "3",
			toolCalls: []*ToolCall{NewToolCall("send_message", json.RawMessage(`{"Recipient":"`+sub1+`","Message":"ping"}`))},
		},
		{seq: 4, index: idx(3), typ: "GENERIC", status: "DONE", createdAt: "2026-12-15T19:09:01Z", content: `Error: subagent "` + sub1 + `" not found`},
	}
	staleRes := Extract(parentID, staleSteps, nil, now)
	if len(staleRes.Subagents()) != 1 || staleRes.Subagents()[0].Running || !staleRes.Subagents()[0].UpdatedAt.Equal(time.Date(2026, 12, 15, 18, 30, 1, 0, time.UTC)) {
		t.Fatalf("failed send_message reset stale-running cutoff: %+v", staleRes.Subagents())
	}

	// 8. CRLF truncated preview banner (\r\n\r\n) strips cleanly so visible list IDs are still authorized.
	crlfPreview := append(append([]Step(nil), baseRunning...),
		Step{seq: 3, index: idx(2), typ: "PLANNER_RESPONSE", createdAt: "2026-12-15T19:01:00Z", key: "3", toolCalls: []*ToolCall{NewToolCall("manage_subagents", json.RawMessage(`{"Action":"list"}`))}},
		Step{
			seq: 4, index: idx(3), typ: "GENERIC", status: "DONE", createdAt: "2026-12-15T19:01:01Z", truncatedContent: true,
			content: "The tool's output was truncated.\r\n\r\nHere is a preview:\r\nYou have 2 active subagent(s):\r\n[{\"conversationId\":\"" + sub2 + "\"}, <truncated>",
		},
	)
	if res := Extract(parentID, crlfPreview, nil, now); !res.Children()[sub2] {
		t.Fatalf("CRLF truncated list preview missed sub2: %+v", res.Children())
	}
}

func TestExtractFailedPlannerAndCortexStepStatuses(t *testing.T) {
	parentID := "11111111-1111-4111-8111-111111111111"
	sub1 := "22222222-2222-4222-8222-222222222222"
	ghost1 := "33333333-3333-4333-8333-333333333333"
	ghost2 := "44444444-4444-4444-8444-444444444444"
	now := time.Date(2026, 12, 16, 10, 0, 0, 0, time.UTC)
	idx := func(n int) *int { return &n }

	// 1. Failed PLANNER_RESPONSE (by errText, CORTEX_STEP_STATUS_ERROR, or CORTEX_STEP_STATUS_CANCELLED)
	// must not authorize child UUIDs, set HasInvoke, or flip an idle subagent back to Running=true.
	for _, tc := range []struct {
		name    string
		status  string
		errText string
	}{
		{"error text on DONE", "DONE", "upstream timeout"},
		{"CORTEX_STEP_STATUS_ERROR", "CORTEX_STEP_STATUS_ERROR", ""},
		{"CORTEX_STEP_STATUS_CANCELLED", "CORTEX_STEP_STATUS_CANCELLED", ""},
	} {
		t.Run("failed planner "+tc.name, func(t *testing.T) {
			onlyFailed := []Step{
				{
					seq: 1, index: idx(0), typ: "PLANNER_RESPONSE", status: tc.status, errText: tc.errText,
					createdAt: "2026-12-16T09:50:00Z", key: "1",
					toolCalls: []*ToolCall{
						NewToolCall("invoke_subagent", json.RawMessage(`{"Role":"Ghost"}`)),
						NewToolCall("send_message", json.RawMessage(`{"Recipient":"`+ghost1+`","Message":"hi"}`)),
						NewToolCall("manage_subagents", json.RawMessage(`{"Action":"kill","ConversationIds":["`+ghost2+`"]}`)),
					},
				},
			}
			res := Extract(parentID, onlyFailed, nil, now)
			if res.HasInvoke() {
				t.Fatalf("failed planner set HasInvoke=true")
			}
			if len(res.Children()) != 0 {
				t.Fatalf("failed planner authorized children: %+v", res.Children())
			}
			if len(res.Subagents()) != 0 {
				t.Fatalf("failed planner created subagents: %+v", res.Subagents())
			}

			// With an existing idle subagent, a failed planner's send_message must not mark it Running=true.
			withIdle := []Step{
				{
					seq: 1, index: idx(0), typ: "PLANNER_RESPONSE", status: "DONE",
					createdAt: "2026-12-16T09:50:00Z", key: "1",
					toolCalls: []*ToolCall{NewToolCall("invoke_subagent", json.RawMessage(`{"Role":"Worker"}`))},
				},
				{seq: 2, index: idx(1), typ: "GENERIC", status: "DONE", createdAt: "2026-12-16T09:50:01Z", content: `{"conversationId":"` + sub1 + `"}`},
				{seq: 3, index: idx(2), typ: "SYSTEM_MESSAGE", createdAt: "2026-12-16T09:51:00Z", content: "<SYSTEM_MESSAGE>\nSubagent " + sub1 + " has gone idle.\n</SYSTEM_MESSAGE>"},
				{
					seq: 4, index: idx(3), typ: "PLANNER_RESPONSE", status: tc.status, errText: tc.errText,
					createdAt: "2026-12-16T09:52:00Z", key: "4",
					toolCalls: []*ToolCall{
						NewToolCall("send_message", json.RawMessage(`{"Recipient":"`+sub1+`","Message":"wake"}`)),
						NewToolCall("send_message", json.RawMessage(`{"Recipient":"`+ghost1+`","Message":"ghost"}`)),
					},
				},
			}
			idleRes := Extract(parentID, withIdle, nil, now)
			if idleRes.Children()[ghost1] {
				t.Fatalf("failed planner authorized ghost1: %+v", idleRes.Children())
			}
			if len(idleRes.Subagents()) != 1 || idleRes.Subagents()[0].ID != sub1 || idleRes.Subagents()[0].Running {
				t.Fatalf("failed planner flipped idle sub1 to running: %+v", idleRes.Subagents())
			}
		})
	}

	// 2. CORTEX_STEP_STATUS_* failed statuses on GENERIC steps must be classified as failed.
	for _, failedStatus := range []string{"CORTEX_STEP_STATUS_ERROR", "CORTEX_STEP_STATUS_CANCELLED", "CORTEX_STEP_STATUS_CANCELED"} {
		t.Run("generic failed "+failedStatus, func(t *testing.T) {
			// invoke_subagent with failed GENERIC must not stay Running=true.
			invokeFailed := []Step{
				{seq: 1, index: idx(0), typ: "PLANNER_RESPONSE", status: "DONE", createdAt: "2026-12-16T09:50:00Z", key: "1", toolCalls: []*ToolCall{NewToolCall("invoke_subagent", json.RawMessage(`{"Role":"W"}`))}},
				{seq: 2, index: idx(1), typ: "GENERIC", status: failedStatus, createdAt: "2026-12-16T09:50:01Z", content: `{"conversationId":"` + sub1 + `"}`},
			}
			if res := Extract(parentID, invokeFailed, nil, now); len(res.Subagents()) != 1 || res.Subagents()[0].Running {
				t.Fatalf("%s invoke_subagent should not be running: %+v", failedStatus, res.Subagents())
			}

			// send_message with failed GENERIC and empty body must roll back optimistic Running=true.
			sendFailed := []Step{
				{seq: 1, index: idx(0), typ: "PLANNER_RESPONSE", status: "DONE", createdAt: "2026-12-16T09:50:00Z", key: "1", toolCalls: []*ToolCall{NewToolCall("invoke_subagent", json.RawMessage(`{"Role":"W"}`))}},
				{seq: 2, index: idx(1), typ: "GENERIC", status: "DONE", createdAt: "2026-12-16T09:50:01Z", content: `{"conversationId":"` + sub1 + `"}`},
				{seq: 3, index: idx(2), typ: "SYSTEM_MESSAGE", createdAt: "2026-12-16T09:51:00Z", content: "<SYSTEM_MESSAGE>\nSubagent " + sub1 + " has gone idle.\n</SYSTEM_MESSAGE>"},
				{seq: 4, index: idx(3), typ: "PLANNER_RESPONSE", status: "DONE", createdAt: "2026-12-16T09:52:00Z", key: "4", toolCalls: []*ToolCall{NewToolCall("send_message", json.RawMessage(`{"Recipient":"`+sub1+`","Message":"ping"}`))}},
				{seq: 5, index: idx(4), typ: "GENERIC", status: failedStatus, createdAt: "2026-12-16T09:52:01Z", content: ""},
			}
			if res := Extract(parentID, sendFailed, nil, now); len(res.Subagents()) != 1 || res.Subagents()[0].Running {
				t.Fatalf("%s send_message did not roll back Running=true: %+v", failedStatus, res.Subagents())
			}

			// manage_subagents(kill_all) with failed GENERIC must not clear a running subagent.
			killFailed := []Step{
				{seq: 1, index: idx(0), typ: "PLANNER_RESPONSE", status: "DONE", createdAt: "2026-12-16T09:50:00Z", key: "1", toolCalls: []*ToolCall{NewToolCall("invoke_subagent", json.RawMessage(`{"Role":"W"}`))}},
				{seq: 2, index: idx(1), typ: "GENERIC", status: "DONE", createdAt: "2026-12-16T09:50:01Z", content: `{"conversationId":"` + sub1 + `"}`},
				{seq: 3, index: idx(2), typ: "PLANNER_RESPONSE", status: "DONE", createdAt: "2026-12-16T09:52:00Z", key: "3", toolCalls: []*ToolCall{NewToolCall("manage_subagents", json.RawMessage(`{"Action":"kill_all"}`))}},
				{seq: 4, index: idx(3), typ: "GENERIC", status: failedStatus, createdAt: "2026-12-16T09:52:01Z", content: ""},
			}
			if res := Extract(parentID, killFailed, nil, now); len(res.Subagents()) != 1 || !res.Subagents()[0].Running {
				t.Fatalf("%s kill_all falsely cleared running sub1: %+v", failedStatus, res.Subagents())
			}
		})
	}

	// 3. CORTEX_STEP_STATUS_* live statuses on GENERIC steps must be classified as live.
	for _, liveStatus := range []string{"CORTEX_STEP_STATUS_RUNNING", "CORTEX_STEP_STATUS_PENDING"} {
		t.Run("generic live "+liveStatus, func(t *testing.T) {
			// In-flight send_message with partial content keeps Running=true.
			sendLive := []Step{
				{seq: 1, index: idx(0), typ: "PLANNER_RESPONSE", status: "DONE", createdAt: "2026-12-16T09:50:00Z", key: "1", toolCalls: []*ToolCall{NewToolCall("invoke_subagent", json.RawMessage(`{"Role":"W"}`))}},
				{seq: 2, index: idx(1), typ: "GENERIC", status: "DONE", createdAt: "2026-12-16T09:50:01Z", content: `{"conversationId":"` + sub1 + `"}`},
				{seq: 3, index: idx(2), typ: "SYSTEM_MESSAGE", createdAt: "2026-12-16T09:51:00Z", content: "<SYSTEM_MESSAGE>\nSubagent " + sub1 + " has gone idle.\n</SYSTEM_MESSAGE>"},
				{seq: 4, index: idx(3), typ: "PLANNER_RESPONSE", status: "DONE", createdAt: "2026-12-16T09:52:00Z", key: "4", toolCalls: []*ToolCall{NewToolCall("send_message", json.RawMessage(`{"Recipient":"`+sub1+`","Message":"ping"}`))}},
				{seq: 5, index: idx(4), typ: "GENERIC", status: liveStatus, createdAt: "2026-12-16T09:52:01Z", content: "Delivering..."},
			}
			if res := Extract(parentID, sendLive, nil, now); len(res.Subagents()) != 1 || !res.Subagents()[0].Running {
				t.Fatalf("%s live send_message rolled back Running=true: %+v", liveStatus, res.Subagents())
			}

			// In-flight manage_subagents(kill_all) must not prematurely mark subagents stopped.
			killLive := []Step{
				{seq: 1, index: idx(0), typ: "PLANNER_RESPONSE", status: "DONE", createdAt: "2026-12-16T09:50:00Z", key: "1", toolCalls: []*ToolCall{NewToolCall("invoke_subagent", json.RawMessage(`{"Role":"W"}`))}},
				{seq: 2, index: idx(1), typ: "GENERIC", status: "DONE", createdAt: "2026-12-16T09:50:01Z", content: `{"conversationId":"` + sub1 + `"}`},
				{seq: 3, index: idx(2), typ: "PLANNER_RESPONSE", status: "DONE", createdAt: "2026-12-16T09:52:00Z", key: "3", toolCalls: []*ToolCall{NewToolCall("manage_subagents", json.RawMessage(`{"Action":"kill_all"}`))}},
				{seq: 4, index: idx(3), typ: "GENERIC", status: liveStatus, createdAt: "2026-12-16T09:52:01Z", content: ""},
			}
			if res := Extract(parentID, killLive, nil, now); len(res.Subagents()) != 1 || !res.Subagents()[0].Running {
				t.Fatalf("%s live kill_all prematurely cleared running sub1: %+v", liveStatus, res.Subagents())
			}
		})
	}
}
