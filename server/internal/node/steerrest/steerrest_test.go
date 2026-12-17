package steerrest

import (
	"errors"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestAtRest(t *testing.T) {
	for _, status := range []string{proto.StatusIdle, proto.StatusDone, proto.StatusInterrupted, proto.StatusOffline} {
		if !AtRest(status) {
			t.Errorf("AtRest(%q) = false, want true", status)
		}
	}
	for _, status := range []string{proto.StatusWorking, proto.StatusBlocked, proto.StatusUnknown, "starting", ""} {
		if AtRest(status) {
			t.Errorf("AtRest(%q) = true, want false", status)
		}
	}
}

func TestInterruptedResult(t *testing.T) {
	for _, text := range []string{
		"[Request interrupted by user]",
		"Request interrupted by user",
		"request was aborted",
		"Aborted by User",
		"user aborted the turn",
	} {
		if !InterruptedResult(text) {
			t.Errorf("InterruptedResult(%q) = false, want true", text)
		}
	}
	for _, text := range []string{"", "done", "Rate limit reached", "API Error 500"} {
		if InterruptedResult(text) {
			t.Errorf("InterruptedResult(%q) = true, want false", text)
		}
	}
}

func TestSettled(t *testing.T) {
	issued := time.Unix(1_700_000_000, 0)
	after := issued.Add(time.Second)
	before := issued.Add(-time.Second)
	for _, tc := range []struct {
		name                 string
		busy                 bool
		evidenceAt, issuedAt time.Time
		paneLive             bool
		paneStatus           string
		want                 bool
	}{
		{"busy flag cleared settles", false, time.Time{}, issued, false, "", true},
		// The P1-2 regression: interactive TUI Claude is absent from n.agents (paneLive=false) and p.busy stays
		// true until the translated interrupted result is read; the matching evidence must settle the wait.
		{"tui interrupted result settles while busy and pane unknown", true, after, issued, false, "", true},
		{"older interrupted result from a previous turn does not settle", true, before, issued, false, "", false},
		{"no evidence yet and pane still working", true, time.Time{}, issued, true, proto.StatusWorking, false},
		{"host pane reports interrupted rest", true, time.Time{}, issued, true, proto.StatusInterrupted, true},
		{"host pane idle rest", true, time.Time{}, issued, true, proto.StatusIdle, true},
		{"dead pane with no evidence does not settle", true, time.Time{}, issued, false, "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := Settled(tc.busy, tc.evidenceAt, tc.issuedAt, tc.paneLive, tc.paneStatus); got != tc.want {
				t.Fatalf("Settled()=%v want %v", got, tc.want)
			}
		})
	}
}

func TestAnswerAgainExecutionTool(t *testing.T) {
	for _, name := range []string{"Bash", "PowerShell", "Write", "Edit", "MultiEdit", "NotebookEdit", "Shell", "Exec", "Command", "Task"} {
		if !AnswerAgainExecutionTool(name) {
			t.Errorf("%s must be blocked in an answer-only turn", name)
		}
	}
	for _, name := range []string{"Read", "Grep", "Glob", "WebFetch", "mcp__persona__x"} {
		if AnswerAgainExecutionTool(name) {
			t.Errorf("%s must remain available for the answer-again recovery", name)
		}
	}
}

func TestInterruptMarkerBindsAndConsumes(t *testing.T) {
	issued := time.Unix(1_700_000_000, 0)
	var m InterruptMarker
	if m.Age(issued) != 0 {
		t.Fatal("zero marker must report no age")
	}
	m.Mark(issued)
	if got := m.Age(issued.Add(100 * time.Millisecond)); got != 100*time.Millisecond {
		t.Fatalf("age=%v want 100ms", got)
	}
	if got := m.Take(); !got.Equal(issued) {
		t.Fatalf("Take=%v want %v", got, issued)
	}
	if got := m.Take(); !got.IsZero() {
		t.Fatalf("second Take must be zero/consumed, got %v", got)
	}
}

func TestScreenQuietShortensOnlyInsideWindow(t *testing.T) {
	issued := time.Unix(1_700_000_000, 0)
	var m InterruptMarker
	m.Mark(issued)
	if got := m.ScreenQuiet(15*time.Second, issued.Add(100*time.Millisecond)); got != ScreenSettleQuiet {
		t.Fatalf("inside window quiet=%v want %v", got, ScreenSettleQuiet)
	}
	if got := m.ScreenQuiet(15*time.Second, issued.Add(4*time.Second)); got != 15*time.Second {
		t.Fatalf("outside window quiet=%v want default 15s", got)
	}
}

