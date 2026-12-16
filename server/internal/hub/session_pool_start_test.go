package hub

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/extwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

func TestStartSessionWithPoolParentAndLinks(t *testing.T) {
	h := newTestHub(t)
	h.store = newMemStore()
	m := newMachine(h, MachineConfig{
		ID:        "box",
		Name:      "Studio Mac",
		Launchers: []assistantwire.ConfiguredLauncher{{Name: "claude", AgentType: "claude"}},
	})
	m.managed = true
	m.connected = true
	m.peer = &busNode{h: h, id: "box", done: make(chan struct{})}
	registerMachine(h, m)

	h.bus.idents = &memIdents{}
	mux := http.NewServeMux()
	h.busRoutes(mux)
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	token, err := h.createBusToken(context.Background(), assistantwire.AssistantID, "Test manager")
	if err != nil {
		t.Fatal(err)
	}

	var mu sync.Mutex
	var gotResolve assistantwire.ExecutionPoolResolveParams
	var gotNodeParams map[string]any
	var gotLinks assistantwire.EntitySessionLinksParams

	manager := connectGuardManagerWith(t, srv.URL, assistantwire.AssistantID, token, func(method string, raw json.RawMessage) (any, error) {
		switch method {
		case assistantwire.MethodExecutionPoolResolve:
			var p assistantwire.ExecutionPoolResolveParams
			if err := json.Unmarshal(raw, &p); err != nil {
				return nil, err
			}
			mu.Lock()
			gotResolve = p
			mu.Unlock()
			return proto.ExecutionPoolResolveResult{
				PoolID:      "coding-pool",
				Kind:        proto.ExecutionPoolNode,
				Machine:     "box",
				ResolvedCwd: p.Request.MachineDirs["box"],
				Launcher:    "claude",
				Spec: proto.ExecutionSpec{
					Runtime: "claude",
					Channel: "native:claude",
					Model:   "claude-sonnet-4-6",
					Effort:  "high",
				},
				Verdict: proto.CombinationVerdict{Level: proto.CombinationAllowed, Recommended: true},
			}, nil
		case assistantwire.MethodAgentStartParams:
			var p assistantwire.AgentStartParams
			_ = json.Unmarshal(raw, &p)
			return map[string]any{"params": p.Params}, nil
		case devicewire.MethodCall:
			var call devicewire.NodeCall
			if err := json.Unmarshal(raw, &call); err != nil {
				return nil, err
			}
			if call.Method == "session.start" {
				var params map[string]any
				_ = json.Unmarshal(call.Params, &params)
				mu.Lock()
				gotNodeParams = params
				mu.Unlock()
				return map[string]any{
					"session": proto.Session{
						SessionID: "sess-pool-1",
						MachineID: "box",
						Cwd:       "/Users/dev/code/persona",
						Agent:     "claude",
						Launcher:  "claude",
						Model:     "claude-sonnet-4-6",
						State:     proto.StateWorking,
					},
				}, nil
			}
			return map[string]any{}, nil
		case assistantwire.MethodEntitySessionLinks:
			var p assistantwire.EntitySessionLinksParams
			if err := json.Unmarshal(raw, &p); err != nil {
				return nil, err
			}
			mu.Lock()
			gotLinks = p
			mu.Unlock()
			return map[string]any{"ok": true}, nil
		default:
			return map[string]any{}, nil
		}
	})
	poolManagerHello(t, manager, proto.FeatureExecutionPools, proto.FeatureEntityLinks)
	h.devices.mu.Lock()
	h.devices.upOpen = map[string]bool{devicesOwner: true}
	h.devices.mu.Unlock()

	// Caller omits machine_id and cwd; Core resolves both via pool + machine_dirs and attaches parent + peer link.
	body := `{
		"pool": "coding-pool",
		"machine_dirs": {"box": "/Users/dev/code/persona"},
		"parent": "session:devbox/root-1",
		"links": [{"peer": "resource:rfc-pools", "relation": "references"}],
		"prompt": "run tests"
	}`
	req := httptest.NewRequest(http.MethodPost, "/api/v1/sessions", strings.NewReader(body))
	req = req.WithContext(context.WithValue(req.Context(), principalKey{}, principal{Role: roleFull}))
	w := httptest.NewRecorder()
	h.startSession(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("POST /api/v1/sessions with pool: %d %s", w.Code, w.Body.String())
	}

	mu.Lock()
	defer mu.Unlock()
	if gotResolve.Request.Pool != "coding-pool" || gotResolve.Request.MachineDirs["box"] != "/Users/dev/code/persona" {
		t.Fatalf("unexpected pool resolve request: %+v", gotResolve)
	}
	if gotNodeParams["cwd"] != "/Users/dev/code/persona" || gotNodeParams["launcher"] != "claude" || gotNodeParams["model"] != "claude-sonnet-4-6" {
		t.Fatalf("unexpected node session.start params: %+v", gotNodeParams)
	}
	for _, forbidden := range []string{"pool", "machine_dirs", "allowed_machines", "sticky_machine", "parent", "links"} {
		if _, exists := gotNodeParams[forbidden]; exists {
			t.Fatalf("node session.start must not receive %q: %+v", forbidden, gotNodeParams)
		}
	}
	if gotLinks.Session != proto.SessionEntityRef("box", "sess-pool-1") || len(gotLinks.Links) != 2 {
		t.Fatalf("expected 2 initial links attached to box/sess-pool-1, got %+v", gotLinks)
	}
	if gotLinks.Links[0].Peer != "session:devbox/root-1" || gotLinks.Links[0].Direction != "from" || gotLinks.Links[0].Relation != proto.EntityLinkParent {
		t.Fatalf("expected parent link first, got %+v", gotLinks.Links[0])
	}
}

