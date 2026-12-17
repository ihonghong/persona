package integration_test

import (
	"encoding/json"
	"log"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/convswitch"
	"github.com/nwverse/persona/server/internal/assistant/dbpools/pooltest"
	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistant/settings"
	"github.com/nwverse/persona/server/internal/conversationlog/logwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/proto"
)

// A busy live pick must wait. A committed pick must survive a restart before the batch write.
func TestAutomaticReturnPostgres(t *testing.T) {
	for _, path := range []string{"original", "segment"} {
		for _, choice := range []string{"unchanged", "away_and_back", "reselect", "clear_and_reselect", "legacy", "unversioned"} {
			t.Run(path+"/"+choice, func(t *testing.T) { testAutomaticReturn(t, path == "segment", choice) })
		}
	}
}

func testAutomaticReturn(t *testing.T, segmented bool, choice string) {
	ctx := t.Context()
	d, observer, _ := pooltest.OpenObserved(t, pooltest.Migrated(t, db.ManagerSet, true))
	const machine, id = "server", "chat"
	must(t, d.PutSetting(ctx, settings.ProfileKey, assistant.Settings{MachineID: machine, Main: id, LimitFallbacks: []string{"claude"}}))
	now := time.Now().UTC()
	reset := now.Add(time.Hour)
	hub := newHandoffTestHub()
	row := proto.Session{MachineID: machine, SessionID: id, Assistant: true, Agent: "claude", Launcher: "claude", Model: "model-a", Status: proto.StatusWorking, TurnError: "Usage limit reached", TurnErrorKind: proto.TurnErrorUsageLimit, TurnErrorResetsAt: &reset}
	epoch := int64(1)
	if segmented {
		must(t, d.AdoptConversation(ctx, machine, id, "first", "claude", "h1"))
		must(t, d.BeginConversationSwitch(ctx, machine, id, db.ConversationSwitch{OperationID: "adopt", ExpectedEpoch: 1, SourceSegment: "first", Request: json.RawMessage(`{}`)}))
		active := logwire.Segment{ID: "second", MachineID: machine, SessionID: "physical", Engine: "claude", SourceHistory: "h2", Launcher: "claude", Model: "model-a"}
		must(t, d.PrepareConversationSegment(ctx, machine, id, "adopt", active, db.SegmentRoute{}, 7))
		must(t, d.ActivateConversationSegment(ctx, machine, id, "adopt", 1))
		must(t, d.ResolveConversationSwitch(ctx, machine, id, "adopt", "accepted", ""))
		epoch++
	}
	version := func() db.PickVersion {
		t.Helper()
		v, err := d.ConversationPickVersion(ctx, machine, id)
		must(t, err)
		return v
	}
	start := version().Revision
	before := models.ConversationExecution{Machine: machine, Launcher: "claude", Model: "model-a"}
	backup := before
	backup.Model = "model-b"
	item := convswitch.ConversationSwitchItem{Machine: machine, ConversationID: id, ExpectedEpoch: epoch, Before: before, Target: backup, OperationID: "forward", Outcome: convswitch.Queued, ListedPick: true}
	fb := &convswitch.ConversationSwitchFallback{PickRevision: start + 1, ResetsAt: reset, Continued: true, Done: true}
	forward := convswitch.ConversationSwitchBatch{ID: "out", Items: []convswitch.ConversationSwitchItem{item}, FirstTurn: true, Fallback: fb, CreatedAt: now}
	save := func(b ...convswitch.ConversationSwitchBatch) {
		t.Helper()
		must(t, d.PutSetting(ctx, convswitch.SwitchesKey, convswitch.ConversationSwitchState{Batches: b}))
	}
	// Snapshot timers can outlive the manager and this subtest.
	store := func() assistant.Store {
		if ctx.Err() != nil {
			return nil
		}
		return d
	}
	restart := func() *assistant.Service {
		return assistant.New(assistant.Options{Hub: hub, Store: store, Modules: []modapi.Module{}, Logf: log.Printf})
	}
	svc := restart()
	call := func(method, path, body string) []byte {
		t.Helper()
		w := httptest.NewRecorder()
		svc.ServeHTTP(w, httptest.NewRequestWithContext(ctx, method, "/api/v1/assistant/"+path, strings.NewReader(body)))
		if w.Code != http.StatusOK {
			t.Fatalf("%s: %d %s", path, w.Code, w.Body)
		}
		return w.Body.Bytes()
	}
	status := func(batch, want string) convswitch.ConversationSwitchItem {
		t.Helper()
		hub.mu.Lock()
		hub.sessions[[2]string{machine, id}] = row
		hub.mu.Unlock()
		var report convswitch.ConversationSwitchReport
		must(t, json.Unmarshal(call(http.MethodGet, "conversation-switches/"+batch, ""), &report))
		if len(report.Items) != 1 || report.Items[0].Outcome != want {
			t.Fatalf("%s: want %s, got %+v", batch, want, report.Items)
		}
		return report.Items[0]
	}
	save(forward)
	status("out", convswitch.Queued)
	row.Status, row.Starting = proto.StatusIdle, true
	status("out", convswitch.Queued)
	if v := version(); v.Revision != start {
		t.Fatalf("busy conversation took a live pick: %+v", v)
	}
	row.Starting = false
	status("out", convswitch.Switched)
	written := version()
	if written.Revision != start+1 || written.OperationID != "forward" || written.Epoch != epoch || written.Level != models.SwitchLive {
		t.Fatalf("forward version %+v", written)
	}
	// Lose only the progress write, as if the manager stopped after committing the pick.
	fb.ResetsAt = now.Add(-time.Minute)
	save(forward)
	row.Model = "model-b"
	svc = restart()
	forward.Items[0] = status("out", convswitch.Switched)
	if version() != written {
		t.Fatal("recovery repeated a committed pick")
	}
	back := item
	back.OperationID, back.Before, back.Target = "return", backup, before
	restore := convswitch.ConversationSwitchBatch{ID: "back", RestoreOf: "out", Items: []convswitch.ConversationSwitchItem{back}, FirstTurn: true, CreatedAt: now}
	if choice == "legacy" {
		fb.PickRevision = 0
	}
	if choice == "unversioned" {
		// Keep the same execution and batch. A pre-upgrade choice has no owner.
		_, err := observer.Exec(ctx, `DELETE FROM conversation_pick_versions WHERE machine_id=$1 AND session_id=$2`, machine, id)
		must(t, err)
	}
	save(forward, restore)
	pick := func(model string) {
		t.Helper()
		prev := version()
		const path = "conversations/chat/model"
		if model == "" {
			call(http.MethodDelete, path, "")
		} else {
			call(http.MethodPut, path, `{"machine_id":"server","launcher":"claude","model":"`+model+`"}`)
		}
		v := version()
		if v.Revision != prev.Revision+1 || v.OperationID != "" || v.Epoch != epoch {
			t.Fatalf("manual pick %q: %+v -> %+v", model, prev, v)
		}
	}
	switch choice {
	case "away_and_back":
		pick("model-c")
		pick("model-b")
	case "reselect":
		pick("model-b")
	case "clear_and_reselect":
		pick("")
		svc = restart()
		pick("")
		pick("model-b")
	}
	current := version()
	svc = restart()
	if choice == "unchanged" {
		status("back", convswitch.Switched)
		if v := version(); v.OperationID != "return" || v.Revision != current.Revision+1 {
			t.Fatalf("missing return: %+v", v)
		}
		return
	}
	status("back", convswitch.Refused)
	if v := version(); v != current {
		t.Fatalf("return overwrote the pick: %+v -> %+v", current, v)
	}
	if segmented {
		c, err := d.LogicalConversation(ctx, machine, id)
		must(t, err)
		if a, ok := c.Active(); !ok || c.Epoch != epoch || a.ID != "second" || a.Model != "model-b" || c.Switch != nil {
			t.Fatalf("active choice changed: %+v", c)
		}
	} else {
		var book map[string]models.ModelPick
		_, err := d.Setting(ctx, models.ModelPicksKey, &book)
		must(t, err)
		if book[id].Model != "model-b" {
			t.Fatalf("original choice changed: %+v", book)
		}
	}
}
