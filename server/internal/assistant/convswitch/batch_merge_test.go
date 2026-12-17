package convswitch

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

func queuedBatch(id string, sessions ...string) ConversationSwitchBatch {
	b := ConversationSwitchBatch{ID: id}
	for _, sid := range sessions {
		b.Items = append(b.Items, ConversationSwitchItem{Machine: "server", ConversationID: sid, OperationID: id + "-" + sid, Outcome: Queued})
	}
	return b
}

func submit(t *testing.T, c *Component, state *ConversationSwitchState, b ConversationSwitchBatch) {
	t.Helper()
	if err := c.Submit(t.Context(), state, b); err != nil {
		t.Fatal(err)
	}
}

func TestBatchLateProgressAndSummary(t *testing.T) {
	ctx := t.Context()
	base := platformtest.NewBase(t)
	c := New(fakeHost{base})
	var initial ConversationSwitchState
	submit(t, c, &initial, queuedBatch("a", "one", "two"))
	// A cancellation deliberately reuses the same operation ID.
	cancel := queuedBatch("cancel", "one")
	cancel.Items[0].Cancel, cancel.Items[0].OperationID = true, "a-one"
	cancel.RestoreOf = "a"
	submit(t, c, &initial, cancel)
	target := c.SummaryTarget(ctx, "server", "one", "a-one")
	stale := initial.workingCopy()
	for i := range stale.Batches[0].Items {
		item := &stale.Batches[0].Items[i]
		item.Outcome, item.Phase = Switching, "preparing"
	}
	late := progressEdit(initial, stale)
	c.RecordSummary(ctx, target, proto.HandoffSummaryRuntime, "")
	current := initial
	if err := c.update(ctx, &current, late.merge); err != nil {
		t.Fatal(err)
	}
	items := current.batch("a").Items
	if items[0].Version != 1 || items[0].Outcome != Queued || items[0].SummarySource != proto.HandoffSummaryRuntime ||
		items[1].Version != 1 || items[1].Phase != "preparing" || current.batch("cancel").Items[0].Version != 0 {
		t.Fatalf("merge must keep newer summary and independent progress: %+v", current)
	}
	// The phase is unchanged for one. Only the version fences this result.
	puts := base.MemStore().Puts()
	c.RecordSummary(ctx, target, proto.HandoffSummaryNone, "late")
	if base.MemStore().Puts() != puts {
		t.Fatal("stale summary rewrote the same phase")
	}
	earlier := c.SummaryTarget(ctx, "server", "two", "a-two")
	next := current.workingCopy()
	item := &next.batch("a").Items[1]
	item.Outcome, item.Phase = Switched, "accepted"
	advance := progressEdit(current, next)
	if err := c.update(ctx, &current, advance.merge); err != nil {
		t.Fatal(err)
	}
	puts = base.MemStore().Puts()
	c.RecordSummary(ctx, earlier, proto.HandoffSummaryNone, "late")
	c.RecordSummary(ctx, c.SummaryTarget(ctx, "server", "two", "a-two"), proto.HandoffSummaryNone, "terminal")
	if err := c.update(ctx, &current, late.merge); err != nil {
		t.Fatal(err)
	}
	got := current.batch("a").Items[1]
	if base.MemStore().Puts() != puts || got.Version != 2 || got.Outcome != Switched || got.SummaryFallback != "" {
		t.Fatalf("terminal item overwritten: %+v", got)
	}
	raw, err := json.Marshal(makeConversationSwitchReport(*current.batch("a"), false))
	if err != nil || strings.Contains(string(raw), "item_version") {
		t.Fatalf("internal version on wire: %s %v", raw, err)
	}
}

func TestBatchStepGuards(t *testing.T) {
	before := ConversationSwitchState{Batches: []ConversationSwitchBatch{queuedBatch("a", "one")}}
	after := before.workingCopy()
	after.Batches[0].Items[0].Outcome = Refused
	update := progressEdit(before, after)
	for _, field := range []string{"batch", "operation", "version", "phase", "outcome", "removed"} {
		t.Run(field, func(t *testing.T) {
			current := before.workingCopy()
			b := &current.Batches[0]
			item := &b.Items[0]
			switch field {
			case "batch":
				b.ID = "other"
			case "operation":
				item.OperationID = "other"
			case "version":
				item.Version++
			case "phase":
				item.Phase = "prepared"
			case "outcome":
				item.Outcome = Switched
			case "removed":
				current.Batches = nil
			}
			if changed, err := update.merge(&current); err != nil || changed || item.Outcome == Refused {
				t.Fatalf("stale %s: %+v %v", field, current, err)
			}
		})
	}
}