func TestTranscriptInterruptBindsResultTime(t *testing.T) {
	var tr TranscriptInterrupt
	if ev := tr.Result("success", false, "ok"); ev == nil {
		t.Fatal("Result must return a result map")
	} else if _, ok := ev["interrupt_at"]; ok {
		t.Fatal("no interrupt observed yet: must not stamp interrupt_at")
	}
	rowTime := "2023-11-14T22:13:20.123456789Z"
	tr.Observe(rowTime)
	ev := tr.Result("success", false, "Request interrupted by user")
	raw, _ := ev["interrupt_at"].(string)
	got, err := time.Parse(time.RFC3339Nano, raw)
	if err != nil {
		t.Fatalf("stamped interrupt_at %q not RFC3339Nano: %v", raw, err)
	}
	want, _ := time.Parse(time.RFC3339Nano, rowTime)
	if !got.Equal(want) {
		t.Fatalf("interrupt_at=%v want transcript time %v", got, want)
	}
	// The marker is consumed by Apply: a later result must not carry the old time.
	if ev2 := tr.Result("success", false, "next"); ev2 != nil {
		if _, ok := ev2["interrupt_at"]; ok {
			t.Fatal("stale interrupt time must not bind a later result")
		}
	}
	if _, ok := ParseInterruptAt("not-a-time"); ok {
		t.Fatal("malformed timestamp must report false")
	}
	if _, ok := ParseInterruptAt(""); ok {
		t.Fatal("empty timestamp must report false")
	}
}

func TestBindSettleEventsOnlyResultMaps(t *testing.T) {
	issued := time.Unix(1_700_000_000, 0)
	events := []map[string]any{
		{"type": "result", "result": "interrupted"},
		{"type": "system", "subtype": "other"},
	}
	BindSettleEvents(events, issued)
	if _, ok := events[0]["interrupt_at"]; !ok {
		t.Fatal("result event must be bound")
	}
	if _, ok := events[1]["interrupt_at"]; ok {
		t.Fatal("non-result event must not be bound")
	}
	var nilEvent map[string]any
	BindResultInterrupt(nilEvent, issued) // must not panic
}

func TestAnswerOnlyDenyReason(t *testing.T) {
	now := time.Unix(1_700_000_000, 0)
	var g AnswerOnlyGuards
	g.Arm("s1", now)
	if reason, deny := g.Deny("s1", "Bash", now); !deny || reason == "" {
		t.Fatalf("Deny Bash=(%q,%v) want reason+true", reason, deny)
	}
	if _, deny := g.Deny("s1", "Read", now); deny {
		t.Fatal("Deny Read must be false")
	}
	if _, deny := g.Deny("other", "Bash", now); deny {
		t.Fatal("Deny other session must be false")
	}
}

func TestAnswerOnlySyncSendClearsStaleGuard(t *testing.T) {
	now := time.Unix(1_700_000_000, 0)
	var g AnswerOnlyGuards
	g.Arm("s1", now) // a previous answer-again whose result was lost
	g.SyncSend(assistantwire.DeviceAssistantSend, "s1", now.Add(time.Second))
	if g.Blocked("s1", "Bash", now.Add(2*time.Second)) {
		t.Fatal("an ordinary new send must clear the stale answer-only guard")
	}
	g.SyncSend(assistantwire.DeviceAssistantAnswerAgain, "s1", now.Add(time.Second))
	if !g.Blocked("s1", "Bash", now.Add(2*time.Second)) {
		t.Fatal("an answer-again send must arm the guard")
	}
}

// R3-B1: owner channels (Web/iOS/Android/channel) send normal messages through
// session.send / session.send_unseen; both must clear a stale guard exactly like
// assistant.send. An answer-again whose write-phase send fails must also leave
// no guard, matching the root's error-path Disarm.
func TestBindIdleSettleKeepsMarkWithoutEvents(t *testing.T) {
	issued := time.Unix(1_700_000_000, 0)
	var mark InterruptMarker
	mark.Mark(issued)
	BindIdleSettle(nil, &mark) // apiPending idle(): no event, mark must survive
	if got := mark.Take(); !got.Equal(issued) {
		t.Fatalf("empty idle settle consumed mark %v, want %v", got, issued)
	}

	mark.Mark(issued)
	events := []map[string]any{{"type": "result", "result": "done"}}
	BindIdleSettle(events, &mark)
	if _, ok := events[0]["interrupt_at"]; !ok {
		t.Fatal("non-empty idle settle must bind the consumed mark")
	}
	if got := mark.Take(); !got.IsZero() {
		t.Fatalf("mark must be consumed once, got %v", got)
	}
}

