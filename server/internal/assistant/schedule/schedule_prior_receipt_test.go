package schedule

import (
	"context"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/transcript"
)

func priorRunFixture(at time.Time) (ScheduleRun, []proto.Item) {
	r := ScheduleRun{ID: "run-one", RefID: "job", At: at, Of: at, MachineID: "mac", SessionID: "chat-1", Phase: assistantwire.ScheduleUnconfirmed, Status: RunFailed, Error: "unconfirmed"}
	items := []proto.Item{
		{ID: "user-one", Seq: 1, Role: "user", Kind: proto.KindText, Text: "Check", Source: &proto.MessageSource{Kind: proto.SourcePatrol, ScheduleRunID: r.ID}, TS: at.Add(time.Second)},
		{ID: "answer-one", Seq: 2, Role: "assistant", Kind: proto.KindText, Text: "Completed the check", TS: at.Add(65 * time.Minute)},
		{ID: "end-one", Seq: 3, Role: "system", Kind: "turn_duration", TurnDuration: &proto.TurnDuration{TurnID: "first", UserItemID: "user-one", DurationMS: 3900000}, TS: at.Add(66 * time.Minute)},
		{ID: "user-two", Seq: 4, Role: "user", Kind: proto.KindText, Text: "Check", ClientMsgID: "manual", TS: at.Add(68 * time.Minute)},
		{ID: "answer-two", Seq: 5, Role: "assistant", Kind: proto.KindText, Text: "Someone else's answer", TS: at.Add(70 * time.Minute)},
		{ID: "end-two", Seq: 6, Role: "system", Kind: "turn_duration", TurnDuration: &proto.TurnDuration{TurnID: "second", UserItemID: "user-two", DurationMS: 120000}, TS: at.Add(70 * time.Minute)},
	}
	return r, items
}

func TestScheduledResultOvertakenByAnotherTurn(t *testing.T) {
	ctx := t.Context()
	c, h, base := newTransientHarness(t, "job", ctx, proto.Session{SessionID: "chat-1", Assistant: true, Status: proto.StatusDone, State: proto.StateIdle, TurnError: "API Error: 503"})
	r, items := priorRunFixture(time.Now().UTC().Add(-3 * time.Hour))
	c.sched.Runs = []ScheduleRun{r}
	c.sched.Tasks = []Task{{ID: r.RefID, LastRun: time.Now(), LastStatus: RunSkipped}}
	h.setItems(items...)
	c.ReconcileRun(ctx, r.MachineID, r.SessionID)
	if got := c.sched.Runs[0]; got.Phase != assistantwire.ScheduleSucceeded || got.Status != RunOK || got.Error != "" || got.ID != r.ID {
		t.Fatalf("older run did not settle independently: %s / %s", got.Phase, got.Status)
	}
	before := len(base.Events())
	c.ReconcileRun(ctx, r.MachineID, r.SessionID)
	if len(base.Events()) != before || len(h.sendTimes) > 0 || len(h.pushList()) > 0 || c.sched.Tasks[0].LastStatus != RunSkipped {
		t.Fatal("receipt was replayed or overwrote the newer task")
	}
}

