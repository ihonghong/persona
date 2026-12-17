package integration_test

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/settings"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

func readOutboundComposeModeHTTP(t *testing.T, svc *assistant.Service) string {
	t.Helper()
	rec := assistantHTTPRequest(t, svc, http.MethodGet, "/api/v1/assistant", "assistant", "full", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/v1/assistant status=%d body=%s", rec.Code, rec.Body.String())
	}
	var view struct {
		OutboundComposeMode string `json:"outbound_compose_mode"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &view); err != nil {
		t.Fatal(err)
	}
	return view.OutboundComposeMode
}

func TestOutboundComposeModeCatalogTierAndLocalization(t *testing.T) {
	const key = "assistant.outbound_compose_mode"
	entry := settings.ManagerEntry(key, nil)
	if entry.Title == "" || entry.About == "" || entry.Value != `"off", "shadow" or "enforce" (default "off")` {
		t.Fatalf("catalog entry incomplete: %+v", entry)
	}
	if !strings.Contains(strings.ToLower(entry.About), "the default") {
		t.Fatalf("catalog About must state default-off behavior: %q", entry.About)
	}
	if got := settings.SettingRiskTier(key, "set", false, true); got != settings.Tier3HardRedLine {
		t.Fatalf("SettingRiskTier(%q) = %v, want Tier3HardRedLine", key, got)
	}
	if settings.InternalFleetAutoApproved(key) {
		t.Fatal("assistant.outbound_compose_mode must not be auto-approved without owner confirmation")
	}
	for _, lang := range []i18n.Lang{i18n.En, i18n.Ja, i18n.ZhHans} {
		for _, msgKey := range []string{
			"assistant-settings_tool.title_outbound_compose_mode",
			"assistant-settings_tool.change_outbound_compose_mode",
		} {
			got := i18n.T(lang, msgKey, i18n.Args{"before": "off", "after": "shadow"})
			if got == "" || got == msgKey {
				t.Fatalf("missing i18n copy for lang=%q key=%q (got %q)", lang, msgKey, got)
			}
		}
	}
}

func TestOutboundComposeModeHTTPPrecedenceAndSettingsTool(t *testing.T) {
	hub := newBatchTestHub("en", true, assistant.Device{ID: "server", Name: "Server", Home: "/home/dev", Online: true})
	store := newBoardIntegrationStore()
	svc := newBoardIntegrationService(t, hub, store)

	// 1. Default is off when both saved setting and manager.json omit outbound_compose_mode.
	if got := readOutboundComposeModeHTTP(t, svc); got != "off" {
		t.Fatalf("default outbound_compose_mode = %q, want off", got)
	}
	// 2. manager.json (Hello.Assistant.OutboundComposeMode) overrides default off when saved setting is unset.
	hub.outboundComposeMode = "shadow"
	if got := readOutboundComposeModeHTTP(t, svc); got != "shadow" {
		t.Fatalf("manager.json fallback outbound_compose_mode = %q, want shadow", got)
	}
	// 3. Explicit target and role guards on PUT /api/v1/assistant.
	for _, tc := range []struct {
		name, manager, role string
		want                int
	}{
		{"missing manager", "", "full", http.StatusBadRequest},
		{"wrong manager", "other-manager", "full", http.StatusForbidden},
		{"answer role", "assistant", "answer", http.StatusForbidden},
		{"extension role", "assistant", "extension", http.StatusForbidden},
	} {
		if rec := assistantHTTPRequest(t, svc, http.MethodPut, "/api/v1/assistant", tc.manager, tc.role, `{"outbound_compose_mode":"enforce"}`); rec.Code != tc.want {
			t.Fatalf("%s: status=%d want %d body=%s", tc.name, rec.Code, tc.want, rec.Body.String())
		}
	}
	// 4. Invalid values rejected with 400.
	for _, body := range []string{
		`{"outbound_compose_mode":"advisory"}`,
		`{"outbound_compose_mode":"strict"}`,
		`{"outbound_compose_mode":""}`,
		`{"outbound_compose_mode":"SHADOW"}`,
		`{"outbound_compose_mode":true}`,
		`{"outbound_compose_mode":123}`,
	} {
		if rec := assistantHTTPRequest(t, svc, http.MethodPut, "/api/v1/assistant", "assistant", "full", body); rec.Code != http.StatusBadRequest {
			t.Fatalf("invalid body %s status=%d, want 400", body, rec.Code)
		}
	}
	// 5. Saved setting overrides manager.json ("shadow"), and omitting or null preserves saved value.
	if rec := assistantHTTPRequest(t, svc, http.MethodPut, "/api/v1/assistant", "assistant", "full", `{"outbound_compose_mode":"enforce"}`); rec.Code != http.StatusOK {
		t.Fatalf("PUT enforce status=%d body=%s", rec.Code, rec.Body.String())
	}
	if got := readOutboundComposeModeHTTP(t, svc); got != "enforce" {
		t.Fatalf("saved setting failed to override manager.json: got %q, want enforce", got)
	}
	for _, preserveBody := range []string{`{}`, `{"outbound_compose_mode":null}`} {
		if rec := assistantHTTPRequest(t, svc, http.MethodPut, "/api/v1/assistant", "assistant", "full", preserveBody); rec.Code != http.StatusOK {
			t.Fatalf("PUT %s status=%d body=%s", preserveBody, rec.Code, rec.Body.String())
		}
		if got := readOutboundComposeModeHTTP(t, svc); got != "enforce" {
			t.Fatalf("PUT %s clobbered saved outbound_compose_mode: got %q, want enforce", preserveBody, got)
		}
	}
	// Saved "off" also overrides manager.json "shadow".
	if rec := assistantHTTPRequest(t, svc, http.MethodPut, "/api/v1/assistant", "assistant", "full", `{"outbound_compose_mode":"off"}`); rec.Code != http.StatusOK {
		t.Fatalf("PUT off status=%d body=%s", rec.Code, rec.Body.String())
	}
	if got := readOutboundComposeModeHTTP(t, svc); got != "off" {
		t.Fatalf("saved off failed to override manager.json shadow: got %q", got)
	}

	// 6. persona_settings get and invalid set rejection.
	res := svc.Tool(t.Context(), assistant.ToolCall{
		Name:      "persona_settings",
		MachineID: "server",
		SessionID: "main-1",
		Arguments: json.RawMessage(`{"action":"get","key":"assistant.outbound_compose_mode"}`),
	})
	if res.IsError || !strings.Contains(toolText(res), "off") {
		t.Fatalf("persona_settings get = err:%v %q", res.IsError, toolText(res))
	}
	bad := svc.Tool(t.Context(), assistant.ToolCall{
		Name:      "persona_settings",
		MachineID: "server",
		SessionID: "main-1",
		Arguments: json.RawMessage(`{"action":"set","key":"assistant.outbound_compose_mode","value":"advisory"}`),
	})
	if !bad.IsError || !strings.Contains(toolText(bad), "off, shadow or enforce") {
		t.Fatalf("invalid persona_settings set = err:%v %q", bad.IsError, toolText(bad))
	}

	// 7. persona_settings set pops a DecisionOutward approval card and persists the mode after Allow.
	sFleet, fHub, _, _, _, _ := newFleetHarness(t, true)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	done := make(chan proto.ToolResult, 1)
	go func() {
		done <- sFleet.Tool(ctx, assistant.ToolCall{
			Name:      "persona_settings",
			MachineID: "server",
			SessionID: "main-1",
			Arguments: json.RawMessage(`{"action":"set","key":"assistant.outbound_compose_mode","value":"shadow"}`),
		})
	}()
	select {
	case card := <-fHub.cards:
		if card.DecisionClass != proto.DecisionOutward {
			t.Fatalf("card DecisionClass = %q, want %q", card.DecisionClass, proto.DecisionOutward)
		}
		yes := true
		raw, _ := json.Marshal(proto.Resolution{Allow: &yes})
		if _, err := sFleet.Action(ctx, assistant.Action{Op: "answer", InteractionID: card.ID, Answer: raw}); err != nil {
			t.Fatalf("allow card err = %v", err)
		}
	case <-ctx.Done():
		t.Fatal("timed out waiting for DecisionOutward approval card")
	}
	select {
	case setRes := <-done:
		if setRes.IsError || !strings.Contains(toolText(setRes), "shadow") {
			t.Fatalf("persona_settings set after allow = err:%v %q", setRes.IsError, toolText(setRes))
		}
	case <-ctx.Done():
		t.Fatal("timed out waiting for persona_settings set result")
	}
	getRes := sFleet.Tool(t.Context(), assistant.ToolCall{
		Name:      "persona_settings",
		MachineID: "server",
		SessionID: "main-1",
		Arguments: json.RawMessage(`{"action":"get","key":"assistant.outbound_compose_mode"}`),
	})
	if getRes.IsError || !strings.Contains(toolText(getRes), "shadow") {
		t.Fatalf("persona_settings get after allow = err:%v %q", getRes.IsError, toolText(getRes))
	}
}
