package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistant/conversationhistory"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/builtinext"
	"github.com/nwverse/persona/server/internal/bus"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/rpc"
)

// The hub relays assistantwire.Routes (it does not run this package): they are exactly the ones the assistant serves.
func TestRoutesAreTheWireOnes(t *testing.T) {
	needsLarkLayer(t)
	s := newTestService(t, newFakeHub())
	got, want := s.Routes(), slices.Concat(assistantwire.Routes, assistantwire.InboxRoutes)
	if !s.recordingOn() { // the recording module's routes are served only with it (recording.go)
		want = slices.DeleteFunc(want, func(r string) bool {
			// Stored photos and shared artifacts' lists and images are the core's own routes (kb_recording_media.go): they stay.
			return strings.Contains(r, " /api/v1/recordings") && r != "GET /api/v1/recordings/{id}/photos" && r != "GET /api/v1/recordings/{id}/photos/{n}" &&
				r != "GET /api/v1/recordings/{id}/artifacts" && r != "GET /api/v1/recordings/{id}/artifacts/{n}"
		})
	}
	if !s.healthOn() { // the Health module's routes likewise (health_layer.go); Tell Health and workouts stay in the core
		want = slices.DeleteFunc(want, func(r string) bool {
			// Every /health route is the module's except the core's own Tell Health (assistant/healthtell) and workout
			// upload (assistant/workouts); the archive routes (assistantwire/health_intake.go) go with the module too.
			_, path, _ := strings.Cut(r, " ")
			return strings.HasPrefix(path, "/api/v1/assistant/health/") &&
				path != "/api/v1/assistant/health/tell" && path != "/api/v1/assistant/health/workouts"
		})
	}
	if _, bundled := builtinext.LookupProgram("weekly-review"); !bundled {
		want = slices.DeleteFunc(want, func(r string) bool {
			return strings.Contains(r, " /api/v1/weekly-review") && r != assistantwire.WeeklyReviewsRoute && r != assistantwire.WeeklyReviewRoute
		})
	}
	if !s.moduleRuntime.Current().Kernel().Loaded("personal-todos") {
		want = slices.DeleteFunc(want, func(r string) bool {
			_, path, _ := strings.Cut(r, " ")
			return strings.HasPrefix(path, modapi.PersonalTodosPath+"/")
		})
	}
	if !s.moduleRuntime.Current().Kernel().Loaded("task-workspace") {
		want = slices.DeleteFunc(want, func(r string) bool {
			_, path, _ := strings.Cut(r, " ")
			return strings.HasPrefix(path, modapi.TaskWorkspacePath+"/")
		})
	}
	slices.Sort(got)
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Fatalf("the assistant serves %v\nthe hub relays %v", got, want)
	}
}

// The hub's coded errors get their kind back over the bus (the assistant's code checks errors.Is), with the hub's
// message; others stay as they came.
func TestBusErrorKinds(t *testing.T) {
	for code, is := range map[string]func(error) bool{
		assistantwire.CodeNoDevice:       func(err error) bool { return errors.Is(err, ErrNoDevice) },
		assistantwire.CodeMachineOffline: func(err error) bool { return errors.Is(err, apierr.ErrOffline) },
		assistantwire.CodeNodeClosed:     func(err error) bool { return errors.Is(err, rpc.ErrClosed) },
		assistantwire.CodeStaleSnapshot:  func(err error) bool { return errors.Is(err, ErrStaleSnapshot) },
	} {
		err := busError(&rpc.Error{Code: code, Message: "说明"})
		if !is(err) || err.Error() != "说明" {
			t.Errorf("%s: %v (%T)", code, err, err)
		}
	}
	var re *rpc.Error
	if err := busError(&rpc.Error{Code: "permission_denied", Message: "不行"}); !errors.As(err, &re) || re.Code != "permission_denied" {
		t.Errorf("a node's own refusal: %v", err)
	}
	if err := busError(context.DeadlineExceeded); err != context.DeadlineExceeded {
		t.Errorf("not coded: %v", err)
	}
	if busError(nil) != nil {
		t.Error("nil")
	}
}

