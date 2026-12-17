package integration_test

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestBudgetSettingsDefaultsPersonaSettingsAndPUT(t *testing.T) {
	hub := newBatchTestHub("en", false)
	store := &platformtest.MemStore{}
	s := newBatchService(t, hub, store)
	ctx := t.Context()
	get := func(key string) string {
		t.Helper()
		res := callSettingsTool(ctx, s, "main-1", map[string]any{"action": "get", "key": key})
		if res.IsError {
			t.Fatalf("get %s: %s", key, toolText(res))
		}
		return strings.TrimSpace(toolText(res))
	}
	for key, want := range map[string]string{
		"assistant.tool_startup_budget_bytes":       "20000",
		"assistant.tool_discovery_budget_bytes":     "40000",
		"assistant.pinned_skill_summary_bytes":      "8192",
		"assistant.pinned_skill_summary_item_bytes": "2048",
	} {
		if got := get(key); got != want {
			t.Fatalf("default %s = %q, want %q", key, got, want)
		}
	}
	rec := assistantHTTPRequest(t, s, http.MethodGet, "/api/v1/assistant", "", "", "")
	var view map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &view); err != nil || rec.Code != http.StatusOK ||
		view["tool_startup_budget_bytes"] != float64(20000) || view["tool_discovery_budget_bytes"] != float64(40000) ||
		view["pinned_skill_summary_bytes"] != float64(8192) || view["pinned_skill_summary_item_bytes"] != float64(2048) {
		t.Fatalf("default view: status=%d body=%s err=%v", rec.Code, rec.Body.String(), err)
	}
	for _, c := range []struct{ key, value string }{
		{"assistant.tool_startup_budget_bytes", "1023"}, {"assistant.tool_startup_budget_bytes", "128001"},
		{"assistant.tool_discovery_budget_bytes", "1023"}, {"assistant.tool_discovery_budget_bytes", "128001"},
		{"assistant.pinned_skill_summary_bytes", "1023"}, {"assistant.pinned_skill_summary_bytes", "32769"},
		{"assistant.pinned_skill_summary_item_bytes", "255"}, {"assistant.pinned_skill_summary_item_bytes", "8193"},
	} {
		res := callSettingsTool(ctx, s, "main-1", map[string]any{"action": "set", "key": c.key, "value": json.RawMessage(c.value)})
		if !res.IsError || strings.Contains(toolText(res), "no setting") {
			t.Fatalf("invalid set %s=%s: err=%v %q", c.key, c.value, res.IsError, toolText(res))
		}
	}
	done := make(chan proto.ToolResult, 1)
	go func() {
		done <- callSettingsTool(ctx, s, "main-1", map[string]any{"action": "set", "key": "assistant.tool_startup_budget_bytes", "value": 16000})
	}()
	card := awaitBatchCard(t, hub)
	answerCard(t, ctx, s, card.ID, true)
	select {
	case res := <-done:
		if res.IsError || strings.TrimSpace(toolText(res)) == "" {
			t.Fatalf("valid set: err=%v %q", res.IsError, toolText(res))
		}
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for persona_settings set")
	}
	if got := get("assistant.tool_startup_budget_bytes"); got != "16000" {
		t.Fatalf("set value = %q, want 16000", got)
	}
	for _, body := range []string{
		`{"tool_startup_budget_bytes":1023}`, `{"tool_startup_budget_bytes":128001}`,
		`{"tool_discovery_budget_bytes":1023}`, `{"tool_discovery_budget_bytes":128001}`,
		`{"pinned_skill_summary_bytes":1023}`, `{"pinned_skill_summary_bytes":32769}`,
		`{"pinned_skill_summary_item_bytes":255}`, `{"pinned_skill_summary_item_bytes":8193}`,
	} {
		if rec := assistantHTTPRequest(t, s, http.MethodPut, "/api/v1/assistant", "assistant", "full", body); rec.Code != http.StatusBadRequest {
			t.Fatalf("invalid PUT %s: %d %s", body, rec.Code, rec.Body.String())
		}
	}
	body := `{"tool_startup_budget_bytes":12000,"tool_discovery_budget_bytes":30000,"pinned_skill_summary_bytes":12288,"pinned_skill_summary_item_bytes":3072}`
	if rec := assistantHTTPRequest(t, s, http.MethodPut, "/api/v1/assistant", "assistant", "full", body); rec.Code != http.StatusOK {
		t.Fatalf("valid PUT: %d %s", rec.Code, rec.Body.String())
	}
	for key, want := range map[string]string{
		"assistant.tool_startup_budget_bytes":       "12000",
		"assistant.tool_discovery_budget_bytes":     "30000",
		"assistant.pinned_skill_summary_bytes":      "12288",
		"assistant.pinned_skill_summary_item_bytes": "3072",
	} {
		if got := get(key); got != want {
			t.Fatalf("after PUT %s = %q, want %q", key, got, want)
		}
	}
}
