package hub

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/rpc"
)

// receiptSentStore is sentStore with the apps' operation receipts (client_ops) as db.DB keeps them.
type receiptSentStore struct {
	*sentStore
	ops *clientOpsStore
}

func newReceiptSentStore() *receiptSentStore {
	return &receiptSentStore{sentStore: newSentStore(), ops: &clientOpsStore{ops: map[string]db.ClientOp{}}}
}

func (s *receiptSentStore) BeginClientOp(ctx context.Context, op db.ClientOp) (*db.ClientOp, bool, error) {
	return s.ops.BeginClientOp(ctx, op)
}
func (s *receiptSentStore) ClientOp(ctx context.Context, id string) (*db.ClientOp, error) {
	return s.ops.ClientOp(ctx, id)
}
func (s *receiptSentStore) FinishClientOp(ctx context.Context, id, state string, result json.RawMessage) error {
	s.ops.mu.Lock()
	defer s.ops.mu.Unlock()
	if op, ok := s.ops.ops[id]; ok && op.State == "pending" { // WHERE state = 'pending'
		op.State, op.Result = state, result
		s.ops.ops[id] = op
	}
	return nil
}
func (s *receiptSentStore) ForgetClientOp(_ context.Context, id string) error {
	s.ops.mu.Lock()
	defer s.ops.mu.Unlock()
	if op, ok := s.ops.ops[id]; ok && op.State == "pending" {
		delete(s.ops.ops, id)
	}
	return nil
}
func (s *receiptSentStore) ReopenClientOp(_ context.Context, id, state string) (bool, error) {
	s.ops.mu.Lock()
	defer s.ops.mu.Unlock()
	op, ok := s.ops.ops[id]
	if !ok || op.State != state || state == "pending" {
		return false, nil
	}
	op.State, op.Result = "pending", nil
	s.ops.ops[id] = op
	return true, nil
}

// postOp sends a message as the iOS app does: the message's id is its op id (X-Persona-Op-Id) and its client_msg_id.
func postOp(t *testing.T, h *Hub, mux http.Handler, opID, body string) (int, map[string]any) {
	t.Helper()
	req := httptest.NewRequest("POST", sendPath, strings.NewReader(body))
	req.RemoteAddr = "127.0.0.1:12345"
	req.Header = http.Header{"Authorization": {"Bearer " + h.cfg.Token}, "X-Persona-Client-Protocol": {"2"}, "X-Persona-Min-Hub-Protocol": {"1"}, "X-Persona-Op-Id": {opID}}
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, req)
	out := map[string]any{}
	_ = json.Unmarshal(w.Body.Bytes(), &out)
	return w.Code, out
}