func TestStartSessionWithPoolDualMachineRoutingAndConflict(t *testing.T) {
	h := newTestHub(t)
	h.store = newMemStore()

	machineA := newMachine(h, MachineConfig{
		ID:        "machine-a",
		Name:      "Machine A",
		Launchers: []assistantwire.ConfiguredLauncher{{Name: "launcher-a", AgentType: "claude"}},
	})
	machineA.managed = true
	machineA.connected = true
	machineA.peer = &busNode{h: h, id: "machine-a", done: make(chan struct{})}
	registerMachine(h, machineA)

	machineB := newMachine(h, MachineConfig{
		ID:        "machine-b",
		Name:      "Machine B",
		Launchers: []assistantwire.ConfiguredLauncher{{Name: "launcher-b", AgentType: "claude"}},
	})
	machineB.managed = true
	machineB.connected = true
	machineB.peer = &busNode{h: h, id: "machine-b", done: make(chan struct{})}
	registerMachine(h, machineB)

	h.bus.idents = &memIdents{}
	mux := http.NewServeMux()
	h.busRoutes(mux)
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	token, err := h.createBusToken(context.Background(), assistantwire.AssistantID, "Test manager")
	if err != nil {
		t.Fatal(err)
	}

	var mu sync.Mutex
	var resolveCalls []assistantwire.ExecutionPoolResolveParams
	var startedMachine string
	var startedParams map[string]any

	manager := connectGuardManagerWith(t, srv.URL, assistantwire.AssistantID, token, func(method string, raw json.RawMessage) (any, error) {
		switch method {
		case assistantwire.MethodExecutionPoolResolve:
			var p assistantwire.ExecutionPoolResolveParams
			if err := json.Unmarshal(raw, &p); err != nil {
				return nil, err
			}
			mu.Lock()
			resolveCalls = append(resolveCalls, p)
			mu.Unlock()
			// Simulate a pool where only machine-b is runnable.
			return proto.ExecutionPoolResolveResult{
				PoolID:      "coding-pool",
				Kind:        proto.ExecutionPoolNode,
				Machine:     "machine-b",
				ResolvedCwd: p.Request.MachineDirs["machine-b"],
				Launcher:    "launcher-b",
				Spec: proto.ExecutionSpec{
					Runtime: "claude",
					Channel: "gw",
					Model:   "claude-sonnet-4-6",
				},
				Verdict: proto.CombinationVerdict{Level: proto.CombinationAllowed, Recommended: true},
			}, nil
		case assistantwire.MethodAgentStartParams:
			var p assistantwire.AgentStartParams
			_ = json.Unmarshal(raw, &p)
			return map[string]any{"params": p.Params}, nil
		case devicewire.MethodCall:
			var call devicewire.NodeCall
			if err := json.Unmarshal(raw, &call); err != nil {
				return nil, err
			}
			if call.Method == "session.start" {
				var params map[string]any
				_ = json.Unmarshal(call.Params, &params)
				mu.Lock()
				startedMachine = call.MachineID
				startedParams = params
				mu.Unlock()
				return map[string]any{
					"session": proto.Session{
						SessionID: "sess-b-1",
						MachineID: call.MachineID,
						Cwd:       params["cwd"].(string),
						Agent:     "claude",
						Launcher:  params["launcher"].(string),
						Model:     "claude-sonnet-4-6",
						State:     proto.StateWorking,
					},
				}, nil
			}
			return map[string]any{}, nil
		default:
			return map[string]any{}, nil
		}
	})
	poolManagerHello(t, manager, proto.FeatureExecutionPools, proto.FeatureEntityLinks)
	h.devices.mu.Lock()
	h.devices.upOpen = map[string]bool{devicesOwner: true}
	h.devices.mu.Unlock()

	t.Run("sticky preference A routes cleanly to ready machine B with B checkout and launcher", func(t *testing.T) {
		mu.Lock()
		resolveCalls = nil
		startedMachine = ""
		startedParams = nil
		mu.Unlock()

		body := `{
			"pool": "coding-pool",
			"sticky_machine": "machine-a",
			"machine_dirs": {"machine-a": "/checkout/a", "machine-b": "/checkout/b"},
			"prompt": "run tests"
		}`
		req := httptest.NewRequest(http.MethodPost, "/api/v1/sessions", strings.NewReader(body))
		req = req.WithContext(context.WithValue(req.Context(), principalKey{}, principal{Role: roleFull}))
		w := httptest.NewRecorder()
		h.startSession(w, req)
		if w.Code != http.StatusOK {
			t.Fatalf("expected 200, got %d %s", w.Code, w.Body.String())
		}

		mu.Lock()
		defer mu.Unlock()
		if len(resolveCalls) != 1 {
			t.Fatalf("expected 1 resolve call, got %d", len(resolveCalls))
		}
		if resolveCalls[0].Request.StickyMachine != "machine-a" || len(resolveCalls[0].Request.AllowedMachines) != 0 {
			t.Fatalf("expected sticky preference machine-a without locking allowed_machines, got %+v", resolveCalls[0].Request)
		}
		if startedMachine != "machine-b" {
			t.Fatalf("expected session.start on machine-b, got %q", startedMachine)
		}
		if startedParams["cwd"] != "/checkout/b" || startedParams["launcher"] != "launcher-b" {
			t.Fatalf("expected machine-b checkout and launcher, got %+v", startedParams)
		}
	})

	t.Run("explicit machine_id A conflicts with allowed_machines B before start", func(t *testing.T) {
		mu.Lock()
		resolveCalls = nil
		startedMachine = ""
		startedParams = nil
		mu.Unlock()

		body := `{
			"pool": "coding-pool",
			"machine_id": "machine-a",
			"allowed_machines": ["machine-b"],
			"machine_dirs": {"machine-a": "/checkout/a", "machine-b": "/checkout/b"},
			"prompt": "run tests"
		}`
		req := httptest.NewRequest(http.MethodPost, "/api/v1/sessions", strings.NewReader(body))
		req = req.WithContext(context.WithValue(req.Context(), principalKey{}, principal{Role: roleFull}))
		w := httptest.NewRecorder()
		h.startSession(w, req)
		if w.Code != http.StatusBadRequest {
			t.Fatalf("expected 400 conflict, got %d %s", w.Code, w.Body.String())
		}

		mu.Lock()
		defer mu.Unlock()
		if len(resolveCalls) != 0 {
			t.Fatalf("expected no resolve call on conflicting machine_id/allowed_machines, got %+v", resolveCalls)
		}
		if startedMachine != "" {
			t.Fatalf("expected no session.start on conflict, got %q (%+v)", startedMachine, startedParams)
		}
	})

	t.Run("explicit machine_id A rejects mismatched resolved machine B before start", func(t *testing.T) {
		mu.Lock()
		resolveCalls = nil
		startedMachine = ""
		startedParams = nil
		mu.Unlock()

		body := `{
			"pool": "coding-pool",
			"machine_id": "machine-a",
			"machine_dirs": {"machine-a": "/checkout/a", "machine-b": "/checkout/b"},
			"prompt": "run tests"
		}`
		req := httptest.NewRequest(http.MethodPost, "/api/v1/sessions", strings.NewReader(body))
		req = req.WithContext(context.WithValue(req.Context(), principalKey{}, principal{Role: roleFull}))
		w := httptest.NewRecorder()
		h.startSession(w, req)
		if w.Code != http.StatusBadRequest {
			t.Fatalf("expected 400 mismatch, got %d %s", w.Code, w.Body.String())
		}

		mu.Lock()
		defer mu.Unlock()
		if len(resolveCalls) != 1 || len(resolveCalls[0].Request.AllowedMachines) != 1 || resolveCalls[0].Request.AllowedMachines[0] != "machine-a" {
			t.Fatalf("expected allowed_machines locked to [machine-a], got %+v", resolveCalls)
		}
		if startedMachine != "" {
			t.Fatalf("expected no session.start when resolved machine mismatches machine_id, got %q", startedMachine)
		}
	})
}

