package transcript

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/devicewire"
)

func shareSyntheticAgyHistory() []byte {
	return []byte(strings.Join([]string{
		`{"step_index":0,"source":"USER_EXPLICIT","type":"USER_INPUT","status":"DONE","created_at":"2026-02-01T00:00:00Z","content":"<USER_REQUEST>\nSynthetic direct CLI prompt\n</USER_REQUEST>"}`,
		`{"step_index":1,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-02-01T00:00:01Z","model":"synthetic-model","thinking":"Synthetic private reasoning","content":"Synthetic intermediate narration","tool_calls":[{"name":"read_file","args":{"Path":"/workspace/a.txt","password":"synthetic-arg-secret"}},{"name":"run_command","args":{"CommandLine":"echo ok"}}]}`,
		// Out-of-order parallel tool completion: slot 1 (step_index 3) arrives before slot 0 (step_index 2).
		`{"step_index":3,"source":"MODEL","type":"GENERIC","status":"ERROR","created_at":"2026-02-01T00:00:02Z","content":"Created At: 2026-02-01T00:00:02Z\nCompleted At: 2026-02-01T00:00:02Z\nOutput:\nignored","error":"Synthetic tool error Authorization: Bearer synthetic-err-token"}`,
		`{"step_index":2,"source":"MODEL","type":"GENERIC","status":"DONE","created_at":"2026-02-01T00:00:02Z","content":"Created At: 2026-02-01T00:00:01Z\nCompleted At: 2026-02-01T00:00:02Z\nOutput:\nSynthetic file output token=synthetic-out-secret","media":[{"mime_type":"image/png","uri":"file:///workspace/private.png"}]}`,
		`{"step_index":4,"source":"SYSTEM","type":"SYSTEM_MESSAGE","status":"DONE","created_at":"2026-02-01T00:00:03Z","content":"<SYSTEM_MESSAGE>Synthetic internal notification</SYSTEM_MESSAGE>"}`,
		`{"step_index":5,"source":"SYSTEM","type":"CHECKPOINT","status":"DONE","created_at":"2026-02-01T00:00:04Z","content":"Synthetic compaction summary"}`,
		`{"step_index":6,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-02-01T00:00:05Z","model":"synthetic-model","thinking":"More private reasoning","content":"Synthetic final answer"}`,
	}, "\n") + "\n")
}

func TestShareAgyProjectionCompleteTurnsAndProvenance(t *testing.T) {
	data := append(append([]byte(nil), shareSyntheticAgyHistory()...),
		[]byte(`{"step_index":7,"source":"USER_EXPLICIT","type":"USER_INPUT","status":"DONE","created_at":"2026-02-01T00:01:00Z","content":"<USER_REQUEST>\nSecond synthetic prompt\n</USER_REQUEST>"}`+"\n"+
			`{"step_index":8,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-02-01T00:01:01Z","content":"Pending narration","tool_calls":[{"name":"read_file","args":{"Path":"/workspace/b.txt"}}]}`+"\n")...)

	out, err := ProjectShareBytes(context.Background(), data, "synthetic-agy-source", "synthetic-incarnation", nil)
	if err != nil || !out.Complete {
		t.Fatalf("agy projection failed: %+v %v", out, err)
	}
	if out.Frontier.Adapter != "agy-jsonl.v1" {
		t.Fatalf("adapter = %q, want agy-jsonl.v1", out.Frontier.Adapter)
	}
	if len(out.Messages) != 3 {
		t.Fatalf("messages = %d, want 3 (2 user + 1 completed assistant): %+v", len(out.Messages), out.Messages)
	}
	// Only the trailing unfinished turn is omitted; native USER_INPUT rows are kept as ordinary user messages.
	if out.Omitted != 1 || out.OmissionCounts["unfinished_turn"] != 1 {
		t.Fatalf("omitted = %d counts=%v, want 1 unfinished_turn (%v)", out.Omitted, out.OmissionCounts, out.Omissions)
	}
	if out.Messages[0].Message.Role != devicewire.PublicShareRoleUser ||
		out.Messages[0].Message.Text != "Synthetic direct CLI prompt" {
		t.Fatalf("unexpected first user message: %+v", out.Messages[0].Message)
	}
	if out.Messages[2].Message.Role != devicewire.PublicShareRoleUser ||
		out.Messages[2].Message.Text != "Second synthetic prompt" {
		t.Fatalf("unexpected second user message: %+v", out.Messages[2].Message)
	}

	msg := out.Messages[1]
	if msg.Message.Role != devicewire.PublicShareRoleAssistant || msg.Message.Text != "Synthetic final answer" {
		t.Fatalf("unexpected assistant message: %+v", msg.Message)
	}
	if msg.Timestamp.IsZero() {
		t.Fatal("expected non-zero RFC3339 timestamp for receipt interleaving")
	}
	// Execution must have both tools (paired in tool_calls order despite out-of-order GENERIC steps) plus intermediate narration.
	if len(msg.Message.Execution) != 3 {
		t.Fatalf("execution len = %d, want 3: %+v", len(msg.Message.Execution), msg.Message.Execution)
	}
	tool0 := msg.Message.Execution[0]
	tool1 := msg.Message.Execution[1]
	narration := msg.Message.Execution[2]
	if tool0.Kind != devicewire.ShareExecutionKindTool || tool0.Name != "read_file" || len(tool0.Results) != 1 || !strings.Contains(tool0.Results[0].Text, "Synthetic file output") {
		t.Fatalf("tool0 pairing mismatch: %+v", tool0)
	}
	if strings.Contains(tool0.Results[0].Text, "Created At:") {
		t.Fatalf("timestamp header was not stripped from tool output: %q", tool0.Results[0].Text)
	}
	if tool1.Kind != devicewire.ShareExecutionKindTool || tool1.Name != "run_command" || len(tool1.Results) != 1 || !strings.Contains(tool1.Results[0].Text, "Synthetic tool error") {
		t.Fatalf("tool1 pairing mismatch: %+v", tool1)
	}
	if narration.Kind != devicewire.ShareExecutionKindText || narration.Text != "Synthetic intermediate narration" {
		t.Fatalf("narration mismatch: %+v", narration)
	}

	raw, err := json.Marshal(out.Messages)
	if err != nil {
		t.Fatal(err)
	}
	encoded := string(raw)
	for _, forbidden := range []string{
		"Synthetic private reasoning",
		"More private reasoning",
		"Synthetic internal notification",
		"Synthetic compaction summary",
		"private.png",
		"synthetic-arg-secret",
		"synthetic-out-secret",
		"synthetic-err-token",
		"Pending narration",
	} {
		if strings.Contains(encoded, forbidden) {
			t.Fatalf("forbidden/private text %q leaked into projection: %s", forbidden, encoded)
		}
	}
}

