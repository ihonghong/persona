package schedule

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestPriorResultWhileTheNextTurnIsActive(t *testing.T) {
	for _, state := range []string{proto.StateWorking, proto.StateNeedsYou, proto.StateIdle} {
		t.Run(state, func(t *testing.T) {
			ctx := t.Context()
			sess := proto.Session{SessionID: "chat-1", Assistant: true, Status: proto.StatusWorking, State: state}
			if state == proto.StateNeedsYou {
				sess.Status = proto.StatusBlocked
				sess.AwaitsReply = true
			}
			if state == proto.StateIdle {
				sess.Status = proto.StatusIdle
			}
			c, h, _ := newTransientHarness(t, "job", ctx, sess)
			r, items := priorRunFixture(time.Now().UTC().Add(-3 * time.Hour))
			c.sched.Runs = []ScheduleRun{r}
			h.setItems(items[:4]...)
			c.ReconcileRun(ctx, r.MachineID, r.SessionID)
			if c.sched.Runs[0].Phase != assistantwire.ScheduleSucceeded {
				t.Fatalf("later %s state hid completed run", state)
			}
			c.sched.Runs = []ScheduleRun{r}
			h.setItems(items[:2]...)
			c.ReconcileRun(ctx, r.MachineID, r.SessionID)
			if c.sched.Runs[0].Phase != assistantwire.ScheduleUnconfirmed || len(h.sendTimes) != 0 || len(h.pushes) != 0 {
				t.Fatal("unsettled work was advanced or replayed")
			}
		})
	}
}

func TestReceiptNativeAndPersistedIdentity(t *testing.T) {
	for _, kind := range []string{"persisted", "claude", "persisted claude", "wrong parent", "no parent", "earlier prompt", "contradictory", "wrong source", "pasted", "queued", "structured conflict", "duplicate envelope", "unknown parent type"} {
		t.Run(kind, func(t *testing.T) {
			r, a := priorRunFixture(time.Now().UTC().Add(-3 * time.Hour))
			a[1].ID = "reply-uuid#3"
			claude := &proto.TurnDuration{Source: "claude_turn_duration", ParentUUID: "reply-uuid", DurationMS: 12}
			text := prompts.MessageSourceText("Check", a[0].Source)
			a[0].Source = nil
			a[0].Text = text
			want := false
			switch kind {
			case "persisted":
				want = true
			case "claude":
				a[0].Source = &proto.MessageSource{Kind: proto.SourcePatrol, ScheduleRunID: r.ID}
				a[0].Text = "Check"
				a[2].TurnDuration = claude
				want = true
			case "persisted claude":
				a[2].TurnDuration = claude
				want = true
			case "wrong parent":
				a[2].TurnDuration = claude
				claude.ParentUUID = "reply"
			case "no parent":
				a[2].TurnDuration = claude
				claude.ParentUUID = ""
			case "earlier prompt":
				a[2].TurnDuration = claude
				claude.ParentUUID = a[0].ID
			case "contradictory":
				a[2].TurnDuration = claude
				claude.UserItemID = "user-two"
			case "wrong source":
				a[0].Text = prompts.MessageSourceText("Check", &proto.MessageSource{Kind: proto.SourceConversation, ScheduleRunID: r.ID})
			case "pasted":
				a[0].ClientMsgID = "owner-message"
			case "queued":
				a[0].Queued = true
			case "structured conflict":
				a[0].Source = &proto.MessageSource{Kind: proto.SourcePatrol, ScheduleRunID: "another"}
			case "duplicate envelope":
				a[3].Text = text
				a[3].ClientMsgID = ""
			case "unknown parent type":
				a[2].TurnDuration = claude
				claude.Source = "unknown"
			}
			turn, current := receiptTurn(a, r)
			if (len(turn) > 0) != want || current {
				t.Fatalf("turn length %d, current %v", len(turn), current)
			}
		})
	}
}

func TestSuppressedLateFailureDoesNotSpendTheStreakNotice(t *testing.T) {
	ctx := t.Context()
	c, h, _ := newTransientHarness(t, "job", ctx)
	r, items := priorRunFixture(time.Now().UTC().Add(-3 * time.Hour))
	items[1].Text = "API Error: 503"
	h.setItems(items...)
	failure := func(id string) ScheduleRun {
		return ScheduleRun{ID: id, RefID: "job", Phase: assistantwire.ScheduleFailed, Status: RunFailed}
	}
	c.sched.Tasks = []Task{{ID: "job", Title: "Check", Repeat: RepeatInterval, EveryMinutes: 30, Enabled: true}}
	c.sched.Runs = []ScheduleRun{failure("older"), failure("previous"), r}
	c.ReconcileMachineRuns(ctx, "mac")
	if c.sched.Runs[2].Phase != assistantwire.ScheduleFailed || c.sched.Runs[2].StreakTold || len(h.pushList()) > 0 {
		t.Fatal("a quiet recovery claimed delivery")
	}
	raw, err := json.Marshal(c.sched.Runs)
	if err != nil {
		t.Fatal(err)
	}
	var restored []ScheduleRun
	if err = json.Unmarshal(raw, &restored); err != nil {
		t.Fatal(err)
	}
	if !restored[2].StreakDeferred {
		t.Fatal("quiet recovery lost the unsent alert on restart")
	}
	public := historyResponse(append([]ScheduleRun(nil), restored...))["runs"].([]ScheduleRun)
	if public[2].StreakDeferred {
		t.Fatal("exposed internal streak bookkeeping")
	}
	reset := &Schedule{Runs: append([]ScheduleRun(nil), restored...), Tasks: c.sched.Tasks}
	reset.Runs = append(reset.Runs, ScheduleRun{ID: "done", RefID: "job", Status: RunOK, Phase: assistantwire.ScheduleSucceeded}, failure("new failure"))
	if _, _, tell := StreakToldLocked(reset, len(reset.Runs)-1, false); tell {
		t.Fatal("a previous streak leaked through a successful run")
	}
	sc := &Schedule{Runs: append(restored, failure("next")), Tasks: c.sched.Tasks}
	if _, n, tell := StreakToldLocked(sc, 3, false); !tell || n != 4 {
		t.Fatalf("next alert tell=%v n=%d", tell, n)
	}
	sc.Runs = append(sc.Runs, failure("fifth"))
	if _, _, tell := StreakToldLocked(sc, 4, false); tell {
		t.Fatal("sent twice")
	}
}
