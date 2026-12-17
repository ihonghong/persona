package integration_test

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/convtags/grouptest"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistant/startops"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/db/dbtest"
	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

const (
	op     = "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa"
	legacy = "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb"
	prompt = `{"prompt":"hello"}`
)

func TestMain(m *testing.M) { os.Exit(dbtest.Main(m)) }

func database(t *testing.T) *db.DB {
	t.Helper()
	url := os.Getenv(dbtest.Env)
	if url == "" {
		t.Skip(dbtest.Env + " not set")
	}
	d, err := db.Open(t.Context(), url, db.ManagerSet)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(d.Close)
	if err := d.TruncateForTest(t.Context()); err != nil {
		t.Fatal(err)
	}
	return d
}

type peer struct {
	*grouptest.Node
	respond func(assistant.DeviceCall) (string, error)

	call func(context.Context, assistant.DeviceCall) (json.RawMessage, error)
}

func (h peer) Hello(context.Context) (assistant.Hello, error) {
	return assistant.Hello{Locale: "en", Assistant: assistant.Placement{MachineID: h.Machine, Machines: []string{"first", "second"}}}, nil
}

func (h peer) DeviceCall(ctx context.Context, p assistant.DeviceCall) (json.RawMessage, error) {
	switch p.Method {
	case assistantwire.DeviceDevicesList:
		return json.RawMessage(`{"devices":[{"id":"first","online":true},{"id":"second","online":true}]}`), nil
	case assistantwire.DeviceAssistantPrepare:
		return json.RawMessage(`{"cwd":"/home/me/.persona/assistant"}`), nil
	case assistantwire.DeviceAssistantSend, proto.MethodStartStatus, assistantwire.DeviceSessionGet:
		if h.respond != nil {
			reply, err := h.respond(p)
			return []byte(reply), err
		}
		return h.call(ctx, p)
	}
	return json.RawMessage(`{}`), nil
}

func manager(d *db.DB, h peer) *assistant.Service {
	// Only start receipts need persistence across these manager instances.
	store := struct {
		*platformtest.MemStore
		startops.Store
	}{&platformtest.MemStore{}, d}
	return assistant.New(assistant.Options{Hub: h, Store: func() assistant.Store { return store }, Modules: []modapi.Module{}})
}

func post(ctx context.Context, s *assistant.Service, id, device, body string) *httptest.ResponseRecorder {
	r := httptest.NewRequestWithContext(ctx, http.MethodPost, "/api/v1/assistant/conversations", strings.NewReader(body))
	r.Header.Set(startops.OpIDHeader, id)
	r.Header.Set(assistantwire.DeviceIDHeader, device)
	w := httptest.NewRecorder()
	s.ServeHTTP(w, r)
	return w
}

