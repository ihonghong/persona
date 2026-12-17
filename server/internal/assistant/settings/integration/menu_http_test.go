package integration_test

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant"
	g "github.com/nwverse/persona/server/internal/assistant/convtags/grouptest"
	"github.com/nwverse/persona/server/internal/assistant/dbpools/pooltest"
	"github.com/nwverse/persona/server/internal/assistant/repositorystore"
	"github.com/nwverse/persona/server/internal/assistant/settings"
	w "github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/modapi"
)

const menuProfile = `{"pinned_directions_migrated":true,"timezone":"UTC","future":[null,9007199254740993]}`

type menuHub struct {
	*g.Node
	hello, devices, apps atomic.Int32
}

func (h *menuHub) Hello(ctx context.Context) (w.Hello, error) {
	h.hello.Add(1)
	return h.Node.Hello(ctx)
}

func (h *menuHub) DeviceCall(ctx context.Context, call w.DeviceCall) (json.RawMessage, error) {
	h.devices.Add(1)
	return h.Node.DeviceCall(ctx, call)
}

func (h *menuHub) AppCall(ctx context.Context, call w.AppCall) (json.RawMessage, error) {
	h.apps.Add(1)
	return h.Node.AppCall(ctx, call)
}

func menuService(store assistant.Store) (*assistant.Service, *menuHub) {
	hub := &menuHub{Node: g.Inventory("default-machine", g.Other)}
	s := assistant.New(assistant.Options{Hub: g.ObservedHub{Hub: hub}, Store: func() assistant.Store { return store }, Modules: []modapi.Module{}})
	return s, hub
}

func TestHTTPMenuOnly(t *testing.T) {
	if *menuCounters {
		checkMenuPropagation(t)
	}
	for _, tc := range []struct {
		name, from, method, body, want string
	}{
		{"explicit off", "null", "PUT", `{"main_context_menu":false,"expected_ui_labs":{"main_context_menu":null}}`, "false"},
		{"enable", "false", "PATCH", `{"main_context_menu":true}`, "true"},
		{"repeat", "true", "PUT", `{"main_context_menu":true,"expected_ui_labs":{"main_context_menu":true}}`, "true"},
		{"null alone", "true", "PATCH", `{"main_context_menu":null}`, "true"},
		{"reset", "true", "PATCH", `{"MAIN_CONTEXT_MENU":null,"expected_ui_labs":{"main_context_menu":true}}`, "null"},
		{"reset explicit off", "false", "PUT", `{"main_context_menu":null,"expected_ui_labs":{"main_context_menu":false}}`, "null"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			store := new(g.CompositeStore)
			raw := strings.TrimSuffix(menuProfile, "}") + `,"main_context_menu":` + tc.from + "}"
			g.Put(t, store, settings.ProfileKey, json.RawMessage(raw))
			s, hub := menuService(store)
			hellos, devices, apps := hub.hello.Load(), hub.devices.Load(), hub.apps.Load()
			trace := &g.Trace{AfterDigestRead: func() { t.Error("unexpected profile reload") }}
			out := trace.Do(t, s, tc.method, g.Root, tc.body, http.StatusOK)
			var reply map[string]json.RawMessage
			if json.Unmarshal(out.Body.Bytes(), &reply) != nil || string(reply["main_context_menu"]) != tc.want || string(reply["manager"]) != `"assistant"` {
				t.Fatalf("menu reply: %s", out.Body)
			}
			if a, b, c := hub.hello.Load()-hellos, hub.devices.Load()-devices, hub.apps.Load()-apps; a != 0 || b != 0 || c != 0 {
				t.Errorf("menu reached defaults or runtime: hello=%d device=%d app=%d", a, b, c)
			}
			saved := g.Read[assistant.Settings](t, store, settings.ProfileKey)
			if saved.MachineID != "" || saved.Launcher != "" || g.JSON(t, saved.MainContextMenu) != tc.want {
				t.Errorf("persisted machine=%q launcher=%q choice=%v", saved.MachineID, saved.Launcher, saved.MainContextMenu)
			}
			if tc.from != tc.want {
				trace.WantCAS(t, 1, map[string]int64{settings.ProfileKey: 1}, settings.ProfileKey)
				trace.WantEvents(t, 0, w.AssistantID)
				if store.Puts() != 2 || !strings.Contains(g.ReadRow(t, store, settings.ProfileKey).JSON, `"future":[null,9007199254740993]`) {
					t.Fatal("expected a single preserving profile write")
				}
			} else {
				trace.WantCAS(t, 0, nil)
				trace.WantEvents(t, 0)
				if store.Puts() != 1 {
					t.Fatal("unchanged menu wrote the profile")
				}
			}
		})
	}
}