func TestReceiptTurnRequiresBoundNativeEvidence(t *testing.T) {
	for _, tc := range []string{"no marker", "wrong prompt", "wrong end", "missing input ID", "repeated input", "queued input", "queued next", "wrong source", "wrapper", "no role", "tool output", "narration", "no content", "interrupted", "in flight", "wrong time", "image boundary", "earlier end", "source only in prose", "supervision"} {
		t.Run(tc, func(t *testing.T) {
			r, items := priorRunFixture(time.Now().Add(-3 * time.Hour))
			valid := false
			switch tc {
			case "no marker":
				items[2].TurnDuration = nil
			case "wrong prompt":
				items[0].Source.ScheduleRunID = "someone-else"
			case "wrong end":
				items[2].TurnDuration.UserItemID = "user-two"
			case "missing input ID":
				items[0].ID = ""
			case "repeated input":
				items[3].Source = items[0].Source
			case "queued input":
				items[0].Queued = true
			case "queued next":
				items[3].Queued = true
			case "wrong source":
				items[0].Source.Kind = proto.SourceConversation
			case "wrapper":
				items[0].ClientMsgID = "user-generated"
			case "no role":
				items[1].Role = "system"
			case "tool output":
				items[1].Kind = proto.KindToolUse
			case "narration":
				items[1].Narration = true
			case "no content":
				items[1].Text = "(no content)"
			case "interrupted":
				items = append(items[:1:1], append([]proto.Item{{Kind: proto.KindNotice, Text: transcript.InterruptedNotice}}, items[1:]...)...)
			case "in flight":
				items[2].Kind = proto.KindToolUse
			case "wrong time":
				items[0].TS = r.At.Add(-time.Hour)
			case "image boundary":
				items[3].Kind = proto.KindImage
				valid = true
			case "earlier end":
				items[2].TS = items[0].TS.Add(-time.Second)
			case "source only in prose":
				items[0].Source = nil
				items[0].Text = "run-one"
			case "supervision":
				items[3].Source = &proto.MessageSource{Kind: "supervision"}
				items[3].ClientMsgID = ""
				valid = true
			}
			turn, current := receiptTurn(items, r)
			if (len(turn) > 0) != valid || current {
				t.Errorf("confirmed %d items, current=%v", len(turn), current)
			}
		})
	}
}

func TestReconnectReconcilesOnlyConfirmedRunHistory(t *testing.T) {
	for _, tc := range []string{"earlier", "current", "current working", "current offline", "current error", "earlier error", "missing history", "delivery unknown", "expired", "retry", "different machine", "cancelled", "standby", "error notice", "already settled", "duplicate event", "newer summary"} {
		t.Run(tc, func(t *testing.T) {
			ctx := t.Context()
			sess := proto.Session{SessionID: "chat-1", Assistant: true, Status: proto.StatusDone, State: proto.StateIdle}
			r, items := priorRunFixture(time.Now().UTC().Add(-3 * time.Hour))
			want := assistantwire.ScheduleUnconfirmed
			switch tc {
			case "earlier", "duplicate event", "newer summary":
				want = assistantwire.ScheduleSucceeded
				sess.TurnError = "later failure"
			case "current":
				items = items[:3]
				want = assistantwire.ScheduleSucceeded
			case "current working":
				items = items[:3]
				sess.State = proto.StateWorking
				sess.Status = proto.StatusWorking
			case "current offline":
				items = items[:3]
				sess.Status = proto.StatusOffline
			case "current error":
				items = items[:3]
				sess.TurnError = "original failure"
				want = assistantwire.ScheduleFailed
			case "earlier error":
				items[1].Text = "API Error: 503"
				want = assistantwire.ScheduleFailed
			case "missing history":
				items = nil
			case "delivery unknown":
				r.DeliveryUnknown = true
			case "expired":
				r.At = r.At.Add(-doneKeep)
			case "retry":
				r.Retried = true
			case "different machine":
				r.MachineID = "other"
			case "already settled":
				r.Phase = assistantwire.ScheduleFailed
				want = r.Phase
			case "error notice":
				items = append(items[:1:1], append([]proto.Item{{Kind: proto.KindNotice, Text: transcript.APIErrorPrefix + "503"}}, items[1:]...)...)
			}
			c, h, b := newTransientHarness(t, "job", ctx, sess)
			c.sched.Runs = []ScheduleRun{r}
			c.sched.Tasks = []Task{{ID: r.RefID, LastRun: r.At, LastPhase: assistantwire.ScheduleUnconfirmed, LastStatus: RunFailed}}
			if tc == "newer summary" {
				c.sched.Tasks[0].LastRun = r.At.Add(time.Hour)
				c.sched.Tasks[0].LastStatus = RunSkipped
				r.Of = time.Time{}
				c.sched.Runs[0] = r
			}
			if tc == "standby" {
				hello := b.Hello(ctx)
				hello.Assistant.Standby = true
				b.SetHello(hello)
			}
			if tc == "cancelled" {
				cancelled, cancel := context.WithCancel(ctx)
				cancel()
				ctx = cancelled
			}
			h.setItems(items...)
			c.ReconcileMachineRuns(ctx, "mac")
			before := len(b.Events())
			c.ReconcileMachineRuns(ctx, "mac")
			if got := c.sched.Runs[0]; got.Phase != want || got.ID != r.ID {
				t.Fatalf("phase %s want %s, id %s", got.Phase, want, got.ID)
			}
			if len(h.sendTimes) > 0 || len(h.pushes) > 0 || len(b.Events()) != before {
				t.Error("history check replayed a notification, input or update")
			}
			if tc == "newer summary" && c.sched.Tasks[0].LastStatus != RunSkipped {
				t.Error("old run replaced a newer summary")
			}
		})
	}
}

