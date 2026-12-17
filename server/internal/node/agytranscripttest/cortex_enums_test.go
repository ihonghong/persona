package agytranscripttest_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/transcript"
)

func TestAgyDirectReadNormalizesCortexStepEnums(t *testing.T) {
	at := time.Date(2026, 2, 2, 0, 0, 0, 0, time.UTC)
	ts := func(d time.Duration) string { return at.Add(d).Format(time.RFC3339) }

	t.Run("CORTEX_STEP_STATUS_RUNNING in-place update preserves history without branch rewrite", func(t *testing.T) {
		f := newDirectAgyFixture(t, "44444444-5555-4666-8777-888888888841")
		lines := []string{
			`{"step_index":0,"type":"USER_INPUT","source":"USER_EXPLICIT","status":"CORTEX_STEP_STATUS_DONE","created_at":"` + ts(0) + `","content":"Check status."}`,
			`{"step_index":1,"type":"PLANNER_RESPONSE","source":"MODEL","status":"CORTEX_STEP_STATUS_RUNNING","created_at":"` + ts(time.Second) + `","content":"Checking","tool_calls":[{"name":"run_command","args":{"CommandLine":"echo ok"}}]}`,
			`{"step_index":2,"type":"GENERIC","source":"MODEL","status":"CORTEX_STEP_STATUS_RUNNING","created_at":"` + ts(2*time.Second) + `","content":"ok"}`,
		}
		f.writeTranscript(lines...)
		var before struct {
			Items   []proto.Item `json:"items"`
			History string       `json:"history"`
		}
		if err := f.call("session.items", map[string]any{"session_id": f.sid, "limit": 20}, &before); err != nil {
			t.Fatalf("session.items before: %v", err)
		}
		// Append an in-place status completion for earlier step 1 while step 2 already exists.
		// Without normalizing CORTEX_STEP_STATUS_RUNNING, step 1 is treated as a non-running rewrite,
		// truncating step 2 and mutating the branch token.
		path := filepath.Join(f.agyDir, "brain", f.rawID, ".system_generated", "logs", "transcript.jsonl")
		update := `{"step_index":1,"type":"PLANNER_RESPONSE","source":"MODEL","status":"CORTEX_STEP_STATUS_DONE","created_at":"` + ts(time.Second) + `","content":"Checking","tool_calls":[{"name":"run_command","args":{"CommandLine":"echo ok"}}]}` + "\n"
		fh, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0o600)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := fh.WriteString(update); err != nil {
			_ = fh.Close()
			t.Fatal(err)
		}
		_ = fh.Close()

		var after struct {
			Items   []proto.Item `json:"items"`
			History string       `json:"history"`
		}
		if err := f.call("session.items", map[string]any{"session_id": f.sid, "limit": 20}, &after); err != nil {
			t.Fatalf("session.items after: %v", err)
		}
		if after.History != before.History {
			t.Fatalf("in-place CORTEX_STEP_STATUS_RUNNING -> DONE update changed history token: before=%q after=%q", before.History, after.History)
		}
		var sawToolResult bool
		for _, it := range after.Items {
			if it.Kind == proto.KindToolResult && strings.Contains(it.Text, "ok") {
				sawToolResult = true
			}
		}
		if !sawToolResult {
			t.Fatalf("in-place update truncated following GENERIC step: %+v", after.Items)
		}
	})

	t.Run("CORTEX_STEP_STATUS_DONE and CORTEX_STEP_TYPE_SYSTEM_MESSAGE emit wake notice", func(t *testing.T) {
		f := newDirectAgyFixture(t, "44444444-5555-4666-8777-888888888842")
		f.writeTranscript(
			`{"step_index":0,"type":"USER_INPUT","source":"USER_EXPLICIT","status":"CORTEX_STEP_STATUS_DONE","created_at":"`+ts(0)+`","content":"Start monitor."}`,
			`{"step_index":1,"type":"PLANNER_RESPONSE","source":"MODEL","status":"CORTEX_STEP_STATUS_DONE","created_at":"`+ts(time.Second)+`","content":"Monitoring started."}`,
			`{"step_index":2,"type":"CORTEX_STEP_TYPE_SYSTEM_MESSAGE","status":"CORTEX_STEP_STATUS_DONE","created_at":"`+ts(2*time.Second)+`","content":"Background task finished."}`,
			`{"step_index":3,"type":"PLANNER_RESPONSE","source":"MODEL","status":"CORTEX_STEP_STATUS_DONE","created_at":"`+ts(3*time.Second)+`","content":"Monitor complete."}`,
		)
		items := f.items()
		var sawWake bool
		for _, it := range items {
			if it.Kind == proto.KindNotice && it.Wake && it.Text == transcript.BackgroundTaskUpdate {
				sawWake = true
			}
		}
		if !sawWake {
			t.Fatalf("expected wake notice after CORTEX_STEP_STATUS_DONE + CORTEX_STEP_TYPE_SYSTEM_MESSAGE, got %+v", items)
		}
	})

	t.Run("GENERIC tool result with CORTEX_STEP_STATUS_ERROR sets IsError", func(t *testing.T) {
		f := newDirectAgyFixture(t, "44444444-5555-4666-8777-888888888843")
		f.writeTranscript(
			`{"step_index":0,"type":"USER_INPUT","source":"USER_EXPLICIT","status":"CORTEX_STEP_STATUS_DONE","created_at":"`+ts(0)+`","content":"Run check."}`,
			`{"step_index":1,"type":"PLANNER_RESPONSE","source":"MODEL","status":"CORTEX_STEP_STATUS_DONE","created_at":"`+ts(time.Second)+`","tool_calls":[{"name":"run_command","args":{"CommandLine":"false"}}]}`,
			`{"step_index":2,"type":"GENERIC","source":"MODEL","status":"CORTEX_STEP_STATUS_ERROR","created_at":"`+ts(2*time.Second)+`","content":"Command exited with status 1"}`,
		)
		items := f.items()
		var found bool
		for _, it := range items {
			if it.Kind == proto.KindToolResult {
				found = true
				if !it.IsError {
					t.Fatalf("GENERIC with CORTEX_STEP_STATUS_ERROR had IsError=false: %+v", it)
				}
			}
		}
		if !found {
			t.Fatalf("missing tool_result item: %+v", items)
		}
	})
}