func TestHTTPMenuPublication(t *testing.T) {
	store := new(g.CompositeStore)
	s, _ := menuService(store)
	g.Put(t, store, settings.ProfileKey, json.RawMessage(`{"timezone":"Asia/Tokyo"}`))
	if s.Location(t.Context()).String() != "Asia/Tokyo" {
		t.Fatal("failed to warm the profile cache")
	}
	// A peer changed the zone. The menu save must publish that same read before notifying.
	g.Put(t, store, settings.ProfileKey, json.RawMessage(menuProfile))
	const body = `{"main_context_menu":true}`
	trace := &g.Trace{AfterDigestRead: func() { t.Error("unexpected profile reload") }}
	read := func(ctx context.Context) {
		if got := s.Location(ctx).String(); got != "UTC" {
			t.Errorf("cached zone = %s", got)
		}
	}
	trace.OnSettings = func(ctx context.Context) {
		read(ctx)
		// A listener can immediately enter the same writer and see the saved choice.
		repeat := new(g.Trace)
		repeat.Do(t, s, "PATCH", g.Root, body, 200)
		repeat.WantCAS(t, 0, nil)
		repeat.WantEvents(t, 0)
	}
	trace.Do(t, s, "PUT", g.Root, body, 200)
	trace.WantEvents(t, 0, w.AssistantID)
	trace.WantCAS(t, 1, map[string]int64{settings.ProfileKey: 2}, settings.ProfileKey)
	read(trace.Context(t.Context()))
}

func TestHTTPMenuMixed(t *testing.T) {
	store := new(g.Store)
	g.Put(t, store, settings.ProfileKey, json.RawMessage(menuProfile))
	s, _ := menuService(store)
	s.Resync(t.Context()) // finish the first snapshot's unrelated migrations
	puts := store.Puts()
	trace := new(g.Trace)
	out := trace.Do(t, s, "PATCH", g.Root, `{"main_context_menu":true,"notes":"edited","expected_ui_labs":{"main_context_menu":null}}`, 200)
	trace.WantCAS(t, 1, map[string]int64{settings.ProfileKey: 1}, settings.ProfileKey)
	trace.WantEvents(t, 1, w.AssistantID)
	var reply assistant.Settings
	if json.Unmarshal(out.Body.Bytes(), &reply) != nil || reply.Notes == nil || *reply.Notes != "edited" || reply.MainContextMenu != w.LabOn {
		t.Fatalf("mixed reply: %s", out.Body)
	}
	saved := g.Read[assistant.Settings](t, store, settings.ProfileKey)
	if store.Puts() != puts+1 || saved.MainContextMenu != w.LabOn || saved.Notes == nil || *saved.Notes != "edited" || saved.MachineID != "default-machine" || saved.Launcher == "" {
		t.Fatalf("mixed edit writes=%d menu=%v machine=%q launcher=%q", store.Puts()-puts, saved.MainContextMenu, saved.MachineID, saved.Launcher)
	}
	// A menu repeat cannot suppress another field, even when its edit is a reset.
	g.Put(t, store, settings.ProfileKey, json.RawMessage(`{"main_context_menu":true,"code_projects":true,"pinned_directions_migrated":true}`))
	trace = new(g.Trace)
	trace.Do(t, s, "PUT", g.Root, `{"main_context_menu":true,"code_projects":null,"expected_ui_labs":{"code_projects":true}}`, 200)
	trace.WantCAS(t, 1, map[string]int64{settings.ProfileKey: 3}, settings.ProfileKey)
	trace.WantEvents(t, 1, w.AssistantID)
	if saved := g.Read[assistant.Settings](t, store, settings.ProfileKey); saved.CodeProjects != w.LabUnset || saved.MainContextMenu != w.LabOn {
		t.Fatal("mixed edit skipped the sibling reset")
	}
	before := g.ReadRow(t, store, settings.ProfileKey)
	for _, body := range []string{
		`{"main_context_menu":false,"notes":"lost","expected_ui_labs":{"main_context_menu":false}}`,
		`{"main_context_menu":false,"hide_leader_view_bar":true,"expected_ui_labs":{"hide_leader_view_bar":false}}`,
	} {
		trace = new(g.Trace)
		trace.Refusal(t, s, "PUT", g.Root, body)
		trace.WantCAS(t, 0, nil)
		if g.ReadRow(t, store, settings.ProfileKey) != before {
			t.Fatal("mixed conflict partially committed")
		}
	}
}

