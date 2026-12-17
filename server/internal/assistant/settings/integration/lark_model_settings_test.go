package integration_test

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/proto"
)

type larkModelTestHub struct {
	*batchTestHub
}

func (h *larkModelTestHub) DeviceCall(ctx context.Context, call assistant.DeviceCall) (json.RawMessage, error) {
	switch call.Method {
	case assistantwire.DeviceLaunchersList:
		return json.RawMessage(`{"launchers":[]}`), nil
	case assistantwire.DeviceLaunchersModelCheck:
		return json.RawMessage(`{"agent":"claude"}`), nil
	}
	return h.batchTestHub.DeviceCall(ctx, call)
}

func TestPersonaSettingsLarkAgentModelAndEffort(t *testing.T) {
	ctx := t.Context()
	hub := &larkModelTestHub{batchTestHub: newBatchTestHub("en", false, assistant.Device{ID: "server", Name: "server", Online: true, Reachable: true, ClaudeVersion: "2.1.300"})}
	store := newDurableBatchMemStore()
	if err := store.PutSetting(ctx, "assistant", map[string]any{"main": "main-1", "machine_id": "server"}); err != nil {
		t.Fatal(err)
	}
	if err := store.PutSetting(ctx, models.LaunchersManagedKey, []models.StoredLauncher{
		{ManagedLauncher: proto.ManagedLauncher{Name: "lark-settings", Agent: "claude", Model: "default-model"}},
	}); err != nil {
		t.Fatal(err)
	}
	if err := store.PutSetting(ctx, models.ModelRecordKey("assistant"), models.ModelRecord{
		Revision: 1,
		Binding:  assistantwire.ModelBinding{Provider: "launcher.claude", Model: "conversation-default", Effort: "medium"},
	}); err != nil {
		t.Fatal(err)
	}
	s := assistant.New(assistant.Options{
		Hub:     hub,
		Store:   func() assistant.Store { return store },
		Modules: []modapi.Module{},
		Logf:    safeBatchLogf(t),
	})
	key := models.ModelKey(models.PurposeLarkAgent)
	readRecord := func() models.ModelRecord {
		t.Helper()
		var r models.ModelRecord
		if _, err := store.Setting(ctx, models.ModelRecordKey(models.PurposeLarkAgent), &r); err != nil {
			t.Fatal(err)
		}
		return r
	}

	listed := callSettingsTool(ctx, s, "", map[string]any{"action": "list", "category": "model_config", "query": "lark"})
	if listed.IsError || !strings.Contains(toolResultText(listed), key) {
		t.Fatalf("list does not expose %s: %s", key, toolResultText(listed))
	}
	got := callSettingsTool(ctx, s, "", map[string]any{"action": "get", "key": key})
	if got.IsError || !strings.Contains(toolResultText(got), `"model":"conversation-default"`) {
		t.Fatalf("get did not read inherited binding: %s", toolResultText(got))
	}

	done := make(chan proto.ToolResult, 1)
	go func() {
		done <- callSettingsTool(ctx, s, "main-1", map[string]any{
			"action": "set",
			"key":    key,
			"value":  map[string]any{"provider": "launcher.lark-settings", "model": "kuka-t", "effort": "low"},
		})
	}()
	var card proto.Interaction
	waitCardCtx, cancelCard := context.WithTimeout(ctx, 5*time.Second)
	defer cancelCard()
	select {
	case card = <-hub.cards:
	case early := <-done:
		t.Fatalf("set returned without approval card: %+v (%s)", early.IsError, toolResultText(early))
	case <-waitCardCtx.Done():
		t.Fatal("timed out waiting for approval card")
	}
	if before := readRecord(); before.Revision != 0 || before.Binding.Model != "" {
		t.Fatalf("saved before approval: %+v", before)
	}
	answerCard(t, ctx, s, card.ID, true)
	waitCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	select {
	case result := <-done:
		if result.IsError {
			t.Fatalf("approved set failed: %s", toolResultText(result))
		}
	case <-waitCtx.Done():
		t.Fatal("approved set did not finish")
	}
	saved := readRecord()
	if saved.Revision != 1 || saved.Binding.Provider != "launcher.lark-settings" || saved.Binding.Model != "kuka-t" || saved.Binding.Effort != "low" {
		t.Fatalf("saved binding: %+v", saved)
	}

	// A sparse model/effort edit keeps the provider, and null restores inheritance with the same revision rules.
	req := httptest.NewRequest("PATCH", "/api/v1/model-config/purposes/"+models.PurposeLarkAgent, strings.NewReader(`{"revision":1,"model":"kuka-t","effort":"high"}`))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	s.ServeHTTP(w, req)
	if w.Code != 200 {
		t.Fatalf("web-equivalent sparse update: %d %s", w.Code, w.Body.String())
	}
	done = make(chan proto.ToolResult, 1)
	go func() {
		done <- s.Tool(ctx, assistant.ToolCall{
			Name:      "persona_settings",
			MachineID: "server",
			SessionID: "main-1",
			Arguments: json.RawMessage(`{"action":"set","key":"` + key + `","value":null}`),
		})
	}()
	card = awaitBatchCard(t, hub.batchTestHub)
	answerCard(t, ctx, s, card.ID, true)
	waitCtx2, cancel2 := context.WithTimeout(ctx, 5*time.Second)
	defer cancel2()
	select {
	case result := <-done:
		if result.IsError {
			t.Fatalf("approved reset failed: %s", toolResultText(result))
		}
	case <-waitCtx2.Done():
		t.Fatal("approved reset did not finish")
	}
	reset := readRecord()
	if reset.Revision != 3 || reset.Binding != (assistantwire.ModelBinding{}) {
		t.Fatalf("reset binding: %+v", reset)
	}
}