// A pool is its manager's: a start that names a manager has that manager resolve it, not the default one, which may
// keep another pool of the same name on other computers.
func TestStartSessionResolvesThePoolOnTheRequestsManager(t *testing.T) {
	h := newTestHub(t)
	h.store = newMemStore()
	h.bus.idents = &memIdents{}
	mux := http.NewServeMux()
	h.busRoutes(mux)
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)

	var mu sync.Mutex
	asked := map[string]int{}
	answer := func(id string) func(string, json.RawMessage) (any, error) {
		return func(method string, _ json.RawMessage) (any, error) {
			if method != assistantwire.MethodExecutionPoolResolve {
				return map[string]any{}, nil
			}
			mu.Lock()
			asked[id]++
			mu.Unlock()
			return proto.ExecutionPoolResolveResult{PoolID: "coding", Kind: proto.ExecutionPoolNode,
				Verdict: proto.CombinationVerdict{Level: proto.CombinationBlocked}}, nil
		}
	}
	const other = "m-0b0b0b"
	poolManagerHello(t, connectGuardManager(t, h, srv.URL, assistantwire.AssistantID, answer(assistantwire.AssistantID)), proto.FeatureExecutionPools)
	poolManagerHello(t, connectGuardManager(t, h, srv.URL, other, answer(other)), proto.FeatureExecutionPools)

	start := func(manager string) int {
		req := httptest.NewRequest(http.MethodPost, "/api/v1/sessions", strings.NewReader(`{"pool":"coding","prompt":"go"}`))
		if manager != "" {
			req.Header.Set(assistantwire.ManagerHeader, manager)
		}
		req = req.WithContext(context.WithValue(req.Context(), principalKey{}, principal{Role: roleFull}))
		w := httptest.NewRecorder()
		h.startSession(w, req)
		return w.Code
	}
	count := func(id string) int {
		mu.Lock()
		defer mu.Unlock()
		return asked[id]
	}
	// Both managers answer "nothing is ready", so each start ends at 400 once its manager was asked.
	if code := start(""); code != http.StatusBadRequest || count(assistantwire.AssistantID) != 1 || count(other) != 0 {
		t.Fatalf("a start naming no manager: %d, asked %v", code, asked)
	}
	if code := start(other); code != http.StatusBadRequest || count(other) != 1 || count(assistantwire.AssistantID) != 1 {
		t.Fatalf("a start naming %s: %d, asked %v", other, code, asked)
	}
	if code := start("m-0c0c0c"); code != http.StatusNotFound || count(other) != 1 || count(assistantwire.AssistantID) != 1 {
		t.Fatalf("a start naming a manager the hub does not know: %d, asked %v", code, asked)
	}
}

