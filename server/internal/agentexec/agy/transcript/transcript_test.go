package transcript_test

import (
	"testing"
	"time"

	agytranscript "github.com/nwverse/persona/server/internal/agentexec/agy/transcript"
)

const sampleTranscript = `{"step_index":0,"type":"USER_INPUT","source":"USER_EXPLICIT","created_at":"2026-01-01T00:00:00Z","content":"hello"}
{"type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-01-01T00:00:01Z","model":"test-model","content":"working on it","input_tokens":10,"output_tokens":5}
{"type":"GENERIC","status":"DONE","created_at":"2026-01-01T00:00:02Z","content":"tool output"}
`

func TestParseStepsAssignsSequenceAndIdentity(t *testing.T) {
	steps, rev := agytranscript.ParseSteps([]byte(sampleTranscript), "conv-1")
	if len(steps) != 3 {
		t.Fatalf("len(steps) = %d, want 3", len(steps))
	}
	for i, s := range steps {
		if s.Seq() != i+1 {
			t.Fatalf("step %d Seq = %d, want %d", i, s.Seq(), i+1)
		}
		if s.Key() == "" {
			t.Fatalf("step %d has empty key", i)
		}
		if s.Rendered() == [32]byte{} {
			t.Fatalf("step %d has zero rendered hash", i)
		}
	}
	if rev.Length() != len(sampleTranscript) {
		t.Fatalf("revision length = %d, want %d", rev.Length(), len(sampleTranscript))
	}
	if agytranscript.StepIndex(steps[0]) != 0 {
		t.Fatalf("StepIndex(first) = %d, want 0", agytranscript.StepIndex(steps[0]))
	}
}

func TestMapHistoryProjectsUserAndAssistant(t *testing.T) {
	steps, _ := agytranscript.ParseSteps([]byte(sampleTranscript), "conv-1")
	history := agytranscript.MapHistory(steps, time.Date(2026, 1, 1, 0, 0, 3, 0, time.UTC), nil)
	if len(history.Items()) == 0 {
		t.Fatal("MapHistory produced no items")
	}
	var sawUser, sawAssistant bool
	for _, it := range history.Items() {
		switch it.Role {
		case "user":
			if it.Text == "hello" {
				sawUser = true
			}
		case "assistant":
			if it.Text == "working on it" {
				sawAssistant = true
			}
		}
	}
	if !sawUser {
		t.Fatal("history missing the explicit user text")
	}
	if !sawAssistant {
		t.Fatal("history missing the planner reply text")
	}
}

func TestSummarizeTurnTracksInputAndReply(t *testing.T) {
	steps, _ := agytranscript.ParseSteps([]byte(sampleTranscript), "conv-1")
	turn := agytranscript.SummarizeTurn(steps)
	if turn.InputSeq() != 1 {
		t.Fatalf("InputSeq = %d, want 1", turn.InputSeq())
	}
	if turn.LastText() != "working on it" {
		t.Fatalf("LastText = %q, want the planner reply", turn.LastText())
	}
	if turn.CancelledSeq() != 0 {
		t.Fatalf("CancelledSeq = %d, want 0", turn.CancelledSeq())
	}
}

func TestExtractUsageCountsTurnsAndTokens(t *testing.T) {
	steps, _ := agytranscript.ParseSteps([]byte(sampleTranscript), "conv-1")
	usage := agytranscript.ExtractUsage(steps)
	if usage.Turns() != 1 {
		t.Fatalf("Turns = %d, want 1", usage.Turns())
	}
	if usage.Model() != "test-model" {
		t.Fatalf("Model = %q, want test-model", usage.Model())
	}
	if usage.OutputTokens() != 5 {
		t.Fatalf("OutputTokens = %d, want 5", usage.OutputTokens())
	}
}

func TestDigestStable(t *testing.T) {
	if a, b := agytranscript.Digest("same"), agytranscript.Digest("same"); a != b || a == "" {
		t.Fatalf("Digest not stable: %q %q", a, b)
	}
	if agytranscript.Digest("a") == agytranscript.Digest("b") {
		t.Fatal("Digest collided for distinct inputs")
	}
}
