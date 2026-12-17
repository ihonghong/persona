package assistant

import (
	"encoding/json"
	"net/http"
	"slices"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
)

func TestTasksGASettingsLifecycle(t *testing.T) {
	store := &memStore{}
	mustDo(t, store.PutSetting(t.Context(), settingsKey, json.RawMessage(`{"todos_v2":false,"tasks_kernel":false}`)))
	hub := newFakeHub().withMachine()
	service := newServiceOn(t, hub, store)
	service.id = "example-manager"
	check := func(s *Service, method, body, zone string) {
		t.Helper()
		response, state := permissionSettingsRequest(t, s, method, "/api/v1/assistant", s.id, "full", body)
		if response.Code != http.StatusOK || !state.TasksKernel || state.Timezone != zone {
			t.Fatalf("%s %s: HTTP %d, task-kernel=%t, timezone %q, want 200, task-kernel on and timezone %q",
				method, body, response.Code, state.TasksKernel, state.Timezone, zone)
		}
		assertProfileWireAbsent(t, response, "todos_v2", "settings_v2", "integrations_v2")
		if method == http.MethodPut {
			snapshot := hub.lastSnapshot()
			if snapshot.Seq == 0 || !snapshot.TasksKernel {
				t.Fatalf("%s: snapshot %d has tasks_kernel=%t, want true", body, snapshot.Seq, snapshot.TasksKernel)
			}
		}
	}
	check(service, http.MethodPut, `{"todos_v2":true,"expected_todos_v2":true,"tasks_kernel":true,"expected_tasks_kernel":true,"timezone":"UTC"}`, "UTC")
	check(service, http.MethodPut, `{"tasks_kernel":null,"expected_tasks_kernel":false,"timezone":"Asia/Tokyo"}`, "Asia/Tokyo")
	reloaded := newServiceOn(t, hub, store)
	reloaded.id = service.id
	check(reloaded, http.MethodGet, "", "Asia/Tokyo")

	var stored map[string]json.RawMessage
	if ok, err := store.Setting(t.Context(), settingsKey, &stored); err != nil || !ok ||
		string(stored["todos_v2"]) != "false" || string(stored["tasks_kernel"]) != "false" {
		t.Fatalf("saved rollback preferences: todos_v2=%s tasks_kernel=%s (found %t, error %v)", stored["todos_v2"], stored["tasks_kernel"], ok, err)
	}
}

func TestTasksKernelManagerHelloNamesWireSupport(t *testing.T) {
	b := NewBusHub(BusOptions{})
	params := b.client.HelloParams().(map[string]any)
	if caps := params["capabilities"].([]string); !slices.Contains(caps, assistantwire.CapabilityTaskContracts) {
		t.Fatalf("manager.hello omitted %q from %v", assistantwire.CapabilityTaskContracts, caps)
	}
}

func TestTasksKernelSettingsValidation(t *testing.T) {
	s := newServiceOn(t, newFakeHub().withMachine(), &memStore{})
	manager := s.managerIdentity()
	for _, tc := range []struct {
		name, target, role, body string
		status                   int
	}{
		{"string", manager, "full", `{"tasks_kernel":"true","todos_v2":false}`, http.StatusBadRequest},
		{"number", manager, "full", `{"tasks_kernel":1}`, http.StatusBadRequest},
		{"non-boolean expectation", manager, "full", `{"tasks_kernel":true,"expected_tasks_kernel":"true"}`, http.StatusBadRequest},
		{"untargeted reset", "", "full", `{"tasks_kernel":null}`, http.StatusBadRequest},
		{"other manager", "another", "full", `{"tasks_kernel":true}`, http.StatusForbidden},
		{"read-only role", manager, "read", `{"tasks_kernel":true}`, http.StatusForbidden},
	} {
		t.Run(tc.name, func(t *testing.T) {
			response, _ := permissionSettingsRequest(t, s, http.MethodPut, "/api/v1/assistant", tc.target, tc.role, tc.body)
			if response.Code != tc.status {
				t.Fatalf("PUT returned %d %s, want %d", response.Code, response.Body, tc.status)
			}
		})
	}
	if saved, ok := s.savedSettings(t.Context()); !ok || saved.TasksKernel.isSet() || saved.TodosV2 != nil {
		t.Fatal("a rejected patch changed the saved preferences")
	}
}

func TestSettingsV2ShellRetired(t *testing.T) {
	check := func(t *testing.T, newStore func(*testing.T) Store) {
		for _, tc := range []struct{ name, initial, stored string }{
			{"off", `{"timezone":"Europe/Paris","settings_v2":false}`, "false"},
			{"unset", `{"timezone":"Europe/Paris"}`, ""},
			{"on", `{"timezone":"Europe/Paris","settings_v2":true}`, "true"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				const path = "/api/v1/assistant"
				ctx := t.Context()
				store := newStore(t)
				if err := store.PutSetting(ctx, settingsKey, json.RawMessage(tc.initial)); err != nil {
					t.Fatal(err)
				}
				var initial json.RawMessage
				if ok, err := store.Setting(ctx, settingsKey, &initial); err != nil || !ok {
					t.Fatalf("read seed settings: found %t, error %v", ok, err)
				}

				hub := newFakeHub().withMachine()
				s := newServiceOn(t, hub, store)
				getW, view := permissionSettingsRequest(t, s, http.MethodGet, path, s.managerIdentity(), "full", "")
				if getW.Code != http.StatusOK {
					t.Fatalf("GET: %d %s", getW.Code, getW.Body)
				}
				assertProfileWireAbsent(t, getW, "settings_v2")
				if view.SettingsV2.isSet() {
					t.Fatalf("promoted settings_v2 must be scrubbed from the view, got %+v", view.SettingsV2)
				}
				if rawSetting(t, s, settingsKey) != string(initial) {
					t.Fatal("reading the profile changed the stored preference")
				}

				// The retired explicit-off shell no longer produces the graduated 409.
				res, err := serveHTTP(ctx, s, assistantwire.HTTPRequest{
					Method: http.MethodPut, Path: path,
					Header: map[string][]string{
						assistantwire.ManagerHeader: {s.managerIdentity()}, "Accept-Language": {"en"}, RoleHeader: {"full"},
					},
					Body: []byte(`{"settings_v2":false,"timezone":"America/New_York","labs_seen":["terminal"]}`),
				}, nil)
				if err != nil || res.Status != http.StatusOK {
					t.Fatalf("explicit settings_v2=false: %d %s, err=%v", res.Status, res.Body, err)
				}
				var saved map[string]json.RawMessage
				if ok, err := store.Setting(ctx, settingsKey, &saved); err != nil || !ok {
					t.Fatalf("read saved settings: found %t, error %v", ok, err)
				}
				// The L3 rollback value is preserved untouched; the write only changed timezone.
				if string(saved["settings_v2"]) != tc.stored {
					t.Fatalf("stored settings_v2 = %s, want %s", saved["settings_v2"], tc.stored)
				}
				if string(saved["timezone"]) != `"America/New_York"` {
					t.Fatalf("timezone = %s, want New York", saved["timezone"])
				}
			})
		}
	}
	t.Run("memory", func(t *testing.T) { check(t, func(*testing.T) Store { return &memStore{} }) })
	t.Run("postgres", func(t *testing.T) {
		check(t, func(t *testing.T) Store { return openChannelDB(t, newMigratedDatabase(t, db.ManagerSet)) })
	})
}
