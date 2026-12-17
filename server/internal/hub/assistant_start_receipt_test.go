package hub

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/devicewire"
)

// startRequest posts a new conversation's start (its first message), with op as X-Persona-Op-Id when set.
func startRequest(t *testing.T, ctx context.Context, handler http.Handler, token, op string) (int, map[string]any) {
	t.Helper()
	r := httptest.NewRequestWithContext(ctx, http.MethodPost, "https://hub.example.com/api/v1/assistant/conversations",
		strings.NewReader(`{"prompt":"Plan a weekend trip.","main":true}`))
	r.RemoteAddr = "127.0.0.1:12345"
	r.Header = http.Header{"Authorization": {"Bearer " + token}, "X-Persona-Client-Protocol": {"2"}, "X-Persona-Min-Hub-Protocol": {"1"}}
	if op != "" {
		r.Header.Set("X-Persona-Op-Id", op)
	}
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, r)
	var out map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
		t.Fatalf("response %d: %s", w.Code, w.Body.String())
	}
	return w.Code, out
}

func startedSession(id string) assistantwire.HTTPResponse {
	return assistantwire.HTTPResponse{Status: 200, Header: map[string][]string{"Content-Type": {"application/json"}},
		Body: []byte(`{"session":{"machine_id":"m1","session_id":"` + id + `"}}`)}
}

func receiptStates(s *receiptStore) map[string]string {
	s.ops.mu.Lock()
	defer s.ops.mu.Unlock()
	states := map[string]string{}
	for id, op := range s.ops.ops {
		states[id] = op.State
	}
	return states
}

// #1349: the same op id starts one conversation, however often it is asked, and gets the first answer back; a caller
// that went away before the answer still has its start finished and recorded.
func TestAssistantStartReceipt(t *testing.T) {
	h := newTestHub(t)
	store := &receiptStore{memStore: newMemStore(), ops: &clientOpsStore{ops: map[string]db.ClientOp{}}}
	h.store = store
	store.ops.read = make(chan struct{}, 1)
	manager, link := connectInboxManager(t, h)
	enableStartOps(t, link)
	var starts atomic.Int32
	arrived, finish := make(chan struct{}, 1), make(chan struct{})
	manager.mu.Lock()
	manager.http = func(_ context.Context, r assistantwire.HTTPRequest) (any, error) {
		if r.Path != "/api/v1/assistant/conversations" {
			return assistantwire.HTTPResponse{Status: 404, Body: []byte(`{}`)}, nil
		}
		n := starts.Add(1)
		if n == 1 {
			arrived <- struct{}{}
			<-finish
		}
		return startedSession("s" + string(rune('0'+n))), nil
	}
	manager.mu.Unlock()
	mux := h.routes()
	const op = "00000000-0000-4000-8000-000000001349"

	// The first: the app goes away while the assistant starts it.
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		r := httptest.NewRequestWithContext(ctx, http.MethodPost, "https://hub.example.com/api/v1/assistant/conversations",
			strings.NewReader(`{"prompt":"Plan a weekend trip.","main":true}`))
		r.RemoteAddr = "127.0.0.1:12345"
		r.Header = http.Header{"Authorization": {"Bearer " + h.cfg.Token}, "X-Persona-Client-Protocol": {"2"}, "X-Persona-Min-Hub-Protocol": {"1"}, "X-Persona-Op-Id": {op}}
		mux.ServeHTTP(httptest.NewRecorder(), r)
	}()
	<-arrived
	cancel()
	// The duplicate must wait on the pending receipt, even though the caller disconnected.
	go func() {
		select {
		case <-store.ops.read:
		case <-time.After(5 * time.Second):
			t.Error("duplicate did not poll the original receipt")
		}
		close(finish)
	}()
	if code, out := startRequest(t, t.Context(), mux, h.cfg.Token, op); code != 200 {
		t.Fatalf("concurrent retry: %d %v", code, out)
	}
	<-done
	if got := receiptStates(store); got[op] != "done" {
		t.Fatalf("receipt after the caller went away = %v", got)
	}

	// Asked again: the first answer, nothing started.
	for range 2 {
		code, out := startRequest(t, context.Background(), mux, h.cfg.Token, op)
		session, _ := out["session"].(map[string]any)
		if code != 200 || session["session_id"] != "s1" {
			t.Fatalf("repeat: %d %v", code, out)
		}
	}
	if n := starts.Load(); n != 1 {
		t.Fatalf("started %d times", n)
	}

	// Without an op id nothing changes: each request starts one.
	for range 2 {
		if code, out := startRequest(t, context.Background(), mux, h.cfg.Token, ""); code != 200 {
			t.Fatalf("without op id: %d %v", code, out)
		}
	}
	if n := starts.Load(); n != 3 {
		t.Fatalf("without op id: started %d times in all", n)
	}
}

