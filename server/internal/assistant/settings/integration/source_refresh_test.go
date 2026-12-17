package integration_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/ownconfig"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistant/settings"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/bus"
	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/rpc"
)

type sourceHub struct {
	*assistant.BusHub
	views atomic.Int32
}

func (h *sourceHub) Broadcast(_ context.Context, message assistantwire.Broadcast) {
	var event assistantwire.SettingsChangedEvent
	if json.Unmarshal(message.Message, &event) == nil && event.Type == assistantwire.SettingsChangedEventType {
		h.views.Add(1)
	}
}

// Exercise the real handshake, event queue and snapshot RPC. Keep the callbacks
// of the retired peer so late delivery is deterministic even after reconnect.
func TestBusSnapshotWaitsForTheConnection(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	const hello = `{"assistant":{"machine_id":"a","machines":["a","b"],"launcher":"first"}}`
	snapshots := make(chan assistantwire.Snapshot, 16)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ws, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		conn := bus.NewConn(r.Context(), ws)
		p := rpc.New("h", conn)
		p.OnRequest = func(_ context.Context, method string, params json.RawMessage) (any, error) {
			switch method {
			case assistantwire.MethodHello:
				return json.RawMessage(hello), nil
			case assistantwire.MethodSnapshot:
				var snap assistantwire.Snapshot
				if err := json.Unmarshal(params, &snap); err != nil {
					return nil, err
				}
				snapshots <- snap
				return struct{}{}, nil
			}
			return nil, &rpc.Error{Code: "not_found", Message: method}
		}
		_ = p.Serve(r.Context(), conn)
	}))
	defer srv.Close()

	file := filepath.Join(t.TempDir(), "manager.json")
	write := func(body string) {
		t.Helper()
		if err := os.WriteFile(file, []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
	}
	write("{}")
	b := assistant.NewBusHub(assistant.BusOptions{Hub: srv.URL, Token: "test", ConfigFile: file, Backoff: time.Millisecond})
	type connection struct {
		event rpc.EventHandler
		hello bus.HelloHandler
	}
	ready := make(chan connection, 4)
	connect := b.Client().OnConnecting
	b.Client().OnConnecting = func() (rpc.EventHandler, bus.HelloHandler) {
		events, keep := connect()
		return events, func(res json.RawMessage) error {
			if err := keep(res); err != nil {
				return err
			}
			// Keep the peer unpublished long enough to detect a premature report.
			select {
			case <-snapshots:
				t.Error("snapshot reached the hub before the handshake completed")
			case <-time.After(100 * time.Millisecond):
			}
			ready <- connection{events, keep}
			return nil
		}
	}
	st := &platformtest.MemStore{}
	const saved = `{"timezone":"Europe/Paris","notes":"personal"}`
	st.SetRaw(settings.ProfileKey, []byte(saved))
	hub := &sourceHub{BusHub: b}
	svc := assistant.New(assistant.Options{Hub: hub, Store: func() assistant.Store { return st }, Modules: []modapi.Module{}})
	served := make(chan error, 1)
	go func() { served <- b.Serve(ctx, svc) }()
	defer func() { cancel(); <-served }()
	var last assistantwire.Snapshot
	receive := func(machine, launcher string) {
		t.Helper()
		select {
		case snap := <-snapshots:
			if snap.Epoch == "" || last.Epoch != "" && last.Epoch != snap.Epoch || snap.Seq <= last.Seq ||
				snap.Profile == nil || snap.Profile.MachineID != machine || snap.Profile.Launcher != launcher ||
				snap.Profile.Timezone != "Europe/Paris" || snap.Partial != last.Partial && last.Epoch != "" ||
				snap.Sessions == nil || snap.Tasks == nil || snap.Todos == nil {
				t.Fatalf("invalid snapshot %q #%d partial=%v profile=%+v", snap.Epoch, snap.Seq, snap.Partial, snap.Profile)
			}
			last = snap
		case <-ctx.Done():
			t.Fatal("missing snapshot", ctx.Err())
		}
	}
	receive("a", "first")
	first := <-ready
	puts := st.Puts()
	viewCount := hub.views.Load()
	check := func(label string, changed bool) {
		t.Helper()
		b.Settle()
		if changed {
			viewCount++
		}
		if got := hub.views.Load(); got != viewCount || len(snapshots) != 0 {
			t.Fatalf("%s: views %d want %d, unexpected reports %d", label, got, viewCount, len(snapshots))
		}
	}
	update := func() { first.event(assistantwire.EventUpdated, json.RawMessage(hello)); b.Settle() }
	write(`{"assistant":{"launcher":"first"}}`)
	update()
	check("source only", true)
	update()
	check("repeat", false)
	write(`{"assistant":{"launcher":"first","notes":"masked"}}`)
	update()
	check("masked notes", false)
	write(`{"assistant":{"launcher":"first","memory_dreaming":true}}`)
	update()
	check("memory", true)
	write(`{"assistant":{"launcher":"first","memory_dreaming":true,"supervision_batch_minutes":30}}`)
	update()
	check("pin", true)
	update()
	check("repeat pin", false)
	write(`{"assistant":{"launcher":"first","memory_dreaming":true}}`)
	update()
	check("unpin", true)
	write(`{"assistant":{"launcher":"first"}}`)
	update()
	check("memory fallback", true)
	write(`{"assistant":{"launcher":"next"}}`)
	update()
	receive("a", "next")
	check("behavior only", true)
	write("{")
	update()
	check("bad local edit", false)
	write(`{"assistant":{"machine":"b","launcher":"next"}}`)
	update()
	receive("b", "next")
	check("machine", true)

	b.Client().Peer().Close(errors.New("reconnect"))
	receive("b", "next") // identical defaults still require a full snapshot
	second := <-ready
	viewCount = hub.views.Load()
	write(`{"assistant":{"machine":"a","launcher":"late"}}`)
	if err := first.hello(json.RawMessage(hello)); err != nil {
		t.Fatal(err)
	}
	first.event(assistantwire.EventUpdated, json.RawMessage(hello))
	first.event(assistantwire.EventResync, nil)
	check("stale connection", false)
	if got, err := b.Hello(ctx); err != nil || got.Assistant.MachineID != "b" || got.Assistant.Launcher != "next" {
		t.Fatalf("late delivery replaced the source: %+v, %v", got.Assistant, err)
	}
	second.event(assistantwire.EventResync, nil)
	receive("b", "next")
	if raw, ok := st.Raw(settings.ProfileKey); !ok || string(raw) != saved || st.Puts() != puts {
		t.Fatalf("source changes wrote storage: %s, puts %d -> %d", raw, puts, st.Puts())
	}
}