func TestHTTPMenuRefusals(t *testing.T) {
	store := new(g.Store)
	g.Put(t, store, settings.ProfileKey, json.RawMessage(`{"pinned_directions_migrated":true,"main_context_menu":false}`))
	s, _ := menuService(store)
	before := g.ReadRow(t, store, settings.ProfileKey)
	for _, body := range []string{
		`{"main_context_menu":false,"expected_ui_labs":{"main_context_menu":null}}`,
		`{"main_context_menu":null,"expected_ui_labs":{"main_context_menu":true}}`,
	} {
		trace := new(g.Trace)
		out := trace.Do(t, s, "PATCH", g.Root, body, 409)
		if !strings.Contains(out.Body.String(), `"code":"configuration_conflict"`) {
			t.Fatalf("unexpected precondition response: %s", out.Body)
		}
		trace.WantCAS(t, 0, nil)
		trace.WantEvents(t, 0)
	}
	for _, tc := range []struct {
		manager, role, body string
		status              int
	}{
		{"assistant", "read", `{"main_context_menu":true}`, 403},
		{"other", "full", `{"main_context_menu":true}`, 403},
		{"", "full", `{"main_context_menu":null,"expected_ui_labs":{"main_context_menu":false}}`, 400},
		{"assistant", "full", `{"main_context_menu":1}`, 400},
	} {
		out := labsProfileRequest(t, s, "PUT", tc.manager, tc.role, tc.body)
		if out.Code != tc.status {
			t.Fatalf("%s status=%d, want %d", tc.body, out.Code, tc.status)
		}
	}
	if g.ReadRow(t, store, settings.ProfileKey) != before {
		t.Fatal("rejected menu request wrote the profile")
	}

	trace := &g.Trace{BeforeCAS: func() { g.Put(t, store, settings.ProfileKey, json.RawMessage(menuProfile)) }}
	trace.Refusal(t, s, "PUT", g.Root, `{"main_context_menu":true}`)
	trace.WantCAS(t, 1, map[string]int64{settings.ProfileKey: 1}, settings.ProfileKey)
	if g.ReadRow(t, store, settings.ProfileKey).JSON != menuProfile {
		t.Fatal("stale save overwrote the winning profile")
	}
}

func TestHTTPMenuMigrationMarkerOnly(t *testing.T) {
	store := new(g.Store)
	s, _ := menuService(store)
	trace := new(g.Trace)
	trace.Do(t, s, "PUT", g.Root, `{"main_context_menu":null,"expected_ui_labs":{"main_context_menu":null}}`, 200)
	trace.WantCAS(t, 1, map[string]int64{settings.ProfileKey: 0}, settings.ProfileKey)
	trace.WantEvents(t, 0)
	saved := g.Read[assistant.Settings](t, store, settings.ProfileKey)
	if !saved.PinnedDirectionsMigrated || saved.MainContextMenu != w.LabUnset || saved.MachineID != "" || saved.Launcher != "" {
		t.Fatal("expected only the migration marker")
	}
}