// Offline nothing reached the assistant: no receipt, and the same op id starts it once the assistant is back.
func TestAssistantStartOfflineKeepsNoReceipt(t *testing.T) {
	h := newTestHub(t)
	store := &receiptStore{memStore: newMemStore(), ops: &clientOpsStore{ops: map[string]db.ClientOp{}}}
	h.store = store
	mux := h.routes()
	const op = "00000000-0000-4000-8000-000000001350"
	if code, out := startRequest(t, context.Background(), mux, h.cfg.Token, op); code != 503 || out["code"] != assistantwire.CodeAssistantOffline {
		t.Fatalf("offline: %d %v", code, out)
	}
	if got := receiptStates(store); len(got) != 0 {
		t.Fatalf("offline kept a receipt: %v", got)
	}
	manager, _ := connectInboxManager(t, h)
	var starts atomic.Int32
	manager.mu.Lock()
	manager.http = func(context.Context, assistantwire.HTTPRequest) (any, error) {
		starts.Add(1)
		return startedSession("s1"), nil
	}
	manager.mu.Unlock()
	for range 2 {
		if code, out := startRequest(t, context.Background(), mux, h.cfg.Token, op); code != 200 {
			t.Fatalf("back online: %d %v", code, out)
		}
	}
	if n := starts.Load(); n != 1 {
		t.Fatalf("started %d times", n)
	}
}

// Upgrading after a lost legacy reply cannot make the original start safe to repeat.
func TestAssistantStartCutOffStaysUnknown(t *testing.T) {
	h := newTestHub(t)
	store := newReceiptSentStore()
	h.store = store
	manager, link := connectInboxManager(t, h)
	manager.mu.Lock()
	manager.http = func(ctx context.Context, _ assistantwire.HTTPRequest) (any, error) {
		_ = link.ws.CloseNow()
		return nil, ctx.Err()
	}
	manager.mu.Unlock()
	mux := h.routes()
	const op = "00000000-0000-4000-8000-000000001351"
	check := func() {
		t.Helper()
		if code, out := startRequest(t, t.Context(), mux, h.cfg.Token, op); code != 502 || out["code"] != assistantwire.CodeAssistantInDoubt || out["delivered"] != "unknown" {
			t.Fatalf("cut off: %d %v", code, out)
		}
	}
	check()
	if got, _ := store.ClientOp(t.Context(), op); got == nil || got.State != "unknown" {
		t.Fatalf("receipt = %v", got)
	}
	replacement, peer := connectInboxManager(t, h)
	replacement.mu.Lock()
	replacement.http = func(context.Context, assistantwire.HTTPRequest) (any, error) {
		t.Error("repeated a legacy start")
		return startedSession("second"), nil
	}
	replacement.mu.Unlock()
	check()
	enableStartOps(t, peer)
	check()
}