func poolManagerHello(t *testing.T, manager *guardManager, capabilities ...string) {
	t.Helper()
	if err := manager.call(t, busHello, map[string]any{"id": manager.id, "capabilities": capabilities}, nil); err != nil {
		t.Fatal(err)
	}
}

func TestExecutionPoolFeaturesFollowDefaultManager(t *testing.T) {
	h := newTestHub(t)
	const pools, links = proto.FeatureExecutionPools, proto.FeatureEntityLinks
	both := []string{pools, links}
	h.keepExtReport("extension", &extwire.Report{Features: both})
	other := helloManager(t, h, "m-0b0b0b")
	other.presence.Capabilities = both
	wantFeatures(t, "only other manager and extension", h.features(), nil, both)
	m := helloManager(t, h, assistantwire.AssistantID, both...)
	for _, caps := range [][]string{nil, {pools}, {links}, both} {
		m.presence.Capabilities = caps
		got := h.features()
		for _, feature := range both {
			if slices.Contains(got, feature) != slices.Contains(caps, feature) {
				t.Errorf("manager capabilities %v: feature %s listed=%v", caps, feature, slices.Contains(got, feature))
			}
		}
	}
	managerGone(h, assistantwire.AssistantID)
	wantFeatures(t, "default disconnected", h.features(), nil, both)
}

func TestStartSessionPoolAdmission(t *testing.T) {
	const pool, plan = proto.FeatureExecutionPools, assistantwire.CapabilityAgentStartPlan
	for _, tc := range []struct {
		name, body             string
		caps                   []string
		saturated              bool
		status                 int
		code                   string
		resolves, fits, starts int32
	}{
		{"missing pool launcher", `{"pool":"coding"}`, []string{pool}, false, 400, "", 1, 1, 0},
		{"manager returned a replacement", `{"pool":"coding","machine_id":"machine"}`, []string{pool}, false, 409, proto.CodeLauncherMissing, 1, 1, 0},
		{"ordinary start swaps", `{"machine_id":"machine","launcher":"codex"}`, nil, false, 200, "", 0, 1, 1},
		{"negotiated start swaps", `{"machine_id":"machine","launcher":"codex"}`, []string{plan}, false, 200, "", 0, 1, 1},
		{"scoped mode escalation", `{"machine_id":"machine"}`, []string{plan}, false, 403, "", 0, 1, 0},
		{"pool outside allowlist", `{"pool":"coding","allowed_machines":["other"]}`, []string{pool}, false, 400, "", 1, 0, 0},
		{"caller launcher overrides pool", `{"pool":"coding","launcher":"codex"}`, []string{pool}, false, 200, "", 1, 1, 1},
		{"saturated", `{"pool":"coding"}`, []string{pool}, true, 409, "pool_saturated", 1, 0, 0},
		{"older pool manager", `{"pool":"coding"}`, []string{proto.FeatureEntityLinks}, false, 409, "manager_outdated", 0, 0, 0},
		{"older links manager", `{"machine_id":"machine","links":[{"peer":"ext:board/card"}]}`, []string{pool}, false, 409, "manager_outdated", 0, 0, 0},
		{"older parent manager", `{"machine_id":"machine","parent":"session:machine/root"}`, []string{pool}, false, 409, "manager_outdated", 0, 0, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newTestHub(t)
			var resolves, fits, starts atomic.Int32
			startReceiptNode(t, h, func(_ context.Context, raw json.RawMessage) (any, error) {
				starts.Add(1)
				var in struct{ Launcher string }
				if err := json.Unmarshal(raw, &in); err != nil || in.Launcher != "codex-cpa" {
					t.Errorf("node launcher: %s, %v", raw, err)
				}
				return map[string]any{"session": proto.Session{SessionID: "created"}}, nil
			})
			hub, _ := testRPCPair(t, nil, func(_ context.Context, method string, raw json.RawMessage) (any, error) {
				switch method {
				case assistantwire.MethodExecutionPoolResolve:
					resolves.Add(1)
					return proto.ExecutionPoolResolveResult{Machine: "machine", PoolName: "Coding", Launcher: "codex", Saturated: tc.saturated,
						Kind: proto.ExecutionPoolNode, Verdict: proto.CombinationVerdict{Level: proto.CombinationAllowed}}, nil
				case assistantwire.MethodAgentStartParams:
					fits.Add(1)
					var p assistantwire.AgentStartParams
					if err := json.Unmarshal(raw, &p); err != nil {
						return nil, err
					}
					if slices.Contains(tc.caps, plan) {
						if p.Plan == nil || p.Params != nil {
							return nil, errors.New("missing typed intent")
						}
						out := assistantwire.AgentStartPlan{MachineID: "machine", AgentStartSelection: p.Plan.AgentStartSelection}
						out.Launcher, out.PermissionMode = "codex-cpa", proto.ModeBypass
						return out, nil
					}
					if p.Params["require_launcher"] == true && tc.code != proto.CodeLauncherMissing {
						return nil, &rpc.Error{Code: assistantwire.CodeBadRequest, Message: "Launcher codex is unavailable"}
					}
					p.Params["launcher"] = "codex-cpa"
					return map[string]any{"params": p.Params}, nil
				}
				t.Errorf("extra synchronous call: %s", method)
				return nil, nil
			}, nil)
			h.bus.current = map[string]*busConn{assistantwire.AssistantID: {peer: hub,
				presence: busPresence{ID: assistantwire.AssistantID, Capabilities: tc.caps}}}
			r := httptest.NewRequest(http.MethodPost, "/api/v1/sessions", strings.NewReader(tc.body))
			caller := principal{Role: roleFull}
			if tc.status == http.StatusForbidden {
				caller.Role = roleScoped
			}
			r = r.WithContext(context.WithValue(r.Context(), principalKey{}, caller))
			w := httptest.NewRecorder()
			h.startSession(inboxLocaleWriter{w, i18n.En}, r)
			var body struct{ Code, Error string }
			if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
				t.Fatal(err)
			}
			if w.Code != tc.status || tc.code != "" && body.Code != tc.code || resolves.Load() != tc.resolves || fits.Load() != tc.fits || starts.Load() != tc.starts {
				t.Errorf("HTTP %d %s; resolve/fit/start = %d/%d/%d", w.Code, w.Body, resolves.Load(), fits.Load(), starts.Load())
			}
			if tc.saturated && body.Error != "Coding is already running its maximum number of tasks. Try again when one finishes." {
				t.Errorf("saturation message = %q", body.Error)
			}
		})
	}
}