func TestOwnConfigIgnoresLegacyWorkMachines(t *testing.T) {
	file := filepath.Join(t.TempDir(), "manager.json")
	h := assistantwire.Hello{Assistant: assistantwire.Placement{MachineID: "personal", Machines: []string{"personal", "work"}, WorkMachines: []string{"work"}}}
	raw, err := json.Marshal(h)
	if err != nil {
		t.Fatal(err)
	}
	opts := assistant.BusOptions{ConfigFile: file, Logf: t.Logf}
	b := assistant.NewBusHub(opts)
	check := func(b *assistant.BusHub, machine string) {
		t.Helper()
		_, hello := b.Client().OnConnecting()
		if err := hello(raw); err != nil {
			t.Fatal(err)
		}
		if got, err := b.Hello(t.Context()); err != nil || got.Assistant.MachineID != machine || len(got.Assistant.WorkMachines) != 0 {
			t.Fatalf("hello placement: %+v, %v", got.Assistant, err)
		}
	}
	for _, machine := range []string{"personal", "work"} {
		if err := os.WriteFile(file, []byte(`{"assistant":{"machine":"`+machine+`"}}`), 0o600); err != nil {
			t.Fatal(err)
		}
		check(b, machine)
	}
	c, err := ownconfig.Read(file, 1440)
	if err != nil {
		t.Fatal(err)
	}
	if got := c.Over(h); got.Assistant.MachineID != "work" || len(got.Assistant.WorkMachines) != 0 {
		t.Fatalf("legacy work override: %+v", got.Assistant)
	}
	check(assistant.NewBusHub(opts), "work")
}

type sourceModule struct{}

func (sourceModule) Info() modapi.Info {
	return modapi.Info{ID: "source-test", Feature: "module.source-test", API: modapi.API, Origin: modapi.OriginBuiltin, HotReload: true}
}

func (sourceModule) Register(modapi.Host) error { return nil }

func TestModuleSourceRefresh(t *testing.T) {
	st := &platformtest.MemStore{}
	hub := &visualAnswersTestHub{}
	s := assistant.New(assistant.Options{Hub: hub, Store: func() assistant.Store { return st }, Modules: []modapi.Module{sourceModule{}}})
	const saved = `{"launcher":"custom"}`
	st.SetRaw(settings.ProfileKey, []byte(saved))
	for _, step := range []struct {
		state string
		views int
	}{{"disabled", 1}, {"disabled", 1}, {"enabled", 2}} {
		r := httptest.NewRequestWithContext(t.Context(), http.MethodPut, assistantwire.ModulesPath,
			strings.NewReader(`{"module":"source-test","state":"`+step.state+`"}`))
		r.Header.Set(assistant.RoleHeader, "full")
		r.Header.Set(assistantwire.ManagerHeader, assistantwire.AssistantID)
		w := httptest.NewRecorder()
		s.ServeHTTP(w, r)
		var out assistantwire.ModuleSwitchView
		if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &out) != nil ||
			slices.Contains(out.Loaded, "source-test") != (step.state == "enabled") {
			t.Fatalf("%s: HTTP %d, %s", step.state, w.Code, w.Body)
		}
		if events := hub.recordedEvents(); len(events) != step.views || events[len(events)-1] != string(assistantwire.SettingsChangedEventType) {
			t.Fatalf("%s: unexpected refresh %v", step.state, events)
		}
		if raw, _ := st.Raw(settings.ProfileKey); string(raw) != saved {
			t.Fatalf("module publication rewrote the profile: %s", raw)
		}
	}
}

func TestModuleSourceRefreshWithoutHub(t *testing.T) {
	st := &platformtest.MemStore{}
	s := assistant.New(assistant.Options{Store: func() assistant.Store { return st }, Modules: []modapi.Module{sourceModule{}}})
	for _, state := range []string{"disabled", "enabled"} {
		r := httptest.NewRequestWithContext(t.Context(), http.MethodPut, assistantwire.ModulesPath,
			strings.NewReader(`{"module":"source-test","state":"`+state+`"}`))
		r.Header.Set(assistant.RoleHeader, "full")
		r.Header.Set(assistantwire.ManagerHeader, assistantwire.AssistantID)
		w := httptest.NewRecorder()
		s.ServeHTTP(w, r)
		var out assistantwire.ModuleSwitchView
		if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &out) != nil ||
			slices.Contains(out.Loaded, "source-test") != (state == "enabled") {
			t.Fatalf("%s without hub: HTTP %d, %s", state, w.Code, w.Body)
		}
	}
}