// The main chat's Agent refused a message before typing anything (2026-12-14: Antigravity's sign-in had expired, the
// runtime answered a coded error with no "delivered"); once it was signed in again, the iPhone's retry of that red
// message, under the same op id, came back with the recorded 409 in a millisecond without reaching the computer, while
// the same words as a new message went. The refusal stays recorded (a client that lost the answer reads it), but the
// same request asked again is sent, once. A send whose outcome is unknown is answered from its receipt, never typed twice.
func TestMessageRetryAfterRefusalWithOpIDIsSent(t *testing.T) {
	store := newReceiptSentStore()
	h := newTestHub(t)
	h.store = store
	var typed atomic.Int32
	var fail atomic.Pointer[rpc.Error] // the node's next answer: a refusal, or nil to type the message
	pipeNode(t, h, "box", func(context.Context) error {
		if err := fail.Swap(nil); err != nil {
			return err
		}
		typed.Add(1)
		return nil
	})
	mux := h.routes()
	body := `{"text":"今天天气怎么样"}`

	for _, tc := range []struct {
		name, id string
		refusal  *rpc.Error
		status   int
		state    string
	}{
		{"runtime error without delivered", "8a67d787-0000-4000-8000-000000000001",
			&rpc.Error{Code: "runtime_error", Message: "Native Antigravity automatic sign-in recovery is paused"}, http.StatusConflict, "failed"},
		{"computer away, delivered none", "8a67d787-0000-4000-8000-000000000002",
			&rpc.Error{Code: "runtime_away", Message: "not connected", Data: json.RawMessage(`{"delivered":"none"}`)}, http.StatusConflict, "failed"},
	} {
		before := typed.Load()
		fail.Store(tc.refusal)
		if code, _ := postOp(t, h, mux, tc.id, body); code != tc.status {
			t.Fatalf("%s: refused send = %d", tc.name, code)
		}
		if op, _ := store.ClientOp(context.Background(), tc.id); op == nil || op.State != tc.state {
			t.Fatalf("%s: the refusal's receipt = %+v, want it kept %s", tc.name, op, tc.state)
		}
		if code, out := postOp(t, h, mux, tc.id, body); code != http.StatusOK || typed.Load() != before+1 {
			t.Fatalf("%s: retry after the refusal = %d %v, typed %d", tc.name, code, out, typed.Load()-before)
		}
		if op, _ := store.ClientOp(context.Background(), tc.id); op == nil || op.State != "done" {
			t.Fatalf("%s: receipt after the retry = %+v", tc.name, op)
		}
		if code, _ := postOp(t, h, mux, tc.id, body); code != http.StatusOK || typed.Load() != before+1 {
			t.Fatalf("%s: a delivered message was typed again: %d", tc.name, code)
		}
		if code, _ := postOp(t, h, mux, tc.id, `{"text":"another"}`); code != http.StatusConflict || typed.Load() != before+1 {
			t.Fatalf("%s: other words under a used id = %d", tc.name, code)
		}
	}

	// It may have been typed: the retry gets the recorded answer and nothing is typed.
	const maybe = "8a67d787-0000-4000-8000-000000000003"
	before := typed.Load()
	fail.Store(&rpc.Error{Code: "send_now_in_doubt", Message: "in doubt", Data: json.RawMessage(`{"delivered":"unknown"}`)})
	code, first := postOp(t, h, mux, maybe, body)
	if first["delivered"] != "unknown" {
		t.Fatalf("in-doubt send = %d %v", code, first)
	}
	if again, out := postOp(t, h, mux, maybe, body); again == http.StatusOK || typed.Load() != before {
		t.Fatalf("retry of an in-doubt send = %d %v, typed %d", again, out, typed.Load()-before)
	}
}

// Only a recorded failure that reached no session is reopened by its retry; one that may have typed something, a
// delivered message, and a receipt a restart left without an answer are answered from their receipt.
func TestMessageReceiptReopensOnlyWhatTypedNothing(t *testing.T) {
	for _, tc := range []struct {
		status int
		body   string
		want   bool
	}{
		{http.StatusOK, `{}`, false},
		{http.StatusAccepted, `{"delivered":"later"}`, false},
		{http.StatusConflict, `{"code":"runtime_error","error":"x"}`, true},
		{http.StatusConflict, `{"code":"input_draft","delivered":"none"}`, true},
		{http.StatusServiceUnavailable, `{"code":"node_unreachable"}`, true},
		{http.StatusBadGateway, `{"code":"timeout","delivered":"unknown"}`, false},
		{http.StatusConflict, `{"delivered":"yes"}`, false},
	} {
		if got := messageTypedNothing(tc.status, []byte(tc.body)); got != tc.want {
			t.Errorf("typed nothing(%d, %s) = %v, want %v", tc.status, tc.body, got, tc.want)
		}
	}
	// A receipt a restart left without an answer is not reopened: its outcome stays unknown.
	store := newReceiptSentStore()
	h := &Hub{store: store}
	store.ops.ops["x"] = db.ClientOp{ID: "x", Kind: "message", State: "unknown"}
	if h.reopenMessageOp(&db.ClientOp{ID: "x", Kind: "message", State: "unknown"}) {
		t.Fatal("reopened a receipt with no recorded answer")
	}
	if h.reopenMessageOp(&db.ClientOp{ID: "x", Kind: "message", State: "done", Result: json.RawMessage(`{"status":200,"body":"e30="}`)}) {
		t.Fatal("reopened a delivered message")
	}
}