func TestShareAgyInterruptedRelayedRunningAndIncompleteTools(t *testing.T) {
	oversized := strings.Repeat("z", ShareMessageLimit+10)
	data := []byte(strings.Join([]string{
		// Unverified user prompt with embedded context snapshot (stripped) and credential (redacted).
		`{"step_index":0,"source":"USER_EXPLICIT","type":"USER_INPUT","status":"DONE","created_at":"2026-02-01T00:00:00Z","content":"<USER_REQUEST>\nContent of persona-context://workspace.txt:\n<persona-context>\nprivate workspace note\n</persona-context>\nCheck token=secret-user-token\n</USER_REQUEST>"}`,
		// Earlier turn interrupted by a new USER_INPUT keeps its partial output marked interrupted=true.
		`{"step_index":1,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-02-01T00:00:01Z","content":"Partial reply before interrupt","tool_calls":[{"name":"read_file","args":{"Path":"/workspace/ok.txt"}},{"name":"read_file","args":{"Path":"/workspace/huge.txt"}}]}`,
		`{"step_index":2,"source":"MODEL","type":"GENERIC","status":"DONE","created_at":"2026-02-01T00:00:02Z","content":"ok inline"}`,
		// Single oversized tool output omits only that tool execution, not the entire turn.
		`{"step_index":3,"source":"MODEL","type":"GENERIC","status":"DONE","created_at":"2026-02-01T00:00:03Z","content":"` + oversized + `"}`,
		// Interrupting user prompt.
		`{"step_index":4,"source":"USER_EXPLICIT","type":"USER_INPUT","status":"DONE","created_at":"2026-02-01T00:01:00Z","content":"<USER_REQUEST>\nSwitch direction\n</USER_REQUEST>"}`,
		// Partial assistant output interrupted by ERROR_MESSAGE.
		`{"step_index":5,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-02-01T00:01:01Z","content":"Partial before stream error","tool_calls":[{"name":"run_command","args":{"CommandLine":"echo hi"}}]}`,
		`{"step_index":6,"source":"SYSTEM","type":"ERROR_MESSAGE","status":"ERROR","created_at":"2026-02-01T00:01:02Z","error":"stream interrupted"}`,
		// Relayed/delegated USER_INPUT sources (e.g. SUBAGENT, cross-session) are included as ordinary user messages;
		// SYSTEM steps stay omitted as unattended_turn.
		`{"step_index":7,"source":"SUBAGENT","type":"USER_INPUT","status":"DONE","created_at":"2026-02-01T00:02:00Z","content":"Subagent report"}`,
		`{"step_index":8,"source":"SYSTEM","type":"USER_INPUT","status":"DONE","created_at":"2026-02-01T00:02:01Z","content":"Scheduled wake"}`,
		`{"step_index":9,"source":"USER_EXPLICIT","type":"USER_INPUT","status":"DONE","created_at":"2026-02-01T00:02:02Z","content":"<USER_REQUEST>\n<cross-session-message from-name=\"peer\">Hello from peer</cross-session-message>\n</USER_REQUEST>"}`,
		// PLANNER_RESPONSE status FINISHED completes normally.
		`{"step_index":10,"source":"MODEL","type":"PLANNER_RESPONSE","status":"FINISHED","created_at":"2026-02-01T00:02:05Z","content":"Finished normally"}`,
		// Genuinely still-running trailing turn stays omitted as unfinished_turn.
		`{"step_index":11,"source":"USER_EXPLICIT","type":"USER_INPUT","status":"DONE","created_at":"2026-02-01T00:03:00Z","content":"<USER_REQUEST>\nFinal active question\n</USER_REQUEST>"}`,
		`{"step_index":12,"source":"MODEL","type":"PLANNER_RESPONSE","status":"RUNNING","created_at":"2026-02-01T00:03:01Z","content":"Still streaming"}`,
	}, "\n") + "\n")

	out, err := ProjectShareBytes(context.Background(), data, "synthetic-agy-rich", "inc-1", nil)
	if err != nil || !out.Complete {
		t.Fatalf("projection failed: %+v %v", out, err)
	}
	// Expected messages:
	// 0: user ("Check token=[REDACTED]")
	// 1: assistant ("Partial reply before interrupt", 1 surviving tool execution)
	// 2: user ("Switch direction")
	// 3: assistant ("Partial before stream error")
	// 4: user ("Subagent report", from SUBAGENT source)
	// 5: user ("Hello from peer", unwrapped from cross-session-message)
	// 6: assistant ("Finished normally")
	// 7: user ("Final active question")
	if len(out.Messages) != 8 {
		t.Fatalf("messages = %d, want 8: %+v", len(out.Messages), out.Messages)
	}
	if out.Messages[0].Message.Role != devicewire.PublicShareRoleUser || out.Messages[0].Message.Text != "Check token=[REDACTED]" {
		t.Fatalf("msg 0 mismatch: %+v", out.Messages[0].Message)
	}
	if out.Messages[1].Message.Text != "Partial reply before interrupt" || len(out.Messages[1].Message.Execution) != 1 {
		t.Fatalf("msg 1 mismatch: %+v", out.Messages[1].Message)
	}
	if out.Messages[3].Message.Text != "Partial before stream error" {
		t.Fatalf("msg 3 mismatch: %+v", out.Messages[3].Message)
	}
	if out.Messages[4].Message.Role != devicewire.PublicShareRoleUser || out.Messages[4].Message.Text != "Subagent report" {
		t.Fatalf("msg 4 mismatch: %+v", out.Messages[4].Message)
	}
	if out.Messages[5].Message.Role != devicewire.PublicShareRoleUser || out.Messages[5].Message.Text != "Hello from peer" {
		t.Fatalf("msg 5 mismatch: %+v", out.Messages[5].Message)
	}
	if out.Messages[6].Message.Text != "Finished normally" {
		t.Fatalf("msg 6 mismatch: %+v", out.Messages[6].Message)
	}
	wantCounts := map[string]int{
		"context_snapshot": 1,
		"component_limit":  1,
		"unattended_turn":  1,
		"unfinished_turn":  1,
	}
	for k, want := range wantCounts {
		if out.OmissionCounts[k] != want {
			t.Fatalf("omission_counts[%q] = %d, want %d (all=%v)", k, out.OmissionCounts[k], want, out.OmissionCounts)
		}
	}
	if out.OmissionCounts["relayed_turn"] != 0 {
		t.Fatalf("unexpected relayed_turn omissions: %v", out.OmissionCounts)
	}
	raw, _ := json.Marshal(out.Messages)
	for _, forbidden := range []string{"private workspace note", "secret-user-token", "Scheduled wake", "cross-session-message", "Still streaming"} {
		if strings.Contains(string(raw), forbidden) {
			t.Fatalf("forbidden text %q leaked: %s", forbidden, raw)
		}
	}
}

