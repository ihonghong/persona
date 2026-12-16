package db

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

// A second connection can replace the same choice after inspection. Both
// the pick and its version must roll back when the conditional write loses.
func TestConversationPickGuardPostgres(t *testing.T) {
	ctx := t.Context()
	d, url := historyDB(t)
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	other, err := Open(ctx, url, ManagerSet)
	must(err)
	defer other.Close()
	const m, id = "root-machine", "root-chat"
	read := func() PickVersion {
		t.Helper()
		got, err := other.ConversationPickVersion(ctx, m, id)
		must(err)
		return got
	}
	reject := func(err error, v PickVersion) {
		t.Helper()
		if !errors.Is(err, ErrConversationEpoch) || read() != v {
			t.Fatalf("stale write: %v, version %+v, want %+v", err, read(), v)
		}
	}

	book := json.RawMessage(`{"root-chat":{"machine_id":"root-machine","launcher":"backup"}}`)
	forward := PickVersion{Epoch: 1, OperationID: "resume", Level: proto.SwitchResume}
	must(d.PutOriginalConversationPick(ctx, m, id, book, &forward))
	if v := read(); v.Revision != 1 || v.OperationID != "resume" || v.Level != proto.SwitchResume {
		t.Fatalf("original resume: %+v", v)
	}
	back := PickVersion{Epoch: 1, Revision: 1, OperationID: "back", Level: proto.SwitchResume}
	must(other.PutOriginalConversationPick(ctx, m, id, book, nil))
	v := read()
	reject(d.PutOriginalConversationPick(ctx, m, id, json.RawMessage(`{}`), &back), v)
	var picks map[string]json.RawMessage
	_, err = d.Setting(ctx, ModelPicksKey, &picks)
	must(err)
	if len(picks[id]) == 0 || v.Revision != 2 || v.OperationID != "" {
		t.Fatalf("reselection lost: %+v %+v", picks, v)
	}

	op := prepareLogicalSwitch(t, d)
	must(d.ActivateConversationSegment(ctx, m, id, op.OperationID, 1))
	must(d.ResolveConversationSwitch(ctx, m, id, op.OperationID, "accepted", ""))
	v = read()
	if v.Revision != 3 || v.SegmentID != "second" || v.Epoch != 2 || v.OperationID != op.OperationID || v.Level != proto.SwitchHandoff {
		t.Fatalf("handoff: %+v", v)
	}
	sw := PickVersion{Epoch: 2, Revision: v.Revision, OperationID: "switch", Level: proto.SwitchResume, SegmentID: "second"}
	must(d.SetConversationPick(ctx, m, id, 2, ConversationPick{Launcher: "backup", Model: "b", Switch: &sw}))
	v = read()
	if v.Revision != 4 || v.Level != proto.SwitchResume || v.OperationID != "switch" {
		t.Fatalf("segment resume: %+v", v)
	}
	sw.OperationID, sw.Revision = "late", v.Revision
	for _, model := range []string{"c", "b"} {
		must(other.SetConversationSegmentModes(ctx, m, id, 2, "second", &model, nil, nil))
	}
	v = read()
	if v.Revision != 6 || v.OperationID != "" {
		t.Fatalf("mode writes: %+v", v)
	}
	reject(d.SetConversationPick(ctx, m, id, 2, ConversationPick{Launcher: "original", Switch: &sw}), v)

	// A handoff return must check at admission and again after preparation.
	ret := ConversationSwitch{OperationID: "return", ExpectedEpoch: 2, SourceSegment: "second", Request: json.RawMessage(`{}`), ExpectedPickRevision: &sw.Revision}
	reject(d.BeginConversationSwitch(ctx, m, id, ret), v)
	ret.ExpectedPickRevision = &v.Revision
	must(d.BeginConversationSwitch(ctx, m, id, ret))
	must(d.PrepareConversationSegment(ctx, m, id, "return", switchTestTarget("third", "third-chat", "h3"), SegmentRoute{}, 8))
	must(other.SetConversationPick(ctx, m, id, 2, ConversationPick{Launcher: "backup", Model: "b"}))
	reject(other.ActivateConversationSegment(ctx, m, id, "return", 2), read())
	c, err := d.LogicalConversation(ctx, m, id)
	must(err)
	if a, ok := c.Active(); !ok || c.Epoch != 2 || c.Switch != nil || a.ID != "second" || a.Launcher != "backup" || a.Model != "b" {
		t.Fatalf("late return changed the source: %+v", c)
	}
	receipt, err := d.ConversationSwitch(ctx, m, id, "return")
	must(err)
	if receipt == nil || receipt.Phase != "rejected" {
		t.Fatalf("late activation did not settle: %+v", receipt)
	}

	must(d.PutConversationDeletion(ctx, m, id, json.RawMessage(`{}`)))
	if read() != (PickVersion{}) {
		t.Fatal("a deleted conversation retained switch ownership")
	}
	if err := other.PutOriginalConversationPick(ctx, m, id, book, &back); !errors.Is(err, ErrConversationDeleted) {
		t.Fatalf("late pick after deletion: %v", err)
	}
}