// The hub's refusal of a machine another manager owns says so in its data: the read failure is then one that stays until
// the machine changes hands, while a bare no_device (a machine the hub does not know yet) and an offline machine stay
// transient.
func TestBusErrorKeepsTheOtherManagerReason(t *testing.T) {
	other := json.RawMessage(`{"reason":"` + devicewire.RefusalOtherManager + `"}`)
	refused := busError(&rpc.Error{Code: assistantwire.CodeNoDevice, Message: "another manager's", Data: other})
	if !errors.Is(refused, ErrNoDevice) {
		t.Fatalf("lost its kind: %v", refused)
	}
	if class, key := conversationhistory.ClassifyReadFailure(fmt.Errorf("read: %w", refused)); class != conversationhistory.ReadFailurePermanent || key != devicewire.RefusalOtherManager {
		t.Fatalf("another manager's machine: class %d key %q", class, key)
	}
	for _, err := range []error{
		&rpc.Error{Code: assistantwire.CodeNoDevice, Message: "no such machine"},
		&rpc.Error{Code: assistantwire.CodeMachineOffline, Message: "offline", Data: other},
	} {
		if class, _ := conversationhistory.ClassifyReadFailure(busError(err)); class != conversationhistory.ReadFailureTransient {
			t.Fatalf("%v: class %d, want transient", err, class)
		}
	}
}

// The hub's own manager offers the hub no compression (bus.Client.Uncompressed): its child, and the built-in manager's
// service dialing the hub's local address. A manager elsewhere, or one made in the app, compresses as before (a
// manager's own service is DeployService too, manager/service.go).
func TestBusHubUncompressedOnTheHubsMachine(t *testing.T) {
	for _, c := range []struct {
		deploy, id, hub string
		want            bool
	}{
		{"child", "", "http://127.0.0.1:18660", true},
		{"child", "", "http://198.51.100.5:18660", true},
		{DeployService, "", "http://127.0.0.1:18660", true},
		{DeployService, assistantwire.AssistantID, "http://localhost:18660", true},
		{DeployService, assistantwire.AssistantID, "http://[::1]:18660", true},
		{DeployService, assistantwire.AssistantID, "https://203.0.113.7:18661", false},
		{DeployService, "m_1", "http://127.0.0.1:18660", false},
		{"external", "", "http://127.0.0.1:18660", false},
		{"docker", "", "http://127.0.0.1:18660", false},
	} {
		b := NewBusHub(BusOptions{ID: c.id, Deploy: c.deploy, Hub: c.hub, Token: "t"})
		if b.client.Uncompressed != c.want {
			t.Errorf("%+v: Uncompressed %v", c, b.client.Uncompressed)
		}
	}
}

func TestIntegrationProjectionCapabilityInHello(t *testing.T) {
	b := NewBusHub(BusOptions{Hub: "http://127.0.0.1:18660", Token: "test-token"})
	params := b.client.HelloParams().(map[string]any)
	for _, capability := range []string{assistantwire.CapabilityIntegrationsProjection, assistantwire.CapabilityCatalogV1, assistantwire.CapabilityNavigationTabs} {
		if !slices.Contains(params["capabilities"].([]string), capability) {
			t.Fatalf("manager.hello does not advertise %s", capability)
		}
	}
}

