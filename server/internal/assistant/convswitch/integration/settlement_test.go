package integration_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/convswitch"
	"github.com/nwverse/persona/server/internal/assistant/dbpools/pooltest"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/conversationlog/logwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/db/dbtest"
	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/testhome"
)

func TestMain(m *testing.M) { os.Exit(testhome.Main(func() int { return dbtest.Main(m) })) }

// Pause after observation, immediately before the real store takes the row lock.
// A competing writer commits while the HTTP request is still in flight.
type settlementStore struct {
	*db.DB
	entered, resume chan struct{}
}

func (s *settlementStore) AcceptIdleConversationSwitch(ctx context.Context, m, id, op string, epoch int64) (bool, error) {
	close(s.entered)
	<-s.resume
	return s.DB.AcceptIdleConversationSwitch(ctx, m, id, op, epoch)
}

func (s *settlementStore) CancelConversationSwitch(ctx context.Context, m, id, op string, epoch int64, reason string) (bool, error) {
	close(s.entered)
	<-s.resume
	return s.DB.CancelConversationSwitch(ctx, m, id, op, epoch, reason)
}

func TestBatchSettlementRace(t *testing.T) {
	for _, race := range []string{"activation_before_cancel", "input_before_idle", "delete_before_idle"} {
		t.Run(race, func(t *testing.T) {
			ctx := t.Context()
			d, _, _ := pooltest.OpenObserved(t, pooltest.Migrated(t, db.ManagerSet, true))
			must := func(err error) {
				t.Helper()
				if err != nil {
					t.Fatal(err)
				}
			}
			const machine, id, op = "server", "chat", "change"
			must(d.AdoptConversation(ctx, machine, id, "first", "claude", "h1"))
			must(d.BeginConversationSwitch(ctx, machine, id, db.ConversationSwitch{OperationID: op, ExpectedEpoch: 1, SourceSegment: "first", Request: json.RawMessage(`{"launcher":"codex"}`)}))
			target := logwire.Segment{ID: "second", MachineID: "other", SessionID: "target", Engine: "codex", SourceHistory: "h2"}
			must(d.PrepareConversationSegment(ctx, machine, id, op, target, db.SegmentRoute{}, 7))
			item := convswitch.ConversationSwitchItem{Machine: machine, ConversationID: id, OperationID: op, ExpectedEpoch: 1, Outcome: convswitch.Queued}
			activate := func() { must(d.ActivateConversationSegment(ctx, machine, id, op, 1)) }
			item.Cancel = race == "activation_before_cancel"
			if !item.Cancel {
				activate()
			}
			// The book still shows queued, as after a crash before the first progress write.
			batch := convswitch.ConversationSwitchBatch{ID: "batch", Items: []convswitch.ConversationSwitchItem{item}}
			must(d.PutSetting(ctx, convswitch.SwitchesKey, convswitch.ConversationSwitchState{Batches: []convswitch.ConversationSwitchBatch{batch}}))
			st := &settlementStore{DB: d, entered: make(chan struct{}), resume: make(chan struct{})}
			svc := assistant.New(assistant.Options{Hub: newHandoffTestHub(), Store: func() assistant.Store { return st }, Modules: []modapi.Module{}})
			status := func() *httptest.ResponseRecorder {
				w := httptest.NewRecorder()
				svc.ServeHTTP(w, httptest.NewRequestWithContext(ctx, http.MethodGet, "/api/v1/assistant/conversation-switches/batch", nil))
				return w
			}
			read := func(w *httptest.ResponseRecorder) convswitch.ConversationSwitchItem {
				t.Helper()
				var report convswitch.ConversationSwitchReport
				if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &report) != nil || len(report.Items) != 1 {
					t.Fatalf("batch status %d: %s", w.Code, w.Body)
				}
				return report.Items[0]
			}
			done := make(chan *httptest.ResponseRecorder, 1)
			go func() { done <- status() }()
			func() {
				defer close(st.resume)
				select {
				case <-st.entered:
				case w := <-done:
					t.Fatalf("no settlement attempted: %d %s", w.Code, w.Body)
				case <-time.After(5 * time.Second):
					t.Fatal("settlement did not start")
				}
				switch race {
				case "activation_before_cancel":
					activate()
				case "input_before_idle":
					for _, msg := range []string{"one", "two"} {
						must(d.EnqueueConversationInput(ctx, machine, id, msg, 2, json.RawMessage(`{"text":"continue"}`)))
					}
				case "delete_before_idle":
					must(d.PutConversationDeletion(ctx, machine, id, json.RawMessage(`{"machine_id":"server","session_id":"chat"}`)))
				}
			}()
			got := read(<-done)
			c, err := d.LogicalConversation(ctx, machine, id)
			must(err)
			if race == "delete_before_idle" {
				if c != nil || got.Outcome == convswitch.Switched {
					t.Fatalf("deleted conversation was accepted: %+v %+v", c, got)
				}
				return
			}
			a, ok := c.Active()
			if !ok || c.Epoch != 2 || a.ID != "second" || c.Switch == nil || c.Switch.Phase != "active" ||
				c.Segments[0].FrozenEnd == nil || *c.Segments[0].FrozenEnd != 7 {
				t.Fatalf("activation or history changed: %+v", c)
			}
			if item.Cancel {
				if got.Outcome != convswitch.Refused {
					t.Fatalf("late cancel succeeded: %+v", got)
				}
				return
			}
			if got.Outcome != convswitch.Switching || got.Phase != "active" {
				t.Fatalf("accepted past the first input: %+v", got)
			}
			first, err := d.ClaimConversationInput(ctx, machine, id, 2)
			must(err)
			if first == nil || first.ClientMsgID != "one" {
				t.Fatalf("queue head: %+v", first)
			}
			must(d.ResolveConversationInput(ctx, machine, id, "one", "in_doubt"))
			blocked := read(status())
			if blocked.BlockedInput == nil || blocked.BlockedInput.ClientMsgID != "one" || blocked.Outcome != convswitch.Switching {
				t.Fatalf("lost blocked input: %+v", blocked)
			}
			if next, err := d.ClaimConversationInput(ctx, machine, id, 2); err != nil || next != nil {
				t.Fatalf("overtook uncertain input: %+v %v", next, err)
			}
			must(d.ResolveClaimedConversationDelivery(ctx, machine, id, 2, *blocked.BlockedInput, op, "rejected"))
			rejected := read(status())
			c, err = d.LogicalConversation(ctx, machine, id)
			must(err)
			if a, ok := c.Active(); !ok || a.ID != "first" || c.Epoch != 3 || rejected.Outcome != convswitch.Refused || rejected.BlockedInput != nil {
				t.Fatalf("definite refusal must restore the source at a new epoch: %+v %+v", c, rejected)
			}
		})
	}
}

