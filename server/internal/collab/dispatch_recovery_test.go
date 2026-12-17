package collab

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/collabwire"
)

type failedDispatch struct{ cause error }

func (f failedDispatch) DispatchTurn(context.Context, collabwire.TurnDispatchRequest) (collabwire.TurnDispatchOutput, error) {
	// Partial output accompanying an error is not a successful reply.
	return collabwire.TurnDispatchOutput{Text: "private partial output @verifier"}, f.cause
}

func TestExecutorDeliveryFailureDoesNotCompleteOrLeak(t *testing.T) {
	for _, tc := range []struct {
		err  error
		want collabwire.RunStopReason
	}{
		{errors.New("internal provider details"), collabwire.RunStopReasonDispatchFailed},
		{ErrDispatchDenied, collabwire.RunStopReasonDispatchDenied},
		{context.DeadlineExceeded, collabwire.RunStopReasonTimeoutGuardrail},
	} {
		t.Run(string(tc.want), func(t *testing.T) {
			ctx := t.Context()
			eng := NewEngine(NewMemoryStore())
			group := newRelayGroup(t, eng)
			x := startExecutor(t, eng, failedDispatch{tc.err})
			post, err := eng.PostMessage(ctx, collabwire.PostMessageRequest{GroupID: group, SenderID: "owner", Text: "@codex review", ClientID: "one"})
			if err != nil {
				t.Fatal(err)
			}
			x.Wait()
			run, err := eng.GetRun(ctx, post.Run.ID)
			if err != nil || run.Status != collabwire.GroupRunStatusStopped || run.StopReason != tc.want || run.ActiveTurn != nil {
				t.Fatalf("terminal outcome: %+v %v", run, err)
			}
			log, _, _, err := eng.ListGroupMessages(ctx, group, 0, 0, 20)
			if err != nil || len(log) != 2 || log[1].Kind != collabwire.GroupMessageKindSystem ||
				strings.Contains(log[1].Text, "private") || strings.Contains(log[1].Text, tc.err.Error()) {
				t.Fatalf("unsafe or missing receipt: %+v %v", log, err)
			}
		})
	}
}

func TestExecutorReplayWhileAwaitingOwnerAndAfterRestart(t *testing.T) {
	cell := &kvCell{}
	load := func() *Engine {
		st, err := NewKVStore(cell.load, cell.save)
		if err != nil {
			t.Fatal(err)
		}
		return NewEngine(st)
	}
	ctx := t.Context()
	eng := load()
	group := newRelayGroup(t, eng)
	f := newFakeTransport()
	f.block["codex"] = true
	x := startExecutor(t, eng, f)
	req := collabwire.PostMessageRequest{GroupID: group, SenderID: "owner", Text: "@codex check", ClientID: "stable"}
	post, err := eng.PostMessage(ctx, req)
	if err != nil {
		t.Fatal(err)
	}
	waitStarted(t, f, "codex")
	p := *post.Run.ActiveTurn
	// Run a duplicate event synchronously while the first transport is waiting.
	x.runTurn(group, p.RunID, p.TurnID)
	x.Close()
	if got := f.dispatched(); len(got) != 1 {
		t.Fatalf("dispatched %v", got)
	}
	eng = load()
	if err := eng.InterruptDeliveries(ctx); err != nil {
		t.Fatal(err)
	}
	eng = load()
	if err := eng.InterruptDeliveries(ctx); err != nil {
		t.Fatal(err)
	}
	x = startExecutor(t, eng, f)
	x.runTurn(group, p.RunID, p.TurnID)
	again, err := eng.PostMessage(ctx, req)
	if err != nil || !again.DedupeHit || again.Message.ID != post.Message.ID || again.Run != nil {
		t.Fatalf("replayed request: %+v %v", again, err)
	}
	if _, err := eng.SubmitTurn(ctx, collabwire.SubmitTurnRequest{Permit: p, Text: "late"}); !errors.Is(err, ErrStaleTurnPermit) {
		t.Fatalf("accepted stale reply: %v", err)
	}
	run, err := eng.GetRun(ctx, p.RunID)
	if err != nil || run.StopReason != collabwire.RunStopReasonDispatchInterrupted || run.ActiveTurn != nil {
		t.Fatalf("recovery: %+v %v", run, err)
	}
	log, _, _, err := eng.ListGroupMessages(ctx, group, 0, 0, 20)
	if err != nil || len(log) != 2 || len(f.dispatched()) != 1 {
		t.Fatalf("duplicate: %v %+v", err, log)
	}
	f.block["codex"] = false
	f.answers["codex"] = "new answer"
	req.ClientID = "explicit-retry"
	retry, err := eng.PostMessage(ctx, req)
	if err != nil || retry.Run == nil || retry.Run.ID == p.RunID {
		t.Fatalf("retry: %+v %v", retry, err)
	}
	x.Wait()
	if got := f.dispatched(); len(got) != 2 {
		t.Fatalf("retry dispatched %v", got)
	}
}