func poolTestManager(t *testing.T, h *Hub, id string, answer rpc.Handler, capabilities ...string) {
	t.Helper()
	peer, _ := testRPCPair(t, nil, answer, nil)
	if h.bus.current == nil {
		h.bus.current = make(map[string]*busConn)
	}
	h.bus.current[id] = &busConn{peer: peer, presence: busPresence{ID: id, Capabilities: append(capabilities, assistantwire.CapabilityExecutionPools)}}
}

func poolTarget() proto.ExecutionPoolResolveResult {
	return proto.ExecutionPoolResolveResult{
		PoolID: "coding", PoolName: "Coding", Kind: proto.ExecutionPoolNode, Machine: "machine",
		Launcher: "claude", MaxConcurrentTasks: 1, Verdict: proto.CombinationVerdict{Level: proto.CombinationAllowed},
	}
}

func TestStartSessionPoolAtomicReserveConcurrencyAndRelease(t *testing.T) {
	t.Run("concurrent starts racing for last slot allow only one and release on completion", func(t *testing.T) {
		h := newTestHub(t)
		h.listedWait = 50 * time.Millisecond

		nodeEntered := make(chan struct{}, 2)
		nodeRelease := make(chan struct{})
		var nodeStarts atomic.Int32
		startReceiptNode(t, h, func(_ context.Context, _ json.RawMessage) (any, error) {
			nodeStarts.Add(1)
			nodeEntered <- struct{}{}
			<-nodeRelease
			return map[string]any{"session": proto.Session{SessionID: "sess-1", State: proto.StateWorking}}, nil
		})

		var mu sync.Mutex
		activeSlots := 0
		nextID := 0
		var released []assistantwire.ExecutionPoolReservationID
		var reserveCalls, resolveCalls atomic.Int32

		poolTestManager(t, h, assistantwire.AssistantID, func(_ context.Context, method string, raw json.RawMessage) (any, error) {
			switch method {
			case assistantwire.MethodExecutionPoolResolve:
				resolveCalls.Add(1)
				return nil, errors.New("unexpected fallback to pool_resolve")
			case assistantwire.MethodExecutionPoolReserve:
				reserveCalls.Add(1)
				mu.Lock()
				defer mu.Unlock()
				out := assistantwire.ExecutionPoolReserveResult{Result: poolTarget()}
				if activeSlots >= 1 {
					out.Result.ActiveTasks, out.Result.Saturated = activeSlots, true
					return out, nil
				}
				activeSlots++
				nextID++
				out.ReservationID = assistantwire.ExecutionPoolReservationID(fmt.Sprintf("res-%d", nextID))
				return out, nil
			case assistantwire.MethodExecutionPoolRelease:
				var p assistantwire.ExecutionPoolReleaseParams
				if err := json.Unmarshal(raw, &p); err != nil {
					return nil, err
				}
				mu.Lock()
				if activeSlots > 0 {
					activeSlots--
				}
				released = append(released, p.ReservationID)
				mu.Unlock()
				return assistantwire.ExecutionPoolReleaseResult{Released: true}, nil
			case assistantwire.MethodAgentStartParams:
				var p assistantwire.AgentStartParams
				_ = json.Unmarshal(raw, &p)
				return map[string]any{"params": p.Params}, nil
			}
			return nil, nil
		}, assistantwire.CapabilityExecutionPoolReserve)

		doStart := func() *httptest.ResponseRecorder {
			r := httptest.NewRequest(http.MethodPost, "/api/v1/sessions", strings.NewReader(`{"pool":"coding","prompt":"hi"}`))
			r = r.WithContext(context.WithValue(r.Context(), principalKey{}, principal{Role: roleFull}))
			w := httptest.NewRecorder()
			h.startSession(inboxLocaleWriter{w, i18n.En}, r)
			return w
		}

		var w1, w2 *httptest.ResponseRecorder
		done1 := make(chan struct{})
		go func() {
			w1 = doStart()
			close(done1)
		}()
		// Wait until start #1 holds the slot and is blocked inside session.start on the node.
		<-nodeEntered

		// Start #2 races while start #1 is in flight and must get 409 pool_saturated immediately.
		w2 = doStart()
		if w2.Code != http.StatusConflict || !strings.Contains(w2.Body.String(), "pool_saturated") {
			t.Fatalf("second racing start = %d %s, want 409 pool_saturated", w2.Code, w2.Body.String())
		}
		close(nodeRelease)
		<-done1
		if w1.Code != http.StatusOK {
			t.Fatalf("first start = %d %s, want 200", w1.Code, w1.Body.String())
		}

		mu.Lock()
		gotReleased := slices.Clone(released)
		gotActive := activeSlots
		mu.Unlock()
		if nodeStarts.Load() != 1 || reserveCalls.Load() != 2 || resolveCalls.Load() != 0 {
			t.Fatalf("starts=%d reserve=%d resolve=%d", nodeStarts.Load(), reserveCalls.Load(), resolveCalls.Load())
		}
		if gotActive != 0 || len(gotReleased) != 1 || gotReleased[0] != "res-1" {
			t.Fatalf("after completion active=%d released=%v", gotActive, gotReleased)
		}
	})

	for _, failAt := range []string{"success", "node_error", "agent_start_params", "timeout", "cancel", "wrong_machine", "owner_changed", "wrong_launcher", "permission", "legacy_reply"} {
		t.Run("release on issuer/"+failAt, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				h := newTestHub(t)
				var reserves, releases, fits, starts atomic.Int32
				startReceiptNode(t, h, func(_ context.Context, _ json.RawMessage) (any, error) {
					starts.Add(1)
					if failAt == "node_error" {
						return nil, errors.New("node start boom")
					}
					return map[string]any{"session": proto.Session{SessionID: "created"}}, nil
				})
				const owner = "m-0b0b0b"
				h.cfg.Machines = []MachineConfig{h.byID["machine"].cfg}
				h.devices.assign, h.devices.assignRead = map[string]string{"machine": owner}, true
				ctx, cancel := context.WithTimeout(t.Context(), time.Second)
				defer cancel()
				poolTestManager(t, h, assistantwire.AssistantID, func(_ context.Context, method string, raw json.RawMessage) (any, error) {
					switch method {
					case assistantwire.MethodExecutionPoolReserve:
						reserves.Add(1)
						return assistantwire.ExecutionPoolReserveResult{ReservationID: "res-fail", Result: poolTarget()}, nil
					case assistantwire.MethodExecutionPoolRelease:
						var p assistantwire.ExecutionPoolReleaseParams
						if json.Unmarshal(raw, &p) != nil || p.ReservationID != "res-fail" {
							t.Errorf("wrong reservation: %s", raw)
						}
						releases.Add(1)
						return assistantwire.ExecutionPoolReleaseResult{Released: true}, nil
					}
					t.Errorf("unexpected request to issuer: %s", method)
					return nil, nil
				}, assistantwire.CapabilityExecutionPoolReserve)
				poolTestManager(t, h, owner, func(_ context.Context, method string, raw json.RawMessage) (any, error) {
					fits.Add(1)
					var p assistantwire.AgentStartParams
					if method != assistantwire.MethodAgentStartParams || json.Unmarshal(raw, &p) != nil || p.Plan == nil || !p.Plan.RequireLauncher || p.Params != nil {
						t.Errorf("unexpected request to machine owner: %s %s", method, raw)
						return nil, errors.New("unexpected call")
					}
					plan := assistantwire.AgentStartPlan{MachineID: "machine", AgentStartSelection: p.Plan.AgentStartSelection}
					switch failAt {
					case "agent_start_params":
						return nil, &rpc.Error{Code: assistantwire.CodeBadRequest, Message: "bad launcher"}
					case "cancel":
						cancel()
						fallthrough
					case "timeout":
						<-ctx.Done()
						<-t.Context().Done()
					case "owner_changed":
						h.devices.mu.Lock()
						h.devices.assign["machine"] = assistantwire.AssistantID
						h.devices.mu.Unlock()
					case "wrong_machine":
						plan.MachineID = "another"
					case "wrong_launcher":
						plan.Launcher = "replacement"
					case "permission":
						plan.PermissionMode = proto.ModeBypass
					case "legacy_reply":
						return struct{}{}, nil
					}
					return plan, nil
				}, assistantwire.CapabilityAgentStartPlan)
				r := httptest.NewRequestWithContext(context.WithValue(ctx, principalKey{}, principal{Role: roleFull}), http.MethodPost, "/api/v1/sessions", strings.NewReader(`{"pool":"coding","permission_mode":"default"}`))
				w := httptest.NewRecorder()
				h.startSession(inboxLocaleWriter{w, i18n.En}, r)
				wantStarts := int32(0)
				if failAt == "success" || failAt == "node_error" {
					wantStarts = 1
				}
				if (w.Code == http.StatusOK) != (failAt == "success") || reserves.Load() != 1 || releases.Load() != 1 || fits.Load() != 1 || starts.Load() != wantStarts {
					t.Fatalf("HTTP %d %s; reserve/release/plan/start = %d/%d/%d/%d", w.Code, w.Body, reserves.Load(), releases.Load(), fits.Load(), starts.Load())
				}
			})
		})
	}

	t.Run("async starting session holds reservation until settled", func(t *testing.T) {
		h := newTestHub(t)
		h.listedWait = 30 * time.Millisecond
		startReceiptNode(t, h, func(_ context.Context, _ json.RawMessage) (any, error) {
			return map[string]any{"session": proto.Session{SessionID: "sess-async", Starting: true}}, nil
		})
		m := h.localMachine("machine")
		releaseCh := make(chan assistantwire.ExecutionPoolReservationID, 1)
		poolTestManager(t, h, assistantwire.AssistantID, func(_ context.Context, method string, raw json.RawMessage) (any, error) {
			switch method {
			case assistantwire.MethodExecutionPoolReserve:
				return assistantwire.ExecutionPoolReserveResult{
					Result:        poolTarget(),
					ReservationID: "res-async",
				}, nil
			case assistantwire.MethodExecutionPoolRelease:
				var p assistantwire.ExecutionPoolReleaseParams
				_ = json.Unmarshal(raw, &p)
				releaseCh <- p.ReservationID
				return assistantwire.ExecutionPoolReleaseResult{Released: true}, nil
			case assistantwire.MethodAgentStartParams:
				var p assistantwire.AgentStartParams
				_ = json.Unmarshal(raw, &p)
				return map[string]any{"params": p.Params}, nil
			}
			return nil, nil
		}, assistantwire.CapabilityExecutionPoolReserve)

		r := httptest.NewRequest(http.MethodPost, "/api/v1/sessions", strings.NewReader(`{"pool":"coding","async":true,"prompt":"hi"}`))
		r = r.WithContext(context.WithValue(r.Context(), principalKey{}, principal{Role: roleFull}))
		w := httptest.NewRecorder()
		h.startSession(inboxLocaleWriter{w, i18n.En}, r)
		if w.Code != http.StatusOK {
			t.Fatalf("async start = %d %s", w.Code, w.Body.String())
		}
		select {
		case got := <-releaseCh:
			t.Fatalf("released %q prematurely while async session was still Starting", got)
		case <-time.After(80 * time.Millisecond):
		}

		// Mark the session as settled (working, Starting=false) in the machine's session list.
		m.mu.Lock()
		m.sessions = []proto.Session{
			{SessionID: "sess-async", MachineID: "machine", State: proto.StateWorking, Starting: false},
		}
		m.mu.Unlock()

		select {
		case got := <-releaseCh:
			if got != "res-async" {
				t.Fatalf("released id = %q, want res-async", got)
			}
		case <-time.After(2 * time.Second):
			t.Fatal("timed out waiting for async reservation release after session settled")
		}
	})

	t.Run("older manager without execution_pool_reserve falls back to check-only pool_resolve", func(t *testing.T) {
		h := newTestHub(t)
		startReceiptNode(t, h, func(_ context.Context, _ json.RawMessage) (any, error) {
			return map[string]any{"session": proto.Session{SessionID: "sess-legacy", State: proto.StateWorking}}, nil
		})
		var resolveCalls, reserveCalls, releaseCalls atomic.Int32
		poolTestManager(t, h, assistantwire.AssistantID, func(_ context.Context, method string, raw json.RawMessage) (any, error) {
			switch method {
			case assistantwire.MethodExecutionPoolResolve:
				resolveCalls.Add(1)
				return poolTarget(), nil
			case assistantwire.MethodExecutionPoolReserve:
				reserveCalls.Add(1)
				return nil, &rpc.Error{Code: "method_not_found", Message: "unknown method"}
			case assistantwire.MethodExecutionPoolRelease:
				releaseCalls.Add(1)
				return nil, &rpc.Error{Code: "method_not_found", Message: "unknown method"}
			case assistantwire.MethodAgentStartParams:
				var p assistantwire.AgentStartParams
				_ = json.Unmarshal(raw, &p)
				return map[string]any{"params": p.Params}, nil
			}
			return nil, nil
		})

		r := httptest.NewRequest(http.MethodPost, "/api/v1/sessions", strings.NewReader(`{"pool":"coding","prompt":"hi"}`))
		r = r.WithContext(context.WithValue(r.Context(), principalKey{}, principal{Role: roleFull}))
		w := httptest.NewRecorder()
		h.startSession(inboxLocaleWriter{w, i18n.En}, r)
		if w.Code != http.StatusOK {
			t.Fatalf("older manager start = %d %s", w.Code, w.Body.String())
		}
		if resolveCalls.Load() != 1 || reserveCalls.Load() != 0 || releaseCalls.Load() != 0 {
			t.Fatalf("resolve=%d reserve=%d release=%d, want 1/0/0", resolveCalls.Load(), reserveCalls.Load(), releaseCalls.Load())
		}
	})

	t.Run("partial runtime or channel override propagates pool-resolved spec dimensions to agent start params", func(t *testing.T) {
		for _, tc := range []struct {
			name string
			body string
		}{
			{name: "runtime_only", body: `{"pool":"coding","runtime":"codex","prompt":"hi"}`},
			{name: "channel_only", body: `{"pool":"coding","channel":"gw","prompt":"hi"}`},
		} {
			t.Run(tc.name, func(t *testing.T) {
				h := newTestHub(t)
				startReceiptNode(t, h, func(_ context.Context, _ json.RawMessage) (any, error) {
					return map[string]any{"session": proto.Session{SessionID: "sess-pool-override", State: proto.StateWorking}}, nil
				})
				var gotStartParams map[string]any
				poolTestManager(t, h, assistantwire.AssistantID, func(_ context.Context, method string, raw json.RawMessage) (any, error) {
					switch method {
					case assistantwire.MethodExecutionPoolReserve:
						return assistantwire.ExecutionPoolReserveResult{
							Result: proto.ExecutionPoolResolveResult{
								PoolID:   "coding",
								Kind:     proto.ExecutionPoolNode,
								Machine:  "machine",
								Launcher: "gw-codex",
								Spec: proto.ExecutionSpec{
									Runtime: "codex",
									Channel: "gw",
									Model:   "m1",
								},
								Verdict: proto.CombinationVerdict{Level: proto.CombinationAllowed},
							},
						}, nil
					case assistantwire.MethodAgentStartParams:
						var p assistantwire.AgentStartParams
						_ = json.Unmarshal(raw, &p)
						gotStartParams = p.Params
						return map[string]any{"params": p.Params}, nil
					}
					return nil, nil
				}, assistantwire.CapabilityExecutionPoolReserve)

				r := httptest.NewRequest(http.MethodPost, "/api/v1/sessions", strings.NewReader(tc.body))
				r = r.WithContext(context.WithValue(r.Context(), principalKey{}, principal{Role: roleFull}))
				w := httptest.NewRecorder()
				h.startSession(inboxLocaleWriter{w, i18n.En}, r)
				if w.Code != http.StatusOK {
					t.Fatalf("%s start = %d %s", tc.name, w.Code, w.Body.String())
				}
				if gotStartParams["runtime"] != "codex" || gotStartParams["channel"] != "gw" || gotStartParams["launcher"] != "gw-codex" {
					t.Fatalf("%s forwarded start params = %+v, want runtime=codex channel=gw launcher=gw-codex", tc.name, gotStartParams)
				}
			})
		}
	})
}