func TestConcurrentStartTargetPostgres(t *testing.T) {
	d := database(t)
	var sends atomic.Int32
	h := peer{Node: grouptest.Inventory("first"), call: func(ctx context.Context, p assistant.DeviceCall) (json.RawMessage, error) {
		if p.Method != assistantwire.DeviceAssistantSend {
			return json.RawMessage(`{}`), nil
		}
		sends.Add(1)
		if p.Device != "second" {
			t.Errorf("sent to %q instead of the explicit computer", p.Device)
		}
		return json.RawMessage(`{"session_id":"s1"}`), nil
	}}
	slots := []*assistant.Service{manager(d, h), manager(d, h)}
	const body = `{"prompt":"hello","machine_id":"second"}`
	var wg sync.WaitGroup
	for i := range 8 {
		wg.Go(func() {
			w := post(t.Context(), slots[i%2], op, "phone", body)
			if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"session_id":"s1"`) {
				t.Errorf("concurrent response = %d %s", w.Code, w.Body)
			}
		})
	}
	wg.Wait()
	for _, req := range []struct{ device, body string }{{"phone", prompt}, {"tablet", body}} {
		w := post(t.Context(), slots[0], op, req.device, req.body)
		if w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), "op_id_reused") {
			t.Fatalf("conflict = %d %s", w.Code, w.Body)
		}
	}
	row, err := d.AssistantStartOp(t.Context(), op)
	if err != nil || row == nil || row.State != db.AssistantStartOpDone || row.TargetMachineID != "second" || sends.Load() != 1 {
		t.Fatalf("receipt %+v, error %v, sends %d", row, err, sends.Load())
	}
}

func TestStartTargetRecoveryPostgres(t *testing.T) {
	ctx := t.Context()
	d := database(t)
	conn, err := pgx.Connect(ctx, os.Getenv(dbtest.Env))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(context.Background())
	exec := func(sql string) {
		t.Helper()
		if _, err := conn.Exec(ctx, sql); err != nil {
			t.Fatal(err)
		}
	}
	var sends, probes atomic.Int32
	replies := []string{
		"", `{"state":"unknown"}`, `{"state":"pending"}`,
		`{"state":"started"}`, `{"state":"started","session_id":"bad/id"}`,
		`{"state":"started","session_id":"s1","retry_safe":true}`,
		`{"state":"started","session_id":"wrong-machine"}`,
		`{"state":"started","session_id":"wrong-session"}`,
		`{"state":"started","session_id":"s1"}`,
	}
	h := peer{Node: grouptest.Inventory("first"), call: func(ctx context.Context, p assistant.DeviceCall) (json.RawMessage, error) {
		if p.Device != "first" {
			t.Errorf("%s reached %s", p.Method, p.Device)
		}
		if p.Method == assistantwire.DeviceSessionGet {
			var request struct {
				ID string `json:"session_id"`
			}
			if err := json.Unmarshal(p.Params, &request); err != nil {
				t.Error(err)
			}
			switch request.ID {
			case "wrong-machine":
				return json.RawMessage(`{"ok":true,"session":{"machine_id":"second","session_id":"wrong-machine"}}`), nil
			case "wrong-session":
				return json.RawMessage(`{"ok":true,"session":{"machine_id":"first","session_id":"other"}}`), nil
			}
			return json.RawMessage(`{"ok":false}`), nil
		}
		var request proto.StartStatusParams
		if err := json.Unmarshal(p.Params, &request); err != nil || request.OpID != op {
			t.Errorf("%s operation = %+v, %v", p.Method, request, err)
		}
		if p.Method == assistantwire.DeviceAssistantSend {
			sends.Add(1)
			// An independent read at the send boundary must see the committed binding.
			row, err := d.AssistantStartOp(ctx, op)
			if err != nil || row == nil || row.TargetMachineID != "first" || row.State != db.AssistantStartOpPending {
				t.Errorf("receipt at send = %+v, %v", row, err)
			}
			return nil, rpc.ErrDropped
		}
		n := int(probes.Add(1))
		if n > len(replies) || replies[n-1] == "" {
			return nil, rpc.ErrDropped
		}
		return json.RawMessage(replies[n-1]), nil
	}}
	s := manager(d, h)
	check := func(id string, want int) {
		t.Helper()
		w := post(ctx, s, id, "phone", prompt)
		if w.Code != want {
			t.Fatalf("status %d, want %d: %s", w.Code, want, w.Body)
		}
		if want == http.StatusOK && (!strings.Contains(w.Body.String(), `"machine_id":"first"`) || !strings.Contains(w.Body.String(), `"session_id":"s1"`)) {
			t.Fatalf("wrong session: %s", w.Body)
		}
	}
	// Fail only the binding UPDATE. A later explicit retry may claim the unsent start.
	exec(`ALTER TABLE assistant_start_ops ADD CONSTRAINT fail_bind CHECK (target_machine_id IS NULL)`)
	check(op, http.StatusServiceUnavailable)
	if sends.Load() != 0 {
		t.Fatal("dispatched without saving the computer")
	}
	exec(`ALTER TABLE assistant_start_ops DROP CONSTRAINT fail_bind`)

	// Lose both the remote acknowledgement and the first manager's finish write.
	exec(`ALTER TABLE assistant_start_ops ADD CONSTRAINT fail_finish CHECK (state = 'pending')`)
	check(op, http.StatusBadGateway)
	exec(`ALTER TABLE assistant_start_ops DROP CONSTRAINT fail_finish`)
	if sends.Load() != 1 {
		t.Fatal("expected one dispatch")
	}
	row, err := d.AssistantStartOp(ctx, op)
	if err != nil || row == nil || row.State != db.AssistantStartOpPending {
		t.Fatalf("before restart: %+v, %v", row, err)
	}
	if _, claimed, err := d.BeginAssistantStartOp(ctx, db.AssistantStartOp{OpID: legacy, Caller: row.Caller, Digest: row.Digest}); err != nil || !claimed {
		t.Fatalf("legacy claim: %v, %v", claimed, err)
	}

	h.Node = grouptest.Inventory("second")
	s = manager(d, h)
	if err := d.RecoverAssistantStartOps(ctx); err != nil {
		t.Fatal(err)
	}
	row, err = d.AssistantStartOp(ctx, op)
	if err != nil || row == nil || row.RecoveredAt.IsZero() {
		t.Fatalf("recovered: %+v, %v", row, err)
	}
	grace := startops.New()
	if !grace.MayStillFinish(row, row.RecoveredAt.Add(30*time.Second-time.Nanosecond)) || grace.MayStillFinish(row, row.RecoveredAt.Add(30*time.Second)) {
		t.Fatal("late finish grace must last exactly 30 seconds")
	}
	exec(`UPDATE assistant_start_ops SET recovered_at = now() - interval '31 seconds'`)
	for range 2 {
		check(legacy, http.StatusBadGateway)
	}
	if probes.Load() != 0 {
		t.Fatal("queried an unbound start")
	}
	if old, err := d.AssistantStartOp(ctx, legacy); err != nil || old == nil || old.State != db.AssistantStartOpUnknown || old.TargetMachineID != "" {
		t.Fatalf("legacy receipt: %+v, %v", old, err)
	}
	for range replies[:len(replies)-1] {
		check(op, http.StatusBadGateway)
		if row, err := d.AssistantStartOp(ctx, op); err != nil || row == nil || row.State != db.AssistantStartOpUnknown {
			t.Fatalf("unproven receipt: %+v, %v", row, err)
		}
	}
	check(op, http.StatusOK)
	check(op, http.StatusOK)
	row, err = d.AssistantStartOp(ctx, op)
	if err != nil || row == nil || row.State != db.AssistantStartOpDone || row.TargetMachineID != "first" || sends.Load() != 1 || int(probes.Load()) != len(replies) {
		t.Fatalf("receipt %+v, error %v, sends %d, probes %d", row, err, sends.Load(), probes.Load())
	}
}

func TestStartEmptySessionIDDistinguishedFromCutConnection(t *testing.T) {
	newSvc := func(st startops.Store, h peer) *assistant.Service {
		store := struct {
			*platformtest.MemStore
			startops.Store
		}{&platformtest.MemStore{}, st}
		return assistant.New(assistant.Options{Hub: h, Store: func() assistant.Store { return store }, Modules: []modapi.Module{}})
	}

	t.Run("answered empty session_id preserves unknown receipt without node_unreachable", func(t *testing.T) {
		var sends, probes atomic.Int32
		st := startops.NewMemStore(nil, 4)
		h := peer{Node: grouptest.Inventory("first"), call: func(_ context.Context, p assistant.DeviceCall) (json.RawMessage, error) {
			switch p.Method {
			case assistantwire.DeviceAssistantSend:
				sends.Add(1)
				return json.RawMessage(`{}`), nil
			case proto.MethodStartStatus:
				probes.Add(1)
				return json.RawMessage(`{"state":"unknown"}`), nil
			}
			return json.RawMessage(`{}`), nil
		}}
		s := newSvc(st, h)

		w := post(t.Context(), s, op, "phone", prompt)
		var body struct {
			Code      string `json:"code"`
			Error     string `json:"error"`
			Delivered string `json:"delivered"`
			Retryable bool   `json:"retryable"`
		}
		if w.Code != http.StatusBadGateway || json.Unmarshal(w.Body.Bytes(), &body) != nil {
			t.Fatalf("response = %d %s", w.Code, w.Body)
		}
		if body.Code != "internal" || body.Error != "assistant.send returned no session_id" || body.Delivered != "unknown" || body.Retryable {
			t.Fatalf("unexpected body = %+v (raw: %s)", body, w.Body)
		}
		// Retry with the same op_id queries start.status instead of dispatching a duplicate start.
		w2 := post(t.Context(), s, op, "phone", prompt)
		if w2.Code != http.StatusBadGateway || sends.Load() != 1 || probes.Load() != 1 {
			t.Fatalf("retry = %d %s, sends=%d probes=%d", w2.Code, w2.Body, sends.Load(), probes.Load())
		}
	})

	t.Run("cut connection still reports node_unreachable", func(t *testing.T) {
		st := startops.NewMemStore(nil, 4)
		h := peer{Node: grouptest.Inventory("first"), call: func(_ context.Context, p assistant.DeviceCall) (json.RawMessage, error) {
			if p.Method == assistantwire.DeviceAssistantSend {
				return nil, io.ErrUnexpectedEOF
			}
			return json.RawMessage(`{}`), nil
		}}
		s := newSvc(st, h)

		w := post(t.Context(), s, op, "phone", prompt)
		var body struct {
			Code      string `json:"code"`
			Delivered string `json:"delivered"`
			Retryable bool   `json:"retryable"`
		}
		if w.Code != http.StatusBadGateway || json.Unmarshal(w.Body.Bytes(), &body) != nil {
			t.Fatalf("response = %d %s", w.Code, w.Body)
		}
		if body.Code != "node_unreachable" || body.Delivered != "unknown" || body.Retryable {
			t.Fatalf("unexpected cut-connection body = %+v (raw: %s)", body, w.Body)
		}
	})
}