func TestTurnSaveFailureRollsBackReceiptAndHandoff(t *testing.T) {
	ctx := t.Context()
	cell := &kvCell{}
	st, err := NewKVStore(cell.load, cell.save)
	if err != nil {
		t.Fatal(err)
	}
	eng := NewEngine(st)
	group := newRelayGroup(t, eng)
	var issued int
	eng.SubscribeEvents(func(ev collabwire.CollabEvent) {
		if ev.Kind == collabwire.CollabEventKindTurnIssued {
			issued++
		}
	})
	req := collabwire.PostMessageRequest{GroupID: group, SenderID: "owner", Text: "@codex check", ClientID: "stable"}
	cell.fail = errors.New("storage unavailable")
	if _, err := eng.PostMessage(ctx, req); err == nil || issued != 0 {
		t.Fatalf("uncommitted owner message: %v / %d", err, issued)
	}
	cell.fail = nil
	post, err := eng.PostMessage(ctx, req)
	if err != nil || post.Run == nil || issued != 1 {
		t.Fatalf("retry: %+v %v", post, err)
	}
	reply := collabwire.SubmitTurnRequest{Permit: *post.Run.ActiveTurn, Text: "@verifier check", ClientID: "answer"}
	cell.fail = errors.New("storage unavailable")
	if _, err := eng.SubmitTurn(ctx, reply); err == nil || issued != 1 {
		t.Fatalf("uncommitted handoff: %v / %d", err, issued)
	}
	cell.fail = nil
	if result, err := eng.SubmitTurn(ctx, reply); err != nil || result.DedupeHit || issued != 2 {
		t.Fatalf("retry: %+v %v", result, err)
	}
	if result, err := eng.SubmitTurn(ctx, reply); err != nil || !result.DedupeHit || issued != 2 {
		t.Fatalf("duplicate: %+v %v", result, err)
	}
}

func TestRoundtableExplicitOrderNeverBroadensToUninvitedSpeakers(t *testing.T) {
	ctx := t.Context()
	eng := NewEngine(NewMemoryStore())
	group := newRelayGroup(t, eng)
	for _, id := range []collabwire.ParticipantID{"pal", "owner", "missing", "verifier"} {
		_, err := eng.StartRoundtable(ctx, collabwire.StartRoundtableRequest{
			GroupID: group, AutoConfirm: true, InitiatedByID: "owner", Topic: "Review",
			Policy: collabwire.RunPolicy{ChairID: "verifier", ParticipantOrder: []collabwire.ParticipantID{id}},
		})
		if !errors.Is(err, ErrInvalidPolicy) {
			t.Fatalf("order %s: %v", id, err)
		}
	}
	if runs, err := eng.ListRuns(ctx, group); err != nil || len(runs) != 0 {
		t.Fatalf("invalid invitations created runs: %+v %v", runs, err)
	}
}
