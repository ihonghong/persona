//go:build !assistant_shard || assistant_models

package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistant/convswitch"
	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// The usage-limit fallback (#14435, limit_fallback.go) on the conversation-switch rig: real Postgres, the logical
// segment switch, and a fake node that prepares a target and takes sends.

// limitRow updates machine "server"'s row id as the node would list it.
func limitRow(r *conversationSwitchTestRig, id string, change func(*proto.Session)) {
	r.f.mu.Lock()
	defer r.f.mu.Unlock()
	rows := r.f.sessions["server"]
	for i := range rows {
		if rows[i].SessionID == id {
			change(&rows[i])
			return
		}
	}
	row := proto.Session{SessionID: id, MachineID: "server", Assistant: true, Rev: 100}
	change(&row)
	r.f.sessions["server"] = append(rows, row)
	r.f.known[id] = true
}

func usageLimitTurn(reset time.Time) func(*proto.Session) {
	return func(row *proto.Session) {
		row.MachineID, row.Assistant, row.Agent, row.Launcher, row.Effort = "server", true, "claude", "sub", "high"
		row.Model, row.RequestedModel = "transcript-model", ptr("old-model")
		row.Status, row.State = proto.StatusIdle, proto.StateIdle
		row.TurnError, row.TurnErrorKind, row.TurnErrorResetsAt = "You've hit your usage limit", proto.TurnErrorUsageLimit, &reset
	}
}

func gatewayFailureTurn(at time.Time, text string) func(*proto.Session) {
	return func(row *proto.Session) {
		row.Assistant, row.Agent, row.Launcher = true, "claude", "sub"
		row.Status, row.State = proto.StatusDone, proto.StateUnread
		row.UpdatedAt, row.TurnError, row.LastText = at, text, text
	}
}

// limitSends records the sends that reached a node, by physical session.
type limitSends struct {
	mu   sync.Mutex
	sent []map[string]any
}

func (l *limitSends) to(id string) []map[string]any {
	l.mu.Lock()
	defer l.mu.Unlock()
	var out []map[string]any
	for _, p := range l.sent {
		if p["session_id"] == id {
			out = append(out, p)
		}
	}
	return out
}

func newLimitFallbackRig(t *testing.T) (*conversationSwitchTestRig, *limitSends) {
	t.Helper()
	r := newConversationSwitchTestRig(t)
	sends := &limitSends{}
	r.f.answerNode(DeviceSessionSend, func(_ string, raw json.RawMessage) (any, error) {
		var p map[string]any
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, err
		}
		sends.mu.Lock()
		sends.sent = append(sends.sent, p)
		sends.mu.Unlock()
		return map[string]any{"ok": true, "session_id": p["session_id"]}, nil
	})
	setSettings(t, r.s, func(cfg *Settings) { cfg.LimitFallbacks = []string{"sub", "backup"} })
	return r, sends
}

func limitFallbackState(t *testing.T, s *Service) convswitch.ConversationSwitchState {
	t.Helper()
	state, _, err := s.convswitch().Load(context.Background())
	mustDo(t, err)
	return state
}

func setLimitHealth(s *Service, launcher string, reset time.Time) {
	s.models().HealthState().Mu.Lock()
	defer s.models().HealthState().Mu.Unlock()
	s.models().HealthLoadLocked(context.Background())
	s.models().HealthState().Recs[models.HealthKey("server", launcher)] = &models.LauncherHealth{Machine: "server", Launcher: launcher, State: models.HealthFailing,
		Kind: models.ErrKindUsageLimit, ResetsAt: &reset, CheckedAt: time.Now()}
}

func clearLimitHealth(s *Service, launcher string) {
	s.models().HealthState().Mu.Lock()
	defer s.models().HealthState().Mu.Unlock()
	delete(s.models().HealthState().Recs, models.HealthKey("server", launcher))
}

// runDueLimitRestore moves the restore time into the past and runs one switch pass.
func runDueLimitRestore(t *testing.T, s *Service, id string) (fallbacks, restores []convswitch.ConversationSwitchBatch) {
	t.Helper()
	state := limitFallbackState(t, s)
	for i := range state.Batches {
		if state.Batches[i].ID == id {
			state.Batches[i].Fallback.RestoreAt = time.Now().Add(-time.Minute)
		}
	}
	mustDo(t, s.store().PutSetting(t.Context(), convswitch.SwitchesKey, state))
	conversationSwitchTestStatus(t, s, id)
	return limitFallbackBatches(limitFallbackState(t, s))
}

// limitFallbackBatches are the fallback batches, and the restores, in state.
func limitFallbackBatches(state convswitch.ConversationSwitchState) (fallbacks, restores []convswitch.ConversationSwitchBatch) {
	for _, b := range state.Batches {
		switch {
		case b.Fallback != nil:
			fallbacks = append(fallbacks, b)
		case b.RestoreOf != "":
			restores = append(restores, b)
		}
	}
	return fallbacks, restores
}