func TestStaleScheduledReceiptDoesNotCommit(t *testing.T) {
	for _, tc := range []string{"settled", "moved", "machine", "different task", "reused ID", "already retried", "unknown delivery", "new writer", "cancelled"} {
		t.Run(tc, func(t *testing.T) {
			ctx := t.Context()
			c, _, b := newTransientHarness(t, "job", ctx)
			r, _ := priorRunFixture(time.Now().UTC().Add(-3 * time.Hour))
			current := r
			switch tc {
			case "settled":
				current.Phase = assistantwire.ScheduleFailed
			case "moved":
				current.SessionID = "replacement"
			case "machine":
				current.MachineID = "other"
			case "different task":
				current.RefID = "different"
			case "reused ID":
				current.At = r.At.Add(time.Hour)
			case "already retried":
				current.Retried = true
			case "unknown delivery":
				current.DeliveryUnknown = true
			case "new writer":
				c.sched.writerEpoch++
			case "cancelled":
				cancelled, cancel := context.WithCancel(ctx)
				cancel()
				ctx = cancelled
			}
			c.sched.Runs = []ScheduleRun{current}
			outcome := r
			outcome.Phase = assistantwire.ScheduleSucceeded
			events := len(b.Events())
			_, _ = c.updateRunResult(ctx, outcome, RunOK, "", false, &r, true)
			if len(b.Events()) != events || c.sched.Runs[0].Phase != current.Phase {
				t.Fatalf("accepted stale result for %s", tc)
			}
		})
	}
}

type receiptReadHost struct {
	*transientTestHost
	pages map[string]int
}

func (h *receiptReadHost) Call(ctx context.Context, machine, method string, params, out any) error {
	if method == assistantwire.DeviceSessionItems {
		args := params.(map[string]any)
		if args["turns"] == TaskStateTurns && args["lazy_images"] == true {
			h.pages[args["session_id"].(string)]++
		}
	}
	return h.transientTestHost.Call(ctx, machine, method, params, out)
}

func TestReconnectReceiptReadBudget(t *testing.T) {
	ctx := t.Context()
	_, host, _ := newTransientHarness(t, "job", ctx)
	h := &receiptReadHost{transientTestHost: host, pages: make(map[string]int)}
	c := NewWithFeatures(h, nil, nil, h.PushRoutine)
	c.sched.Loaded = true
	for i := range receiptSessionsPerConnect + 4 {
		for j := range 3 {
			r, _ := priorRunFixture(time.Now().UTC().Add(-3 * time.Hour))
			r.SessionID = fmt.Sprintf("session-%d", i)
			r.ID = fmt.Sprintf("run-%d-%d", i, j)
			c.sched.Runs = append(c.sched.Runs, r)
		}
	}
	c.ReconcileMachineRuns(ctx, "another")
	if len(h.pages) != 0 {
		t.Fatal("read another machine's history")
	}
	c.ReconcileMachineRuns(ctx, "mac")
	if len(h.pages) != receiptSessionsPerConnect || h.pages["session-0"] != 1 {
		t.Fatalf("history reads: %v", h.pages)
	}
	for _, count := range h.pages {
		if count != 1 {
			t.Fatal("multiple reads of one conversation")
		}
	}
}