// BusHub sends the host's machine_uid in manager.hello, omits pending_restart when false, sends manager.status live on
// SetPendingRestart changes, and carries pending_restart: true in manager.hello across reconnects.
func TestBusHubHelloMachineUIDAndPendingRestart(t *testing.T) {
	hostDir := t.TempDir()
	const uid = "aaaaaaaa-bbbb-4ccc-8ddd-eeeeeeeeeeee"
	if err := os.WriteFile(filepath.Join(hostDir, "machine-uid"), []byte(uid+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	hellos := make(chan map[string]any, 4)
	statuses := make(chan assistantwire.ManagerStatus, 8)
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
				var m map[string]any
				_ = json.Unmarshal(params, &m)
				hellos <- m
				return map[string]any{}, nil
			case assistantwire.MethodSnapshot:
				return map[string]any{}, nil
			}
			return nil, &rpc.Error{Code: "not_found", Message: method}
		}
		p.OnEvent = func(event string, params json.RawMessage) {
			if event == assistantwire.EventManagerStatus {
				var st assistantwire.ManagerStatus
				if json.Unmarshal(params, &st) == nil {
					statuses <- st
				}
			}
		}
		_ = p.Serve(r.Context(), conn)
	}))
	defer srv.Close()

	b := NewBusHub(BusOptions{ID: "m-123456", Hub: srv.URL, Token: "jb_x", HostDataDir: hostDir, Backoff: 10 * time.Millisecond, Logf: testLogf(t)})
	st := &memStore{}
	svc := New(Options{Hub: b, Store: func() Store { return st }, Logf: testLogf(t)})
	ctx, cancel := context.WithCancel(context.Background())
	served := make(chan error, 1)
	go func() { served <- b.Serve(ctx, svc) }()
	defer func() { cancel(); <-served }()

	checkHello := func(restart bool) {
		t.Helper()
		h := recvWithin(t, hellos, 5*time.Second, "missing manager.hello")
		pending, sent := h["pending_restart"]
		if h["machine_uid"] != uid || sent != restart || restart && pending != true {
			t.Fatalf("hello = %v, want machine_uid=%q and pending_restart only on reconnect", h, uid)
		}
		if err := b.Wait(ctx); err != nil {
			t.Fatal(err)
		}
	}
	checkHello(false)
	b.SetPendingRestart(true)
	if got := recvWithin(t, statuses, 5*time.Second, "missing manager.status"); !got.PendingRestart {
		t.Fatalf("status = %+v, want pending_restart=true", got)
	}
	b.Client().Peer().Close(errors.New("reconnect"))
	checkHello(true)

	b.SetPendingRestart(false)
	deadline := time.After(5 * time.Second)
	for {
		select {
		case got := <-statuses:
			if !got.PendingRestart {
				return
			}
		case <-deadline:
			t.Fatal("timed out waiting for manager.status false")
		}
	}
}

// A switch to Persona Link that stops waiting for the hub's begin (its time ran out, devices link_switch.go) tells the
// hub so (rpc.cancel), which ends the begin's handler: the hub gives it up instead of switching the computer for a
// manager that no longer waits.
func TestBusCancelsALinkSwitchBeginGivenUp(t *testing.T) {
	cancelled := make(chan struct{}, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ws, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		conn := bus.NewConn(r.Context(), ws)
		p := rpc.New("h", conn)
		p.OnRequest = func(ctx context.Context, method string, _ json.RawMessage) (any, error) {
			switch method {
			case assistantwire.MethodHello, assistantwire.MethodSnapshot:
				return map[string]any{}, nil
			case devicewire.MethodLinkSwitchBegin:
				select {
				case <-ctx.Done():
					cancelled <- struct{}{}
				case <-time.After(10 * time.Second):
				}
				return nil, ctx.Err()
			}
			return nil, &rpc.Error{Code: "not_found", Message: method}
		}
		_ = p.Serve(r.Context(), conn)
	}))
	defer srv.Close()

	b := NewBusHub(BusOptions{Hub: srv.URL, Token: "jb_x", Logf: testLogf(t)})
	st := &memStore{}
	svc := New(Options{Hub: b, Store: func() Store { return st }, Logf: testLogf(t)})
	ctx, cancel := context.WithCancel(context.Background())
	served := make(chan error, 1)
	go func() { served <- b.Serve(ctx, svc) }()
	defer func() {
		cancel()
		<-served
	}()
	wctx, wcancel := context.WithTimeout(ctx, 5*time.Second)
	defer wcancel()
	if err := b.Wait(wctx); err != nil {
		t.Fatal(err)
	}
	cctx, ccancel := context.WithTimeout(ctx, 100*time.Millisecond)
	defer ccancel()
	if err := b.Client().Call(cctx, devicewire.MethodLinkSwitchBegin, devicewire.LinkSwitchBegin{MachineID: "box", Operation: "ls_1"}, nil); err == nil {
		t.Fatal("begin answered")
	}
	select {
	case <-cancelled:
	case <-time.After(5 * time.Second):
		t.Fatal("the hub's begin was not told the manager gave it up")
	}
}