func TestConversationPickLockOrder(t *testing.T) {
	for _, order := range []string{"mode_first", "activation_first", "version_locked"} {
		t.Run(order, func(t *testing.T) {
			d, _ := historyDB(t)
			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			defer cancel()
			must := func(err error) {
				t.Helper()
				if err != nil {
					t.Fatal(err)
				}
			}
			const machine, session = "root", "chat"
			must(d.AdoptConversation(ctx, machine, session, "source", "claude", "h1"))
			must(d.SetConversationPick(ctx, machine, session, 1, ConversationPick{Launcher: "claude"}))
			revision := int64(1)
			op := ConversationSwitch{OperationID: "return", SourceSegment: "source", ExpectedEpoch: 1,
				ExpectedPickRevision: &revision, Request: json.RawMessage(`{}`)}
			must(d.BeginConversationSwitch(ctx, machine, session, op))
			must(d.PrepareConversationSegment(ctx, machine, session, op.OperationID, switchTestTarget("target", "next", "h2"), SegmentRoute{}, 8))
			activate := func() error {
				return d.ActivateConversationSegment(ctx, machine, session, op.OperationID, 1)
			}
			mode := "plan"
			change := func() error {
				return d.SetConversationSegmentModes(ctx, machine, session, 1, "source", nil, nil, &mode)
			}

			hold, err := d.pool.Begin(ctx)
			must(err)
			defer hold.Rollback(context.Background())
			if order == "version_locked" {
				_, err = hold.Exec(ctx, `SELECT 1 FROM conversation_pick_versions WHERE machine_id=$1 AND session_id=$2 FOR UPDATE`, machine, session)
				must(err)
				if err := activate(); !errors.Is(err, ErrConversationRowLocked) || !errors.Is(err, ErrConversationSwitchBusy) || d.PoolStats().LockNotAvailableTotal != 1 {
					t.Fatalf("held version: %v, want a mapped NOWAIT conflict", err)
				}
				must(hold.Rollback(ctx))
				must(d.SetConversationSegmentModes(ctx, machine, session, 1, "source", nil, nil, nil))
				if err := d.SetConversationSegmentModes(ctx, machine, session, 2, "source", nil, nil, &mode); !errors.Is(err, ErrConversationEpoch) {
					t.Fatalf("stale mode: %v", err)
				}
				// A busy activation, empty change and stale epoch must all leave the guard intact.
				must(activate())
			} else {
				// Queue both writers on the source row in a known order. If activation
				// takes the version first, releasing the mode writer forms a deadlock.
				_, err = hold.Exec(ctx, `SELECT 1 FROM conversation_segments WHERE id='source' FOR UPDATE`)
				must(err)
				queue := func(write func() error, want int) <-chan error {
					t.Helper()
					done := make(chan error, 1)
					go func() { done <- write() }()
					tick := time.NewTicker(5 * time.Millisecond)
					defer tick.Stop()
					for {
						waiting, err := d.LockWaits(ctx, 0)
						must(err)
						if len(waiting) == want {
							return done
						}
						select {
						case err := <-done:
							t.Fatalf("writer finished before release: %v", err)
						case <-ctx.Done():
							t.Fatal(ctx.Err())
						case <-tick.C:
						}
					}
				}
				first, second := change, activate
				if order == "activation_first" {
					first, second = activate, change
				}
				winner, loser := queue(first, 1), queue(second, 2)
				must(hold.Commit(ctx))
				if a, b := <-winner, <-loser; a != nil || !errors.Is(b, ErrConversationEpoch) {
					t.Fatalf("first writer: %v, second writer: %v, want success then stale epoch", a, b)
				}
			}

			c, err := d.LogicalConversation(ctx, machine, session)
			must(err)
			receipt, err := d.ConversationSwitch(ctx, machine, session, op.OperationID)
			must(err)
			pick, err := d.ConversationPickVersion(ctx, machine, session)
			must(err)
			if c == nil || len(c.Segments) != 2 || receipt == nil {
				t.Fatalf("missing conversation or receipt: %+v %+v", c, receipt)
			}
			source, target := c.Segments[0], c.Segments[1]
			if order == "mode_first" {
				if receipt.Phase != "rejected" || c.Switch != nil || c.Epoch != 1 || source.State != "active" || source.PermissionMode != mode || target.State != "abandoned" ||
					pick != (PickVersion{Revision: 2, SegmentID: "source", Epoch: 1}) {
					t.Fatalf("lost mode change: %+v %+v %+v", c, receipt, pick)
				}
			} else if receipt.Phase != "active" || c.Epoch != 2 || source.State != "retired" || source.PermissionMode != "" || target.State != "active" ||
				pick != (PickVersion{Revision: 2, SegmentID: "target", Epoch: 2, Level: proto.SwitchHandoff, OperationID: op.OperationID}) {
				t.Fatalf("split activation: %+v %+v %+v", c, receipt, pick)
			}
		})
	}
}