func TestLimitFallbackMovesMainToABackupAndBack(t *testing.T) {
	r, sends := newLimitFallbackRig(t)
	ctx := context.Background()
	reset := time.Now().Add(2 * time.Hour)
	limitRow(r, "main-chat", usageLimitTurn(reset))

	r.s.limitFallbackTurnSettled(ctx, "server", "main-chat")
	fallbacks, _ := limitFallbackBatches(limitFallbackState(t, r.s))
	if len(fallbacks) != 1 {
		t.Fatalf("fallback batches: %+v", fallbacks)
	}
	forward := fallbacks[0]
	item := forward.Items[0]
	// "sub" is the launcher it is on: the next one listed is the backup.
	if !forward.FirstTurn || item.Target.Launcher != "backup" || item.Target.Model != "" || item.Before.Launcher != "sub" || item.Before.Model != "old-model" ||
		item.Outcome != convswitch.Switching || !forward.Fallback.Continued || forward.Fallback.ContinueID != "limit-fallback:"+forward.ID {
		t.Fatalf("forward batch: %+v fallback %+v", forward, forward.Fallback)
	}
	if !forward.Fallback.ResetsAt.Equal(reset.UTC()) || forward.Fallback.RestoreAt.Before(reset) {
		t.Fatalf("restore time: %+v", forward.Fallback)
	}
	// The continuation waits in the switch's queue: nothing reached a node before the backup was ready.
	if pending, err := r.d.ConversationInputPending(ctx, "server", "main-chat"); err != nil || !pending {
		t.Fatalf("continuation not queued behind the switch: %v %v", pending, err)
	}
	if got := sends.to("main-chat"); len(got) != 0 {
		t.Fatalf("continuation reached the stopped launcher: %+v", got)
	}

	conversationSwitchTestDrive(t, r.s, forward.ID, map[string]string{"main-chat": convswitch.Switched})
	first := sends.to("prepared-chat-1")
	if len(first) != 1 {
		t.Fatalf("backup's first input: %+v", first)
	}
	text := fmt.Sprint(first[0]["text"])
	if first[0]["client_msg_id"] != forward.Fallback.ContinueID || !strings.Contains(text, "<persona-context") || !strings.Contains(text, "<persona-limit-fallback />") {
		t.Fatalf("the continuation did not carry the switch's summary and its marker: %+v", first[0])
	}
	if in := prompts.ParseInjected(text); in == nil || in.State != "limit_fallback" {
		t.Fatalf("continuation not recognized as Persona's: %+v", in)
	}
	c, err := r.d.LogicalConversation(ctx, "server", "main-chat")
	mustDo(t, err)
	if a, ok := c.Active(); !ok || a.Launcher != "backup" || c.Switch != nil {
		t.Fatalf("not on the backup: %+v", c)
	}

	// Another limit while it is on the backup waits as before: one level only, no second batch.
	limitRow(r, "main-chat", usageLimitTurn(time.Now().Add(3*time.Hour)))
	r.s.limitFallbackTurnSettled(ctx, "server", "main-chat")
	if fallbacks, _ := limitFallbackBatches(limitFallbackState(t, r.s)); len(fallbacks) != 1 {
		t.Fatalf("a second fallback opened while on the backup: %+v", fallbacks)
	}

	// The reset came: the restore batch is made on a pass, and starts on a later one.
	fallbacks, restores := runDueLimitRestore(t, r.s, forward.ID)
	if len(restores) != 1 || restores[0].RestoreOf != forward.ID || !restores[0].FirstTurn || !fallbacks[0].Fallback.Done || fallbacks[0].Fallback.RestoreBatch != restores[0].ID {
		t.Fatalf("restore: fallbacks %+v restores %+v", fallbacks, restores)
	}
	back := restores[0]
	if back.Items[0].Target.Launcher != "sub" || back.Items[0].Target.Model != "old-model" || back.Items[0].Target.Effort != "high" {
		t.Fatalf("restore target: %+v", back.Items[0])
	}
	// Activated with no input, it is not accepted idle: the summary of the backup's work waits for the next input.
	waitFor(t, "the restore to activate", func() bool {
		r.s.logicalSweep(ctx)
		conversationSwitchTestStatus(t, r.s, back.ID)
		op, err := r.d.ConversationSwitch(ctx, "server", "main-chat", back.Items[0].OperationID)
		return err == nil && op != nil && op.Phase == "active"
	})
	for range 3 {
		r.s.logicalSweep(ctx)
		if got := conversationSwitchTestItemFor(t, conversationSwitchTestStatus(t, r.s, back.ID), "main-chat").Outcome; got != convswitch.Switching {
			t.Fatalf("restore accepted without its first input: %s", got)
		}
	}
	if got := sends.to("prepared-chat-2"); len(got) != 0 {
		t.Fatalf("the restore sent something by itself: %+v", got)
	}

	if err := r.s.call(ctx, "server", DeviceSessionSend, map[string]any{"session_id": "main-chat", "text": "the owner's next message", "client_msg_id": "owner-1"}, nil); err != nil {
		t.Fatal(err)
	}
	conversationSwitchTestDrive(t, r.s, back.ID, map[string]string{"main-chat": convswitch.Switched})
	next := sends.to("prepared-chat-2")
	if len(next) != 1 || next[0]["client_msg_id"] != "owner-1" || !strings.Contains(fmt.Sprint(next[0]["text"]), "<persona-context") || !strings.Contains(fmt.Sprint(next[0]["text"]), "the owner's next message") {
		t.Fatalf("the owner's next message did not carry the summary back: %+v", next)
	}
	c, err = r.d.LogicalConversation(ctx, "server", "main-chat")
	mustDo(t, err)
	if a, ok := c.Active(); !ok || a.Launcher != "sub" || a.Model != "old-model" || c.Switch != nil {
		t.Fatalf("not back on its launcher: %+v", c)
	}
	if !r.s.convswitch().BookIdle() {
		t.Fatal("switch book not idle after the restore")
	}

	resetAgain := time.Now().Add(2 * time.Hour)
	limitRow(r, "main-chat", usageLimitTurn(resetAgain))
	r.s.limitFallbackTurnSettled(ctx, "server", "main-chat")
	fallbacks, _ = limitFallbackBatches(limitFallbackState(t, r.s))
	if len(fallbacks) != 2 {
		t.Fatalf("did not fall back again after the accepted return: %+v", fallbacks)
	}
	repeat := fallbacks[1]
	if repeat.Fallback.ReturnRepeats != 1 || !repeat.Fallback.RestoreAt.Equal(resetAgain.Add(time.Hour)) {
		t.Fatalf("a quick repeated limit should defer the return an hour past reset: %+v", repeat.Fallback)
	}

	conversationSwitchTestDrive(t, r.s, repeat.ID, map[string]string{"main-chat": convswitch.Switched})
	laterReset := time.Now().Add(3 * time.Hour)
	setLimitHealth(r.s, "sub", laterReset)
	fallbacks, restores = runDueLimitRestore(t, r.s, repeat.ID)
	if len(restores) != 1 || !fallbacks[1].Fallback.RestoreAt.Equal(laterReset.Add(time.Hour)) {
		t.Fatalf("a later reset should retain the cooldown: %+v, restores=%d", fallbacks[1].Fallback, len(restores))
	}
}