func TestBatchConditionalRestoreAndPrune(t *testing.T) {
	ctx := t.Context()
	base := platformtest.NewBase(t)
	c := New(fakeHost{base})
	var state ConversationSwitchState
	forward := queuedBatch("forward", "one")
	forward.Items[0].Outcome, forward.Items[0].Phase = Switching, "active"
	forward.Fallback = &ConversationSwitchFallback{Continued: true}
	submit(t, c, &state, forward)
	restore := func() progress {
		next := state.workingCopy()
		b := &next.Batches[0]
		b.Items[0].Outcome, b.Items[0].Phase = Switched, "accepted"
		next.QueueLimitReturn(b, b.Items[0], time.Now())
		return progressEdit(state, next)
	}
	first, late := restore(), restore()
	want := first.policies[forward.ID].restore.ID
	prune := progressEdit(state, ConversationSwitchState{})
	injected := errors.New("storage unavailable")
	base.MemStore().FailPuts(injected)
	if err := c.update(ctx, &state, first.merge); !errors.Is(err, injected) || state.Batches[0].Fallback.Done || state.Batches[0].Items[0].Outcome != Switching || len(state.Batches) != 1 {
		t.Fatalf("published failed commit: %+v %v", state, err)
	}
	base.MemStore().FailPuts(nil)
	if err := c.update(ctx, &state, first.merge); err != nil {
		t.Fatal(err)
	}
	puts := base.MemStore().Puts()
	for _, p := range []progress{late, prune} {
		if err := c.update(ctx, &state, p.merge); err != nil {
			t.Fatal(err)
		}
	}
	if len(state.Batches) != 2 || state.batch("forward").Fallback.RestoreBatch != want || state.batch(want) == nil ||
		state.batch(want).RestoreOf != forward.ID || state.Batches[0].Items[0].Outcome != Switched || base.MemStore().Puts() != puts {
		t.Fatalf("stale restore or prune broke forward link: %+v", state)
	}
}

func TestBatchConfirmationAndAdmissionRace(t *testing.T) {
	for _, when := range []string{"confirm", "commit"} {
		t.Run(when, func(t *testing.T) {
			ctx := t.Context()
			base := platformtest.NewBase(t)
			c := New(chatHost{fakeHost: fakeHost{base}, switches: &chatSwitches{}})
			other := New(fakeHost{base})
			compete := func() {
				var state ConversationSwitchState
				b := queuedBatch("other", "one")
				b.Items[0].Outcome, b.Items[0].Phase = Switched, "accepted"
				submit(t, other, &state, b)
			}
			calls := 0
			resolve := func(context.Context, string, string) (proto.Session, error) {
				calls++
				if when == "commit" && calls == 2 {
					compete()
				}
				return proto.Session{Assistant: true, SessionID: "one", MachineID: "server", Status: proto.StatusIdle}, nil
			}
			a := ConversationsSwitchArgs{Machine: "server", ConversationIDs: []string{"one"}, Launcher: proto.ExternalLauncherPrefix + strings.Repeat("a", 32)}
			report, _, err := c.ExecuteSwitches(ctx, a, "", resolve, func(string) (bool, string, error) {
				if when == "confirm" {
					compete()
				}
				return true, "", nil
			})
			if !errors.Is(err, db.ErrConversationSwitchBusy) || report.BatchID != "" {
				t.Fatalf("stale approval: %+v %v", report, err)
			}
			s, _, err := c.Load(ctx)
			if err != nil || len(s.Batches) != 1 || s.Batches[0].ID != "other" {
				t.Fatalf("lost competing batch: %+v %v", s, err)
			}
		})
	}
}

func TestBatchAdmissionFailureDoesNotRunChat(t *testing.T) {
	base := platformtest.NewBase(t)
	base.SetSessions("server", proto.Session{SessionID: "one", Assistant: true})
	switches := &chatSwitches{}
	c := New(chatHost{fakeHost: fakeHost{base}, switches: switches})
	q := assistantwire.ChatModelSwitchReq{Target: assistantwire.ChatTarget{Kind: assistantwire.ChatPersona, MachineID: "server", SessionID: "one"}, MessageID: "one", Reset: true}
	injected := errors.New("write failed")
	base.MemStore().FailPuts(injected)
	if _, err := c.ChatSwitch(t.Context(), q); !errors.Is(err, injected) || len(switches.resets) != 0 || base.MemStore().Puts() != 0 {
		t.Fatalf("operation ran before journal: %v %v", switches.resets, err)
	}
}