func TestShareAgyGapsSpilledOutputsRunningAndBackgroundWakeTurns(t *testing.T) {
	// Covers:
	// - Gap from a canceled parallel tool step (step_index 2 missing between slot 0=idx 1 and slot 2=idx 3).
	// - Spilled external tool output (.system_generated/steps/<n>/output.txt) omitted as component_incomplete without reading side file.
	// - Background GENERIC staying status=RUNNING in a completed turn.
	// - Background SYSTEM_MESSAGE waking the model after a final answer without USER_INPUT (separate assistant turn, never merged).
	data := []byte(strings.Join([]string{
		`{"step_index":0,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-02-01T00:00:01Z","tool_calls":[{"name":"read_file","args":{"Path":"/workspace/small.txt"}},{"name":"grep_search","args":{"Query":"canceled"}},{"name":"run_command","args":{"CommandLine":"huge-log"}},{"name":"run_command","args":{"CommandLine":"bg-task"}}]}`,
		// Slot 0 (idx=1): normal complete inline output.
		`{"step_index":1,"source":"MODEL","type":"GENERIC","status":"DONE","created_at":"2026-02-01T00:00:02Z","content":"Small inline output"}`,
		// Slot 1 (idx=2): GAP (canceled step omitted from JSONL) - must not be guessed or filled with slot 2's output!
		// Slot 2 (idx=3): spilled to external output.txt side file - execution entry must be omitted as component_incomplete.
		`{"step_index":3,"source":"MODEL","type":"GENERIC","status":"DONE","created_at":"2026-02-01T00:00:03Z","content":"Created At: 2026-02-01T00:00:02Z\nCompleted At: 2026-02-01T00:00:03Z\nOutput:\nThe tool's output was truncated due to being too long. You can find the full output in a file at file:///workspace/.system_generated/steps/3/output.txt.\n\nPreview snippet"}`,
		// Slot 3 (idx=4): stays RUNNING (backgrounded command).
		`{"step_index":4,"source":"MODEL","type":"GENERIC","status":"RUNNING","created_at":"2026-02-01T00:00:04Z","content":"Tool is running as a background task"}`,
		// Gap at step_index 5 (canceled planner retry), final answer at step_index 6.
		`{"step_index":6,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-02-01T00:00:05Z","content":"First turn complete"}`,
		// Background event wakes the model without any USER_INPUT.
		`{"step_index":7,"source":"SYSTEM","type":"SYSTEM_MESSAGE","status":"DONE","created_at":"2026-02-01T00:01:00Z","content":"<SYSTEM_MESSAGE>Background task finished</SYSTEM_MESSAGE>"}`,
		`{"step_index":8,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-02-01T00:01:01Z","content":"Autonomous follow-up turn"}`,
	}, "\n") + "\n")

	out, err := ProjectShareBytes(context.Background(), data, "synthetic-agy-gaps", "inc-1", nil)
	if err != nil || !out.Complete || out.Frontier.Adapter != "agy-jsonl.v1" {
		t.Fatalf("projection: %+v %v", out, err)
	}
	if len(out.Messages) != 2 {
		t.Fatalf("expected 2 separate assistant turns (not merged across background wake), got %d: %+v", len(out.Messages), out.Messages)
	}
	if out.Messages[0].Message.Text != "First turn complete" || out.Messages[1].Message.Text != "Autonomous follow-up turn" {
		t.Fatalf("unexpected turn texts: %q, %q", out.Messages[0].Message.Text, out.Messages[1].Message.Text)
	}
	if out.Omitted != 1 || len(out.Omissions) != 1 || out.Omissions[0] != "component_incomplete" {
		t.Fatalf("expected 1 component_incomplete omission for spilled output, got omitted=%d omissions=%v", out.Omitted, out.Omissions)
	}
	// Execution of turn 0 should retain slot 0 (inline), slot 1 (empty results, not guessed), slot 3 (RUNNING), and omit slot 2 (spilled).
	exec := out.Messages[0].Message.Execution
	if len(exec) != 3 {
		t.Fatalf("expected 3 execution entries after omitting spilled tool, got %d: %+v", len(exec), exec)
	}
	if exec[0].Name != "read_file" || len(exec[0].Results) != 1 || exec[0].Results[0].Text != "Small inline output" {
		t.Fatalf("slot 0 mismatch: %+v", exec[0])
	}
	if exec[1].Name != "grep_search" || len(exec[1].Results) != 0 {
		t.Fatalf("canceled gap slot 1 was filled or shifted: %+v", exec[1])
	}
	if exec[2].Name != "run_command" || len(exec[2].Results) != 1 || exec[2].Results[0].Text != "Tool is running as a background task" {
		t.Fatalf("running background slot 3 mismatch: %+v", exec[2])
	}
	raw, _ := json.Marshal(out.Messages)
	for _, leaked := range []string{"huge-log", "output.txt", "Preview snippet", "Background task finished"} {
		if strings.Contains(string(raw), leaked) {
			t.Fatalf("spilled or internal content %q leaked: %s", leaked, raw)
		}
	}
}

func TestShareAgyRejectsTruncatedAndMalformedRecords(t *testing.T) {
	cases := []struct {
		name   string
		data   string
		reason string
	}{
		{
			name:   "compact truncated_fields",
			data:   `{"step_index":0,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-02-01T00:00:01Z","content":"Clipped","truncated_fields":["content"]}` + "\n",
			reason: "source_incomplete",
		},
		{
			name:   "missing step_index",
			data:   `{"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-02-01T00:00:01Z","content":"No index"}` + "\n",
			reason: "source_incomplete",
		},
		{
			name:   "malformed json after agy header",
			data:   `{"step_index":0,"source":"USER_EXPLICIT","type":"USER_INPUT","status":"DONE","created_at":"2026-02-01T00:00:00Z","content":"hi"}` + "\n{broken\n",
			reason: "source_incomplete",
		},
		{
			name:   "unknown step type mid-file",
			data:   `{"step_index":0,"source":"USER_EXPLICIT","type":"USER_INPUT","status":"DONE","created_at":"2026-02-01T00:00:00Z","content":"hi"}` + "\n" + `{"step_index":1,"source":"MODEL","type":"FUTURE_UNKNOWN_STEP","status":"DONE","created_at":"2026-02-01T00:00:01Z","content":"x"}` + "\n",
			reason: "source_unsupported",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			out, err := ProjectShareBytes(context.Background(), []byte(tc.data), "synthetic-source", "synthetic-incarnation", nil)
			if err != nil || out.Complete || out.Reason != tc.reason || len(out.Messages) != 0 {
				t.Fatalf("got (%+v, %v), want incomplete reason=%q", out, err, tc.reason)
			}
		})
	}
}

