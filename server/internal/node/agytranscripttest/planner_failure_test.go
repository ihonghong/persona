package agytranscripttest_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

func (f *directAgyFixture) attachSubagent(subID string, subLines ...string) (subSID string, writeSub func(lines ...string)) {
	f.t.Helper()
	at := time.Date(2026, 2, 1, 0, 0, 0, 0, time.UTC).Format(time.RFC3339)
	f.writeTranscript(
		`{"step_index":0,"type":"USER_INPUT","source":"USER_EXPLICIT","status":"DONE","created_at":"`+at+`","content":"Delegate task."}`,
		`{"step_index":1,"type":"PLANNER_RESPONSE","status":"DONE","created_at":"`+at+`","tool_calls":[{"name":"invoke_subagent","args":{"Role":"Worker"}}]}`,
		`{"step_index":2,"type":"GENERIC","status":"DONE","created_at":"`+at+`","content":"Subagent started: conversationId=`+subID+`"}`,
	)
	subLogs := filepath.Join(f.agyDir, "brain", subID, ".system_generated", "logs")
	if err := os.MkdirAll(subLogs, 0o700); err != nil {
		f.t.Fatal(err)
	}
	writeSub = func(lines ...string) {
		f.t.Helper()
		if err := os.WriteFile(filepath.Join(subLogs, "transcript.jsonl"), []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
			f.t.Fatal(err)
		}
	}
	writeSub(subLines...)
	return f.sid + "@" + subID, writeSub
}

func TestAgyDirectReadSkipsFailedPlannerUsage(t *testing.T) {
	f := newDirectAgyFixture(t, "44444444-5555-4666-8777-888888888821")
	at := time.Date(2026, 2, 1, 0, 0, 0, 0, time.UTC)
	ts := func(d time.Duration) string { return at.Add(d).Format(time.RFC3339) }
	subSID, _ := f.attachSubagent("eeeeeeee-5555-4666-8777-888888888821",
		`{"step_index":0,"type":"USER_INPUT","source":"USER_EXPLICIT","status":"DONE","created_at":"`+ts(0)+`","content":"Summarize this."}`,
		`{"step_index":1,"type":"PLANNER_RESPONSE","source":"MODEL","status":"DONE","created_at":"`+ts(time.Second)+`","model":"gemini-2.5-pro","input_tokens":1000,"output_tokens":200,"content":"Summary ready."}`,
		`{"step_index":2,"type":"CHECKPOINT","status":"DONE","created_at":"`+ts(2*time.Second)+`","content":"Compacted."}`,
		`{"step_index":3,"type":"PLANNER_RESPONSE","source":"MODEL","status":"CORTEX_STEP_STATUS_ERROR","created_at":"`+ts(3*time.Second)+`","model":"failed-model","input_tokens":99999,"output_tokens":555,"content":"upstream error"}`,
		`{"step_index":4,"type":"PLANNER_RESPONSE","source":"MODEL","status":"DONE","error":"quota exceeded","created_at":"`+ts(4*time.Second)+`","model":"quota-model","input_tokens":88888,"output_tokens":444,"content":"partial"}`,
	)

	var info struct {
		Model         string `json:"model"`
		ContextTokens int    `json:"context_tokens"`
		OutputTokens  int    `json:"output_tokens"`
		Turns         int    `json:"turns"`
	}
	if err := f.call("session.info", map[string]any{"session_id": subSID}, &info); err != nil {
		t.Fatalf("session.info: %v", err)
	}
	if info.Model != "gemini-2.5-pro" {
		t.Fatalf("model = %q, want %q (failed PLANNER_RESPONSE polluted model)", info.Model, "gemini-2.5-pro")
	}
	if info.OutputTokens != 200 {
		t.Fatalf("output_tokens = %d, want 200 (failed PLANNER_RESPONSE polluted output_tokens)", info.OutputTokens)
	}
	if info.ContextTokens != 0 {
		t.Fatalf("context_tokens = %d, want 0 after checkpoint (failed PLANNER_RESPONSE polluted context_tokens)", info.ContextTokens)
	}
	if info.Turns != 1 {
		t.Fatalf("turns = %d, want 1", info.Turns)
	}
}