func TestHTTPMenuFirstPinMigration(t *testing.T) {
	for _, tc := range []struct {
		name, body string
		snapshots  int
	}{
		{"repeat", `{"main_context_menu":true}`, 0},
		{"change", `{"main_context_menu":false}`, 0},
		{"mixed", `{"main_context_menu":false,"notes":"edited"}`, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			store := new(g.Store)
			g.Put(t, store, settings.ProfileKey, assistant.Settings{UILabs: w.UILabs{MainContextMenu: w.LabOn}, Leaders: []string{g.Other}})
			g.Put(t, store, settings.DirectionsKey, map[string]any{g.Other: map[string]string{"machine_id": "default-machine"}})
			s, _ := menuService(store)
			if tc.snapshots != 0 {
				s.Resync(t.Context())
			}
			puts := store.Puts()
			trace := new(g.Trace)
			trace.Do(t, s, "PUT", g.Root, tc.body, 200)
			trace.WantEvents(t, tc.snapshots, w.AssistantID)
			saved := g.Read[assistant.Settings](t, store, settings.ProfileKey)
			if trace.Calls != 1 || store.Puts() != puts+1 || !saved.PinnedDirectionsMigrated || len(saved.PinnedConversations) != 1 || saved.PinnedConversations[0].ConversationID != g.Other {
				t.Fatalf("first save calls=%d puts=%d pins=%v", trace.Calls, store.Puts(), saved.PinnedConversations)
			}
			if tc.snapshots == 0 {
				trace = new(g.Trace)
				trace.Do(t, s, "PATCH", g.Root, tc.body, 200)
				trace.WantCAS(t, 0, nil)
				trace.WantEvents(t, 0)
			}
		})
	}
}

type menuLostReply struct{ *g.Store }

func (st menuLostReply) CompareSettingsRevisions(ctx context.Context, expected map[string]int64, values map[string]any) (map[string]int64, bool, error) {
	revs, saved, err := st.Store.CompareSettingsRevisions(ctx, expected, values)
	if saved && len(values) > 0 {
		return nil, false, io.ErrUnexpectedEOF
	}
	return revs, saved, err
}

func TestHTTPMenuLostReply(t *testing.T) {
	store := menuLostReply{new(g.Store)}
	g.Put(t, store, settings.ProfileKey, json.RawMessage(menuProfile))
	s, _ := menuService(store)
	trace := new(g.Trace)
	out := trace.Do(t, s, "PUT", g.Root, `{"main_context_menu":true}`, 500)
	if !strings.Contains(out.Body.String(), settings.ErrCommitUnknown.Error()) {
		t.Fatalf("missing unknown commit outcome: %s", out.Body)
	}
	trace.WantCAS(t, 1, map[string]int64{settings.ProfileKey: 1}, settings.ProfileKey)
	trace.WantEvents(t, 0)
	read := new(g.Trace)
	out = read.Do(t, s, "GET", g.Root, "", 200)
	read.WantCAS(t, 1, map[string]int64{settings.ProfileKey: 1})
	if store.Puts() != 2 || !strings.Contains(out.Body.String(), `"main_context_menu":true`) {
		t.Fatal("next read must recover the committed menu without replay")
	}
}

func TestHTTPMenuPostgres(t *testing.T) {
	database, observer, _ := pooltest.OpenObserved(t, pooltest.Migrated(t, db.ManagerSet, true))
	store := repositorystore.New(database)
	g.Put(t, store, settings.ProfileKey, json.RawMessage(menuProfile))
	s, _ := menuService(store)
	for _, tc := range []struct {
		body     string
		status   int
		revision int64
		choice   w.LabChoice
	}{
		{`{"main_context_menu":false}`, 200, 2, w.LabOff},
		{`{"main_context_menu":false}`, 200, 2, w.LabOff},
		{`{"main_context_menu":null,"expected_ui_labs":{"main_context_menu":null}}`, 409, 2, w.LabOff},
		{`{"main_context_menu":null,"expected_ui_labs":{"main_context_menu":false}}`, 200, 3, w.LabUnset},
	} {
		new(g.Trace).Do(t, s, "PATCH", g.Root, tc.body, tc.status)
		var revision int64
		var profile assistant.Settings
		var kept bool
		err := observer.QueryRow(t.Context(), "SELECT revision, value, value @> $2::jsonb FROM settings WHERE key=$1", settings.ProfileKey, menuProfile).Scan(&revision, &profile, &kept)
		if err != nil || revision != tc.revision || !kept || profile.MainContextMenu != tc.choice || profile.MachineID != "" || profile.Launcher != "" {
			t.Fatalf("%s: revision=%d kept=%t menu=%v machine=%q launcher=%q err=%v", tc.body, revision, kept, profile.MainContextMenu, profile.MachineID, profile.Launcher, err)
		}
	}
}