func TestShareAgyEOFRewritePruneAndRewindFrontiers(t *testing.T) {
	ctx := context.Background()
	base := shareSyntheticAgyHistory()
	// Start a pending turn AND a partial trailing JSON line before frontier capture.
	pendingTurn := `{"step_index":7,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-02-01T00:01:00Z","tool_calls":[{"name":"read_file","args":{"Path":"/workspace/c.txt"}}]}` + "\n"
	partialLine := `{"step_index":8,"source":"MODEL","type":"GENERIC","status":"DONE","created_at":"2026-02-01T00:01:01Z","content":"Partial`
	observed := append(append(append([]byte(nil), base...), []byte(pendingTurn)...), []byte(partialLine)...)

	first, err := ProjectShareBytes(ctx, observed, "source-1", "inc-1", nil)
	if err != nil || !first.Complete || len(first.Messages) != 2 {
		t.Fatalf("first projection: %+v %v", first, err)
	}

	// Finish the partial line + close the pending turn, AND append a brand-new completed future turn.
	rest := ` tool output"}` + "\n" +
		`{"step_index":9,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-02-01T00:01:02Z","content":"Pending turn finished"}` + "\n" +
		`{"step_index":10,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-02-01T00:02:00Z","content":"Brand new future turn"}` + "\n"
	appended := append(append([]byte(nil), observed...), []byte(rest)...)
	next, err := ProjectShareBytes(ctx, appended, "source-1", "inc-1", &first.Frontier)
	if err != nil || !next.Complete || len(next.Messages) != 4 {
		t.Fatalf("next projection: %+v %v", next, err)
	}
	// Pending turn began before first.Frontier.EOF so its FirstSeen must stay < first.Frontier.EOF.
	if next.Messages[2].Message.Text != "Pending turn finished" || next.Messages[2].FirstSeen >= first.Frontier.EOF {
		t.Fatalf("pending turn became future content: firstSeen=%d eof=%d", next.Messages[2].FirstSeen, first.Frontier.EOF)
	}
	// Brand new turn began at/after first.Frontier.EOF so it is future-eligible.
	if next.Messages[3].Message.Text != "Brand new future turn" || next.Messages[3].FirstSeen < first.Frontier.EOF {
		t.Fatalf("future turn lost eligibility: firstSeen=%d eof=%d", next.Messages[3].FirstSeen, first.Frontier.EOF)
	}

	// Same-length byte rewrite (WriteFullTranscript) in accepted prefix must fail closed.
	rewritten := append([]byte(nil), appended...)
	rewritten[20] = 'X'
	bad, err := ProjectShareBytes(ctx, rewritten, "source-1", "inc-1", &next.Frontier)
	if err != nil || bad.Complete || bad.Reason != "source_changed" {
		t.Fatalf("same-length rewrite accepted: %+v %v", bad, err)
	}

	// Pruned/truncated file (pruneTranscriptFile) must fail closed with source_changed.
	pruned := base
	prunedRes, err := ProjectShareBytes(ctx, pruned, "source-1", "inc-1", &next.Frontier)
	if err != nil || prunedRes.Complete || prunedRes.Reason != "source_changed" {
		t.Fatalf("pruned transcript accepted: %+v %v", prunedRes, err)
	}

	// Source identity replacement must fail closed.
	replaced, err := ProjectShareBytes(ctx, appended, "source-other", "inc-1", &next.Frontier)
	if err != nil || replaced.Complete || replaced.Reason != "source_changed" {
		t.Fatalf("source replacement accepted: %+v %v", replaced, err)
	}

	// Post-frontier append-only rewind (earlier step_index) must fail closed with branch_changed.
	rewound := append(append([]byte(nil), appended...),
		[]byte(`{"step_index":6,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-02-01T00:03:00Z","content":"Rewound replacement answer"}`+"\n")...)
	branchBad, err := ProjectShareBytes(ctx, rewound, "source-1", "inc-1", &next.Frontier)
	if err != nil || branchBad.Complete || branchBad.Reason != "branch_changed" {
		t.Fatalf("post-frontier rewind accepted: %+v %v", branchBad, err)
	}

	// Post-frontier late GENERIC attempting to insert into an already-finalized earlier turn must fail closed.
	lateMutate := append(append([]byte(nil), appended...),
		[]byte(`{"step_index":4,"source":"MODEL","type":"GENERIC","status":"DONE","created_at":"2026-02-01T00:03:05Z","content":"Late injection"}`+"\n")...)
	lateBad, err := ProjectShareBytes(ctx, lateMutate, "source-1", "inc-1", &next.Frontier)
	if err != nil || lateBad.Complete || lateBad.Reason != "branch_changed" {
		t.Fatalf("retroactive late GENERIC accepted: %+v %v", lateBad, err)
	}

	// Pre-snapshot rewind: snapshot taken AFTER rewind hides abandoned branch and continues cleanly on active branch.
	preRewind := []byte(strings.Join([]string{
		`{"step_index":0,"source":"USER_EXPLICIT","type":"USER_INPUT","status":"DONE","created_at":"2026-02-01T00:00:00Z","content":"Old prompt"}`,
		`{"step_index":1,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-02-01T00:00:01Z","content":"Abandoned answer"}`,
		`{"step_index":0,"source":"USER_EXPLICIT","type":"USER_INPUT","status":"DONE","created_at":"2026-02-01T00:00:10Z","content":"Active prompt"}`,
		`{"step_index":1,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-02-01T00:00:11Z","content":"Active answer"}`,
	}, "\n") + "\n")
	snap, err := ProjectShareBytes(ctx, preRewind, "source-rewind", "inc-1", nil)
	if err != nil || !snap.Complete || len(snap.Messages) != 2 || snap.Messages[0].Message.Text != "Active prompt" || snap.Messages[1].Message.Text != "Active answer" {
		t.Fatalf("pre-snapshot rewind: %+v %v", snap, err)
	}
	continued := append(append([]byte(nil), preRewind...),
		[]byte(`{"step_index":2,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-02-01T00:00:20Z","content":"Follow-up answer"}`+"\n")...)
	snap2, err := ProjectShareBytes(ctx, continued, "source-rewind", "inc-1", &snap.Frontier)
	if err != nil || !snap2.Complete || len(snap2.Messages) != 3 || snap2.Messages[2].Message.Text != "Follow-up answer" {
		t.Fatalf("post-rewind continuation: %+v %v", snap2, err)
	}

	// Late parallel GENERIC arriving across a frontier while the turn is still pending stays on the
	// same branch and preserves the pending turn's original FirstSeen (< frontier.EOF).
	parallelPending := []byte(strings.Join([]string{
		`{"step_index":0,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-02-01T00:00:01Z","tool_calls":[{"name":"read_file","args":{"Path":"/workspace/x.txt"}},{"name":"read_file","args":{"Path":"/workspace/y.txt"}}]}`,
		`{"step_index":2,"source":"MODEL","type":"GENERIC","status":"DONE","created_at":"2026-02-01T00:00:02Z","content":"Second slot finished first"}`,
	}, "\n") + "\n")
	pFirst, err := ProjectShareBytes(ctx, parallelPending, "source-parallel", "inc-1", nil)
	if err != nil || !pFirst.Complete || len(pFirst.Messages) != 0 {
		t.Fatalf("parallel pending frontier: %+v %v", pFirst, err)
	}
	parallelFinished := append(append([]byte(nil), parallelPending...),
		[]byte(`{"step_index":1,"source":"MODEL","type":"GENERIC","status":"DONE","created_at":"2026-02-01T00:00:03Z","content":"First slot arrived late"}`+"\n"+
			`{"step_index":3,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-02-01T00:00:04Z","content":"Both parallel slots paired"}`+"\n")...)
	pSecond, err := ProjectShareBytes(ctx, parallelFinished, "source-parallel", "inc-1", &pFirst.Frontier)
	if err != nil || !pSecond.Complete || len(pSecond.Messages) != 1 {
		t.Fatalf("parallel late arrival across frontier: %+v %v", pSecond, err)
	}
	if pSecond.Messages[0].FirstSeen >= pFirst.Frontier.EOF {
		t.Fatalf("pending parallel turn became future content: firstSeen=%d eof=%d", pSecond.Messages[0].FirstSeen, pFirst.Frontier.EOF)
	}
	if len(pSecond.Messages[0].Message.Execution) != 2 ||
		pSecond.Messages[0].Message.Execution[0].Results[0].Text != "First slot arrived late" ||
		pSecond.Messages[0].Message.Execution[1].Results[0].Text != "Second slot finished first" {
		t.Fatalf("parallel late arrival slot pairing mismatch: %+v", pSecond.Messages[0].Message.Execution)
	}
	// An out-of-range late GENERIC after the parallel batch triggers branch_changed rather than insertion.
	outOfRangePending := append(append([]byte(nil), parallelPending...),
		[]byte(`{"step_index":9,"source":"MODEL","type":"GENERIC","status":"DONE","created_at":"2026-02-01T00:00:03Z","content":"Orphan"}`+"\n")...)
	pOrphan, err := ProjectShareBytes(ctx, outOfRangePending, "source-orphan", "inc-1", nil)
	if err != nil || !pOrphan.Complete {
		t.Fatalf("orphan baseline: %+v %v", pOrphan, err)
	}
	outOfRangeLate := append(append([]byte(nil), outOfRangePending...),
		[]byte(`{"step_index":5,"source":"MODEL","type":"GENERIC","status":"DONE","created_at":"2026-02-01T00:00:04Z","content":"Out of range late"}`+"\n")...)
	pOrphanLate, err := ProjectShareBytes(ctx, outOfRangeLate, "source-orphan", "inc-1", &pOrphan.Frontier)
	if err != nil || pOrphanLate.Complete || pOrphanLate.Reason != "branch_changed" {
		t.Fatalf("out-of-range late GENERIC accepted: %+v %v", pOrphanLate, err)
	}
}