func TestAgyDirectReadFailedDonePlannerDoesNotEmitWakeNotice(t *testing.T) {
	at := time.Date(2026, 2, 1, 0, 0, 0, 0, time.UTC)
	ts := func(d time.Duration) string { return at.Add(d).Format(time.RFC3339) }

	t.Run("DONE planner response with non-empty error does not set delivered", func(t *testing.T) {
		f := newDirectAgyFixture(t, "44444444-5555-4666-8777-888888888822")
		f.writeTranscript(
			`{"step_index":0,"type":"USER_INPUT","source":"USER_EXPLICIT","status":"DONE","created_at":"`+ts(0)+`","content":"Run task."}`,
			`{"step_index":1,"type":"PLANNER_RESPONSE","source":"MODEL","status":"DONE","error":"generation failed","created_at":"`+ts(time.Second)+`","content":"Partial text"}`,
			`{"step_index":2,"type":"SYSTEM_MESSAGE","status":"DONE","created_at":"`+ts(2*time.Second)+`","content":"System update"}`,
			`{"step_index":3,"type":"PLANNER_RESPONSE","source":"MODEL","status":"DONE","created_at":"`+ts(3*time.Second)+`","content":"Recovered reply."}`,
		)
		items := f.items()
		for _, it := range items {
			if it.Wake {
				t.Fatalf("failed DONE PLANNER_RESPONSE spuriously emitted wake notice: %+v", items)
			}
		}
	})

	t.Run("normal DONE planner response without error still emits wake notice", func(t *testing.T) {
		f := newDirectAgyFixture(t, "44444444-5555-4666-8777-888888888823")
		f.writeTranscript(
			`{"step_index":0,"type":"USER_INPUT","source":"USER_EXPLICIT","status":"DONE","created_at":"`+ts(0)+`","content":"Run task."}`,
			`{"step_index":1,"type":"PLANNER_RESPONSE","source":"MODEL","status":"DONE","created_at":"`+ts(time.Second)+`","content":"Completed reply."}`,
			`{"step_index":2,"type":"SYSTEM_MESSAGE","status":"DONE","created_at":"`+ts(2*time.Second)+`","content":"System update"}`,
			`{"step_index":3,"type":"PLANNER_RESPONSE","source":"MODEL","status":"DONE","created_at":"`+ts(3*time.Second)+`","content":"Follow-up reply."}`,
		)
		items := f.items()
		if itemIndex(items, func(it proto.Item) bool { return it.Wake }) < 0 {
			t.Fatalf("normal completed reply did not emit wake notice: %+v", items)
		}
	})
}