// #13360: retry when the node received nothing, but keep non-retryable refusals.
func TestAssistantStartNodeUnreachableKeepsNoReceipt(t *testing.T) {
	h := newTestHub(t)
	store := &receiptStore{memStore: newMemStore(), ops: &clientOpsStore{ops: map[string]db.ClientOp{}}}
	h.store = store
	manager, _ := connectInboxManager(t, h)
	var starts atomic.Int32
	var answer atomic.Value
	answer.Store(assistantwire.HTTPResponse{Status: http.StatusServiceUnavailable, Header: map[string][]string{"Content-Type": {"application/json"}},
		Body: []byte(`{"code":"node_unreachable","delivered":"none","retryable":true,"error":"machine is offline"}`)})
	manager.mu.Lock()
	manager.http = func(_ context.Context, r assistantwire.HTTPRequest) (any, error) {
		if r.Path != "/api/v1/assistant/conversations" {
			return assistantwire.HTTPResponse{Status: 404, Body: []byte(`{}`)}, nil
		}
		starts.Add(1)
		return answer.Load(), nil
	}
	manager.mu.Unlock()
	mux := h.routes()
	const op = "00000000-0000-4000-8000-000000013360"
	for i := range 2 { // the node away: each try reaches the manager
		code, out := startRequest(t, context.Background(), mux, h.cfg.Token, op)
		if code != http.StatusServiceUnavailable || out["code"] != "node_unreachable" || out["delivered"] != "none" {
			t.Fatalf("node away, try %d: %d %v", i+1, code, out)
		}
		if got := receiptStates(store); len(got) != 0 {
			t.Fatalf("node away, try %d kept a receipt: %v", i+1, got)
		}
		if n := starts.Load(); n != int32(i+1) {
			t.Fatalf("node away, try %d: the manager was asked %d times", i+1, n)
		}
	}
	answer.Store(startedSession("s1")) // the node back
	for range 2 {
		code, out := startRequest(t, context.Background(), mux, h.cfg.Token, op)
		if session, _ := out["session"].(map[string]any); code != http.StatusOK || session["session_id"] != "s1" {
			t.Fatalf("node back: %d %v", code, out)
		}
	}
	if n := starts.Load(); n != 3 {
		t.Fatalf("the manager was asked %d times, want 3 (two refused, one started)", n)
	}
	if got := receiptStates(store); got[op] != "done" {
		t.Fatalf("receipt after the start = %v", got)
	}

	const busyOp = "00000000-0000-4000-8000-000000013361"
	answer.Store(assistantwire.HTTPResponse{Status: http.StatusConflict, Header: map[string][]string{"Content-Type": {"application/json"}},
		Body: []byte(`{"code":"conversation_busy","delivered":"none","retryable":false,"error":"busy"}`)})
	for range 2 {
		if code, out := startRequest(t, context.Background(), mux, h.cfg.Token, busyOp); code != http.StatusConflict || out["code"] != "conversation_busy" {
			t.Fatalf("busy: %d %v", code, out)
		}
	}
	if n := starts.Load(); n != 4 {
		t.Fatalf("a refusal that is not retryable reached the manager %d times in all, want 4", n)
	}
	if got := receiptStates(store); got[busyOp] != "failed" {
		t.Fatalf("receipt of the busy refusal = %v", got)
	}
}

type startReceiptStore struct {
	*receiptSentStore
	beforeReopen func()
}

func (s *startReceiptStore) ReopenClientOp(ctx context.Context, id, state string) (bool, error) {
	if s.beforeReopen != nil {
		s.beforeReopen()
	}
	return s.receiptSentStore.ReopenClientOp(ctx, id, state)
}

