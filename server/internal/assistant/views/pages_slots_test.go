package views

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/assistant/scheduledrun"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestPageSlotSchema(t *testing.T) {
	const id = "pg_0123456789abcdef"
	const prefix = `{"action":"patch","id":"` + id + `","reading":{"value":3},`
	if _, err := validatePageSlotArgs(id, json.RawMessage(prefix+`"reading":{"value":2}}`)); err == nil {
		t.Fatal("duplicate reading")
	}
	const displayAlert = `{"action":"patch","id":"` + id + `","items":[{"key":"count","type":"metric","label":"N","value":"2"}],"alert_text":"changed"}`
	if _, err := validatePageSlotArgs(id, json.RawMessage(displayAlert)); err == nil {
		t.Fatal("alert without a reading")
	}
	for _, literal := range []string{"1", "1.0", "10e-1", "1.0000000000"} {
		value, err := validatePageSlotArgs(id, json.RawMessage(prefix+`"expected_version":`+literal+`}`))
		if err != nil || value != 1 {
			t.Fatalf("%s: %v, %v", literal, value, err)
		}
	}
	for _, field := range []string{`"note":null`, `"note":" "`, `"alert_text":""`, `"items":null`, `"expected_version":null`, `"expected_version":"1"`, `"expected_version":1.0000000000000001`, `"expected_version":9007199254740991`, `"expected_version":0`, `"view":{}`, `"ACTION":"update"`, `"items":[{"key":"count","type":"metric","label":"N","value":"2","action":{"open":"https://example.com"}}]`} {
		if _, err := validatePageSlotArgs(id, json.RawMessage(prefix+field+`}`)); err == nil {
			t.Fatal(field)
		}
	}
	for _, raw := range []string{`{"action":"get","id":"pg_0123456789abcdef","note":"extra"}`, `{"action":"get","id":"other"}`, `{"action":"patch","id":"pg_0123456789abcdef","reading":{"status":"ok","text":"  "}}`} {
		if _, err := validatePageSlotArgs(id, json.RawMessage(raw)); err == nil {
			t.Fatal(raw)
		}
	}
}

func TestPageSlotDeclarations(t *testing.T) {
	page := &db.AssistantPageRow{View: json.RawMessage(`{"sections":[{"items":[
		{"key":"count","type":"metric","value":"1","label":"Count"},
		{"key":"click","type":"text","text":"Click","action":{"id":"click"}},
		{"key":"url","type":"text","text":"https://example.com"},
		{"key":"duplicate","type":"text","text":"First"}
	]}],"pages":{"details":{"sections":[{"items":[{"key":"duplicate","type":"text","text":"Second"}]}]}}}`)}
	slots := declaredPageSlots(page)
	if slots.Reading || len(slots.Items) != 1 || slots.Items["count"] != "metric" {
		t.Fatalf("slots %+v", slots)
	}
	page.Watch = json.RawMessage(`{"display":"number","question":"Count"}`)
	legacy, err := EffectivePageSlots(page, nil)
	if err != nil || !legacy.Reading || len(legacy.Items) != 0 {
		t.Fatal("legacy grant expanded", legacy, err)
	}
}

type slotHost struct {
	*pagesHost
	id string
}

func (h slotHost) PageRoutineTimes(context.Context, string) (time.Time, time.Time, time.Time, bool) {
	return time.Time{}, time.Time{}, time.Time{}, false
}

func (h slotHost) PageRoutineOf(context.Context, string, string) (string, string, bool, error) {
	return "routine", h.id, true, nil
}

func (h slotHost) PageRoutineGrant(context.Context, string, string, string, string, string, string, bool) (*db.AssistantPageRow, string, string, string, error) {
	return nil, "server", "slot-run", "run-1", nil
}

type refreshSlotHost struct {
	slotHost
	ready   chan struct{}
	stopped chan struct{}
}

func (host refreshSlotHost) RunTaskNow(context.Context, string, time.Time) (proto.Session, error) {
	return proto.Session{MachineID: "server", SessionID: "slot-run"}, nil
}

