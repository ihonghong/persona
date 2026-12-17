package integration_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/devices"
	"github.com/nwverse/persona/server/internal/modapi"
)

func TestMCPDiscoverySettingsInvalidation(t *testing.T) {
	hub := newBatchTestHub("en", false)
	store := &platformtest.MemStore{}
	if err := store.PutSetting(t.Context(), "assistant", json.RawMessage(`{"todos_v2":false,"tasks_kernel":false,"settings_v2":false}`)); err != nil {
		t.Fatal(err)
	}
	s := assistant.New(assistant.Options{Hub: hub, Devices: devices.New(devices.Options{}), Store: func() assistant.Store { return store }, Modules: []modapi.Module{}})
	list := func(t *testing.T) assistantwire.MCPToolsReply {
		t.Helper()
		out, handled, err := s.NodeRequest(t.Context(), "server", assistantwire.NodeMCPTools, json.RawMessage(`{"session_id":"ordinary"}`))
		if err != nil || !handled {
			t.Fatalf("discovery: handled=%v, %v", handled, err)
		}
		body, err := json.Marshal(out)
		if err != nil {
			t.Fatal(err)
		}
		var reply assistantwire.MCPToolsReply
		if err := json.Unmarshal(body, &reply); err != nil || reply.Revision == "" || reply.Error != "" || len(reply.Tools) == 0 {
			t.Fatalf("discovery reply: %+v, %v", reply, err)
		}
		return reply
	}
	for _, tc := range []struct {
		name    string
		patch   string
		status  int
		changes bool
	}{
		{"unrelated preferences", `{"cache_keepalive_minutes":19,"visual_answers_density":"compact","todos_v2_quiet_hours":"22:00-07:00"}`, http.StatusOK, false},
		{"explicit defaults", `{"work_guide":true,"dashboards":false,"settings_v2":true,"tasks_kernel":true,"todos_v2":true}`, http.StatusOK, false},
		{"work guide", `{"work_guide":false}`, http.StatusOK, true},
		{"dashboards", `{"dashboards":true}`, http.StatusOK, true},
		{"same dashboards value", `{"dashboards":true}`, http.StatusOK, false},
		{"accept retired settings v2 shell", `{"settings_v2":false}`, http.StatusOK, false},
		{"acknowledge settings v2", `{"settings_v2":true}`, http.StatusOK, false},
		{"disable tasks kernel", `{"tasks_kernel":false}`, http.StatusConflict, false},
		{"reset tasks kernel", `{"tasks_kernel":null}`, http.StatusOK, false},
		{"accept retired todos v2 shell", `{"todos_v2":false}`, http.StatusOK, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			before := list(t)
			r := httptest.NewRequest(http.MethodPut, "/api/v1/assistant?manager=assistant", strings.NewReader(tc.patch)).WithContext(t.Context())
			w := httptest.NewRecorder()
			s.ServeHTTP(w, r)
			if w.Code != tc.status {
				t.Fatalf("save settings: %d %s, want %d", w.Code, w.Body, tc.status)
			}
			if after := list(t); (after.Revision != before.Revision) != tc.changes {
				t.Fatalf("discovery revision changed = %t, want %t", after.Revision != before.Revision, tc.changes)
			}
		})
	}
	// MCP tool folding defaults on (#23568): an unset tool_folding reads as on via
	// toolfold.ToolFoldingEnabled; explicit false is the byte-identical rollback path.
	if !s.ToolFoldingOn(t.Context()) {
		t.Fatal("folding must default to on")
	}
	// Stateful sequence on the same service: with the unset default now on, saving explicit false first changes
	// the advertised catalog and advances the revision; the remaining transitions are off->on, same value, on->off.
	for _, tc := range []struct{ on, changes bool }{{false, true}, {true, true}, {true, false}, {false, true}} {
		before := list(t)
		if err := s.SaveToolFolding(t.Context(), tc.on); err != nil {
			t.Fatal(err)
		}
		if after := list(t); (after.Revision != before.Revision) != tc.changes {
			t.Fatalf("saving folding=%t changed the discovery revision = %t, want %t", tc.on, after.Revision != before.Revision, tc.changes)
		}
	}
	before := list(t)
	s.ProfileChanged(t.Context())
	if after := list(t); after.Revision != before.Revision {
		t.Fatal("a profile refresh with the same locale advanced the discovery cursor")
	}
	hub.mu.Lock()
	hub.locale = "ja"
	hub.mu.Unlock()
	s.ProfileChanged(t.Context())
	if after := list(t); after.Revision == before.Revision || after.ToolLanguage != "ja" {
		t.Fatalf("locale refresh: revision changed = %t, language = %q", after.Revision != before.Revision, after.ToolLanguage)
	}
}

// TestSettingsV2ShellWriteGuards covers the contract left after the settings_v2
// boolean shell graduated with the protocol-2 floor. The opt-out 409 and its
// explicit-manager target gate are retired, so a boolean compat write is accepted
// without a manager header; the retained L3 field still decodes only as a boolean,
// and the generic read-only role guard still rejects writes.
func TestSettingsV2ShellWriteGuards(t *testing.T) {
	const manager = assistantwire.AssistantID
	for _, tc := range []struct {
		name, target, role, body string
		status                   int
		rejected                 bool
	}{
		{"string before manager check", "another", "full", `{"settings_v2":"false"}`, http.StatusBadRequest, true},
		{"number", manager, "full", `{"settings_v2":1}`, http.StatusBadRequest, true},
		{"missing manager true accepted", "", "full", `{"settings_v2":true}`, http.StatusOK, false},
		{"missing manager false accepted", "", "full", `{"settings_v2":false}`, http.StatusOK, false},
		{"different manager accepted", "another", "full", `{"settings_v2":false}`, http.StatusOK, false},
		{"read-only role", manager, "read", `{"settings_v2":false}`, http.StatusForbidden, true},
	} {
		for _, method := range []string{http.MethodPut, http.MethodPatch} {
			t.Run(method+"/"+tc.name, func(t *testing.T) {
				store := &platformtest.MemStore{}
				s := assistant.New(assistant.Options{Hub: newBatchTestHub("en", false), Devices: devices.New(devices.Options{}), Store: func() assistant.Store { return store }, Modules: []modapi.Module{}})
				r := httptest.NewRequestWithContext(t.Context(), method, "/api/v1/assistant", strings.NewReader(tc.body))
				r.Header.Set(assistantwire.ManagerHeader, tc.target)
				r.Header.Set(assistant.RoleHeader, tc.role)
				w := httptest.NewRecorder()
				s.ServeHTTP(w, r)
				if w.Code != tc.status {
					t.Fatalf("%s: %d %s, want %d", method, w.Code, w.Body, tc.status)
				}
				var raw json.RawMessage
				if ok, err := store.Setting(t.Context(), "assistant", &raw); err != nil {
					t.Fatal(err)
				} else if tc.rejected && ok {
					t.Fatalf("a rejected patch saved settings: %s", raw)
				}
			})
		}
	}
}