func TestGatewayFallbackContinuesOnBackup(t *testing.T) {
	for _, tc := range []struct {
		name, errText string
		unusable      bool
	}{
		{name: "retry budget exhausted", errText: "Request timed out"},
		{name: "launcher becomes unusable before wake", errText: "upstream request failed", unusable: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r, sends := newLimitFallbackRig(t)
			ctx := context.Background()
			const id = "main-chat"
			key := [2]string{"server", id}
			r.f.setHello(func(h *Hello) { h.Agents.Triage.MaxRetries = 1 })
			setSettings(t, r.s, func(cfg *Settings) { cfg.LimitFallbacks = []string{"sub", "unusable", "backup"} })
			setGatewayHealth(r.s, "server", "unusable")
			at := time.Now().Add(-time.Minute)
			limitRow(r, id, gatewayFailureTurn(at, tc.errText))
			r.s.workTurnSettled(ctx, "server", id)
			pending, ok := r.s.workEntry(key)
			if !ok || pending.WakeAt == nil {
				t.Fatalf("first failure should schedule a retry: %+v", pending)
			}
			if fallbacks, _ := limitFallbackBatches(limitFallbackState(t, r.s)); len(fallbacks) != 0 {
				t.Fatalf("first failure switched launchers before trying again: %+v", fallbacks)
			}
			if tc.unusable {
				setGatewayHealth(r.s, "server", "sub")
			}
			r.s.workTick(ctx, *pending.WakeAt)
			if !tc.unusable {
				if got := r.f.sentToAgents(); len(got) != 1 {
					t.Fatalf("first retry did not reach original launcher: %v", got)
				}
				r.s.workStarted(ctx, "server", id, time.Now())
				limitRow(r, id, func(row *proto.Session) { row.UpdatedAt = at.Add(30 * time.Second) })
				r.s.workTurnSettled(ctx, "server", id)
			}
			stopped, ok := r.s.workEntry(key)
			if !ok || stopped.WakeAt != nil || !stopped.Work.WakeAt.IsZero() {
				t.Fatalf("fallback left an automatic retry pending: %+v", stopped)
			}
			fallbacks, _ := limitFallbackBatches(limitFallbackState(t, r.s))
			if len(fallbacks) != 1 || !fallbacks[0].FirstTurn || fallbacks[0].Items[0].Target.Launcher != "backup" {
				t.Fatalf("expected one FirstTurn switch to backup: %+v", fallbacks)
			}
			forward := fallbacks[0]
			if !forward.Fallback.ResetsAt.IsZero() || !forward.Fallback.RestoreAt.Equal(forward.CreatedAt.Add(convswitch.LimitFallbackRecheck)) {
				t.Fatalf("gateway fallback needs a recheck time without a quota reset: %+v", forward.Fallback)
			}
			conversationSwitchTestDrive(t, r.s, forward.ID, map[string]string{id: convswitch.Switched})
			first := sends.to("prepared-chat-1")
			if len(first) != 1 || first[0]["client_msg_id"] != forward.Fallback.ContinueID || !strings.Contains(fmt.Sprint(first[0]["text"]), "<persona-context") {
				t.Fatalf("backup did not get exactly one continuation with the summary: %+v", first)
			}
			requireAutoContinueSource(t, first[0])
			r.s.workTick(ctx, time.Now().Add(time.Hour))
			wantRetries := 1
			if tc.unusable {
				wantRetries = 0
			}
			if len(sends.to(id)) != 0 || len(r.f.sentToAgents()) != wantRetries {
				t.Fatalf("automatic retries continued on the original launcher: %v %v", sends.to(id), r.f.sentToAgents())
			}
			setGatewayHealth(r.s, "server", "sub")
			checkedAt := time.Now()
			fallbacks, restores := runDueLimitRestore(t, r.s, forward.ID)
			if len(restores) != 0 || fallbacks[0].Fallback.RestoreAt.Before(checkedAt.Add(convswitch.LimitFallbackRecheck)) {
				t.Fatalf("return was not postponed while the original launcher was unusable: %+v, restores=%+v", fallbacks, restores)
			}
		})
	}
}