func TestSessionStartVersionMatrix(t *testing.T) {
	for _, manager := range []string{"old", "new"} {
		t.Run(manager+" manager", func(t *testing.T) {
			h := newTestHub(t)
			h.store = &newAgentStore{memStore: newMemStore(), b: assistantwire.ModelBinding{Provider: "launcher.claude", Model: "chosen"}}
			var starts atomic.Int32
			startReceiptNode(t, h, func(_ context.Context, raw json.RawMessage) (any, error) {
				starts.Add(1)
				var p struct{ Launcher, Model, Prompt string }
				if json.Unmarshal(raw, &p) != nil || p.Launcher != "claude" || p.Model != "chosen" || p.Prompt != "original" {
					t.Errorf("node input: %s", raw)
				}
				return map[string]any{"session": proto.Session{SessionID: "created"}}, nil
			})
			if manager == "new" {
				connectAssistant(t, h)
				requireThat(t, h.managerCan(assistantwire.AssistantID, assistantwire.CapabilityAgentStartPlan), "missing plan capability")
			} else {
				poolTestManager(t, h, assistantwire.AssistantID, func(_ context.Context, method string, raw json.RawMessage) (any, error) {
					var p assistantwire.AgentStartParams
					if method != assistantwire.MethodAgentStartParams || json.Unmarshal(raw, &p) != nil || p.Plan != nil || p.Params == nil {
						t.Errorf("unexpected legacy request: %s %s", method, raw)
						return nil, errors.New("unexpected request")
					}
					p.Params["launcher"], p.Params["model"] = "claude", "chosen"
					return map[string]any{"params": p.Params}, nil
				})
			}
			t.Run("old hub", func(t *testing.T) {
				var out struct {
					Params assistantwire.AgentStartSelection
				}
				in := assistantwire.AgentStartParams{MachineID: "machine", Params: map[string]any{"prompt": "original"}}
				err := h.asstOf(assistantwire.AssistantID).call(t.Context(), assistantwire.MethodAgentStartParams, in, &out)
				requireThat(t, err == nil && out.Params.Launcher == "claude" && out.Params.Model == "chosen", "legacy reply: %+v, %v", out, err)
			})
			t.Run("new hub", func(t *testing.T) {
				for _, tc := range []struct{ capability, mode string }{
					{"", ""}, {"default", ""}, {"acceptEdits", ""}, {"auto", ""}, {"bypassPermissions", ""}, {"dontask", ""}, {"readonly", ""}, {"readonly", proto.ModeBypass},
				} {
					body := fmt.Sprintf(`{"machine_id":"machine","prompt":"original","tab_name":"existing","capability":%q,"permission_mode":%q}`, tc.capability, tc.mode)
					w := modelsRequest(h, http.MethodPost, "/api/v1/sessions", body)
					checkThat(t, w.Code == http.StatusOK, "%+v: HTTP %d %s", tc, w.Code, w.Body)
					checkEqual(t, starts.Swap(0), 1, "node starts")
				}
			})
		})
	}
}