func TestMenuSavedChoiceMatrix(t *testing.T) {
	choices := []w.LabChoice{w.LabUnset, w.LabOff, w.LabOn}
	for _, from := range choices {
		for _, to := range choices {
			old, next := g.JSON(t, from), g.JSON(t, to)
			t.Run(old+" to "+next, func(t *testing.T) {
				for _, method := range []string{"PUT", "PATCH"} {
					for _, expected := range choices {
						store := new(g.Store)
						g.Put(t, store, settings.ProfileKey, assistant.Settings{PinnedDirectionsMigrated: true, UILabs: w.UILabs{MainContextMenu: from}})
						s, _ := menuService(store)
						status, want := 200, to
						if from != expected {
							status, want = 409, from
						}
						trace := new(g.Trace)
						trace.Do(t, s, method, g.Root, `{"main_context_menu":`+next+`,"expected_ui_labs":{"main_context_menu":`+g.JSON(t, expected)+`}}`, status)
						if want == from {
							trace.WantCAS(t, 0, nil)
							trace.WantEvents(t, 0)
						} else {
							trace.WantCAS(t, 1, map[string]int64{settings.ProfileKey: 1}, settings.ProfileKey)
							trace.WantEvents(t, 0, w.AssistantID)
						}
						if got := g.Read[assistant.Settings](t, store, settings.ProfileKey).MainContextMenu; got != want || store.Puts() != 1+trace.Calls {
							t.Fatalf("%s expected %v: saved %v, want %v, puts=%d", method, expected, got, want, store.Puts())
						}
					}
				}

				s, h, st := newMenuMCP(t, true)
				g.Put(t, st, settings.ProfileKey, assistant.Settings{PinnedDirectionsMigrated: true, AutoApproveReversibleSettings: new(true), UILabs: w.UILabs{MainContextMenu: from}})
				got := callLabSetting(t.Context(), s, "set", menuKey, next)
				if got.IsError {
					t.Fatal(labResultText(got))
				}
				records := st.auditRecords()
				if from == to {
					st.check(t, h, 0, 0, 2, to)
					if len(records) != 0 {
						t.Fatal("repeat created an audit")
					}
				} else {
					st.check(t, h, 1, 1, 3, to)
					if len(records) != 1 || string(requireReversibleRestore(t, records[0]).Arguments.Value) != old {
						t.Fatal("restore must distinguish default from explicit off")
					}
					requireReversibleOutcome(t, records[0], "saved")
				}
			})
		}
	}
}

// An unrelated, unguarded profile writer keeps its existing error contract.
// The menu pilot must not opt it into reconciliation merely because it uses CAS.
func TestMenuRecoveryScope(t *testing.T) {
	store := menuLostReply{new(g.Store)}
	g.Put(t, store, settings.ProfileKey, json.RawMessage(menuProfile))
	s, _ := menuService(store)
	trace := new(g.Trace)
	out := trace.Do(t, s, "PATCH", g.Root, `{"notes":"ordinary edit"}`, 500)
	if strings.Contains(out.Body.String(), settings.ErrCommitUnknown.Error()) {
		t.Fatal("ordinary update acquired the menu outcome contract")
	}
	trace.WantCAS(t, 1, map[string]int64{settings.ProfileKey: 1}, settings.ProfileKey)
	trace.WantEvents(t, 0)
	read := new(g.Trace)
	read.Do(t, s, "GET", g.Root, "", 200)
	read.WantCAS(t, 0, nil)
	if store.Puts() != 2 {
		t.Fatal("unexpected replay")
	}
}