func TestBatchConfirmationCannotAddResolvedMember(t *testing.T) {
	base := platformtest.NewBase(t)
	c := New(chatHost{fakeHost: fakeHost{base}, switches: &chatSwitches{}})
	// The same prefix resolves to another conversation while approval is open.
	member := "first"
	resolve := func(context.Context, string, string) (proto.Session, error) {
		return proto.Session{Assistant: true, SessionID: member, MachineID: "server", Status: proto.StatusIdle}, nil
	}
	a := ConversationsSwitchArgs{Machine: "server", ConversationIDs: []string{"prefix"}, Launcher: proto.ExternalLauncherPrefix + strings.Repeat("a", 32)}
	report, _, err := c.ExecuteSwitches(t.Context(), a, "", resolve, func(string) (bool, string, error) {
		member = "second"
		return true, "", nil
	})
	if err != nil || report.BatchID != "" || len(report.Items) != 1 || report.Items[0].Outcome != Refused || base.MemStore().Puts() != 0 {
		t.Fatalf("newly resolved member was admitted: %+v %v", report, err)
	}
}

func TestBatchPruneKeepsConcurrentReturn(t *testing.T) {
	original := queuedBatch("original", "one")
	original.Items[0].Outcome = Switched
	original.Fallback = &ConversationSwitchFallback{Done: true}
	before := ConversationSwitchState{Batches: []ConversationSwitchBatch{original}}
	prune := progressEdit(before, ConversationSwitchState{})
	current := before.workingCopy()
	restore := queuedBatch("restore", "one")
	restore.RestoreOf = original.ID
	current.Batches = append(current.Batches, restore)
	if changed, err := prune.merge(&current); err != nil || changed || len(current.Batches) != 2 {
		t.Fatalf("pruned forward batch with a concurrent return: %+v %v", current, err)
	}
	current.Batches[1].Items[0].Outcome = Switched
	prune = progressEdit(current, ConversationSwitchState{})
	current.Batches = append(current.Batches, queuedBatch("parallel", "two"))
	if changed, err := prune.merge(&current); err != nil || !changed || len(current.Batches) != 1 || current.Batches[0].ID != "parallel" {
		t.Fatalf("pruning removed unrelated work: %+v %v", current, err)
	}
}

// An intent's record reaches the book with its times as the process made them: here in a local zone at offset zero,
// which the store writes as "Z" and decodes as UTC. The pass that follows admission must still settle the batch in
// the write that records its outcome, and the caller continues from the stored copy.
func TestBatchSettlesInThePassAfterAdmission(t *testing.T) {
	ctx := t.Context()
	base := platformtest.NewBase(t)
	settle := func(_ context.Context, s *ConversationSwitchState, _ time.Time) bool {
		changed := false
		for _, b := range s.Batches {
			if af := b.AutoFresh; af != nil && !af.Settled && ItemsSettled(b.Items) {
				af.Settled, changed = true, true
			}
		}
		return changed
	}
	observer := batchObserver{observe: func(k OperationKey) Receipt { return k.Accepted(proto.SwitchHandoff) }}
	c := New(chatHost{fakeHost{base}, observer}, settle)
	b := queuedBatch("rotation", "one")
	b.AutoFresh = &ConversationSwitchAutoFresh{ActivityAt: time.Date(2026, 1, 2, 3, 4, 5, 0, time.FixedZone("local", 0))}
	var state ConversationSwitchState
	submit(t, c, &state, b)
	if err := c.Advance(ctx, &state); err != nil {
		t.Fatal(err)
	}
	saved, _, err := c.Load(ctx)
	if err != nil || len(saved.Batches) != 1 || saved.Batches[0].Items[0].Outcome != Switched || !saved.Batches[0].AutoFresh.Settled {
		t.Fatalf("outcome written without its settlement: %+v %v", saved, err)
	}
	if !reflect.DeepEqual(state, saved) {
		t.Fatalf("the caller continues from %+v, the store holds %+v", state, saved)
	}
}
