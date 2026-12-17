package integration_test

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/settings"
	w "github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/proto"
)

type layoutHub struct {
	*labsTestHub
	changes atomic.Int32
}

func (h *layoutHub) Hello(ctx context.Context) (assistant.Hello, error) {
	hello, err := h.batchTestHub.Hello(ctx)
	hello.UIPlacementsOwner = w.UIPlacementOwnerRef{Kind: w.UIPlacementOwnerKindHubPublic, HubScope: "example", ManagerID: w.AssistantID}
	return hello, err
}

func (h *layoutHub) Broadcast(_ context.Context, b assistant.Broadcast) {
	var e w.UIPlacementChangedEvent
	if json.Unmarshal(b.Message, &e) == nil && e.Type == w.UIPlacementChangedType && e.Owner.HubScope == "example" && e.Revision != "" {
		h.changes.Add(1)
	}
}

func TestLayoutSettingsApprovalAndAutomaticUndo(t *testing.T) {
	const key = settings.UIPlacementsKey
	const target = `{"scope":"web:regular","region_id":"core/conversation.header","id":"core/conversation.tasks"}`
	const patch = `{"operations":[{"op":"set_visibility","target":` + target + `,"visibility":"hidden"}]}`
	for _, action := range []string{"set", "reset"} {
		if settings.SettingRiskTier(key, action, false, true) != settings.Tier1InternalReversible {
			t.Fatal(action)
		}
	}
	for _, mode := range []string{"approval", "guided", "autonomous"} {
		automatic := mode != "approval"
		ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
		defer cancel()
		h := &layoutHub{labsTestHub: &labsTestHub{batchTestHub: newBatchTestHub("en", automatic, assistant.Device{ID: "server", Online: true, Reachable: true})}}
		h.sessions["server"] = []proto.Session{{MachineID: "server", SessionID: "conv1", Assistant: true}}
		st := &labsTestStore{durableBatchMemStore: newDurableBatchMemStore()}
		if automatic {
			seedGuidedOwner(t, st, "conv1")
			if err := st.PutSetting(ctx, settings.ProfileKey, assistant.Settings{Main: "conv1", OrchestrationPolicy: mode, AutoApproveReversibleSettings: &automatic}); err != nil {
				t.Fatal(err)
			}
		}
		svc := assistant.New(assistant.Options{Hub: h, Store: func() assistant.Store { return st }, Modules: []modapi.Module{}, Logf: safeBatchLogf(t)})
		for _, q := range []string{"appearance", "layout", "placement"} {
			got := callSettingsTool(ctx, svc, "conv1", map[string]string{"action": "list", "query": q})
			if got.IsError || !strings.Contains(toolText(got), key) {
				t.Fatalf("missing %s: %s", q, toolText(got))
			}
		}
		get := func() string {
			got := callSettingsTool(ctx, svc, "conv1", map[string]string{"action": "get", "key": key})
			if got.IsError || !json.Valid([]byte(toolText(got))) {
				t.Fatalf("invalid get (%d bytes)", len(toolText(got)))
			}
			return toolText(got)
		}
		before := get()
		if mode == "autonomous" {
			requireAutomaticLabSet(t, svc, h.labsTestHub, key, patch)
			if get() == before || h.changes.Load() != 1 {
				t.Fatal("autonomous edit failed")
			}
			request := func(method, path string) *httptest.ResponseRecorder {
				req := httptest.NewRequestWithContext(ctx, method, "/api/v1/assistant/autonomy/audit"+path, nil)
				req.Header.Set(assistant.RoleHeader, "full")
				rec := httptest.NewRecorder()
				svc.ServeHTTP(rec, req)
				return rec
			}
			var list w.AutonomousAuditList
			rec := request("GET", "")
			if json.Unmarshal(rec.Body.Bytes(), &list) != nil || len(list.Entries) != 1 || !list.Entries[0].Reversible {
				t.Fatalf("missing reversible audit: %s", rec.Body)
			}
			if rb := request("POST", "/"+string(list.Entries[0].ID)+"/rollback"); rb.Code != 200 || get() != before || h.changes.Load() != 2 {
				t.Fatalf("rollback: %s", rb.Body)
			}
			continue
		}
		if automatic {
			requireAutomaticLabSet(t, svc, h.labsTestHub, key, patch)
			if len(st.auditRecords()) != 1 || h.changes.Load() != 1 || get() == before {
				t.Fatal("missing audited change")
			}
			rec := st.auditRecords()[0]
			requireReversibleOutcome(t, rec, "saved")
			restore := requireReversibleRestore(t, rec)
			if r := callSettingsTool(ctx, svc, "conv1", restore.Arguments); r.IsError || get() != before {
				t.Fatalf("restore: %s", toolText(r))
			}
			if r := callSettingsTool(ctx, svc, "conv1", restore.Arguments); !r.IsError {
				t.Fatal("replayed restore")
			}
			requireAutomaticLabSet(t, svc, h.labsTestHub, key, patch)
			if r := callLabSetting(ctx, svc, "reset", key, target); r.IsError || get() != before || h.pendingCardCount() != 0 || h.changes.Load() != 4 {
				t.Fatalf("reset: %s", toolText(r))
			}
			continue
		}
		card := requireLabApproval(t, svc, h.labsTestHub, key, patch, false)
		if !strings.Contains(card.Summary, "Conversation header (web:regular) · Tasks · Pinned → Hidden") || h.changes.Load() != 0 || get() != before {
			t.Fatal(card.Summary)
		}
		requireLabApproval(t, svc, h.labsTestHub, key, patch, true)
		if h.changes.Load() != 1 || get() == before {
			t.Fatal("approved change not saved")
		}
		if r := callLabSetting(ctx, svc, "set", key, patch); r.IsError || !strings.Contains(toolText(r), "unchanged") || h.pendingCardCount() != 0 || h.changes.Load() != 1 {
			t.Fatal(toolText(r))
		}
	}
}