// A retry may consult only the manager that took the first request, on a connection that still deduplicates it.
func TestAssistantStartCutOffReconcilesWhenManagerSupportsOpID(t *testing.T) {
	const owner, team = assistantwire.AssistantID, "m-44a001"
	const op, body = "00000000-0000-4000-8000-000000023538", `{"prompt":"Investigate deploy."}`
	for _, caller := range []principal{
		{ID: "dev_phone", Role: roleFull},
		{ID: "extension:chat", Role: roleExtension, Extension: "chat", Manager: owner},
	} {
		t.Run(caller.Role, func(t *testing.T) {
			h := newTestHub(t)
			store := &startReceiptStore{receiptSentStore: newReceiptSentStore()}
			h.store, h.bus.idents = store, newMemManagerStore()
			other := connectFakeManager(t, h, serveTestBusHub(t, h), team, assistantwire.CapabilityAssistantStartOpID)
			start, requestID := h.startConversationOnce(), op
			post := func(p principal, manager, payload string, want int) {
				t.Helper()
				r := httptest.NewRequest("POST", "/api/v1/assistant/conversations", strings.NewReader(payload))
				r.Header.Set("X-Persona-Op-Id", requestID)
				r.Header.Set(ManagerHeader, manager)
				w := httptest.NewRecorder()
				start(w, r.WithContext(context.WithValue(r.Context(), principalKey{}, p)))
				if w.Code != want || want == 409 && errorCodeOf(w.Body.Bytes()) != "op_id_reused" ||
					want == 502 && errorCodeOf(w.Body.Bytes()) != assistantwire.CodeAssistantInDoubt ||
					want == 200 && !strings.Contains(w.Body.String(), "s-reconciled") {
					t.Fatalf("start: %d %s, want %d", w.Code, w.Body, want)
				}
			}
			var calls atomic.Int32
			connect := func(capable bool) *rawBus {
				m, link := connectInboxManager(t, h)
				if capable {
					enableStartOps(t, link)
				}
				m.mu.Lock()
				m.http = func(ctx context.Context, r assistantwire.HTTPRequest) (any, error) {
					if !capable || http.Header(r.Header).Get("X-Persona-Op-Id") != op {
						t.Error("start reached an old manager or lost its operation ID")
					}
					if calls.Add(1) == 1 {
						_ = link.ws.CloseNow()
						return nil, ctx.Err()
					}
					return startedSession("s-reconciled"), nil
				}
				m.mu.Unlock()
				return link
			}
			connect(true)
			post(caller, "", body, 502)
			first, err := store.ClientOp(t.Context(), op)
			if err != nil || first == nil || first.State != "unknown" || first.DeviceID != caller.ID || first.Digest == "" {
				t.Fatalf("lost original receipt: %+v, %v", first, err)
			}
			code, view := call(t, h.routes(), "GET", "/api/v1/ops/"+op, h.cfg.Token, "")
			result, _ := view["result"].(map[string]any)
			if code != 200 || view["state"] != "unknown" || result["status"] != float64(502) || result["reconcile_start"] != nil {
				t.Fatalf("public receipt: %d %v", code, view)
			}
			eventually(t, 5*time.Second, "owner offline", func() bool { return h.busConnOf(owner) == nil })
			post(caller, owner, body, 503)
			requireNoError(t, h.managerStore().PutSetting(t.Context(), managerDefaultKey, team))
			h.ownersChanged()
			if caller.Role == roleFull {
				post(caller, "", body, 409)
				post(caller, team, body, 409)
			}
			connect(false)
			post(caller, owner, body, 502)
			link := connect(true)
			post(principal{Role: roleFull}, owner, body, 409)
			post(principal{ID: "dev_other", Role: roleFull}, owner, body, 409)
			post(caller, owner, `{"prompt":"Changed"}`, 409)

			// Replace the capable peer with an old one between admission and relay.
			store.beforeReopen = func() {
				_ = link.ws.CloseNow()
				eventually(t, 5*time.Second, "closed peer", func() bool { return h.busConnOf(owner) == nil })
				connect(false)
			}
			post(caller, owner, body, 502)
			store.beforeReopen = nil
			again, _ := store.ClientOp(t.Context(), op)
			if again == nil || again.State != "unknown" || again.Digest != first.Digest || again.DeviceID != first.DeviceID {
				t.Fatalf("lost binding after disconnect: %+v", again)
			}
			connect(true)
			for range 2 {
				post(caller, owner, body, 200)
			}
			// Before manager binding, header and default selection both left the target query empty.
			store.beforeReopen = func() { t.Fatal("reopened an unbound start receipt") }
			target := devicewire.ClientOpTarget("/api/v1/assistant/conversations", "")
			digest := devicewire.ClientOpDigest("assistant_start", target, true, json.RawMessage(body))
			for state, res := range map[string]clientOpResult{
				"done":    {Status: 200, Body: startedSession("s-reconciled").Body},
				"unknown": {Status: 502, Body: []byte(`{"code":"assistant_in_doubt","delivered":"unknown"}`)},
			} {
				requestID = fmt.Sprintf("00000000-0000-4000-8000-%012d", res.Status)
				result, _ := json.Marshal(res)
				store.ops.ops[requestID] = db.ClientOp{ID: requestID, Kind: "assistant_start", DeviceID: caller.ID,
					Target: target, Digest: digest, State: state, Result: result}
				post(caller, owner, body, res.Status)
				post(caller, "", body, res.Status)
				post(caller, owner, `{"prompt":"Changed"}`, 409)
				post(principal{ID: "dev_other", Role: roleFull}, owner, body, 409)
				post(principal{Role: roleFull}, owner, body, 409)
			}
			final, _ := store.ClientOp(t.Context(), op)
			if final == nil || final.State != "done" || calls.Load() != 2 || len(other.got) != 0 {
				t.Fatalf("receipt %+v, owner calls %d (start + reconciliation), other calls %d", final, calls.Load(), len(other.got))
			}
		})
	}
}