func TestLimitFallbackQueuedRevalidation(t *testing.T) {
	for _, change := range []string{"working", "starting", "meeting", "resume", "lost scope", "expired", "expired while busy",
		"reset replaced", "revoked", "unhealthy", "new model", "gateway resumed", "new gateway turn", "new model-route turn"} {
		t.Run(change, func(t *testing.T) {
			r, sends := newLimitFallbackRig(t)
			ctx, at := t.Context(), time.Now().Add(-time.Minute)
			const id = "main-chat"
			turn, settle := usageLimitTurn(time.Now().Add(2*time.Hour)), r.s.limitFallbackTurnSettled
			switch change {
			case "gateway resumed", "new gateway turn":
				turn, settle = gatewayFailureTurn(at, "Request timed out"), r.s.workTurnSettled
				setGatewayHealth(r.s, "server", "sub")
			case "new model-route turn":
				turn = gatewayFailureTurn(at, unknownModelError)
			}
			target, level := "prepared-chat-1", proto.SwitchHandoff
			limitRow(r, id, turn)
			if change == "resume" {
				target, level = id, proto.SwitchResume
				launchers := []proto.Launcher{{Name: "codex", Agent: "codex", Source: "builtin", Assistant: true}, {Name: "backup", Agent: "codex", Source: "path", Assistant: true}}
				putRcLaunchers(t, r.s, map[string][]proto.Launcher{"server": launchers})
				setSettings(t, r.s, func(v *Settings) { v.LimitFallbacks = []string{"backup"} })
				limitRow(r, id, func(row *proto.Session) {
					r.f.launcherList = launchers
					row.Agent, row.Launcher, row.Model, row.RequestedModel = "codex", "codex", "gpt", nil
				})
			}
			limitRow(r, id, func(row *proto.Session) { row.Background = []proto.BackgroundTask{{ID: "shell-1", Kind: "shell"}} })
			settle(ctx, "server", id)
			state := limitFallbackState(t, r.s)
			if len(state.Batches) != 1 || state.Batches[0].Items[0].Outcome != convswitch.Queued || state.Batches[0].Fallback.Continued {
				t.Fatalf("expected a queued fallback: %+v", state)
			}
			b := state.Batches[0]
			switch change {
			case "meeting":
				needsRecordingModule(t)
				_, err := r.s.meetingTurnSent("server", id, "meeting", true)
				mustDo(t, err)
				r.s.meetingTurnStarted("server", id, true)
			case "expired", "expired while busy":
				b.Fallback.ResetsAt = at
				mustDo(t, r.d.PutSetting(ctx, convswitch.SwitchesKey, state))
			case "revoked":
				setSettings(t, r.s, func(v *Settings) { v.LimitFallbacks = []string{"third"} })
			case "unhealthy":
				setLimitHealth(r.s, "backup", time.Now().Add(time.Hour))
			}
			limitRow(r, id, func(row *proto.Session) {
				if change != "expired while busy" {
					row.Background = nil
				}
				switch change {
				case "working", "resume", "gateway resumed":
					row.Status, row.State = proto.StatusWorking, proto.StateWorking
				case "starting":
					row.Starting = true
				case "lost scope":
					row.Space, row.Status = "shared", proto.StatusWorking
				case "expired":
					row.TurnErrorResetsAt = &at
				case "reset replaced":
					row.TurnErrorResetsAt = ptr(time.Now().Add(time.Hour))
				case "new model":
					row.RequestedModel = nil
				case "new gateway turn", "new model-route turn":
					row.UpdatedAt, row.TurnError, row.LastText = at.Add(time.Second), "", "Finished"
				}
			})
			item := conversationSwitchTestItemFor(t, conversationSwitchTestStatus(t, r.s, b.ID), id)
			switch change {
			case "working", "starting", "meeting", "resume":
				if item.Outcome != convswitch.Queued || item.OperationID != b.Items[0].OperationID ||
					len(conversationSwitchTestPreparations(r)) != 0 || len(sends.to(target)) != 0 {
					t.Fatalf("busy fallback did not keep its queued operation: %+v", item)
				}
				limitRow(r, id, func(row *proto.Session) {
					row.Starting, row.Status, row.State = false, proto.StatusIdle, proto.StateIdle
				})
				r.s.meetingTurnUserSpoke("server", id)
				final := conversationSwitchTestDrive(t, r.s, b.ID, map[string]string{id: convswitch.Switched})
				if got := sends.to(target); final.Items[0].Level != level || len(got) != 1 || got[0]["client_msg_id"] != b.Fallback.ContinueID {
					t.Fatalf("wanted one %s continuation, got %s: %+v", level, final.Items[0].Level, got)
				}
				return
			}
			if item.Outcome != convswitch.Refused || change == "expired" && !strings.Contains(item.Reason, "usage limit reset") {
				t.Fatalf("stale switch: %+v", item)
			}
			op, err := r.d.ConversationSwitch(ctx, "server", id, item.OperationID)
			fb := limitFallbackState(t, r.s).Batches[0].Fallback
			if err != nil || op != nil || !fb.Done || fb.ContinueTries != 0 || len(sends.to(id)) != 0 || len(conversationSwitchTestPreparations(r)) != 0 {
				t.Fatalf("stale fallback acted: op=%+v err=%v fallback=%+v", op, err, fb)
			}
		})
	}
}

func TestLimitFallbackContinuationBudget(t *testing.T) {
	r, sends := newLimitFallbackRig(t)
	fb := &convswitch.ConversationSwitchFallback{ContinueID: "fixed", FailedTurnAt: time.Now()}
	b := convswitch.ConversationSwitchBatch{Fallback: fb, Items: []convswitch.ConversationSwitchItem{{Machine: "server", ConversationID: "main-chat", Outcome: convswitch.Switched, Level: models.SwitchLive}}}
	send := func(err error, tries int, done bool) {
		t.Helper()
		r.f.beforeNodeCall(DeviceSessionSend, func(_ context.Context, call DeviceCall) error {
			if !strings.Contains(string(call.Params), `"client_msg_id":"fixed"`) {
				t.Error("continuation changed identity")
			}
			return err
		})
		r.s.limitFallbackContinue(t.Context(), &b)
		if fb.Continued != done || fb.ContinueTries != tries {
			t.Fatalf("after %v: %+v", err, fb)
		}
	}
	for i := 1; i <= 5; i++ {
		send(rpc.NotSent(context.DeadlineExceeded), i, i == 5)
	}
	for _, err := range []error{context.DeadlineExceeded, &rpc.Error{Data: json.RawMessage(`{"delivered":"yes"}`)}, nil} {
		fb.ContinueTries, fb.Continued = 1, false
		send(err, 1, true)
	}
	if len(sends.to("main-chat")) != 1 {
		t.Fatal("missing successful continuation")
	}
}

func TestLimitFallbackOwnerInputWins(t *testing.T) {
	r, sends := newLimitFallbackRig(t)
	const id = "main-chat"
	ctx := t.Context()
	limitRow(r, id, usageLimitTurn(time.Now().Add(time.Hour)))
	limitRow(r, id, func(row *proto.Session) { row.Background = []proto.BackgroundTask{{ID: "work", Kind: "shell"}} })
	r.s.limitFallbackTurnSettled(ctx, "server", id)
	state := limitFallbackState(t, r.s)
	b := &state.Batches[0]
	limitRow(r, id, func(row *proto.Session) { row.Background = nil })
	// Start the durable operation, then let the owner speak before policy settlement.
	if !r.s.convswitch().RunSwitchItem(ctx, &state, b, &b.Items[0]) || b.Items[0].Outcome != convswitch.Switching {
		t.Fatalf("switch did not start: %+v", b)
	}
	_, handled, err := r.s.logicalCall(ctx, "server", DeviceSessionSend, json.RawMessage(`{"session_id":"main-chat","text":"resume here","client_msg_id":"owner"}`))
	if !handled || err != nil {
		t.Fatal(handled, err)
	}
	conversationSwitchTestDrive(t, r.s, b.ID, map[string]string{id: convswitch.Switched})
	if got := sends.to("prepared-chat-1"); len(got) != 1 || got[0]["client_msg_id"] != "owner" || !strings.Contains(fmt.Sprint(got[0]["text"]), "<persona-context") {
		t.Fatalf("expected only the owner's first input with the handoff, got %d sends", len(got))
	}
}