func TestBusUpdatedSourceConsumers(t *testing.T) {
	hub := newOutboxHub(t)
	hub.up.Store(true)
	b := NewBusHub(BusOptions{Hub: hub.srv.URL, Token: "jb_x", Backoff: time.Millisecond})
	st := newFleetMem()
	s := New(Options{Hub: b, Store: func() Store { return st }, Modules: []modapi.Module{}})
	ctx, cancel := context.WithCancel(t.Context())
	served := make(chan error, 1)
	go func() { served <- b.Serve(ctx, s) }()
	t.Cleanup(func() { cancel(); <-served })
	t.Cleanup(s.stopSuperviseTimers)
	seq := func() uint64 {
		s.pubMu.Lock()
		defer s.pubMu.Unlock()
		return s.seq
	}
	waitFor(t, "initial snapshot", func() bool { return seq() > 0 })
	h := Hello{Assistant: assistantwire.Placement{MachineID: "a", Machines: []string{"a", "b"}}}
	update := func() {
		t.Helper()
		if err := b.event(ctx, busEvent{name: assistantwire.EventUpdated, params: mustJSON(h)}); err != nil {
			t.Fatal(err)
		}
	}
	update()
	s.supervise.mu.Lock()
	s.supervise.pending = map[string]superviseSignal{"held": {Kind: sigStalled, NotBefore: time.Now().Add(time.Hour)}}
	s.supervise.mu.Unlock()
	check := func(t *testing.T, deliver func(), watch, resume, schedule bool) {
		t.Helper()
		before, _ := s.mcpChanges.Snapshot()
		s.relays.mu.Lock()
		s.relays.setup.Record("held", "a", "no_launcher", time.Minute, time.Hour, time.Now())
		s.relays.mu.Unlock()
		deliver()
		after, _ := s.mcpChanges.Snapshot()
		s.relays.mu.Lock()
		resumed := s.relays.setup.Len() == 0
		s.relays.mu.Unlock()
		s.supervise.mu.Lock()
		defer s.supervise.mu.Unlock()
		if (before != after) != watch || resumed != resume || (s.supervise.timer != nil) != schedule {
			t.Errorf("watch=%t resume=%t schedule=%t", before != after, resumed, s.supervise.timer != nil)
		}
		if timer := s.supervise.timer; timer != nil {
			timer.Stop()
			s.supervise.timer, s.supervise.timerAt = nil, time.Time{}
		}
	}
	check(t, update, false, false, false)
	h.Assistant.MachineID = "b"
	check(t, update, true, true, false)
	h.Assistant.SupervisionBatchMinutes = ptr(30)
	check(t, update, false, false, true)
	t.Run("reconnect", func(t *testing.T) {
		old := b.conns.Load()
		reconnect := func() {
			before := seq()
			b.Client().Peer().Close(errors.New("reconnect"))
			waitFor(t, "reconnect snapshot", func() bool { return seq() > before })
		}
		// The hub's empty Hello removes both overrides. A repeat only fences discovery.
		check(t, reconnect, true, true, true)
		check(t, reconnect, true, false, false)
		check(t, func() {
			if err := b.onHello(old, mustJSON(h)); err != nil {
				t.Fatal(err)
			}
		}, false, false, false)
	})
}
