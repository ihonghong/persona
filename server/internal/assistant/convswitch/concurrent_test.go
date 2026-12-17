package convswitch

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

type batchObserver struct {
	ConversationSwitch
	observe func(OperationKey) Receipt
}

func (o batchObserver) Observe(_ context.Context, k OperationKey) (Receipt, error) {
	return o.observe(k), nil
}

// A status request is suspended in session I/O. The same component must be
// able to record a summary, admit another batch and accept the first item.
func TestBatchParallelStatus(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx := t.Context()
		entered, resume := make(chan struct{}), make(chan struct{})
		observer := batchObserver{observe: func(k OperationKey) Receipt {
			select {
			case <-entered:
				return k.Accepted(proto.SwitchHandoff)
			default:
				close(entered)
				<-resume
				return k.CancelLost()
			}
		}}
		c := New(chatHost{fakeHost{platformtest.NewBase(t)}, observer})
		var state ConversationSwitchState
		original := queuedBatch("original", "one")
		original.Items[0].Outcome = Switching
		submit(t, c, &state, original)
		target := c.SummaryTarget(ctx, "server", "one", "original-one")
		done := make(chan struct{})
		go func() {
			defer close(done)
			got, err := c.conversationSwitchStatus(ctx, "original", nil)
			if err != nil || !got.Settled || got.Items[0].Outcome != Switched ||
				got.Items[0].SummarySource != proto.HandoffSummaryRuntime {
				t.Errorf("late status: %+v %v", got, err)
			}
		}()
		<-entered
		summary := make(chan struct{})
		go func() {
			defer close(summary)
			c.RecordSummary(ctx, target, proto.HandoffSummaryRuntime, "")
		}()
		submit(t, c, &state, queuedBatch("parallel", "two"))
		<-summary
		current, _, err := c.Load(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if err := c.Advance(ctx, &current); err != nil {
			t.Fatal(err)
		}
		got, err := c.conversationSwitchStatus(ctx, "parallel", nil)
		if err != nil || !got.Settled || got.Items[0].Outcome != Switched {
			t.Fatalf("parallel status: %+v %v", got, err)
		}
		close(resume)
		<-done
		saved, _, err := c.Load(ctx)
		if err != nil || len(saved.Batches) != 2 || saved.batch("original").Items[0].Version != 2 ||
			saved.batch("original").Items[0].Outcome != Switched || saved.batch("parallel").Items[0].Version != 1 {
			t.Fatalf("progress overwritten: %+v %v", saved, err)
		}
	})
}

// A policy synchronously reenters status and admission before its outer
// progress write. Only the fresh decision and the unrelated plan may win.
func TestBatchPolicyReentry(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var c *Component
		var reentered bool
		policy := func(ctx context.Context, working *ConversationSwitchState, _ time.Time) bool {
			if reentered {
				return false
			}
			reentered = true
			got, err := c.conversationSwitchStatus(ctx, "first", nil)
			if err != nil || !got.Settled || got.Items[0].Outcome != Switched {
				t.Fatalf("nested status: %+v %v", got, err)
			}
			var fresh ConversationSwitchState
			submit(t, c, &fresh, queuedBatch("other", "two"))
			if working.batch("first").Items[0].Outcome != Refused {
				t.Fatal("policy did not receive a private copy")
			}
			return false
		}
		observer := batchObserver{observe: func(k OperationKey) Receipt {
			if reentered {
				return k.Accepted(proto.SwitchHandoff)
			}
			return k.CancelLost()
		}}
		c = New(chatHost{fakeHost{platformtest.NewBase(t)}, observer}, policy)
		var state ConversationSwitchState
		submit(t, c, &state, queuedBatch("first", "one"))
		if err := c.Advance(t.Context(), &state); err != nil {
			t.Fatal(err)
		}
		saved, _, err := c.Load(t.Context())
		if err != nil || !reentered || len(saved.Batches) != 2 || saved.batch("first").Items[0].Outcome != Switched ||
			saved.batch("other").Items[0].Outcome != Queued || c.BookIdle() {
			t.Fatalf("reentrant progress: %+v %v", saved, err)
		}
	})
}

type delayedCommit struct {
	*platformtest.MemStore
	committed, resume chan struct{}
}

func (s delayedCommit) UpdateSetting(ctx context.Context, key string, edit func(json.RawMessage) (json.RawMessage, error)) (json.RawMessage, error) {
	raw, err := s.MemStore.UpdateSetting(ctx, key, edit)
	select {
	case <-s.committed:
	default:
		close(s.committed)
		<-s.resume
	}
	return raw, err
}

