package hookreceipt

import (
	"strconv"
	"sync"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

func TestConsecutivePermissionResults(t *testing.T) {
	var q Queue
	save := func(id, key string) {
		ix := proto.Interaction{SessionID: "s", ID: id, CanAttachReceipt: true}
		r := proto.Resolution{AnsweredBy: proto.AnsweredByAssistant, AttachReceipt: true, ReceiptMessage: "Bash " + id}
		q.Save(ix, r, "s/Bash", key)
	}
	save("first", "one")
	save("second", "two")
	save("second", "two")
	if q.Result("PostToolUse", "other/Bash", "", "two") != nil {
		t.Fatal("wrong session")
	}
	for _, tc := range []struct{ event, key, want string }{{"PostToolUse", "two", "Bash second"}, {"PostToolUseFailure", "one", "Bash first"}} {
		out := q.Result(tc.event, "s/Bash", "", tc.key)
		result := out.(result).Output
		if result.Event != tc.event || result.Text != tc.want {
			t.Fatalf("misattributed result: %v", out)
		}
		if q.Result(tc.event, "s/Bash", "", tc.key) != nil {
			t.Fatal("duplicate receipt")
		}
	}
	save("third", "one")
	q.Boundary("Stop", "s", "", "", false)
	if q.Result("PostToolUse", "s/Bash", "", "one") != nil {
		t.Fatal("receipt crossed turn")
	}
}

func TestNegotiatedQuestionResult(t *testing.T) {
	var q Queue
	ix := proto.Interaction{SessionID: "s", ID: "card", ToolUseID: "call", CanAttachReceipt: true}
	r := proto.Resolution{AnsweredBy: proto.AnsweredByAssistant, ReceiptMessage: "Delegated answer"}
	q.Save(ix, r, "s/ask", "original")
	if q.Result("PostToolUse", "s/ask", "call", "original") != nil {
		t.Fatal("legacy manager already steers")
	}
	r.AttachReceipt = true
	q.Save(ix, r, "s/ask", "original")
	if q.Result("PostToolUse", "s/ask", "other", "original") != nil || q.Result("PostToolUse", "s/ask", "call", "changed") == nil {
		t.Fatal("question result did not follow its call ID")
	}
}

func TestPlanInputDrift(t *testing.T) {
	for _, raw := range []string{"", "  ", "null", "{}", "{ }"} {
		if Input([]byte(raw), false) != Input([]byte("{}"), false) {
			t.Errorf("empty input %q has a distinct key", raw)
		}
	}
	var q Queue
	ix := proto.Interaction{ID: "plan", SessionID: "s", ToolName: "ExitPlanMode", CanAttachReceipt: true}
	r := proto.Resolution{AnsweredBy: proto.AnsweredByAssistant, AttachReceipt: true, ReceiptMessage: "Plan approved by supervisor"}
	for _, input := range []string{"{}", `{"plan":"Check"}`} {
		q.Save(ix, r, "s/plan", Input([]byte(input), false))
		if q.Result("PostToolUse", "other/plan", "call", input) != nil {
			t.Fatal("crossed agent scope")
		}
		if q.Result("PostToolUse", "s/plan", "call", Input([]byte(`{"plan":"Check","planFilePath":"plan.md"}`), false)) == nil {
			t.Fatal("plan metadata suppressed receipt")
		}
	}
}

func TestAgentBoundaries(t *testing.T) {
	for _, tc := range []struct {
		event, agent        string
		resume, main, child bool
	}{
		{"Stop", "", false, false, true},
		{"Stop", "child", false, true, false},
		{"Stop", "child", true, true, true},
		{"SessionStart", "", true, true, true},
		{"SessionStart", "child", false, true, true},
		{"SessionStart", "", false, false, false},
		{"UserPromptSubmit", "", false, true, true},
	} {
		var q Queue
		for _, agent := range []string{"", "child"} {
			ix := proto.Interaction{ID: "card", SessionID: "s", AgentID: agent, CanAttachReceipt: true}
			q.Save(ix, proto.Resolution{AnsweredBy: proto.AnsweredByAssistant, AttachReceipt: true, ReceiptMessage: "Allowed"}, "s/"+agent, "key")
		}
		q.Boundary(tc.event, "s", tc.agent, "", tc.resume)
		if (q.Result("PostToolUse", "s/", "", "key") != nil) != tc.main || (q.Result("PostToolUse", "s/child", "", "key") != nil) != tc.child {
			t.Errorf("wrong surviving receipts for %+v", tc)
		}
	}
}

func TestReceiptCapacity(t *testing.T) {
	var q Queue
	for i := 0; i <= maxPending; i++ {
		id := strconv.Itoa(i)
		q.Save(proto.Interaction{ID: id, SessionID: "s", CanAttachReceipt: true}, proto.Resolution{AnsweredBy: proto.AnsweredByAssistant, AttachReceipt: true, ReceiptMessage: id}, "s/tool", id)
	}
	if len(q.pending) != maxPending || q.Result("PostToolUse", "s/tool", "", "0") != nil {
		t.Fatal("oldest receipt not evicted")
	}
	if q.Result("PostToolUse", "s/tool", "", "1") == nil || q.pending[:maxPending][maxPending-1] != (entry{}) {
		t.Fatal("consumed receipt retained")
	}
}

func TestConcurrentAgentStop(t *testing.T) {
	var q Queue
	var wg sync.WaitGroup
	for _, agent := range []string{"", "child"} {
		wg.Go(func() {
			ix := proto.Interaction{ID: "same", SessionID: "s", AgentID: agent, CanAttachReceipt: true}
			q.Save(ix, proto.Resolution{AnsweredBy: proto.AnsweredByAssistant, AttachReceipt: true, ReceiptMessage: "Allowed"}, "s/"+agent, "input")
			if agent == "" {
				q.Boundary("Stop", "s", agent, "", false)
			}
		})
	}
	wg.Wait()
	if q.Result("PostToolUse", "s/", "", "input") != nil || q.Result("PostToolUse", "s/child", "", "input") == nil {
		t.Fatal("main stop crossed agent boundary")
	}
}