type limitFallbackAcceptedStore struct {
	logicalSwitchStore
	operation *db.ConversationSwitch
}

func (s limitFallbackAcceptedStore) ConversationSwitch(context.Context, string, string, string) (*db.ConversationSwitch, error) {
	return s.operation, nil
}

func TestLimitFallbackReturnCooldown(t *testing.T) {
	ctx := context.Background()
	accepted := time.Date(2026, time.January, 1, 10, 0, 0, 0, time.UTC)
	current := models.ConversationExecution{Machine: "server", Launcher: "sub"}
	restored := convswitch.ConversationSwitchItem{
		Machine: "server", ConversationID: "main-chat", ExpectedEpoch: 5,
		Target: current, OperationID: "return-operation", Outcome: convswitch.Switched,
	}
	next := convswitch.ConversationSwitchItem{Machine: "server", ConversationID: "main-chat", ExpectedEpoch: 6, Before: current}
	for _, tc := range []struct {
		name    string
		prior   int
		elapsed time.Duration
		change  func(*convswitch.ConversationSwitchItem, *convswitch.ConversationSwitchBatch, *db.ConversationSwitch)
		want    int
		wait    time.Duration
	}{
		{name: "first repeat", elapsed: 3 * time.Minute, want: 1, wait: time.Hour},
		{name: "second repeat after a restart", prior: 1, elapsed: time.Minute, want: 2, wait: 2 * time.Hour},
		{name: "third repeat", prior: 2, elapsed: time.Minute, want: 3, wait: 4 * time.Hour},
		{name: "six hour ceiling", prior: 4, elapsed: time.Minute, want: 4, wait: 6 * time.Hour},
		{name: "hour on original launcher resets count", prior: 3, elapsed: time.Hour},
		{name: "clock before the operation", prior: 3, elapsed: -time.Minute},
		{name: "new owner choice retired that activation", prior: 1, elapsed: time.Minute, change: func(next *convswitch.ConversationSwitchItem, _ *convswitch.ConversationSwitchBatch, _ *db.ConversationSwitch) {
			next.ExpectedEpoch++
		}},
		{name: "other launcher", prior: 1, elapsed: time.Minute, change: func(next *convswitch.ConversationSwitchItem, _ *convswitch.ConversationSwitchBatch, _ *db.ConversationSwitch) {
			next.Before.Launcher = "another"
		}},
		{name: "manual restore", prior: 1, elapsed: time.Minute, change: func(_ *convswitch.ConversationSwitchItem, restore *convswitch.ConversationSwitchBatch, _ *db.ConversationSwitch) {
			restore.FirstTurn = false
		}},
		{name: "without first delivery", prior: 1, elapsed: time.Minute, change: func(_ *convswitch.ConversationSwitchItem, _ *convswitch.ConversationSwitchBatch, op *db.ConversationSwitch) {
			op.Phase = "active"
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fallback := convswitch.ConversationSwitchBatch{ID: "fallback", Fallback: &convswitch.ConversationSwitchFallback{
				Done: true, RestoreBatch: "restore", ReturnRepeats: tc.prior,
			}}
			restore := convswitch.ConversationSwitchBatch{ID: "restore", RestoreOf: fallback.ID, FirstTurn: true,
				CreatedAt: accepted.Add(-90 * time.Minute), Items: []convswitch.ConversationSwitchItem{restored}}
			item, operation := next, db.ConversationSwitch{Phase: "accepted", UpdatedAt: accepted}
			if tc.change != nil {
				tc.change(&item, &restore, &operation)
			}
			// Reload the same JSON the manager keeps in its settings through a restart.
			raw, err := json.Marshal(convswitch.ConversationSwitchState{Batches: []convswitch.ConversationSwitchBatch{fallback, restore}})
			mustDo(t, err)
			var state convswitch.ConversationSwitchState
			mustDo(t, json.Unmarshal(raw, &state))
			now := accepted.Add(tc.elapsed)
			got := limitFallbackReturnRepeats(ctx, limitFallbackAcceptedStore{operation: &operation}, state, item, now)
			if got != tc.want {
				t.Fatalf("repeats = %d, want %d", got, tc.want)
			}
			reset := now.Add(time.Hour)
			wait := limitFallbackReturnAt(reset, now, got).Sub(reset)
			if tc.wait != 0 && wait != tc.wait {
				t.Fatalf("wait = %v, want %v", wait, tc.wait)
			}
			if tc.wait == 0 && (wait < limitContinueAfter || wait >= limitContinueAfter+limitContinueSpread) {
				t.Fatalf("ordinary return wait = %v", wait)
			}
		})
	}
}

func TestLimitFallbackLeavesWhatItShould(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct {
		name string
		id   string
		set  func(*conversationSwitchTestRig)
		row  func(*proto.Session)
	}{
		{name: "off", id: "main-chat", set: func(r *conversationSwitchTestRig) {
			setSettings(t, r.s, func(cfg *Settings) { cfg.LimitFallbacks = nil })
		}},
		{name: "resets soon", id: "main-chat", row: usageLimitTurn(time.Now().Add(5 * time.Minute))},
		{name: "no reset known", id: "main-chat", row: func(row *proto.Session) { row.TurnErrorResetsAt, row.TurnError = nil, "usage limit" }},
		{name: "another error", id: "main-chat", row: func(row *proto.Session) { row.TurnErrorKind = proto.TurnErrorTransient }},
		{name: "coding agent", id: "coding-agent", row: func(row *proto.Session) { row.PaneID = "pane-1" }},
		{name: "side chat a schedule started", id: "side-chat", set: func(r *conversationSwitchTestRig) {
			now := time.Now()
			r.s.availability().AvailInput("server", "side-chat", proto.SourceScheduledTask, now)
			r.s.availability().AvailTurnStarted("server", "side-chat", true, now)
			r.s.availability().AvailTurnEnded(ctx, "server", "side-chat", now)
		}},
		{name: "no backup but its own", id: "main-chat", set: func(r *conversationSwitchTestRig) {
			setSettings(t, r.s, func(cfg *Settings) { cfg.LimitFallbacks = []string{"sub"} })
		}},
		{name: "its backup is limited too", id: "main-chat", set: func(r *conversationSwitchTestRig) {
			setLimitHealth(r.s, "backup", time.Now().Add(3*time.Hour))
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r, sends := newLimitFallbackRig(t)
			limitRow(r, tc.id, usageLimitTurn(time.Now().Add(2*time.Hour)))
			limitRow(r, tc.id, func(row *proto.Session) { row.Archived = false })
			if tc.row != nil {
				limitRow(r, tc.id, tc.row)
			}
			if tc.set != nil {
				tc.set(r)
			}
			r.s.limitFallbackTurnSettled(ctx, "server", tc.id)
			if fallbacks, _ := limitFallbackBatches(limitFallbackState(t, r.s)); len(fallbacks) != 0 {
				t.Fatalf("fell back: %+v", fallbacks)
			}
			if c, err := r.d.LogicalConversation(ctx, "server", tc.id); err != nil || c != nil {
				t.Fatalf("a switch started: %+v %v", c, err)
			}
			if got := sends.to(tc.id); len(got) != 0 {
				t.Fatalf("sent: %+v", got)
			}
		})
	}
}