func TestReconnectReceiptOnlyUpdatesOnce(t *testing.T) {
	ctx := t.Context()
	c, h, base := newTransientHarness(t, "job", ctx)
	r, items := priorRunFixture(time.Now().UTC().Add(-3 * time.Hour))
	c.sched.Runs = []ScheduleRun{r}
	h.setItems(items...)
	// Both readers observed the same pending row before either could publish.
	var wg sync.WaitGroup
	for range 2 {
		wg.Go(func() { c.reconcileReceiptHistory(ctx, []ScheduleRun{r}, "", true) })
	}
	wg.Wait()
	if len(base.Events()) != 1 || c.sched.Runs[0].Phase != assistantwire.ScheduleSucceeded || len(h.sendTimes) != 0 || len(h.pushList()) != 0 {
		t.Fatalf("events=%d, phase=%s", len(base.Events()), c.sched.Runs[0].Phase)
	}
}

func TestScheduledAntigravityReceipt(t *testing.T) {
	for _, tc := range []string{
		"prior", "new work", "checkpoint", "current checkpoint", "native error",
		"wrong parent", "missing parent", "wrong input", "missing input", "foreign source",
		"notice", "wake", "task", "injection", "interruption", "unsettled",
	} {
		t.Run(tc, func(t *testing.T) {
			ctx := t.Context()
			sess := proto.Session{SessionID: "chat-1", Assistant: true, Agent: "antigravity", Status: proto.StatusDone, State: proto.StateIdle}
			r, a := priorRunFixture(time.Now().UTC().Add(-3 * time.Hour))
			// stepsToItems puts the end and reply at the same sequence and timestamp.
			a[0].ID = "1@abc#0"
			a[1].ID = "2@abc#0"
			d := &proto.TurnDuration{Source: "agy_turn_end", ParentUUID: "2@abc", UserItemID: a[0].ID}
			a[2] = proto.Item{ID: "2@abc#turn_duration", Seq: a[1].Seq, Role: "system", Kind: "turn_duration", TurnDuration: d, TS: a[1].TS}
			cp := proto.Item{ID: "3@abc#0", Seq: 3, Role: "system", Kind: proto.KindNotice, Text: transcript.CompactedNotice, TS: a[1].TS.Add(time.Second)}
			want := assistantwire.ScheduleUnconfirmed
			switch tc {
			case "prior":
				want = assistantwire.ScheduleSucceeded
			case "new work":
				sess.State, sess.Status = proto.StateWorking, proto.StatusWorking
				a = a[:4]
				want = assistantwire.ScheduleSucceeded
			case "wrong parent":
				d.ParentUUID = "2@ab"
			case "missing parent":
				d.ParentUUID = ""
			case "wrong input":
				d.UserItemID = a[3].ID
			case "missing input":
				d.UserItemID = ""
			case "foreign source":
				d.Source = "codex_task_complete"
			case "unsettled":
				a = a[:2]
			default:
				switch tc {
				case "checkpoint", "current checkpoint":
					want = assistantwire.ScheduleSucceeded
				case "native error":
					a[1].Text = "API Error: 503"
					want = assistantwire.ScheduleFailed
				case "notice":
					cp.Text = "Waiting for work"
				case "wake":
					cp.Wake = true
				case "task":
					cp.Task = &proto.TaskNote{}
				case "injection":
					cp.Injected = &proto.Injected{}
				case "interruption":
					cp.Text = transcript.InterruptedNotice
				}
				a = append(append(a[:3:3], cp), a[3:]...)
				if tc == "current checkpoint" {
					a = a[:4]
				}
			}
			c, h, b := newTransientHarness(t, "job", ctx, sess)
			c.sched.Runs = []ScheduleRun{r}
			h.setItems(a...)
			check := func() { c.ReconcileMachineRuns(ctx, r.MachineID) }
			if tc == "new work" {
				check = func() { c.ReconcileRun(ctx, r.MachineID, r.SessionID) }
			}
			check()
			if got := c.sched.Runs[0]; got.Phase != want || got.ID != r.ID {
				t.Fatalf("got phase %s, want %s for the original run", got.Phase, want)
			}
			n := len(b.Events())
			check()
			if len(h.sendTimes) != 0 || len(h.pushList()) != 0 || len(b.Events()) != n {
				t.Error("receipt reconciliation replayed work")
			}
		})
	}
}

