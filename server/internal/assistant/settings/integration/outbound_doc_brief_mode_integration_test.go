package integration_test

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	approvalops "github.com/nwverse/persona/server/internal/approval"
	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/knowledge"
	"github.com/nwverse/persona/server/internal/assistant/outboundcomposeadapt"
	"github.com/nwverse/persona/server/internal/assistant/settings"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/connectorwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/visiblewrite"
)

func readOutboundDocBriefModeHTTP(t *testing.T, svc *assistant.Service) string {
	t.Helper()
	rec := assistantHTTPRequest(t, svc, http.MethodGet, "/api/v1/assistant", "assistant", "full", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/v1/assistant status=%d body=%s", rec.Code, rec.Body.String())
	}
	var view struct {
		OutboundDocBriefMode string `json:"outbound_doc_brief_mode"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &view); err != nil {
		t.Fatal(err)
	}
	return view.OutboundDocBriefMode
}

func TestOutboundDocBriefModeCatalogTierAndLocalization(t *testing.T) {
	const key = "assistant.outbound_doc_brief_mode"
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
		t.Fatal("assistant.outbound_doc_brief_mode must not be auto-approved without owner confirmation")
	}
	for _, lang := range []i18n.Lang{i18n.En, i18n.Ja, i18n.ZhHans} {
		for _, msgKey := range []string{
			"assistant-settings_tool.title_outbound_doc_brief_mode",
			"assistant-settings_tool.change_outbound_doc_brief_mode",
			"assistant-outbound.doc_stale_local_hint",
		} {
			got := i18n.T(lang, msgKey, i18n.Args{"before": "off", "after": "shadow"})
			if got == "" || got == msgKey {
				t.Fatalf("missing i18n copy for lang=%q key=%q (got %q)", lang, msgKey, got)
			}
		}
	}
}

func TestOutboundDocBriefModeHTTPPrecedenceIndependenceAndSettingsTool(t *testing.T) {
	hub := newBatchTestHub("en", true, assistant.Device{ID: "server", Name: "Server", Home: "/home/dev", Online: true})
	store := newBoardIntegrationStore()
	svc := newBoardIntegrationService(t, hub, store)

	// 1. Default is off when both saved setting and manager.json omit outbound_doc_brief_mode.
	if got := readOutboundDocBriefModeHTTP(t, svc); got != "off" {
		t.Fatalf("default outbound_doc_brief_mode = %q, want off", got)
	}
	// 2. manager.json (Hello.Assistant.OutboundDocBriefMode) overrides default off when saved setting is unset.
	hub.outboundDocBriefMode = "shadow"
	if got := readOutboundDocBriefModeHTTP(t, svc); got != "shadow" {
		t.Fatalf("manager.json fallback outbound_doc_brief_mode = %q, want shadow", got)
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
		if rec := assistantHTTPRequest(t, svc, http.MethodPut, "/api/v1/assistant", tc.manager, tc.role, `{"outbound_doc_brief_mode":"enforce"}`); rec.Code != tc.want {
			t.Fatalf("%s: status=%d want %d body=%s", tc.name, rec.Code, tc.want, rec.Body.String())
		}
	}
	// 4. Invalid values rejected with 400.
	for _, body := range []string{
		`{"outbound_doc_brief_mode":"advisory"}`,
		`{"outbound_doc_brief_mode":"strict"}`,
		`{"outbound_doc_brief_mode":""}`,
		`{"outbound_doc_brief_mode":"ENFORCE"}`,
		`{"outbound_doc_brief_mode":true}`,
		`{"outbound_doc_brief_mode":123}`,
	} {
		if rec := assistantHTTPRequest(t, svc, http.MethodPut, "/api/v1/assistant", "assistant", "full", body); rec.Code != http.StatusBadRequest {
			t.Fatalf("invalid body %s status=%d, want 400", body, rec.Code)
		}
	}
	// 5. Saved setting overrides manager.json ("shadow"), preserves on {} / null, and stays independent
	//    of assistant.outbound_compose_mode.
	if rec := assistantHTTPRequest(t, svc, http.MethodPut, "/api/v1/assistant", "assistant", "full", `{"outbound_doc_brief_mode":"enforce"}`); rec.Code != http.StatusOK {
		t.Fatalf("PUT doc_brief enforce status=%d body=%s", rec.Code, rec.Body.String())
	}
	if got := readOutboundDocBriefModeHTTP(t, svc); got != "enforce" {
		t.Fatalf("saved doc_brief failed to override manager.json: got %q, want enforce", got)
	}
	if got := readOutboundComposeModeHTTP(t, svc); got != "off" {
		t.Fatalf("enabling outbound_doc_brief_mode mutated outbound_compose_mode to %q, want off", got)
	}
	if rec := assistantHTTPRequest(t, svc, http.MethodPut, "/api/v1/assistant", "assistant", "full", `{"outbound_compose_mode":"shadow"}`); rec.Code != http.StatusOK {
		t.Fatalf("PUT compose shadow status=%d body=%s", rec.Code, rec.Body.String())
	}
	if got := readOutboundDocBriefModeHTTP(t, svc); got != "enforce" {
		t.Fatalf("updating outbound_compose_mode clobbered outbound_doc_brief_mode to %q, want enforce", got)
	}
	for _, preserveBody := range []string{`{}`, `{"outbound_doc_brief_mode":null}`} {
		if rec := assistantHTTPRequest(t, svc, http.MethodPut, "/api/v1/assistant", "assistant", "full", preserveBody); rec.Code != http.StatusOK {
			t.Fatalf("PUT %s status=%d body=%s", preserveBody, rec.Code, rec.Body.String())
		}
		if got := readOutboundDocBriefModeHTTP(t, svc); got != "enforce" {
			t.Fatalf("PUT %s clobbered saved outbound_doc_brief_mode: got %q, want enforce", preserveBody, got)
		}
	}
	// Saved "off" overrides manager.json "shadow" without touching outbound_compose_mode ("shadow").
	if rec := assistantHTTPRequest(t, svc, http.MethodPut, "/api/v1/assistant", "assistant", "full", `{"outbound_doc_brief_mode":"off"}`); rec.Code != http.StatusOK {
		t.Fatalf("PUT off status=%d body=%s", rec.Code, rec.Body.String())
	}
	if got := readOutboundDocBriefModeHTTP(t, svc); got != "off" {
		t.Fatalf("saved off failed to override manager.json shadow: got %q", got)
	}
	if got := readOutboundComposeModeHTTP(t, svc); got != "shadow" {
		t.Fatalf("disabling outbound_doc_brief_mode mutated outbound_compose_mode to %q, want shadow", got)
	}

	// 6. persona_settings get and invalid set rejection.
	res := svc.Tool(t.Context(), assistant.ToolCall{
		Name:      "persona_settings",
		MachineID: "server",
		SessionID: "main-1",
		Arguments: json.RawMessage(`{"action":"get","key":"assistant.outbound_doc_brief_mode"}`),
	})
	if res.IsError || !strings.Contains(toolText(res), "off") {
		t.Fatalf("persona_settings get = err:%v %q", res.IsError, toolText(res))
	}
	bad := svc.Tool(t.Context(), assistant.ToolCall{
		Name:      "persona_settings",
		MachineID: "server",
		SessionID: "main-1",
		Arguments: json.RawMessage(`{"action":"set","key":"assistant.outbound_doc_brief_mode","value":"advisory"}`),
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
			Arguments: json.RawMessage(`{"action":"set","key":"assistant.outbound_doc_brief_mode","value":"shadow"}`),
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
		Arguments: json.RawMessage(`{"action":"get","key":"assistant.outbound_doc_brief_mode"}`),
	})
	if getRes.IsError || !strings.Contains(toolText(getRes), "shadow") {
		t.Fatalf("persona_settings get after allow = err:%v %q", getRes.IsError, toolText(getRes))
	}
}

type docBriefCardTestHub struct {
	*batchTestHub
}

func (h *docBriefCardTestHub) AppCall(_ context.Context, call assistant.AppCall) (json.RawMessage, error) {
	if call.AppID != assistantwire.AppInbox {
		return json.RawMessage(`{}`), nil
	}
	switch call.Method {
	case assistantwire.InboxConfigMethod:
		return json.Marshal(assistantwire.InboxConfig{})
	case assistantwire.InboxOutboundPrepare:
		return json.Marshal(assistantwire.InboxOutboundPrepareResult{
			HasCapOutboundSend: true,
			Options: []assistantwire.InboxOutboundOption{
				{
					Key:            proto.SenderKey("larkcli:bot"),
					Connector:      "larkcli",
					OptionKey:      "bot",
					Label:          "Bot (larkcli)",
					Identity:       connectorwire.OutboundIdentityBot,
					ChatScope:      connectorwire.OutboundChatScopeGroup,
					DispatchTarget: "oc_group_1",
					ResolvedTarget: "oc_group_1",
					ResolvedName:   "Proposal Review Group",
				},
			},
		})
	case assistantwire.InboxChatTitle:
		return json.Marshal(map[string]string{"title": "Proposal Review Group"})
	default:
		return json.RawMessage(`{}`), nil
	}
}

type docBriefRecordNodeSentExt struct {
	assistant.ExtensionTools
}

func (*docBriefRecordNodeSentExt) RecordNodeSent(context.Context, string, json.RawMessage) (any, error) {
	return map[string]any{"ok": true}, nil
}

func TestMessageSendStaleDocLocalHintEndToEndAcrossModes(t *testing.T) {
	kbDir := t.TempDir()
	staleURL := "https://team.feishu.cn/docx/doxcnStaleCard1"
	if !outboundcomposeadapt.NewDocWriteLedger(kbDir, nil).Record(
		staleURL, time.Now().UTC().Add(-9*24*time.Hour), "rev1",
		visiblewrite.ProvenanceAgent, "lark-cli", "acct-work", visiblewrite.PrivacyExternalShared,
	) {
		t.Fatal("failed to seed stale agent doc record")
	}

	baseHub := newBatchTestHub("en", false, assistant.Device{ID: "server", Name: "Server", Home: "/srv/dev", Online: true})
	baseHub.sessions["server"] = []proto.Session{
		{SessionID: "main-1", MachineID: "server", Assistant: true, Status: proto.StatusIdle, Cwd: "/srv/dev/code"},
	}
	hub := &docBriefCardTestHub{batchTestHub: baseHub}
	store := newDurableBatchMemStore()
	if err := store.PutSetting(t.Context(), "assistant", map[string]any{
		"machine_id": "server",
		"main":       "main-1",
	}); err != nil {
		t.Fatal(err)
	}
	svc := assistant.New(assistant.Options{
		Hub:     hub,
		Store:   func() assistant.Store { return store },
		KB:      &knowledge.Options{Dir: kbDir},
		Modules: []modapi.Module{},
		Logf:    safeBatchLogf(t),
	})

	type cardSnapshot struct {
		summary             string
		editableText        string
		frozenEditableText  string
		approvedPayloadHash string
		telemetryLint       *proto.VoiceLintReport
		composeAnnotated    bool
	}
	msgText := "Please review the proposal doc " + staleURL + " before Friday sign-off."
	wantHint := i18n.T(i18n.En, "assistant-outbound.doc_stale_local_hint")

	runSend := func(mode, sourceAcct, key string) cardSnapshot {
		t.Helper()
		if rec := assistantHTTPRequest(t, svc, http.MethodPut, "/api/v1/assistant", "assistant", "full", `{"outbound_doc_brief_mode":"`+mode+`"}`); rec.Code != http.StatusOK {
			t.Fatalf("PUT mode %s status=%d body=%s", mode, rec.Code, rec.Body.String())
		}
		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		defer cancel()
		args, err := json.Marshal(map[string]any{
			"channel":         "larkcli",
			"target":          "oc_group_1",
			"text":            msgText,
			"idempotency_key": key,
			"source_account":  sourceAcct,
		})
		if err != nil {
			t.Fatal(err)
		}
		done := make(chan proto.ToolResult, 1)
		go func() {
			done <- svc.Tool(ctx, assistant.ToolCall{
				Name:      "message_send",
				MachineID: "server",
				SessionID: "main-1",
				Arguments: args,
			})
		}()
		var card proto.Interaction
		select {
		case card = <-hub.cards:
		case <-ctx.Done():
			t.Fatalf("timed out waiting for message_send card in mode %s", mode)
		}
		_, _, _, envBytes, ok, err := store.GetPreparedApproval(ctx, card.ID)
		if err != nil || !ok {
			t.Fatalf("GetPreparedApproval(%s) = ok:%v err:%v", card.ID, ok, err)
		}
		var dur approvalops.Durable
		if err := json.Unmarshal(envBytes, &dur); err != nil {
			t.Fatalf("unmarshal durable envelope: %v", err)
		}
		var meta struct {
			FrozenEditableText  string                 `json:"frozen_editable_text"`
			ApprovedPayloadHash string                 `json:"approved_payload_hash"`
			TelemetryLintReport *proto.VoiceLintReport `json:"telemetry_lint_report"`
			ComposeAnnotated    bool                   `json:"compose_annotated"`
		}
		if err := json.Unmarshal(dur.Meta(), &meta); err != nil {
			t.Fatalf("unmarshal durable meta: %v", err)
		}
		no := false
		rawAns, _ := json.Marshal(proto.Resolution{Allow: &no})
		if _, err := svc.Action(ctx, assistant.Action{Op: "answer", InteractionID: card.ID, Answer: rawAns}); err != nil {
			t.Fatalf("deny card err = %v", err)
		}
		select {
		case <-done:
		case <-ctx.Done():
			t.Fatalf("timed out waiting for message_send exit in mode %s", mode)
		}
		return cardSnapshot{
			summary:             card.Summary,
			editableText:        card.EditableText,
			frozenEditableText:  meta.FrozenEditableText,
			approvedPayloadHash: meta.ApprovedPayloadHash,
			telemetryLint:       meta.TelemetryLintReport,
			composeAnnotated:    meta.ComposeAnnotated,
		}
	}

	offSnap := runSend("off", "acct-work", "k_off")
	if strings.Contains(offSnap.summary, wantHint) {
		t.Fatalf("off mode must NOT show stale-doc hint in summary:\n%s", offSnap.summary)
	}
	if offSnap.approvedPayloadHash == "" || offSnap.editableText != msgText {
		t.Fatalf("unexpected off baseline: editable=%q hash=%q", offSnap.editableText, offSnap.approvedPayloadHash)
	}

	shadowSnap := runSend("shadow", "acct-work", "k_shadow")
	if strings.Contains(shadowSnap.summary, wantHint) {
		t.Fatalf("shadow mode must NOT alter approval card summary:\n%s", shadowSnap.summary)
	}
	if shadowSnap.editableText != offSnap.editableText ||
		shadowSnap.frozenEditableText != offSnap.frozenEditableText ||
		shadowSnap.approvedPayloadHash != offSnap.approvedPayloadHash ||
		shadowSnap.composeAnnotated != offSnap.composeAnnotated ||
		!reflect.DeepEqual(shadowSnap.telemetryLint, offSnap.telemetryLint) {
		t.Fatalf("shadow mode mutated payload/hash/telemetry invariants:\noff=%+v\nshadow=%+v", offSnap, shadowSnap)
	}

	enforceSnap := runSend("enforce", "acct-work", "k_enforce")
	hintIdx := strings.Index(enforceSnap.summary, wantHint)
	bodyIdx := strings.Index(enforceSnap.summary, msgText)
	if hintIdx < 0 || bodyIdx < 0 || hintIdx >= bodyIdx {
		t.Fatalf("enforce mode must prepend localized stale-doc hint above message body:\n%s", enforceSnap.summary)
	}
	if enforceSnap.editableText != offSnap.editableText ||
		enforceSnap.frozenEditableText != offSnap.frozenEditableText ||
		enforceSnap.approvedPayloadHash != offSnap.approvedPayloadHash ||
		enforceSnap.composeAnnotated != offSnap.composeAnnotated ||
		!reflect.DeepEqual(enforceSnap.telemetryLint, offSnap.telemetryLint) {
		t.Fatalf("enforce mode stale-doc hint mutated EditableText/ApprovedPayloadHash/TelemetryLintReport/ComposeAnnotated:\noff=%+v\nenforce=%+v", offSnap, enforceSnap)
	}

	// Strict account isolation (I6): a different source_account must NOT surface acct-work's stale-doc hint.
	otherAcctSnap := runSend("enforce", "acct-other", "k_other_acct")
	if strings.Contains(otherAcctSnap.summary, wantHint) {
		t.Fatalf("enforce mode leaked acct-work stale-doc hint to acct-other:\n%s", otherAcctSnap.summary)
	}
}

func TestMethodLarkSentDocLedgerModePrivacyAndAccountGating(t *testing.T) {
	kbDir := t.TempDir()
	ledgerFile := filepath.Join(kbDir, "outbound_doc_writes.jsonl")

	hub := newFleetTestHub(false, assistant.Device{ID: "server", Name: "Server", Home: "/srv/dev", Online: true, Reachable: true})
	hub.sessions["server"] = []proto.Session{
		{SessionID: "main-1", MachineID: "server", Assistant: true, Status: proto.StatusIdle, Cwd: "/srv/dev/code"},
		{SessionID: "health-1", MachineID: "server", Assistant: true, Status: proto.StatusIdle, Cwd: "/srv/dev/.persona/health", Space: "health"},
	}
	store := newFleetTestStore()
	if err := store.PutSetting(t.Context(), "assistant", map[string]any{
		"machine_id": "server",
		"main":       "main-1",
	}); err != nil {
		t.Fatal(err)
	}
	svc := assistant.New(assistant.Options{
		Hub:     hub,
		Store:   func() assistant.Store { return store },
		Devices: &fleetTestDevices{hub: hub},
		KB:      &knowledge.Options{Dir: kbDir},
		Modules: []modapi.Module{},
		Logf:    safeBatchLogf(t),
	})
	svc.SetExtensions(&docBriefRecordNodeSentExt{})

	sendNodeDocWrite := func(sessionID, docToken, account string) {
		t.Helper()
		raw, err := json.Marshal(proto.LarkSent{
			Command:   "lark-cli",
			Method:    http.MethodPost,
			Path:      "/open-apis/docx/v1/documents/" + docToken + "/blocks/blk_1/children",
			SessionID: sessionID,
			Account:   account,
		})
		if err != nil {
			t.Fatal(err)
		}
		_, handled, err := svc.NodeRequest(t.Context(), "server", proto.MethodLarkSent, raw)
		if !handled || err != nil {
			t.Fatalf("NodeRequest(MethodLarkSent) handled=%v err=%v", handled, err)
		}
	}

	// 1. Default mode off: MethodLarkSent must NOT record into DocWriteLedger or create disk file.
	sendNodeDocWrite("main-1", "doxcnOffMode1", "acct-work")
	if _, err := os.Stat(ledgerFile); !os.IsNotExist(err) {
		t.Fatalf("outbound_doc_writes.jsonl must not be created when mode is off (err=%v)", err)
	}

	// Enable enforce mode.
	if rec := assistantHTTPRequest(t, svc, http.MethodPut, "/api/v1/assistant", "assistant", "full", `{"outbound_doc_brief_mode":"enforce"}`); rec.Code != http.StatusOK {
		t.Fatalf("PUT enforce status=%d body=%s", rec.Code, rec.Body.String())
	}

	// 2. Restricted health-space session (NoKBWrite / HideFromExtensions / Redact): must NOT record.
	sendNodeDocWrite("health-1", "doxcnHealthPriv1", "acct-work")
	if _, err := os.Stat(ledgerFile); !os.IsNotExist(err) {
		t.Fatalf("restricted health session write must not be recorded in DocWriteLedger (err=%v)", err)
	}

	// 3. Normal work session with routed account: recorded and strictly account-isolated on reload.
	sendNodeDocWrite("main-1", "doxcnNodeGate1", "acct-work")
	reloaded := outboundcomposeadapt.NewDocWriteLedger(kbDir, nil)
	if rec, ok := reloaded.Lookup("https://team.feishu.cn/docx/doxcnNodeGate1", "acct-work", visiblewrite.PrivacyExternalShared); !ok || rec.Origin() != visiblewrite.ProvenanceAgent {
		t.Fatalf("expected normal work session write recorded for acct-work, got ok=%v rec=%+v", ok, rec)
	}
	if _, ok := reloaded.Lookup("https://team.feishu.cn/docx/doxcnNodeGate1", "acct-other", visiblewrite.PrivacyExternalShared); ok {
		t.Fatal("MethodLarkSent account record leaked across acct-work -> acct-other")
	}
	if _, ok := reloaded.Lookup("https://team.feishu.cn/docx/doxcnNodeGate1", "", visiblewrite.PrivacyExternalShared); ok {
		t.Fatal("MethodLarkSent account record leaked to untagged lookup")
	}
	if _, ok := reloaded.Lookup("https://team.feishu.cn/docx/doxcnHealthPriv1", "acct-work", visiblewrite.PrivacyExternalShared); ok {
		t.Fatal("restricted health session doc write unexpectedly found in ledger")
	}
}
