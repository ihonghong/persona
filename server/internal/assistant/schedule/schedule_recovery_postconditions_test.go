package schedule

import (
	"context"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

type recoveryPageEvidenceHost struct {
	*transientTestHost
	status string
	calls  int
}

func (h *recoveryPageEvidenceHost) PageRoutineRunEvidence(context.Context, Task, ScheduleRun) (string, db.AssistantPageWriter, time.Time, int64) {
	h.calls++
	return h.status, db.AssistantPageWriter{Kind: db.AssistantPageByRoutine, Machine: "mac", Session: "chat-1", RunID: "run-page"}, time.Now(), 1
}

func (h *recoveryPageEvidenceHost) PageStatusChanged(string) {}

func recoveredStateFixture(t *testing.T, staged, draft bool) (*Component, *transientTestHost, ScheduleRun) {
	t.Helper()
	c, host, base := newTransientHarness(t, "job", t.Context(), proto.Session{MachineID: "mac", SessionID: "chat-1", Assistant: true, Status: proto.StatusDone, State: proto.StateIdle})
	now := time.Now().UTC()
	run := ScheduleRun{ID: "run-state", RefID: "job", At: now, Of: now, MachineID: "mac", SessionID: "chat-1", Phase: assistantwire.ScheduleUnconfirmed, Status: RunOK}
	task := Task{ID: "job", Prompt: "Check", Repeat: RepeatInterval, MachineID: "mac", LastSessionID: "chat-1", promptRunID: run.ID}
	key := c.OpenTaskStateDraft()
	task.StateRunKey = key
	c.sched.Tasks = []Task{task}
	c.sched.Runs = []ScheduleRun{run}
	prompt := settlementPrompt(task, key, now)
	host.setItems(prompt, proto.Item{ID: "reply", Role: "assistant", Kind: proto.KindText, Text: "Completed"}, turnDurationItem())
	if staged {
		if _, err := c.ToolScheduleStateSet(t.Context(), "mac", "chat-1", stateSetArgs(key, "recovered-cursor")); err != nil {
			t.Fatal(err)
		}
	}
	if !draft {
		c.takeTaskStateDraft(key)
	}
	base.SetSessions("mac", proto.Session{MachineID: "mac", SessionID: "chat-1", Assistant: true, Status: proto.StatusDone, State: proto.StateIdle})
	return c, host, run
}

func TestRecoveredRunCommitsStateBeforeSuccess(t *testing.T) {
	for _, tc := range []struct {
		name     string
		staged   bool
		draft    bool
		wantOK   bool
		wantText string
	}{
		{name: "staged state is committed", staged: true, draft: true, wantOK: true, wantText: "recovered-cursor"},
		{name: "empty placeholder has no state to save", draft: true, wantOK: true},
		{name: "missing same-revision draft stays unconfirmed", staged: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, _, run := recoveredStateFixture(t, tc.staged, tc.draft)
			c.ReconcileRun(t.Context(), run.MachineID, run.SessionID)
			got := c.sched.Runs[0]
			note := c.sched.Tasks[0].StateNote
			if (got.Phase == assistantwire.ScheduleSucceeded) != tc.wantOK {
				t.Fatalf("recovered run = %+v", got)
			}
			if tc.wantText != "" && (note == nil || note.Text != tc.wantText || note.Revision != 1) {
				t.Fatalf("saved state = %+v", note)
			}
			if tc.wantText == "" && note != nil {
				t.Fatalf("unexpected saved state = %+v", note)
			}
		})
	}
}

func recoveredPageFixture(t *testing.T, status string) (*Component, *recoveryPageEvidenceHost, ScheduleRun, []proto.Item) {
	t.Helper()
	_, host, base := newTransientHarness(t, "job", t.Context())
	h := &recoveryPageEvidenceHost{transientTestHost: host, status: status}
	c := NewWithFeatures(h, nil, nil, h.PushRoutine)
	c.sched.Loaded = true
	now := time.Now().UTC()
	run := ScheduleRun{ID: "run-page", RefID: "job", At: now, Of: now, MachineID: "mac", SessionID: "chat-1", Phase: assistantwire.ScheduleUnconfirmed, Status: RunOK}
	c.sched.Tasks = []Task{{ID: "job", Prompt: "Check", Repeat: RepeatOnce, MachineID: "mac", LastSessionID: "chat-1", PageID: "pg_test"}}
	c.sched.Runs = []ScheduleRun{run}
	items := []proto.Item{
		{ID: "ask", Role: "user", Kind: proto.KindText, Text: "Check", Source: &proto.MessageSource{Kind: proto.SourcePatrol, ScheduleRunID: run.ID}, TS: now.Add(time.Second)},
		{ID: "reply", Role: "assistant", Kind: proto.KindText, Text: "Completed", TS: now.Add(2 * time.Second)},
		{ID: "end", Role: "system", Kind: "turn_duration", TurnDuration: &proto.TurnDuration{UserItemID: "ask", DurationMS: 1000}, TS: now.Add(3 * time.Second)},
	}
	h.setItems(items...)
	base.SetSessions("mac", proto.Session{MachineID: "mac", SessionID: "chat-1", Assistant: true, Status: proto.StatusDone, State: proto.StateIdle})
	return c, h, run, items
}

func TestRecoveredPageRunRequiresCurrentEvidence(t *testing.T) {
	c, host, run, _ := recoveredPageFixture(t, "missing")
	c.ReconcileRun(t.Context(), run.MachineID, run.SessionID)
	if got := c.sched.Runs[0]; got.Phase != assistantwire.ScheduleUnconfirmed {
		t.Fatalf("missing page evidence recovered as %+v", got)
	}
	host.status = "current"
	c.ReconcileRun(t.Context(), run.MachineID, run.SessionID)
	if got := c.sched.Runs[0]; got.Phase != assistantwire.ScheduleSucceeded || host.calls < 2 {
		t.Fatalf("current page evidence did not recover exactly after verification: %+v calls=%d", got, host.calls)
	}
}

func TestPriorReceiptHistoryRequiresPageEvidence(t *testing.T) {
	c, host, _, _ := recoveredPageFixture(t, "missing")
	run, items := priorRunFixture(time.Now().UTC().Add(-3 * time.Hour))
	run.RefID = "job"
	c.sched.Runs = []ScheduleRun{run}
	host.setItems(items...)
	c.reconcileReceiptHistory(t.Context(), []ScheduleRun{run}, "", false)
	if got := c.sched.Runs[0]; got.Phase != assistantwire.ScheduleUnconfirmed {
		t.Fatalf("history bypassed missing page evidence: %+v", got)
	}
	host.status = "current"
	c.reconcileReceiptHistory(t.Context(), []ScheduleRun{run}, "", false)
	if got := c.sched.Runs[0]; got.Phase != assistantwire.ScheduleSucceeded {
		t.Fatalf("history did not recover after current page evidence: %+v", got)
	}
}