// Hold a terminal write after the store commits it. When it returns late its
// idle snapshot must not prevent a wake from finding a newer submission.
func TestBatchWakeAfterDelayedCommit(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		base := platformtest.NewBase(t)
		store := delayedCommit{base.MemStore(), make(chan struct{}), make(chan struct{})}
		observer := batchObserver{observe: func(k OperationKey) Receipt { return k.Accepted(proto.SwitchHandoff) }}
		c := New(chatHost{fakeHost{base}, observer})
		var original ConversationSwitchState
		submit(t, c, &original, queuedBatch("first", "one"))
		base.SetStore(store)
		done := make(chan error, 1)
		go func() { done <- c.Advance(t.Context(), &original) }()
		<-store.committed
		var state ConversationSwitchState
		submit(t, c, &state, queuedBatch("new", "two"))
		close(store.resume)
		if err := <-done; err != nil || c.BookIdle() {
			t.Fatalf("late commit suppressed wake: %v", err)
		}
		c.Wake()
		synctest.Wait()
		if !c.BookIdle() {
			t.Fatal("wake did not settle the new batch")
		}
		saved, _, err := c.Load(t.Context())
		if err != nil || saved.batch("new").Items[0].Outcome != Switched {
			t.Fatalf("new batch not run: %+v %v", saved, err)
		}
	})
}

func TestBatchAdvanceWriteFailure(t *testing.T) {
	base := platformtest.NewBase(t)
	observer := batchObserver{observe: func(k OperationKey) Receipt { return k.Accepted(proto.SwitchHandoff) }}
	c := New(chatHost{fakeHost{base}, observer})
	var state ConversationSwitchState
	submit(t, c, &state, queuedBatch("first", "one"))
	injected := errors.New("commit failed")
	base.MemStore().FailPuts(injected)
	if err := c.Advance(t.Context(), &state); !errors.Is(err, injected) || state.Batches[0].Items[0].Outcome != Queued || c.BookIdle() {
		t.Fatalf("published uncommitted progress: %+v %v", state, err)
	}
	base.MemStore().FailPuts(nil)
	got, err := c.conversationSwitchStatus(t.Context(), "first", nil)
	if err != nil || got.Items[0].Outcome != Switched || !c.BookIdle() {
		t.Fatalf("receipt recovery: %+v %v", got, err)
	}
}

type rotationSwitch struct {
	chatSwitches
	started, resume chan struct{}
}

func (r *rotationSwitch) Observe(_ context.Context, k OperationKey) (Receipt, error) {
	if k.id == "other-two" {
		return k.Accepted(proto.SwitchLive), nil
	}
	return Receipt{}, nil
}

func (r *rotationSwitch) Apply(_ context.Context, q ConditionalSwitch) (Receipt, error) {
	select {
	case <-r.started:
		return Receipt{}, db.ErrConversationSwitchBusy
	default:
		close(r.started)
		<-r.resume
		return q.Operation().Accepted(proto.SwitchHandoff), nil
	}
}

// A status read during a rotation must not start the same operation again.
// A second start would see a busy session and reject the successful rotation.
func TestBatchConcurrentRotationStart(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		base := platformtest.NewBase(t)
		base.SetSessions("server", proto.Session{SessionID: "one", Assistant: true})
		r := &rotationSwitch{started: make(chan struct{}), resume: make(chan struct{})}
		c := New(chatHost{fakeHost{base}, r})
		batch := queuedBatch("rotate", "one")
		batch.AutoFresh = &ConversationSwitchAutoFresh{}
		batch.Items[0].FreshSegment = true
		batch.Items[0].Outcome = Ready
		var state ConversationSwitchState
		submit(t, c, &state, batch)
		done := make(chan error, 1)
		go func() { done <- c.Advance(t.Context(), &state) }()
		<-r.started
		var parallel ConversationSwitchState
		submit(t, c, &parallel, queuedBatch("other", "two"))
		during, err := c.conversationSwitchStatus(t.Context(), batch.ID, nil)
		close(r.resume)
		if advanceErr := <-done; advanceErr != nil {
			t.Fatal(advanceErr)
		}
		after, _, readErr := c.Load(t.Context())
		if err != nil || during.Settled || readErr != nil || len(after.Batches) != 2 ||
			after.batch("rotate").Items[0].Outcome != Switched || after.batch("other").Items[0].Outcome != Switched {
			t.Fatalf("rotation lost to competing start: during=%+v after=%+v errors=%v %v", during, after, err, readErr)
		}
	})
}