// A backup launcher health shows limited is passed over for the next one; the restore waits while the original
// launcher still shows a later reset, and leaves a conversation alone that someone changed meanwhile.
func TestLimitFallbackSkipsALimitedBackupAndKeepsALaterChoice(t *testing.T) {
	r, sends := newLimitFallbackRig(t)
	ctx := context.Background()
	setSettings(t, r.s, func(cfg *Settings) { cfg.LimitFallbacks = []string{"limited", "backup"} })
	setLimitHealth(r.s, "limited", time.Now().Add(3*time.Hour))
	limitRow(r, "main-chat", usageLimitTurn(time.Now().Add(2*time.Hour)))

	r.s.limitFallbackTurnSettled(ctx, "server", "main-chat")
	fallbacks, _ := limitFallbackBatches(limitFallbackState(t, r.s))
	if len(fallbacks) != 1 || fallbacks[0].Items[0].Target.Launcher != "backup" {
		t.Fatalf("the limited backup was not passed over: %+v", fallbacks)
	}
	forward := fallbacks[0]
	conversationSwitchTestDrive(t, r.s, forward.ID, map[string]string{"main-chat": convswitch.Switched})
	if got := sends.to("prepared-chat-1"); len(got) != 1 {
		t.Fatalf("backup's first input: %+v", got)
	}

	// Its time came, but the original launcher still shows a limit resetting later: the restore waits for that one.
	subReset := time.Now().Add(time.Hour)
	setLimitHealth(r.s, "sub", subReset)
	fallbacks, restores := runDueLimitRestore(t, r.s, forward.ID)
	if len(restores) != 0 || fallbacks[0].Fallback.Done || fallbacks[0].Fallback.RestoreAt.Before(subReset) {
		t.Fatalf("restored while its launcher was still limited: %+v %+v", fallbacks[0].Fallback, restores)
	}

	// That limit is over too, but the conversation got a model of its own meanwhile: that choice stands.
	clearLimitHealth(r.s, "sub")
	waitFor(t, "the conversation's own pick", func() bool {
		c, err := r.d.LogicalConversation(ctx, "server", "main-chat")
		mustDo(t, err)
		err = r.d.SetConversationPick(ctx, "server", "main-chat", c.Epoch, db.ConversationPick{Launcher: "backup", Model: "picked-model"})
		if errors.Is(err, db.ErrConversationSwitchBusy) {
			return false // NOWAIT can overlap a sweep
		}
		mustDo(t, err)
		return true
	})
	fallbacks, restores = runDueLimitRestore(t, r.s, forward.ID)
	if len(restores) != 0 || !fallbacks[0].Fallback.Done {
		t.Fatalf("restore over a later choice: %+v %+v", fallbacks[0].Fallback, restores)
	}
	c, err := r.d.LogicalConversation(ctx, "server", "main-chat")
	mustDo(t, err)
	if a, ok := c.Active(); !ok || a.Launcher != "backup" || a.Model != "picked-model" {
		t.Fatalf("the later choice was overwritten: %+v", c)
	}
}