func TestLogicalSwitchReceiptOnReplay(t *testing.T) {
	svc, hub, store := newHandoffFixture(t, false, assistantwire.ModelBinding{})
	hub.sessions[[2]string{"server", "chat"}] = proto.Session{MachineID: "server", SessionID: "chat", Assistant: true, Launcher: "claude", Status: proto.StatusIdle}
	const path = "/api/v1/assistant/conversations/chat/switch"
	const request = `{"source_machine_id":"server","operation_id":"op","expected_epoch":1,"machine_id":"server","launcher":"codex"}`
	check := func(method, url, body, want string) {
		t.Helper()
		w := httptest.NewRecorder()
		svc.ServeHTTP(w, httptest.NewRequestWithContext(t.Context(), method, url, strings.NewReader(body)))
		var got, expected map[string]json.RawMessage
		if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &got) != nil || json.Unmarshal([]byte(want), &expected) != nil || !reflect.DeepEqual(got, expected) {
			t.Fatalf("%s %s: got %d %s, want %s", method, url, w.Code, w.Body, want)
		}
	}
	check(http.MethodPost, path, request, `{"operation_id":"op","phase":"preparing","epoch":1}`)
	check(http.MethodPost, path, request, `{"operation_id":"op","phase":"preparing"}`)
	check(http.MethodGet, path+"/op?machine_id=server", "", `{"operation_id":"op","phase":"preparing","expected_epoch":1,"error":"","blocked_input":null}`)
	if ops := store.startedSwitches(); len(ops) != 1 {
		t.Fatalf("replay started another operation: %+v", ops)
	}
}