func TestAgyDirectReadRenderedHashTracksCortexErrorAndCancelledStatuses(t *testing.T) {
	at := time.Date(2026, 2, 1, 0, 0, 0, 0, time.UTC)
	ts := func(d time.Duration) string { return at.Add(d).Format(time.RFC3339) }

	t.Run("DONE to CORTEX_STEP_STATUS_ERROR advances history token", func(t *testing.T) {
		f := newDirectAgyFixture(t, "44444444-5555-4666-8777-888888888824")
		u0 := `{"step_index":0,"type":"USER_INPUT","source":"USER_EXPLICIT","status":"DONE","created_at":"` + ts(0) + `","content":"Check."}`
		f.writeTranscript(
			u0,
			`{"step_index":1,"type":"PLANNER_RESPONSE","source":"MODEL","status":"DONE","created_at":"`+ts(time.Second)+`","content":"Upstream error"}`,
		)
		var before struct {
			History string       `json:"history"`
			Items   []proto.Item `json:"items"`
		}
		if err := f.call("session.items", map[string]any{"session_id": f.sid, "limit": 50}, &before); err != nil {
			t.Fatalf("session.items before: %v", err)
		}

		f.writeTranscript(
			u0,
			`{"step_index":1,"type":"PLANNER_RESPONSE","source":"MODEL","status":"CORTEX_STEP_STATUS_ERROR","created_at":"`+ts(time.Second)+`","content":"Upstream error"}`,
		)
		var after struct {
			History string       `json:"history"`
			Items   []proto.Item `json:"items"`
		}
		if err := f.call("session.items", map[string]any{"session_id": f.sid, "limit": 50}, &after); err != nil {
			t.Fatalf("session.items after: %v", err)
		}
		if after.History == before.History {
			t.Fatalf("DONE -> CORTEX_STEP_STATUS_ERROR did not advance history token: %q", after.History)
		}
		if itemIndex(after.Items, func(it proto.Item) bool { return it.Text == "API Error: Upstream error" }) < 0 {
			t.Fatalf("expected API Error item after CORTEX_STEP_STATUS_ERROR: %+v", after.Items)
		}
	})

	t.Run("live watch pushes RUNNING to CORTEX_STEP_STATUS_ERROR update", func(t *testing.T) {
		f := newDirectAgyFixture(t, "44444444-5555-4666-8777-888888888825")
		u0 := `{"step_index":0,"type":"USER_INPUT","source":"USER_EXPLICIT","status":"DONE","created_at":"` + ts(0) + `","content":"Check."}`
		subSID, writeSub := f.attachSubagent("eeeeeeee-5555-4666-8777-888888888825",
			u0,
			`{"step_index":1,"type":"PLANNER_RESPONSE","source":"MODEL","status":"RUNNING","created_at":"`+ts(time.Second)+`","content":"Upstream error"}`,
		)
		var initPage struct {
			History string       `json:"history"`
			ToSeq   int          `json:"to_seq"`
			Items   []proto.Item `json:"items"`
		}
		if err := f.call("session.items", map[string]any{"session_id": subSID, "limit": 50}, &initPage); err != nil {
			t.Fatalf("session.items init: %v", err)
		}
		var watchRes struct{}
		if err := f.call("session.watch", map[string]any{"session_id": subSID, "since_seq": initPage.ToSeq, "history": initPage.History}, &watchRes); err != nil {
			t.Fatalf("session.watch: %v", err)
		}
		t.Cleanup(func() {
			var out struct{}
			_ = f.call("session.unwatch", map[string]any{"session_id": subSID}, &out)
		})
		writeSub(
			u0,
			`{"step_index":1,"type":"PLANNER_RESPONSE","source":"MODEL","status":"CORTEX_STEP_STATUS_ERROR","created_at":"`+ts(time.Second)+`","content":"Upstream error"}`,
		)
		deadline := time.After(3 * time.Second)
		for {
			select {
			case ev := <-f.events:
				if ev.method != "session.items" {
					continue
				}
				var push struct {
					SessionID string       `json:"session_id"`
					Items     []proto.Item `json:"items"`
				}
				if json.Unmarshal(ev.params, &push) == nil && push.SessionID == subSID {
					if itemIndex(push.Items, func(it proto.Item) bool { return it.Text == "API Error: Upstream error" }) >= 0 {
						return
					}
				}
			case <-deadline:
				t.Fatal("timed out waiting for watch push after RUNNING -> CORTEX_STEP_STATUS_ERROR transition")
			}
		}
	})

	t.Run("DONE error to CORTEX_STEP_STATUS_CANCELLED advances history token", func(t *testing.T) {
		f := newDirectAgyFixture(t, "44444444-5555-4666-8777-888888888826")
		u0 := `{"step_index":0,"type":"USER_INPUT","source":"USER_EXPLICIT","status":"DONE","created_at":"` + ts(0) + `","content":"Check."}`
		f.writeTranscript(
			u0,
			`{"step_index":1,"type":"PLANNER_RESPONSE","source":"MODEL","status":"DONE","error":"request aborted","created_at":"`+ts(time.Second)+`","content":""}`,
		)
		var before struct {
			History string `json:"history"`
		}
		if err := f.call("session.items", map[string]any{"session_id": f.sid, "limit": 50}, &before); err != nil {
			t.Fatalf("session.items before: %v", err)
		}
		f.writeTranscript(
			u0,
			`{"step_index":1,"type":"PLANNER_RESPONSE","source":"MODEL","status":"CORTEX_STEP_STATUS_CANCELLED","error":"request aborted","created_at":"`+ts(time.Second)+`","content":""}`,
		)
		var after struct {
			History string       `json:"history"`
			Items   []proto.Item `json:"items"`
		}
		if err := f.call("session.items", map[string]any{"session_id": f.sid, "limit": 50}, &after); err != nil {
			t.Fatalf("session.items after: %v", err)
		}
		if after.History == before.History {
			t.Fatalf("DONE(error) -> CORTEX_STEP_STATUS_CANCELLED did not advance history token: %q", after.History)
		}
		if len(after.Items) != 1 || after.Items[0].Role != "user" {
			t.Fatalf("expected cancelled planner error to be suppressed, got %+v", after.Items)
		}
	})

	t.Run("normal RUNNING to DONE keeps history token unchanged", func(t *testing.T) {
		f := newDirectAgyFixture(t, "44444444-5555-4666-8777-888888888827")
		u0 := `{"step_index":0,"type":"USER_INPUT","source":"USER_EXPLICIT","status":"DONE","created_at":"` + ts(0) + `","content":"Check."}`
		f.writeTranscript(
			u0,
			`{"step_index":1,"type":"PLANNER_RESPONSE","source":"MODEL","status":"RUNNING","created_at":"`+ts(time.Second)+`","content":"All set."}`,
		)
		var before struct {
			History string `json:"history"`
		}
		if err := f.call("session.items", map[string]any{"session_id": f.sid, "limit": 50}, &before); err != nil {
			t.Fatalf("session.items before: %v", err)
		}
		f.writeTranscript(
			u0,
			`{"step_index":1,"type":"PLANNER_RESPONSE","source":"MODEL","status":"DONE","created_at":"`+ts(time.Second)+`","content":"All set."}`,
		)
		var after struct {
			History string `json:"history"`
		}
		if err := f.call("session.items", map[string]any{"session_id": f.sid, "limit": 50}, &after); err != nil {
			t.Fatalf("session.items after: %v", err)
		}
		if after.History != before.History {
			t.Fatalf("RUNNING -> DONE unexpectedly changed history token: %q -> %q", before.History, after.History)
		}
	})
}