// A restore is durable before its first live target check. A brief disconnect there can also
// hide the cached session on later passes. Reconnect must revalidate the same operation.
func TestLimitFallbackRestoreReconnect(t *testing.T) {
	for _, after := range []string{"recover", "owner pick", "unregistered launcher"} {
		t.Run(after, func(t *testing.T) {
			ctx := context.Background()
			r, _ := newLimitFallbackRig(t)
			const id = "main-chat"
			limitRow(r, id, usageLimitTurn(time.Now().Add(2*time.Hour)))
			r.s.limitFallbackTurnSettled(ctx, "server", id)
			fallbacks, _ := limitFallbackBatches(limitFallbackState(t, r.s))
			if len(fallbacks) != 1 {
				t.Fatalf("fallbacks: %+v", fallbacks)
			}
			forward := fallbacks[0]
			conversationSwitchTestDrive(t, r.s, forward.ID, map[string]string{id: convswitch.Switched})
			noSession := func(string, json.RawMessage) (any, error) { return map[string]bool{"ok": false}, nil }
			if after == "recover" {
				// A reset can also arrive while the node is already offline and its cached row is missing.
				r.f.mu.Lock()
				r.f.down = map[string]bool{"server": true}
				r.f.nodes[DeviceSessionGet] = noSession
				r.f.mu.Unlock()
				pending, restores := runDueLimitRestore(t, r.s, forward.ID)
				if len(restores) != 0 || pending[0].Fallback.Done || !pending[0].Fallback.RestoreAt.After(time.Now()) {
					t.Fatalf("restore was not postponed while its node was away: %+v, restores=%+v", pending, restores)
				}
				r.f.mu.Lock()
				delete(r.f.down, "server")
				delete(r.f.nodes, DeviceSessionGet)
				r.f.mu.Unlock()
			}
			_, restores := runDueLimitRestore(t, r.s, forward.ID)
			if len(restores) != 1 {
				t.Fatalf("restores: %+v", restores)
			}
			restore := restores[0]
			item := restore.Items[0]
			if item.Outcome != convswitch.Queued || item.OperationID == "" {
				t.Fatalf("restore was not queued: %+v", item)
			}

			// The cached row is still readable. Only the target check sees the disconnect.
			r.f.mu.Lock()
			check := r.f.nodes["assistant.segment.check"]
			r.f.mu.Unlock()
			r.f.answerNode("assistant.segment.check", func(string, json.RawMessage) (any, error) {
				r.f.down = map[string]bool{"server": true}
				if after == "owner pick" {
					return nil, rpc.ErrClosed
				}
				return nil, apierr.ErrOffline
			})
			assertQueued := func() {
				t.Helper()
				report := conversationSwitchTestStatus(t, r.s, restore.ID)
				got := conversationSwitchTestItemFor(t, report, id)
				if got.Outcome != convswitch.Queued || got.OperationID != item.OperationID {
					t.Fatalf("restore lost its queued operation: %+v", got)
				}
			}
			assertQueued()
			// The node's session list disappears while it remains offline.
			r.f.answerNode(DeviceSessionGet, noSession)
			assertQueued()
			assertQueued()

			r.f.mu.Lock()
			delete(r.f.down, "server")
			delete(r.f.nodes, DeviceSessionGet)
			r.f.nodes["assistant.segment.check"] = check
			r.f.mu.Unlock()
			if after == "owner pick" {
				waitFor(t, "the owner's pick to commit", func() bool {
					err := r.d.SetConversationPick(ctx, "server", id, item.ExpectedEpoch, db.ConversationPick{Launcher: "backup", Model: "owner-model"})
					if errors.Is(err, db.ErrConversationSwitchBusy) {
						return false // NOWAIT can overlap the fallback's final logical sweep.
					}
					mustDo(t, err)
					return true
				})
			}
			if after == "unregistered launcher" {
				r.f.answerNode("assistant.segment.check", func(string, json.RawMessage) (any, error) { return segmentTarget{}, nil })
			}
			if after == "recover" {
				// First-turn restores wait for input; the owner's next message accepts the original operation.
				waitFor(t, "original restore to activate", func() bool {
					conversationSwitchTestStatus(t, r.s, restore.ID)
					r.s.logicalSweep(ctx)
					op, err := r.d.ConversationSwitch(ctx, "server", id, item.OperationID)
					return err == nil && op != nil && op.Phase == "active"
				})
				if err := r.s.call(ctx, "server", DeviceSessionSend, map[string]any{"session_id": id, "text": "continue", "client_msg_id": "owner-reconnected"}, nil); err != nil {
					t.Fatal(err)
				}
				conversationSwitchTestDrive(t, r.s, restore.ID, map[string]string{id: convswitch.Switched})
			} else {
				conversationSwitchTestDrive(t, r.s, restore.ID, map[string]string{id: convswitch.Refused})
			}
			_, restores = limitFallbackBatches(limitFallbackState(t, r.s))
			if len(restores) != 1 || restores[0].ID != restore.ID || restores[0].Items[0].OperationID != item.OperationID {
				t.Fatalf("restore replaced or duplicated: %+v", restores)
			}
			c, err := r.d.LogicalConversation(ctx, "server", id)
			mustDo(t, err)
			active, ok := c.Active()
			if !ok || c.Switch != nil {
				t.Fatalf("unsettled conversation: %+v", c)
			}
			switch after {
			case "recover":
				if active.Launcher != "sub" || active.Model != "old-model" || len(conversationSwitchTestPreparations(r)) != 2 {
					t.Fatalf("expected one fallback and one restore: %+v", active)
				}
			case "owner pick":
				if active.Launcher != "backup" || active.Model != "owner-model" {
					t.Fatalf("owner pick lost: %+v", active)
				}
			case "unregistered launcher":
				if active.Launcher != "backup" {
					t.Fatalf("unsupported launcher accepted: %+v", active)
				}
			}
		})
	}
}

func TestLimitFallbackTakesTheOwnersSideChat(t *testing.T) {
	r, _ := newLimitFallbackRig(t)
	ctx := context.Background()
	limitRow(r, "side-chat", usageLimitTurn(time.Now().Add(2*time.Hour)))
	limitRow(r, "side-chat", func(row *proto.Session) { row.Archived = false })
	now := time.Now()
	r.s.availability().AvailOwnerSpoke(SessionRef{MachineID: "server", SessionID: "side-chat"}, now)
	r.s.availability().AvailTurnStarted("server", "side-chat", true, now)
	r.s.availability().AvailTurnEnded(ctx, "server", "side-chat", now)
	r.s.limitFallbackTurnSettled(ctx, "server", "side-chat")
	fallbacks, _ := limitFallbackBatches(limitFallbackState(t, r.s))
	if len(fallbacks) != 1 || fallbacks[0].Items[0].ConversationID != "side-chat" || fallbacks[0].Items[0].Target.Launcher != "backup" {
		t.Fatalf("the owner's side chat did not fall back: %+v", fallbacks)
	}
}