func (host refreshSlotHost) WaitTurnEndTracked(ctx context.Context, machine, session string, ready func(), rebuilt bool, baselines ...scheduledrun.Baseline) (bool, bool) {
	ready()
	host.ready <- struct{}{}
	<-ctx.Done()
	host.stopped <- struct{}{}
	return true, false
}

func TestPageSlotManualRefresh(t *testing.T) {
	_, host, database := pagesTestService(t)
	ctx := t.Context()
	page := keptWatchPage(t, database, "Totals", "heart", `{"display":"number","question":"Count"}`, runPageView, false, false, time.Now())
	id := page.ID
	if _, _, err := database.BindAssistantPageRoutine(ctx, id, "routine", time.Now()); err != nil {
		t.Fatal(err)
	}
	runner := refreshSlotHost{slotHost{host, id}, make(chan struct{}, 2), make(chan struct{}, 2)}
	service := New(runner)
	defer service.cancelPageRefresh(id)
	wait := func(signal chan struct{}) {
		t.Helper()
		select {
		case <-signal:
		case <-time.After(5 * time.Second):
			t.Fatal("refresh watcher did not transition")
		}
	}
	begin := func() {
		t.Helper()
		menu := mustPage(t, service, id, wire.UIRequest{Action: "persona.slots"}).View
		for _, button := range menu.Sections[0].Items {
			if strings.Contains(button.Title, "(number)") {
				mustPage(t, service, id, wire.UIRequest{Action: button.Action.ID, State: menu.State})
				break
			}
		}
		result := mustPage(t, service, id, wire.UIRequest{Action: "persona.refresh"})
		if result.Toast != "Checking now…" {
			t.Fatalf("refresh: %s", result.Toast)
		}
		wait(runner.ready)
	}
	checkClear := func() {
		t.Helper()
		current, err := database.AssistantPage(ctx, id)
		if err != nil || current.RefreshAskedAt != nil || current.RefreshDevice != "" {
			t.Fatalf("persisted refresh still pending: %v, %v", current.RefreshAskedAt, err)
		}
		if state, _, _, ok := service.PageRefreshOf(id); ok {
			t.Fatalf("active refresh: %s", state)
		}
		if state := New(runner).pageRefreshStatusFor(current, nil, nil, time.Now()); state != "" {
			t.Fatalf("after restart: %s", state)
		}
	}
	begin()
	mustPage(t, service, id, wire.UIRequest{Action: revokeAction(t, service, id)})
	wait(runner.stopped)
	checkClear()
	begin()
	call := func(key string) error {
		_, err := service.ToolPage(ctx, "server", "slot-run", PageJSON(map[string]any{
			"action": "patch", "id": id, "items": []any{map[string]any{"type": "metric", "key": key, "label": "Count", "value": "42"}},
		}))
		return err
	}
	if err := call("wrong"); err == nil {
		t.Fatal("expected refusal")
	}
	if state, _, _, _ := service.PageRefreshOf(id); state != RefreshStateChecking {
		t.Fatal(state)
	}
	if err := call("streak"); err != nil {
		t.Fatal(err)
	}
	checkClear()
	wait(runner.stopped)
	if rows, err := database.AssistantPageReadings(ctx, id, 0); err != nil || len(rows) != 0 {
		t.Fatalf("unexpected reading %v %v", rows, err)
	}
	refresh := &service.pages.events.refresh
	refresh.mu.Lock()
	defer refresh.mu.Unlock()
	if len(refresh.days) != 1 {
		t.Fatal(refresh.days)
	}
	for _, samples := range refresh.days {
		if len(samples) != 1 || samples[0].outcome != refreshOutcomeUpdated {
			t.Fatal(samples)
		}
	}
}

