//go:build !assistant_shard || assistant_schedule

package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

type scheduledRetryWorkStore struct {
	*delayedWaitTestStore
	workStore
	failRead atomic.Bool
}

func (st *scheduledRetryWorkStore) SessionWorks(ctx context.Context, since time.Time) ([]db.SessionWork, error) {
	if st.failRead.Load() {
		return nil, errors.New("session work unavailable")
	}
	return st.workStore.SessionWorks(ctx, since)
}

func TestRestoredScheduledRetryLoadsPendingWake(t *testing.T) {
	ctx := context.Background()
	st := &scheduledRetryWorkStore{delayedWaitTestStore: &delayedWaitTestStore{Store: &memStore{}}, workStore: &workMemStore{}}
	first, node, w := newDelayedRetryFixture(t, st)
	wakeAt := time.Now().Add(time.Minute)
	first.putWork(ctx, db.SessionWork{MachineID: "server", SessionID: "s1", TurnAt: w.Retry.LimitTurn, WakeAt: &wakeAt,
		Work: proto.WorkState{Phase: proto.WorkBlocked, On: proto.WaitTransient, TurnAt: w.Retry.LimitTurn, WakeAt: wakeAt}})

	next := newServiceOn(t, node, st)
	if !next.schedule().RestoreDelayedWaits(ctx) {
		t.Fatal("failed to restore delayed waits")
	}
	waitFor(t, "the scheduled retry to leave the backlog", func() bool {
		doc, err := next.schedule().ReadDelayedWaits(ctx)
		return err == nil && len(doc.Waits) == 0
	})
	if got := node.sent(); got != 0 {
		t.Fatalf("scheduled prompts with a persisted transient wake = %d, want 0", got)
	}
}

func TestRestoredScheduledRetryRearmsOnWorkReadError(t *testing.T) {
	for _, phase := range []string{"before claim", "after claim"} {
		t.Run(phase, func(t *testing.T) {
			ctx := context.Background()
			st := &scheduledRetryWorkStore{delayedWaitTestStore: &delayedWaitTestStore{Store: &memStore{}}, workStore: &workMemStore{}}
			_, node, w := newDelayedRetryFixture(t, st)
			next := newServiceOn(t, node, st)
			next.schedule().SetTurnPoll(10 * time.Millisecond)
			next.schedule().SchedState().RetryWait = 250 * time.Millisecond // 5 s (pinned in the component) shortened: the margin the rearmed, unclaimed check below runs in, then waited out
			if phase == "after claim" {
				// The first validation sees a working turn. It ends before cancellation is revalidated under the claim.
				var firstRead atomic.Bool
				firstRead.Store(true)
				node.answerNode(DeviceSessionGet, func(string, json.RawMessage) (any, error) {
					status := proto.StatusDone
					if firstRead.Swap(false) {
						status = proto.StatusWorking
					}
					return map[string]any{"ok": true, "session": proto.Session{SessionID: "s1", MachineID: "server", Status: status, UpdatedAt: w.Retry.LimitTurn}}, nil
				})
			}
			st.failRead.Store(true)
			next.schedule().RunScheduledLimitRetry(ctx, w, true)
			doc, err := next.schedule().ReadDelayedWaits(ctx)
			if err != nil || len(doc.Waits) != 1 || doc.Waits[0].ID != w.ID || doc.Waits[0].Claim != "" || !doc.Waits[0].At.After(time.Now()) || node.sent() != 0 {
				t.Fatalf("unreadable work: waits=%+v, error=%v, sends=%d; want one rearmed, unclaimed wait and no sends", doc.Waits, err, node.sent())
			}
			st.failRead.Store(false)
			<-time.After(time.Until(doc.Waits[0].At))
			waitFor(t, "the recovered retry to retain its durable watcher", func() bool {
				doc, err := next.schedule().ReadDelayedWaits(ctx)
				return err == nil && len(doc.Waits) == 1 && doc.Waits[0].Dispatch != nil && doc.Waits[0].Dispatch.RunID != ""
			})
			node.answerNode(DeviceSessionGet, nil)
			retryPrompt, _ := node.lastSend(t)["text"].(string)
			node.setItems(proto.Item{ID: "work-retry-prompt", Role: "user", Kind: proto.KindText, Text: retryPrompt},
				proto.Item{ID: "work-retry-reply", Role: "assistant", Kind: proto.KindText, Text: "Done"}, turnDurationItem())
			node.setSessions("server", proto.Session{MachineID: "server", SessionID: "s1", Assistant: true, Cwd: "/assistant",
				Status: proto.StatusDone, State: proto.StateIdle, LastText: "Done", UpdatedAt: time.Now()})
			waitFor(t, "the recovered retry to complete", func() bool {
				doc, err := next.schedule().ReadDelayedWaits(ctx)
				return err == nil && len(doc.Waits) == 0
			})
			doc, err = next.schedule().ReadDelayedWaits(ctx)
			if err != nil || len(doc.Waits) != 0 || node.sent() != 1 {
				t.Fatalf("after recovery: waits=%+v, error=%v, sends=%d; want the wait completed and one send", doc.Waits, err, node.sent())
			}
		})
	}
}