func TestLimitFallbackBookkeeping(t *testing.T) {
	now := time.Date(2026, 11, 24, 12, 0, 0, 0, time.UTC)
	item := func(outcome string) []convswitch.ConversationSwitchItem {
		return []convswitch.ConversationSwitchItem{{Machine: "server", ConversationID: "main-chat", Outcome: outcome}}
	}
	fb := func(done, continued bool, restoreAt time.Time) *convswitch.ConversationSwitchFallback {
		return &convswitch.ConversationSwitchFallback{ResetsAt: now.Add(time.Hour), RestoreAt: restoreAt, Done: done, Continued: continued}
	}
	t.Run("blocked", func(t *testing.T) {
		var noFailedTurn time.Time
		open := convswitch.ConversationSwitchState{Batches: []convswitch.ConversationSwitchBatch{{ID: "a", Items: item(convswitch.Switched), Fallback: fb(false, true, now.Add(time.Hour))}}}
		if open.LimitFallbackBlocked("server", "main-chat", now, noFailedTurn) == "" || open.LimitFallbackBlocked("server", "other", now, noFailedTurn) != "" {
			t.Fatal("an open fallback must block only its own conversation")
		}
		refused := convswitch.ConversationSwitchState{Batches: []convswitch.ConversationSwitchBatch{{ID: "a", Items: item(convswitch.Refused), Fallback: fb(true, false, now)}}}
		if refused.LimitFallbackBlocked("server", "main-chat", now, noFailedTurn) == "" || refused.LimitFallbackBlocked("server", "main-chat", now.Add(2*time.Hour), noFailedTurn) != "" {
			t.Fatal("a refused fallback blocks until its limit resets")
		}
		restored := convswitch.ConversationSwitchState{Batches: []convswitch.ConversationSwitchBatch{{ID: "a", Items: item(convswitch.Switched), Fallback: fb(true, true, now)}}}
		if why := restored.LimitFallbackBlocked("server", "main-chat", now, noFailedTurn); why != "" {
			t.Fatalf("a finished fallback blocks: %s", why)
		}
	})
	t.Run("gateway refusal blocks the same failed turn", func(t *testing.T) {
		failedAt := now.Add(-time.Minute)
		state := convswitch.ConversationSwitchState{Batches: []convswitch.ConversationSwitchBatch{{ID: "g", Items: item(convswitch.Refused),
			Fallback: &convswitch.ConversationSwitchFallback{Done: true, FailedTurnAt: failedAt}}}}
		if state.LimitFallbackBlocked("server", "main-chat", now.Add(time.Hour), failedAt) == "" {
			t.Fatal("the same failed turn can start another fallback after refusal")
		}
		if why := state.LimitFallbackBlocked("server", "main-chat", now, now); why != "" {
			t.Fatalf("the old refusal blocked a new failed turn: %s", why)
		}
	})
	t.Run("prune", func(t *testing.T) {
		old := now.Add(-limitFallbackKeep - time.Hour)
		state := convswitch.ConversationSwitchState{Batches: []convswitch.ConversationSwitchBatch{
			{ID: "old", CreatedAt: old, Items: item(convswitch.Switched), Fallback: fb(true, true, old)},
			{ID: "old-back", RestoreOf: "old", CreatedAt: old, Items: item(convswitch.Switched), FirstTurn: true},
			{ID: "waiting", CreatedAt: old, Items: item(convswitch.Switched), Fallback: fb(true, true, old)},
			{ID: "waiting-back", RestoreOf: "waiting", CreatedAt: now, Items: item(convswitch.Switching), FirstTurn: true},
			{ID: "new", CreatedAt: now, Items: item(convswitch.Switched), Fallback: fb(true, true, now)},
			{ID: "asked", CreatedAt: old, Items: item(convswitch.Switched)},
		}}
		if !pruneLimitFallbacks(&state, now) {
			t.Fatal("nothing pruned")
		}
		var kept []string
		for _, b := range state.Batches {
			kept = append(kept, b.ID)
		}
		if got := strings.Join(kept, ","); got != "waiting,waiting-back,new,asked" {
			t.Fatalf("kept %s", got)
		}
	})
	t.Run("clean", func(t *testing.T) {
		if got := models.CleanLimitFallbacks([]string{" opus ", "", "kimi", "opus"}); strings.Join(got, ",") != "opus,kimi" {
			t.Fatalf("clean: %v", got)
		}
	})
}

func TestLimitFallbacksSetting(t *testing.T) {
	ctx := context.Background()
	s := assistantLauncherFixture(t)
	for _, bad := range []string{`"fast"`, `["missing"]`, `["external:acme"]`, `["a","b","c","d","e","f","g","h","i"]`} {
		if change, err := s.setLimitFallbacks(ctx, json.RawMessage(bad)); err == nil || change != nil {
			t.Fatalf("%s: change=%+v err=%v", bad, change, err)
		}
	}
	change, err := s.setLimitFallbacks(ctx, json.RawMessage(`["fast"," codex ","fast"]`))
	if err != nil || change.apply == nil {
		t.Fatalf("set: %+v %v", change, err)
	}
	if card := change.cardText("en"); !strings.Contains(card, "(none) → fast → codex") {
		t.Fatalf("card: %s", card)
	}
	if _, err := change.apply(ctx); err != nil {
		t.Fatal(err)
	}
	if got := limitFallbacksOf(s.settings(ctx)); strings.Join(got, ",") != "fast,codex" {
		t.Fatalf("saved: %v", got)
	}
	if change, err := s.setLimitFallbacks(ctx, json.RawMessage(`["fast","codex"]`)); err != nil || change.apply != nil || change.summary == "" {
		t.Fatalf("unchanged: %+v %v", change, err)
	}
	got, err := s.getLimitFallbacks(ctx)
	if err != nil || !strings.Contains(got, `now: ["fast","codex"]`) || !strings.Contains(got, "- fast ") {
		t.Fatalf("get: %s %v", got, err)
	}
	change, err = s.setLimitFallbacks(ctx, json.RawMessage(`[]`))
	if err != nil || change.apply == nil {
		t.Fatalf("off: %+v %v", change, err)
	}
	if _, err := change.apply(ctx); err != nil {
		t.Fatal(err)
	}
	if got := limitFallbacksOf(s.settings(ctx)); len(got) != 0 {
		t.Fatalf("not off: %v", got)
	}
}

func TestGoldenLimitFallbackContinueLanguage(t *testing.T) {
	r, _ := newLimitFallbackRig(t)
	for _, locale := range append([]string{"zh-Hans"}, promptLocales...) {
		r.f.setHello(func(h *Hello) { h.Locale = locale })
		text := r.s.limitFallbackContinueText(context.Background())
		if in := prompts.ParseInjected(text); in == nil || in.Kind != proto.InjectedFollowup || in.State != "limit_fallback" {
			t.Fatalf("%s: not recognized: %+v", locale, in)
		}
		if locale == "zh-Hans" {
			golden(t, "limit_fallback_continue", text)
			continue
		}
		golden(t, "limit_fallback_continue."+locale, text)
	}
}