func TestPageSlotOwnerControls(t *testing.T) {
	_, host, database := pagesTestService(t)
	ctx := t.Context()
	page := keptWatchPage(t, database, "Counters", "heart", `{"display":"number","question":"Count"}`, runPageView, false, false, time.Now())
	id := page.ID
	if _, _, err := database.BindAssistantPageRoutine(ctx, id, "routine", time.Now()); err != nil {
		t.Fatal(err)
	}
	service := New(slotHost{host, id})
	call := func(fields map[string]any) (string, error) {
		return service.ToolPage(ctx, "server", "slot-run", PageJSON(fields))
	}
	mustCall := func(fields map[string]any) map[string]any {
		t.Helper()
		raw, err := call(fields)
		var result map[string]any
		if err != nil || json.Unmarshal([]byte(raw), &result) != nil {
			t.Fatal(err, raw)
		}
		return result
	}
	choose := func(title string) {
		t.Helper()
		menu := mustPage(t, service, id, wire.UIRequest{Action: "persona.slots"}).View
		for _, button := range menu.Sections[0].Items {
			if strings.Contains(button.Title, title) {
				mustPage(t, service, id, wire.UIRequest{Action: button.Action.ID, State: menu.State})
				return
			}
		}
		t.Fatalf("missing choice %q", title)
	}
	choose("(number)")
	data := mustCall(map[string]any{"action": "get", "id": id})
	raw, _ := json.Marshal(data)
	if strings.Contains(string(raw), "guide") || strings.Contains(string(raw), "h1") || data["watch"] != nil || data["recent_actions"] != nil {
		t.Fatalf("scope leak: %s", raw)
	}
	count := map[string]any{"type": "metric", "key": "streak", "label": "Count", "value": "42"}
	patch := map[string]any{"action": "patch", "id": id, "items": []any{count}, "expected_version": json.RawMessage(fmt.Sprintf("%.0f.0", data["version"]))}
	mustCall(patch)
	after, err := database.AssistantPage(ctx, id)
	if err != nil || !strings.Contains(string(after.View), "42") || !strings.Contains(string(after.View), "https://example.com/guide") {
		t.Fatal(err, string(after.View))
	}
	deny := func(fields map[string]any) {
		t.Helper()
		fields["action"], fields["id"] = "patch", id
		before, err := database.AssistantPage(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		rows, err := database.AssistantPageReadings(ctx, id, 0)
		if err != nil {
			t.Fatal(err)
		}
		if _, err = call(fields); err == nil {
			t.Fatalf("allowed %v", fields)
		}
		current, err := database.AssistantPage(ctx, id)
		if err != nil || current.Version != before.Version || !current.UpdatedAt.Equal(before.UpdatedAt) || current.WritesWindowN != before.WritesWindowN || string(current.View) != string(before.View) {
			t.Fatal("page changed on refusal", err)
		}
		if got, err := database.AssistantPageReadings(ctx, id, 0); err != nil || len(got) != len(rows) {
			t.Fatal("reading written on refusal", err)
		}
	}
	deny(map[string]any{"reading": map[string]any{"value": 1}})
	deny(map[string]any{"items": []any{map[string]any{"key": "h1", "type": "text", "text": "No"}}})
	deny(map[string]any{"items": []any{map[string]any{"key": "guide", "type": "button", "title": "New", "action": map[string]any{"id": "guide", "open": "https://example.org"}}}})
	for _, bad := range []any{nil, "", " ", "\t"} {
		deny(map[string]any{"items": []any{count}, "note": bad})
	}
	choose("readings only")
	deny(map[string]any{"items": []any{count}, "reading": map[string]any{"value": 1}})
	mustCall(map[string]any{"action": "patch", "id": id, "reading": map[string]any{"value": 1}})
	mustPage(t, service, id, wire.UIRequest{Action: revokeAction(t, service, id)})
	deny(map[string]any{"reading": map[string]any{"value": 2}})
	if _, err := call(map[string]any{"action": "get", "id": id}); err == nil || !strings.Contains(err.Error(), "no_grant") {
		t.Fatal(err)
	}
}