func TestCaptureAgyShareProjectionInRoot(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	logsDir := filepath.Join(dir, ".system_generated", "logs")
	if err := os.MkdirAll(logsDir, 0o700); err != nil {
		t.Fatal(err)
	}
	rel := ".system_generated/logs/transcript_full.jsonl"
	fullPath := filepath.Join(dir, filepath.FromSlash(rel))
	if err := os.WriteFile(fullPath, shareSyntheticAgyHistory(), 0o600); err != nil {
		t.Fatal(err)
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()

	got, err := CaptureAgyShareProjectionInRoot(ctx, root, rel, fullPath, "inc-root", nil)
	if err != nil || !got.Complete || got.Frontier.Adapter != "agy-jsonl.v1" || len(got.Messages) != 2 {
		t.Fatalf("capture regular file: %+v %v", got, err)
	}
	// Missing file -> source_incomplete.
	missing, err := CaptureAgyShareProjectionInRoot(ctx, root, ".system_generated/logs/missing.jsonl", fullPath, "inc-root", nil)
	if err != nil || missing.Complete || missing.Reason != "source_incomplete" {
		t.Fatalf("missing file: %+v %v", missing, err)
	}
	// Symlink -> source_unsupported.
	symRel := ".system_generated/logs/symlink_full.jsonl"
	if err := os.Symlink(fullPath, filepath.Join(dir, filepath.FromSlash(symRel))); err != nil {
		t.Fatal(err)
	}
	sym, err := CaptureAgyShareProjectionInRoot(ctx, root, symRel, fullPath, "inc-root", nil)
	if err != nil || sym.Complete || sym.Reason != "source_unsupported" {
		t.Fatalf("symlink file: %+v %v", sym, err)
	}
}

func TestShareAgyPrivateKeyAcrossAssistantSegments(t *testing.T) {
	data := []byte(strings.Join([]string{
		`{"step_index":0,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-02-01T00:00:01Z","content":"-----BEGIN RSA PRIVATE KEY-----","tool_calls":[{"name":"read_file","args":{"Path":"/workspace/a.txt"}}]}`,
		`{"step_index":1,"source":"MODEL","type":"GENERIC","status":"DONE","created_at":"2026-02-01T00:00:02Z","content":"ok"}`,
		`{"step_index":2,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-02-01T00:00:03Z","content":"SyntheticSecretSuffix"}`,
	}, "\n") + "\n")
	out, err := ProjectShareBytes(context.Background(), data, "synthetic-source", "synthetic-incarnation", nil)
	if err != nil || !out.Complete || out.Frontier.Adapter != "agy-jsonl.v1" {
		t.Fatalf("projection: %+v %v", out, err)
	}
	if out.Omitted != 1 || len(out.Messages) != 0 {
		t.Fatalf("expected omitted component_limit, got: %+v", out)
	}
	raw, _ := json.Marshal(out.Messages)
	if strings.Contains(string(raw), "SyntheticSecretSuffix") {
		t.Fatalf("cross-segment private-key suffix published: %s", raw)
	}
}

func TestShareAgyRunningToDoneUpdatesPreserveTurnsAndLiveFrontier(t *testing.T) {
	ctx := context.Background()

	t.Run("one-shot background GENERIC RUNNING->DONE preserves later turns", func(t *testing.T) {
		data := []byte(strings.Join([]string{
			`{"step_index":0,"source":"USER_EXPLICIT","type":"USER_INPUT","status":"DONE","created_at":"2026-02-01T00:00:00Z","content":"Start server"}`,
			`{"step_index":1,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-02-01T00:00:01Z","tool_calls":[{"name":"run_command","args":{"CommandLine":"npm start"}}]}`,
			`{"step_index":2,"source":"MODEL","type":"GENERIC","status":"RUNNING","created_at":"2026-02-01T00:00:02Z","content":"Tool is running as a background task"}`,
			`{"step_index":3,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-02-01T00:00:03Z","content":"Server started"}`,
			`{"step_index":4,"source":"USER_EXPLICIT","type":"USER_INPUT","status":"DONE","created_at":"2026-02-01T00:01:00Z","content":"Next question"}`,
			`{"step_index":5,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-02-01T00:01:01Z","content":"Second answer"}`,
			`{"step_index":2,"source":"MODEL","type":"GENERIC","status":"DONE","created_at":"2026-02-01T00:00:02Z","content":"exit 0"}`,
		}, "\n") + "\n")

		out, err := ProjectShareBytes(ctx, data, "agy-bg-done", "inc-1", nil)
		if err != nil || !out.Complete {
			t.Fatalf("projection failed: %+v %v", out, err)
		}
		if len(out.Messages) != 4 {
			t.Fatalf("messages = %d, want 4: %+v", len(out.Messages), out.Messages)
		}
		if out.Messages[0].Message.Text != "Start server" ||
			out.Messages[1].Message.Text != "Server started" ||
			out.Messages[2].Message.Text != "Next question" ||
			out.Messages[3].Message.Text != "Second answer" {
			t.Fatalf("unexpected texts: %+v", out.Messages)
		}
		if len(out.Messages[1].Message.Execution) != 1 ||
			len(out.Messages[1].Message.Execution[0].Results) != 1 ||
			out.Messages[1].Message.Execution[0].Results[0].Text != "exit 0" {
			t.Fatalf("expected updated background tool output, got %+v", out.Messages[1].Message.Execution)
		}
		if out.Omitted != 0 {
			t.Fatalf("unexpected omissions: %+v", out.OmissionCounts)
		}
	})

	t.Run("live streaming PLANNER_RESPONSE RUNNING->DONE preserves branch, identity, and FirstSeen", func(t *testing.T) {
		poll1Data := []byte(strings.Join([]string{
			`{"step_index":0,"source":"USER_EXPLICIT","type":"USER_INPUT","status":"DONE","created_at":"2026-02-01T00:00:00Z","content":"First prompt"}`,
			`{"step_index":1,"source":"MODEL","type":"PLANNER_RESPONSE","status":"RUNNING","created_at":"2026-02-01T00:00:01Z","content":"Streaming..."}`,
		}, "\n") + "\n")
		p1, err := ProjectShareBytes(ctx, poll1Data, "agy-live-stream", "inc-1", nil)
		if err != nil || !p1.Complete || len(p1.Messages) != 1 {
			t.Fatalf("poll 1: %+v %v", p1, err)
		}

		poll2Data := append(append([]byte(nil), poll1Data...), []byte(strings.Join([]string{
			`{"step_index":1,"source":"MODEL","type":"PLANNER_RESPONSE","status":"RUNNING","created_at":"2026-02-01T00:00:01Z","content":"Streaming more..."}`,
			`{"step_index":1,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-02-01T00:00:01Z","content":"Pre-frontier finished"}`,
			`{"step_index":2,"source":"USER_EXPLICIT","type":"USER_INPUT","status":"DONE","created_at":"2026-02-01T00:01:00Z","content":"Future prompt"}`,
			`{"step_index":3,"source":"MODEL","type":"PLANNER_RESPONSE","status":"RUNNING","created_at":"2026-02-01T00:01:01Z","content":"Future streaming..."}`,
		}, "\n")+"\n")...)
		p2, err := ProjectShareBytes(ctx, poll2Data, "agy-live-stream", "inc-1", &p1.Frontier)
		if err != nil || !p2.Complete || len(p2.Messages) != 3 {
			t.Fatalf("poll 2: %+v %v", p2, err)
		}
		if p2.Messages[1].Message.Text != "Pre-frontier finished" || p2.Messages[1].FirstSeen >= p1.Frontier.EOF {
			t.Fatalf("pre-frontier RUNNING turn leaked as future content: firstSeen=%d eof=%d", p2.Messages[1].FirstSeen, p1.Frontier.EOF)
		}
		if p2.Messages[2].Message.Text != "Future prompt" || p2.Messages[2].FirstSeen < p1.Frontier.EOF {
			t.Fatalf("future prompt lost eligibility: firstSeen=%d eof=%d", p2.Messages[2].FirstSeen, p1.Frontier.EOF)
		}

		poll3Data := append(append([]byte(nil), poll2Data...),
			[]byte(`{"step_index":3,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-02-01T00:01:01Z","content":"Future finished"}`+"\n")...)
		p3, err := ProjectShareBytes(ctx, poll3Data, "agy-live-stream", "inc-1", &p2.Frontier)
		if err != nil || !p3.Complete || len(p3.Messages) != 4 {
			t.Fatalf("poll 3: %+v %v", p3, err)
		}
		if p3.Messages[1].Identity != p2.Messages[1].Identity {
			t.Fatalf("completed turn identity drifted: %q vs %q", p3.Messages[1].Identity, p2.Messages[1].Identity)
		}
		if p3.Messages[3].Message.Text != "Future finished" || p3.Messages[3].FirstSeen < p1.Frontier.EOF || p3.Messages[3].FirstSeen >= p2.Frontier.EOF {
			t.Fatalf("future RUNNING->DONE turn FirstSeen mismatch: got=%d p1EOF=%d p2EOF=%d", p3.Messages[3].FirstSeen, p1.Frontier.EOF, p2.Frontier.EOF)
		}

		// Re-writing an already-DONE step must still trigger branch_changed.
		rewound := append(append([]byte(nil), poll3Data...),
			[]byte(`{"step_index":3,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-02-01T00:01:01Z","content":"Edited after DONE"}`+"\n")...)
		bad, err := ProjectShareBytes(ctx, rewound, "agy-live-stream", "inc-1", &p3.Frontier)
		if err != nil || bad.Complete || bad.Reason != "branch_changed" {
			t.Fatalf("post-DONE edit accepted: %+v %v", bad, err)
		}
	})

	t.Run("live background GENERIC RUNNING->DONE preserves branch and rejects mismatched created_at or type", func(t *testing.T) {
		poll1Data := []byte(strings.Join([]string{
			`{"step_index":0,"source":"USER_EXPLICIT","type":"USER_INPUT","status":"DONE","created_at":"2026-02-01T00:00:00Z","content":"Start server"}`,
			`{"step_index":1,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-02-01T00:00:01Z","tool_calls":[{"name":"run_command","args":{"CommandLine":"npm start"}}]}`,
			`{"step_index":2,"source":"MODEL","type":"GENERIC","status":"RUNNING","created_at":"2026-02-01T00:00:02Z","content":"Running"}`,
			`{"step_index":3,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-02-01T00:00:03Z","content":"Server started"}`,
		}, "\n") + "\n")
		p1, err := ProjectShareBytes(ctx, poll1Data, "agy-live-bg", "inc-1", nil)
		if err != nil || !p1.Complete || len(p1.Messages) != 2 {
			t.Fatalf("poll 1: %+v %v", p1, err)
		}

		// Mismatched created_at must still trigger branch_changed.
		badTime := append(append([]byte(nil), poll1Data...),
			[]byte(`{"step_index":2,"source":"MODEL","type":"GENERIC","status":"DONE","created_at":"2026-02-01T00:05:00Z","content":"Rewound"}`+"\n")...)
		if res, err := ProjectShareBytes(ctx, badTime, "agy-live-bg", "inc-1", &p1.Frontier); err != nil || res.Complete || res.Reason != "branch_changed" {
			t.Fatalf("mismatched created_at accepted: %+v %v", res, err)
		}

		// Mismatched type must still trigger branch_changed.
		badType := append(append([]byte(nil), poll1Data...),
			[]byte(`{"step_index":2,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-02-01T00:00:02Z","content":"Wrong type"}`+"\n")...)
		if res, err := ProjectShareBytes(ctx, badType, "agy-live-bg", "inc-1", &p1.Frontier); err != nil || res.Complete || res.Reason != "branch_changed" {
			t.Fatalf("mismatched type accepted: %+v %v", res, err)
		}

		// Matching created_at & type advances without branch_changed and preserves sealed turn identity.
		poll2Data := append(append([]byte(nil), poll1Data...), []byte(strings.Join([]string{
			`{"step_index":2,"source":"MODEL","type":"GENERIC","status":"DONE","created_at":"2026-02-01T00:00:02Z","content":"exit 0"}`,
			`{"step_index":4,"source":"USER_EXPLICIT","type":"USER_INPUT","status":"DONE","created_at":"2026-02-01T00:01:00Z","content":"Follow up"}`,
			`{"step_index":5,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-02-01T00:01:01Z","content":"All good"}`,
		}, "\n")+"\n")...)
		p2, err := ProjectShareBytes(ctx, poll2Data, "agy-live-bg", "inc-1", &p1.Frontier)
		if err != nil || !p2.Complete || len(p2.Messages) != 4 {
			t.Fatalf("poll 2: %+v %v", p2, err)
		}
		if p2.Messages[1].Identity != p1.Messages[1].Identity {
			t.Fatalf("turn 1 identity changed: %q vs %q", p2.Messages[1].Identity, p1.Messages[1].Identity)
		}
		if p2.Messages[3].Message.Text != "All good" || p2.Messages[3].FirstSeen < p1.Frontier.EOF {
			t.Fatalf("future turn mismatch: %+v (p1EOF=%d)", p2.Messages[3], p1.Frontier.EOF)
		}
	})
}

func TestShareAgyCortexEnumsFailedPlannerAndDefaultAPIToolNames(t *testing.T) {
	ctx := context.Background()

	t.Run("CORTEX_STEP_TYPE_SYSTEM_MESSAGE, CORTEX_STEP_STATUS_* updates, and default_api: tool names", func(t *testing.T) {
		poll1 := []byte(strings.Join([]string{
			`{"step_index":0,"source":"SYSTEM","type":"CORTEX_STEP_TYPE_SYSTEM_MESSAGE","status":"CORTEX_STEP_STATUS_DONE","created_at":"2026-02-01T00:00:00Z","content":"<SYSTEM_MESSAGE>Internal wake</SYSTEM_MESSAGE>"}`,
			`{"step_index":1,"source":"USER_EXPLICIT","type":"USER_INPUT","status":"CORTEX_STEP_STATUS_DONE","created_at":"2026-02-01T00:00:01Z","content":"Inspect files"}`,
			`{"step_index":2,"source":"MODEL","type":"PLANNER_RESPONSE","status":"CORTEX_STEP_STATUS_DONE","created_at":"2026-02-01T00:00:02Z","tool_calls":[{"name":"default_api:read_file","args":{"Path":"/workspace/a.txt"}}]}`,
			`{"step_index":3,"source":"MODEL","type":"GENERIC","status":"CORTEX_STEP_STATUS_RUNNING","created_at":"2026-02-01T00:00:03Z","content":"Reading..."}`,
			`{"step_index":4,"source":"MODEL","type":"PLANNER_RESPONSE","status":"CORTEX_STEP_STATUS_RUNNING","created_at":"2026-02-01T00:00:04Z","content":"Streaming..."}`,
		}, "\n") + "\n")

		p1, err := ProjectShareBytes(ctx, poll1, "agy-cortex-enums", "inc-1", nil)
		if err != nil || !p1.Complete || p1.Frontier.Adapter != "agy-jsonl.v1" {
			t.Fatalf("poll 1 failed: %+v %v", p1, err)
		}
		if len(p1.Messages) != 1 || p1.Messages[0].Message.Text != "Inspect files" {
			t.Fatalf("poll 1 messages mismatch: %+v", p1.Messages)
		}

		poll2 := append(append([]byte(nil), poll1...), []byte(strings.Join([]string{
			`{"step_index":3,"source":"MODEL","type":"GENERIC","status":"CORTEX_STEP_STATUS_DONE","created_at":"2026-02-01T00:00:03Z","content":"file contents"}`,
			`{"step_index":4,"source":"MODEL","type":"PLANNER_RESPONSE","status":"CORTEX_STEP_STATUS_DONE","created_at":"2026-02-01T00:00:04Z","content":"Inspection complete"}`,
			`{"step_index":5,"source":"SYSTEM","type":"CORTEX_STEP_TYPE_SYSTEM_MESSAGE","status":"CORTEX_STEP_STATUS_DONE","created_at":"2026-02-01T00:00:05Z","content":"<SYSTEM_MESSAGE>Task done</SYSTEM_MESSAGE>"}`,
			`{"step_index":6,"source":"MODEL","type":"PLANNER_RESPONSE","status":"CORTEX_STEP_STATUS_FINISHED","created_at":"2026-02-01T00:00:06Z","content":"Follow-up finished"}`,
		}, "\n")+"\n")...)

		p2, err := ProjectShareBytes(ctx, poll2, "agy-cortex-enums", "inc-1", &p1.Frontier)
		if err != nil || !p2.Complete {
			t.Fatalf("poll 2 failed: %+v %v", p2, err)
		}
		if len(p2.Messages) != 3 {
			t.Fatalf("poll 2 messages = %d, want 3: %+v", len(p2.Messages), p2.Messages)
		}
		if p2.Messages[1].Message.Text != "Inspection complete" || p2.Messages[2].Message.Text != "Follow-up finished" {
			t.Fatalf("unexpected assistant texts: %+v", p2.Messages)
		}
		exec := p2.Messages[1].Message.Execution
		if len(exec) != 1 || exec[0].Name != "read_file" || len(exec[0].Results) != 1 || exec[0].Results[0].Text != "file contents" {
			t.Fatalf("expected normalized tool name read_file and updated output, got %+v", exec)
		}
		raw, _ := json.Marshal(p2.Messages)
		if strings.Contains(string(raw), "Internal wake") || strings.Contains(string(raw), "Task done") || strings.Contains(string(raw), "default_api:") {
			t.Fatalf("internal system message or default_api prefix leaked: %s", raw)
		}
	})

	t.Run("failed DONE PLANNER_RESPONSE and CORTEX_STEP_STATUS_ERROR do not publish error text or unexecuted tools", func(t *testing.T) {
		data := []byte(strings.Join([]string{
			`{"step_index":0,"source":"USER_EXPLICIT","type":"USER_INPUT","status":"DONE","created_at":"2026-02-01T00:00:00Z","content":"Run checks"}`,
			`{"step_index":1,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-02-01T00:00:01Z","content":"Quota error payload","error":"quota exceeded","tool_calls":[{"name":"default_api:run_command","args":{"CommandLine":"go test"}}]}`,
			`{"step_index":2,"source":"USER_EXPLICIT","type":"USER_INPUT","status":"DONE","created_at":"2026-02-01T00:01:00Z","content":"Try again"}`,
			`{"step_index":3,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-02-01T00:01:01Z","content":"Started check","tool_calls":[{"name":"default_api:read_file","args":{"Path":"/workspace/ok.txt"}},{"name":"default_api:","args":{}}]}`,
			`{"step_index":4,"source":"MODEL","type":"GENERIC","status":"DONE","created_at":"2026-02-01T00:01:02Z","content":"ok"}`,
			`{"step_index":5,"source":"MODEL","type":"PLANNER_RESPONSE","status":"CORTEX_STEP_STATUS_ERROR","created_at":"2026-02-01T00:01:03Z","content":"Transient failure text","error":"upstream 503"}`,
			`{"step_index":6,"source":"USER_EXPLICIT","type":"USER_INPUT","status":"DONE","created_at":"2026-02-01T00:02:00Z","content":"Error without error field"}`,
			`{"step_index":7,"source":"MODEL","type":"PLANNER_RESPONSE","status":"CORTEX_STEP_STATUS_ERROR","created_at":"2026-02-01T00:02:01Z","content":"Provider 500 body"}`,
			`{"step_index":8,"source":"USER_EXPLICIT","type":"USER_INPUT","status":"DONE","created_at":"2026-02-01T00:03:00Z","content":"Cancel mid-reply"}`,
			`{"step_index":9,"source":"MODEL","type":"PLANNER_RESPONSE","status":"CORTEX_STEP_STATUS_CANCELLED","created_at":"2026-02-01T00:03:01Z","content":"Partial answer before cancel"}`,
		}, "\n") + "\n")

		out, err := ProjectShareBytes(ctx, data, "agy-failed-planner", "inc-1", nil)
		if err != nil || !out.Complete {
			t.Fatalf("projection failed: %+v %v", out, err)
		}
		// Expect: user0, (failed step 1 omitted), user2, assistant(Started check), user6, (failed step 7 omitted), user8, assistant(Partial answer before cancel) = 6 messages.
		if len(out.Messages) != 6 {
			t.Fatalf("messages = %d, want 6: %+v", len(out.Messages), out.Messages)
		}
		if out.Messages[2].Message.Text != "Started check" {
			t.Fatalf("msg 2 = %q, want Started check", out.Messages[2].Message.Text)
		}
		if len(out.Messages[2].Message.Execution) != 1 || out.Messages[2].Message.Execution[0].Name != "read_file" {
			t.Fatalf("msg 2 execution = %+v, want single normalized read_file tool", out.Messages[2].Message.Execution)
		}
		if out.Messages[5].Message.Text != "Partial answer before cancel" {
			t.Fatalf("msg 5 = %q, want Partial answer before cancel", out.Messages[5].Message.Text)
		}
		if out.OmissionCounts["unfinished_turn"] != 2 || out.OmissionCounts["component_incomplete"] != 1 {
			t.Fatalf("omission_counts = %v, want unfinished_turn=2 component_incomplete=1", out.OmissionCounts)
		}
		raw, _ := json.Marshal(out.Messages)
		for _, leaked := range []string{"Quota error payload", "go test", "Transient failure text", "Provider 500 body", "default_api:"} {
			if strings.Contains(string(raw), leaked) {
				t.Fatalf("failed planner output %q leaked: %s", leaked, raw)
			}
		}
	})
}
