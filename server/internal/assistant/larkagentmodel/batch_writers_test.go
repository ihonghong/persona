package larkagentmodel

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/convswitch"
	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

func (*bookHost) LogicalChanged() {}
func (*bookHost) HistoryWake()    {}

// Hold the four submissions just before the store serializes them. Each book
// has its own mutex, so the shared setting is their only coordination point.
type waitingStore struct {
	*platformtest.MemStore
	ready   chan struct{}
	release chan struct{}
}

func (s *waitingStore) UpdateSetting(ctx context.Context, key string, edit func(json.RawMessage) (json.RawMessage, error)) (json.RawMessage, error) {
	select {
	case s.ready <- struct{}{}:
	case <-s.release:
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	select {
	case <-s.release:
		return s.MemStore.UpdateSetting(ctx, key, edit)
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func TestConcurrentBatchWriters(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	h := newFakeHost(t)
	newBook := func() *convswitch.Component {
		return convswitch.New(&bookHost{FakeBase: h.FakeBase})
	}
	manual, chat, automatic, prior := newBook(), newBook(), newBook(), newBook()
	h.SetSessions("server", larkChat, proto.Session{SessionID: "manual", Assistant: true},
		proto.Session{SessionID: "chat", Assistant: true}, proto.Session{SessionID: "auto", Assistant: true},
		proto.Session{SessionID: "prior", Assistant: true})
	plan := func(id string) convswitch.ConversationSwitchBatch {
		return convswitch.ConversationSwitchBatch{ID: id, Items: []convswitch.ConversationSwitchItem{{
			Machine: "server", ConversationID: id, OperationID: id, Outcome: convswitch.Queued,
		}}}
	}
	var state convswitch.ConversationSwitchState
	err := prior.Submit(ctx, &state, plan("prior"))
	if err != nil {
		t.Fatal(err)
	}
	target := prior.SummaryTarget(ctx, "server", "prior", "prior")
	gate := &waitingStore{MemStore: h.mem, ready: make(chan struct{}), release: make(chan struct{})}
	h.SetStore(gate)
	done := make(chan error, 4)
	go func() {
		a := convswitch.ConversationsSwitchArgs{Machine: "server", ConversationIDs: []string{"manual"}, Launcher: proto.ExternalLauncherPrefix + strings.Repeat("a", 32)}
		report, _, err := manual.ExecuteSwitches(ctx, a, "", h.ConversationSwitchResolver("server"), func(string) (bool, string, error) { return true, "", nil })
		if err == nil && (len(report.Items) != 1 || report.Items[0].ConversationID != "manual" || report.BatchID == "") {
			err = errors.New("confirmation returned another batch")
		}
		done <- err
	}()
	go func() {
		got, err := chat.ChatSwitch(ctx, assistantwire.ChatModelSwitchReq{Target: assistantwire.ChatTarget{Kind: assistantwire.ChatPersona, MachineID: "server", SessionID: "chat"}, MessageID: "chat", Reset: true})
		if err == nil && string(got.Outcome) != convswitch.Queued {
			err = errors.New("chat was not queued")
		}
		done <- err
	}()
	go func() {
		done <- New(h).larkAgentStartSwitch(ctx, "server", larkChat.SessionID, models.ConversationExecution{Machine: "server", Launcher: "codex"})
	}()
	go func() {
		b := plan("auto")
		b.MachineFallback = &convswitch.ConversationSwitchMachineFallback{TargetMachine: "other"}
		done <- automatic.Submit(ctx, &state, b)
	}()
	for range 4 {
		select {
		case <-gate.ready:
		case err := <-done:
			t.Fatalf("writer finished before admission: %v", err)
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
	}
	// A different manager records progress after all four plans have been read.
	b := platformtest.NewBase(t)
	b.SetStore(h.mem)
	convswitch.New(&bookHost{FakeBase: b}).RecordSummary(ctx, target, proto.HandoffSummaryRuntime, "")
	close(gate.release)
	for range 4 {
		if err := <-done; err != nil {
			t.Fatal(err)
		}
	}
	saved, _, err := h.book.Load(ctx)
	if err != nil || len(saved.Batches) != 5 {
		t.Fatalf("lost batch: %+v %v", saved, err)
	}
	want := map[string]bool{"prior": true, "auto": true, "manual": true, "chat": true, larkChat.SessionID: true}
	for _, batch := range saved.Batches {
		item := batch.Items[0]
		if !want[item.ConversationID] || item.OperationID == "" || item.Outcome != convswitch.Queued {
			t.Fatalf("bad operation: %+v", item)
		}
		if item.ConversationID == "prior" && (item.Version != 1 || item.SummarySource != proto.HandoffSummaryRuntime) {
			t.Fatalf("lost prior summary: %+v", item)
		}
		delete(want, item.ConversationID)
	}
}
