package integration_test

import (
	"context"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/convswitch"
	"github.com/nwverse/persona/server/internal/assistant/dbpools/pooltest"
	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

type progressHost struct {
	convswitch.Host
	store    *db.DB
	receipts progressReceipts
}

func (h progressHost) Store() platform.Store { return h.store }
func (h progressHost) ConversationSwitch() convswitch.ConversationSwitch {
	select {
	case <-h.receipts.observed:
		return progressReceipts{}
	default:
		return h.receipts
	}
}
func (progressHost) HistoryWake() {}

type progressReceipts struct {
	convswitch.ConversationSwitch
	observed, resume chan struct{}
}

func (r progressReceipts) Observe(ctx context.Context, key convswitch.OperationKey) (convswitch.Receipt, error) {
	_, sid, id, epoch := key.Address()
	phase := "preparing"
	if r.observed != nil {
		if sid == "two" {
			close(r.observed)
			select {
			case <-r.resume:
			case <-ctx.Done():
				return convswitch.Receipt{}, ctx.Err()
			}
		}
		phase = "rejected"
	} else if sid == "one" {
		phase = "accepted"
	}
	return *convswitch.Started(id, phase, epoch), nil
}

// A second pass commits a terminal decision and a new batch while the
// first pass is still observing old receipts. Exercise both sharing modes.
func TestBatchProgressPostgres(t *testing.T) {
	t.Run("one component", func(t *testing.T) { testBatchProgress(t, true) })
	t.Run("two pools", func(t *testing.T) { testBatchProgress(t, false) })
}

func testBatchProgress(t *testing.T, shared bool) {
	url := pooltest.Migrated(t, db.ManagerSet, true)
	first, _, _ := pooltest.OpenObserved(t, url)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	gate := progressReceipts{observed: make(chan struct{}), resume: make(chan struct{})}
	a := convswitch.New(progressHost{store: first, receipts: gate})
	b := a
	if !shared {
		second, _, _ := pooltest.OpenObserved(t, url)
		b = convswitch.New(progressHost{store: second})
	}
	var state convswitch.ConversationSwitchState
	initial := convswitch.ConversationSwitchBatch{ID: "original"}
	for _, sid := range []string{"one", "two"} {
		initial.Items = append(initial.Items, convswitch.ConversationSwitchItem{Machine: "server", ConversationID: sid, OperationID: sid, ExpectedEpoch: 1, Outcome: convswitch.Switching, Phase: "preparing", Level: proto.SwitchHandoff})
	}
	must(t, b.Submit(ctx, &state, initial))
	snapshot, _, err := a.Load(ctx)
	must(t, err)
	done := make(chan error, 1)
	go func() { done <- a.Advance(ctx, &snapshot) }()
	select {
	case <-gate.observed:
	case err := <-done:
		t.Fatalf("no pending observation: %v", err)
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	must(t, b.Advance(ctx, &state))
	parallel := convswitch.ConversationSwitchBatch{ID: "parallel", Items: []convswitch.ConversationSwitchItem{{Machine: "server", ConversationID: "other", OperationID: "new", Outcome: convswitch.Queued}}}
	must(t, b.Submit(ctx, &state, parallel))
	close(gate.resume)
	must(t, <-done)
	saved, _, err := b.Load(ctx)
	must(t, err)
	for _, s := range []convswitch.ConversationSwitchState{snapshot, saved} {
		if len(s.Batches) != 2 || s.Batches[1].ID != "parallel" || s.Batches[1].Items[0].Outcome != convswitch.Queued {
			t.Fatalf("lost parallel submission: %+v", s)
		}
		items := s.Batches[0].Items
		if items[0].Version != 1 || items[0].Outcome != convswitch.Switched || items[1].Version != 1 || items[1].Outcome != convswitch.Refused {
			t.Fatalf("lost progress: %+v", items)
		}
	}
}