func enableStartOps(t *testing.T, link *rawBus) {
	t.Helper()
	requireNoError(t, link.call(assistantwire.MethodHello, map[string]any{
		"id": assistantwire.AssistantID, "capabilities": []string{assistantwire.CapabilityAssistantStartOpID},
	}, nil))
}

// #23538: the real manager must recover the same session after a mid-start disconnect.
func TestAssistantStartCutOffReconcilesEndToEndWithRealManager(t *testing.T) {
	h := newTestHub(t)
	store := newReceiptSentStore()
	h.store = store

	// Wire a fake assistant node whose assistant.send pauses until released so we can drop the hub-manager bus mid-start.
	inNodeSend := make(chan struct{}, 1)
	releaseNodeSend := make(chan struct{})
	var (
		nodeMu       sync.Mutex
		sendCalls    int
		capturedOpID string
		opState      = map[string]string{}
		opSession    = map[string]string{}
	)
	hubSide, _ := testRPCPair(t, nil, func(_ context.Context, method string, params json.RawMessage) (any, error) {
		var p map[string]any
		_ = json.Unmarshal(params, &p)
		switch method {
		case "assistant.prepare":
			return map[string]any{"cwd": "/home/me/.persona/assistant"}, nil
		case "node.configure":
			return map[string]any{}, nil
		case "start.status":
			op, _ := p["op_id"].(string)
			nodeMu.Lock()
			state := opState[op]
			sid := opSession[op]
			nodeMu.Unlock()
			if state == "" {
				return map[string]any{"state": "unknown"}, nil
			}
			out := map[string]any{"state": state}
			if sid != "" {
				out["session_id"] = sid
			}
			return out, nil
		case "assistant.send":
			nodeMu.Lock()
			sendCalls++
			callNum := sendCalls
			op, _ := p["op_id"].(string)
			if op != "" {
				capturedOpID = op
				opState[op] = "pending"
			}
			nodeMu.Unlock()
			if callNum == 1 {
				inNodeSend <- struct{}{}
				<-releaseNodeSend
			}
			sid := fmt.Sprintf("sess-real-%d", callNum)
			if op != "" {
				nodeMu.Lock()
				opState[op] = "started"
				opSession[op] = sid
				nodeMu.Unlock()
			}
			return map[string]any{"session_id": sid}, nil
		default:
			return map[string]any{}, nil
		}
	}, nil)

	m := newMachine(h, MachineConfig{ID: "server", Name: "server", Kind: "local"})
	m.peer = hubSide
	registerMachine(h, m)

	connectAssistant(t, h, newBusHeaderTestStore())
	if status := h.archiveManagerHas(assistantwire.AssistantID, assistantwire.CapabilityAssistantStartOpID); status != http.StatusOK {
		t.Fatalf("real manager did not advertise %s: status=%d", assistantwire.CapabilityAssistantStartOpID, status)
	}

	const op = "00000000-0000-4000-8000-000000023539"
	const payload = `{"prompt":"Run nightly checks","report_tasks":true}`
	postExt := func(body string) (int, map[string]any) {
		r := httptest.NewRequest(http.MethodPost, "https://hub.example.com/api/v1/assistant/conversations", strings.NewReader(body))
		r.RemoteAddr = "127.0.0.1:12345"
		r.Header.Set("X-Persona-Op-Id", op)
		r = r.WithContext(context.WithValue(r.Context(), principalKey{}, principal{
			ID: "extension:lark", Role: roleExtension, Extension: "lark", Manager: assistantwire.AssistantID,
		}))
		w := httptest.NewRecorder()
		h.startConversationOnce()(w, r)
		var out map[string]any
		requireNoError(t, json.Unmarshal(w.Body.Bytes(), &out))
		return w.Code, out
	}

	type response struct {
		code int
		out  map[string]any
	}
	firstDone := make(chan response, 1)
	go func() {
		code, out := postExt(payload)
		firstDone <- response{code, out}
	}()
	receiveWithin(t, inNodeSend, 5*time.Second, "waiting for assistant.send to reach node")
	firstConn := h.busConnOf(assistantwire.AssistantID)
	if firstConn == nil {
		t.Fatal("expected connected manager before drop")
	}
	_ = firstConn.ws.CloseNow()

	first := <-firstDone
	if first.code != http.StatusBadGateway || first.out["code"] != assistantwire.CodeAssistantInDoubt || first.out["delivered"] != "unknown" {
		t.Fatalf("first cut-off start = %d %v, want 502 assistant_in_doubt", first.code, first.out)
	}
	if got, _ := store.ClientOp(t.Context(), op); got == nil || got.State != "unknown" {
		t.Fatalf("in-doubt receipt = %v", got)
	}

	// Let the node finish the original start while BusHub reconnects to the hub.
	close(releaseNodeSend)
	eventually(t, 5*time.Second, "manager reconnected", func() bool {
		c := h.busConnOf(assistantwire.AssistantID)
		return c != nil && c != firstConn && h.archiveManagerHas(assistantwire.AssistantID, assistantwire.CapabilityAssistantStartOpID) == http.StatusOK
	})

	// Retry with the same X-Persona-Op-Id: reconciles to sess-real-1 without starting a second conversation.
	code, out := postExt(payload)
	sess, _ := out["session"].(map[string]any)
	if code != http.StatusOK || sess["session_id"] != "sess-real-1" || sess["machine_id"] != "server" {
		t.Fatalf("reconciled retry = %d %v, want server/sess-real-1", code, out)
	}
	if got, _ := store.ClientOp(t.Context(), op); got == nil || got.State != "done" {
		t.Fatalf("hub receipt after reconciliation = %v, want done", got)
	}

	nodeMu.Lock()
	gotCalls, gotOp := sendCalls, capturedOpID
	nodeMu.Unlock()
	if gotCalls != 1 || gotOp != op {
		t.Fatalf("node saw %d sends with op_id %q, want one with %q", gotCalls, gotOp, op)
	}

	// Reusing the same op id with a different payload must still be rejected with 409 op_id_reused.
	codeConflict, outConflict := postExt(`{"prompt":"Different prompt","report_tasks":true}`)
	if codeConflict != http.StatusConflict || outConflict["code"] != "op_id_reused" {
		t.Fatalf("reused op id with different payload = %d %v, want 409 op_id_reused", codeConflict, outConflict)
	}
}