func TestObserveInterruptKeepsPriorEvidenceForOtherResults(t *testing.T) {
	issued := time.Unix(1_700_000_000, 0)
	prev := issued.Add(-time.Second)
	if got := ObserveInterrupt(prev, "success", "", issued); !got.Equal(prev) {
		t.Fatalf("non-interrupt result changed evidence to %v", got)
	}
	row := "2023-11-14T22:13:20.123456789Z"
	want, _ := time.Parse(time.RFC3339Nano, row)
	if got := ObserveInterrupt(prev, "[Request interrupted by user]", row, issued); !got.Equal(want) {
		t.Fatalf("interrupt evidence=%v want transcript time %v", got, want)
	}
	if got := ObserveInterrupt(prev, "[Request interrupted by user]", "bad", issued); !got.Equal(issued) {
		t.Fatalf("bad timestamp must fall back to read time %v, got %v", issued, got)
	}
}

func TestAnswerOnlySyncSendCoversSessionSendAndFailedWrite(t *testing.T) {
	now := time.Unix(1_700_000_000, 0)
	for _, method := range []string{"session.send", proto.MethodSessionSendUnseen} {
		var g AnswerOnlyGuards
		g.Arm("s1", now)
		g.SyncSend(method, "s1", now.Add(time.Second))
		if g.Blocked("s1", "Bash", now.Add(2*time.Second)) {
			t.Fatalf("%s must clear a stale answer-only guard for the owner's new message", method)
		}
	}

	var g AnswerOnlyGuards
	g.SyncSend(assistantwire.DeviceAssistantAnswerAgain, "s1", now)
	if !g.Blocked("s1", "Bash", now.Add(time.Second)) {
		t.Fatal("answer-again must arm before the write")
	}
	// The root send path's deferred ClearOnError releases it on a write-phase error.
	g.ClearOnError(assistantwire.DeviceAssistantAnswerAgain, "s1", errors.New("answer_again_changed"))
	if g.Blocked("s1", "Bash", now.Add(time.Second)) {
		t.Fatal("a failed answer-again write must not leave the guard armed")
	}
	// A nil error keeps the guard armed until the result event disarms it.
	g.SyncSend(assistantwire.DeviceAssistantAnswerAgain, "s2", now)
	g.ClearOnError(assistantwire.DeviceAssistantAnswerAgain, "s2", nil)
	if !g.Blocked("s2", "Bash", now.Add(time.Second)) {
		t.Fatal("a successful answer-again send must stay armed for its result")
	}
	// Non-answer-again methods are already cleared by SyncSend; ClearOnError must not re-arm or error.
	g.ClearOnError(assistantwire.DeviceAssistantSend, "s3", errors.New("busy"))
	if g.Blocked("s3", "Bash", now) {
		t.Fatal("ordinary send must not be governed by the answer-again error path")
	}
}

// R5-P2: a result that schedules an in-process model recovery keeps the
// answer-only fence across the retry; only a terminal result releases it.
func TestAnswerOnlyObserveResultKeepsGuardDuringRecovery(t *testing.T) {
	now := time.Unix(1_700_000_000, 0)
	var g AnswerOnlyGuards
	g.Arm("s1", now)

	g.ObserveResult("s1", true) // recoverAssistantResult returned true: same turn retries
	if !g.Blocked("s1", "Bash", now.Add(time.Second)) {
		t.Fatal("a recovering result must keep the answer-only guard armed for the retry")
	}
	if g.Blocked("s1", "Read", now.Add(time.Second)) {
		t.Fatal("read-only tools stay allowed during recovery")
	}

	g.ObserveResult("s1", false) // terminal result: turn ended
	if g.Blocked("s1", "Bash", now.Add(2*time.Second)) {
		t.Fatal("a terminal result must release the guard")
	}

	// A session without a guard stays a no-op.
	var empty AnswerOnlyGuards
	empty.ObserveResult("s2", false)
	if empty.Blocked("s2", "Bash", now) {
		t.Fatal("ObserveResult must not arm anything")
	}
}

func TestAnswerOnlyGuards(t *testing.T) {
	now := time.Unix(1_700_000_000, 0)
	var g AnswerOnlyGuards
	if g.Blocked("s1", "Bash", now) {
		t.Fatal("nil/zero guard must not block")
	}
	g.Arm("s1", now)
	if !g.Blocked("s1", "Bash", now.Add(time.Second)) {
		t.Fatal("armed Bash must be blocked")
	}
	if g.Blocked("s1", "Read", now.Add(time.Second)) {
		t.Fatal("read-only tool must not be blocked")
	}
	if g.Blocked("s2", "Bash", now.Add(time.Second)) {
		t.Fatal("other session must not be blocked")
	}
	if g.Blocked("s1", "Bash", now.Add(AnswerOnlyTTL+time.Second)) {
		t.Fatal("expired guard must not block")
	}
	g.Arm("s1", now)
	g.Disarm("s1")
	if g.Blocked("s1", "Bash", now.Add(time.Second)) {
		t.Fatal("disarmed guard must not block")
	}
}