func TestScheduledReceiptCompactionTail(t *testing.T) {
	notice := func(text string) proto.Item {
		return proto.Item{ID: "checkpoint", Kind: proto.KindNotice, Role: "system", Text: text}
	}
	boundary, summary := notice(transcript.CompactedNotice), notice(transcript.CompactSummaryNotice)
	summary.ID = "continuation"
	metadata := notice("")
	metadata.Compact = &proto.Compact{Trigger: "auto"}
	for _, tc := range []struct {
		name string
		tail []proto.Item
		ok   bool
	}{
		{"boundary and summary", []proto.Item{boundary, summary}, true},
		{"continuation only", []proto.Item{summary}, true},
		{"command", []proto.Item{notice(transcript.CompactNotice)}, true},
		{"structured", []proto.Item{metadata}, true},
		{"new task", []proto.Item{{Role: "system", Kind: proto.KindNotice, Text: summary.Text, Task: &proto.TaskNote{}}}, false},
		{"injected", []proto.Item{{Role: "system", Kind: proto.KindNotice, Text: summary.Text, Injected: &proto.Injected{}}}, false},
		{"wake", []proto.Item{{Role: "system", Kind: proto.KindNotice, Text: summary.Text, Wake: true}}, false},
		{"user notice", []proto.Item{{Role: "user", Kind: proto.KindNotice, Text: summary.Text}}, false},
		{"text", []proto.Item{{Role: "assistant", Kind: proto.KindText, Text: summary.Text}}, false},
		{"interrupted", []proto.Item{notice(transcript.InterruptedNotice), summary}, false},
		{"error metadata", []proto.Item{{Role: "system", Kind: proto.KindNotice, Text: transcript.APIErrorPrefix + "503", Compact: metadata.Compact}}, false},
		{"unrelated before summary", []proto.Item{notice("Other activity"), summary}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r, a := priorRunFixture(time.Now().UTC().Add(-3 * time.Hour))
			a[1].ID = "reply#0"
			a[2].TurnDuration = &proto.TurnDuration{Source: "claude_turn_duration", ParentUUID: "reply", DurationMS: 1300}
			withTail := append(a[:3:3], tc.tail...)
			for _, prior := range []bool{false, true} {
				items := withTail
				if prior {
					items = append(items, a[3:]...)
				}
				turn, current := receiptTurn(items, r)
				if (len(turn) > 0) != tc.ok {
					t.Fatalf("recognized %d items, prior %v", len(turn), prior)
				}
				if tc.ok && (current == prior || len(turn) != len(withTail) || turn[len(turn)-1].ID != tc.tail[len(tc.tail)-1].ID) {
					t.Fatal("lost the visible tail or ownership")
				}
			}
			if turn, _ := receiptTurn(append(a[:2:2], tc.tail...), r); len(turn) > 0 {
				t.Fatal("a notice replaced the native end")
			}
		})
	}
}
