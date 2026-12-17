package hub

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/coder/websocket"
	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/extension/uistream"
	"github.com/nwverse/persona/server/internal/extmgr"
	"github.com/nwverse/persona/server/internal/extwire"
	"github.com/nwverse/persona/server/internal/rpc"
)

// This uses the real SDK Node program, real manager and existing app WebSocket.
// Its sanctioned injected remote process is NOT production sandbox/Deno E2E.
func TestUIStreamRealSDKManagerMainAppSocket(t *testing.T) {
	bun, err := exec.LookPath("bun")
	if err != nil {
		t.Skip("Bun source fixture builder unavailable")
	}
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("Node injected source host unavailable")
	}
	h, srv, _ := newBusHub(t)
	h.public.id = "00000000-0000-4000-8000-000000000001"
	store := managerDB(t, h)
	dir := shortTempDir(t)
	program := filepath.Join(dir, "program.mjs")
	socket := filepath.Join(dir, "p.sock")
	source, err := filepath.Abs("../extmgr/testdata/ui-page-program.tsx")
	requireNoError(t, err)
	if out, err := exec.Command(bun, "build", source, "--target=node", "--outfile="+program).CombinedOutput(); err != nil {
		t.Fatalf("build: %v %s", err, out)
	}
	sourceCtx, stopSource := context.WithCancel(t.Context())
	cmd := exec.CommandContext(sourceCtx, node, program, socket)
	cmd.Dir = dir
	cmd.Env = []string{"PATH=" + os.Getenv("PATH")}
	requireNoError(t, cmd.Start())
	t.Cleanup(func() { stopSource(); _ = cmd.Wait() })
	eventually(t, 3*time.Second, "source socket", func() bool { _, err := os.Stat(socket); return err == nil })
	manifest := json.RawMessage(`{"manifest_version":1,"id":"example-page","name":"Synthetic page","version":"1.0.0","engines":{"extension_protocol":1},"runtime":{"mode":"process","command":"program","rpc":"stdio"},"activation_events":["on_call"],"contributes":{"ui":[{"id":"home","title":"Synthetic page","placement":"extension_page"}]}}`)
	requireNoError(t, resultError(extension.Parse(manifest)))
	requireNoError(t, store.PutExtension(t.Context(), extension.Record{ID: "example-page", Source: extension.SourceInstalled, Version: "1.0.0", Manifest: manifest, Enabled: true, Remote: &extension.Remote{RPCSocket: socket}}))
	t.Cleanup(func() { _ = store.DeleteExtension(context.Background(), "example-page") })
	var manager *extmgr.Manager
	raw := dialRawBusWith(t, srv, busToken(t, h, assistantwire.AssistantID, "Synthetic manager"), func(ctx context.Context, method string, params json.RawMessage) (any, error) {
		if manager != nil {
			if answer, handled, err := manager.Request(ctx, method, params); handled {
				return answer, err
			}
		}
		return map[string]any{}, nil
	})
	manager = extmgr.New(extmgr.Options{Dir: dir, Config: &extmgr.Config{}, Store: store, Hub: raw.peer, Logf: t.Logf})
	raw.peer.OnEvent = func(event string, params json.RawMessage) { manager.Event(event, params) }
	var hello json.RawMessage
	requireNoError(t, raw.call(assistantwire.MethodHello, map[string]any{"id": assistantwire.AssistantID}, &hello))
	manager.Hello(hello)
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- manager.Run(ctx) }()
	t.Cleanup(func() {
		cancel()
		select {
		case <-done:
		case <-time.After(8 * time.Second):
			t.Error("manager shutdown timeout")
		}
	})
	receiveWithin(t, manager.Started(), 5*time.Second, "manager start timeout")
	eventually(t, 3*time.Second, "manager stream capability report", func() bool {
		return slices.Contains(h.extReport().Features, extwire.FeatureUIStream)
	})
	openSocket := func() *websocket.Conn {
		t.Helper()
		url := "ws" + strings.TrimPrefix(srv.URL, "http") + "/api/v1/ws?token=" + h.cfg.Token + "&features=" + extwire.FeatureUIStream
		ws, _, err := websocket.Dial(t.Context(), url, &websocket.DialOptions{HTTPHeader: http.Header{"X-Persona-Client-Protocol": {"2"}, "X-Persona-Min-Hub-Protocol": {"1"}}})
		requireNoError(t, err)
		t.Cleanup(func() { _ = ws.CloseNow() })
		helloCtx, helloCancel := context.WithTimeout(t.Context(), 4*time.Second)
		defer helloCancel()
		for {
			_, frame, err := ws.Read(helloCtx)
			requireNoError(t, err)
			var hello struct {
				Type     string   `json:"type"`
				Features []string `json:"features"`
			}
			if json.Unmarshal(frame, &hello) != nil || hello.Type != "hello" {
				continue
			}
			requireThat(t, slices.Contains(hello.Features, extwire.FeatureUIStream), "authenticated hello omitted manager stream support: %s", frame)
			break
		}
		return ws
	}
	ws := openSocket()
	other := openSocket()
	send := func(ws *websocket.Conn, request wire.UIStreamRequest) {
		t.Helper()
		raw, err := json.Marshal(wire.UIStreamClientEnvelope{Type: "extension_ui_stream", Request: &request})
		requireNoError(t, err)
		requireNoError(t, ws.Write(t.Context(), websocket.MessageText, raw))
	}
	read := func(ws *websocket.Conn) map[string]json.RawMessage {
		t.Helper()
		ctx, cancel := context.WithTimeout(t.Context(), 4*time.Second)
		defer cancel()
		for {
			_, raw, err := ws.Read(ctx)
			requireNoError(t, err)
			var frame map[string]json.RawMessage
			_ = json.Unmarshal(raw, &frame)
			if string(frame["type"]) == `"extension_ui_stream"` {
				return frame
			}
		}
	}
	send(ws, wire.UIStreamRequest{Request: "open", Protocol: 1, RequestID: "open", Extension: "example-page", Contribution: "home", Context: &wire.UIContext{UIVersion: 6, Platform: "web", Stream: &wire.UIStreamCapability{Protocol: 1, Components: []string{"text", "button", "row", "code"}}}})
	first := read(ws)
	requireThat(t, string(first["kind"]) == `"snapshot"`, "first frame: %s", first)
	tree, err := uistream.DecodeSnapshot(first["snapshot"])
	requireNoError(t, err)
	snapshot := tree.Snapshot()
	callback := ""
	for _, item := range snapshot.View.Sections[0].Items {
		if item.Key == "increment" {
			callback = item.Action.ID
		}
	}
	interaction := wire.UIStreamEvent{Protocol: 1, Session: tree.Session(), Epoch: tree.Epoch(), Version: tree.Version(), EventID: "increment", Key: "increment", Action: callback, Event: "press", Value: json.RawMessage(`{}`)}
	request := wire.UIStreamRequest{Request: "event", Protocol: 1, RequestID: "increment", Interaction: &interaction}
	send(ws, request)
	deltaFrame := read(ws)
	requireThat(t, string(deltaFrame["kind"]) == `"delta"`, "expected delta: %s", deltaFrame)
	delta, err := uistream.DecodeDelta(deltaFrame["delta"])
	requireNoError(t, err)
	tree, err = uistream.Apply(tree, delta)
	requireNoError(t, err)
	receipt := read(ws)
	requireThat(t, string(receipt["kind"]) == `"receipt"`, "expected receipt: %s", receipt)
	send(ws, request)
	replay := read(ws)
	requireThat(t, string(replay["receipt"]) == string(receipt["receipt"]), "WS retry did not replay receipt")
	// The other authenticated connection sees public startup traffic, never this tree.
	privacyCtx, privacyCancel := context.WithTimeout(t.Context(), 75*time.Millisecond)
	defer privacyCancel()
	for {
		_, raw, err := other.Read(privacyCtx)
		if err != nil {
			break
		}
		var frame map[string]json.RawMessage
		_ = json.Unmarshal(raw, &frame)
		requireThat(t, string(frame["type"]) != `"extension_ui_stream"`, "private page broadcast to another connection")
	}
	_ = ws.Close(websocket.StatusNormalClosure, "background")
	time.Sleep(25 * time.Millisecond)
	replacement := openSocket()
	send(replacement, wire.UIStreamRequest{Request: "resume", Protocol: 1, RequestID: "resume", Session: tree.Session(), Epoch: tree.Epoch(), Version: tree.Version()})
	resumed := read(replacement)
	requireThat(t, string(resumed["kind"]) == `"snapshot"`, "resume must begin with snapshot: %s", resumed)
}

func TestUIStreamRequiresClientOptInAndAuthenticatedConnection(t *testing.T) {
	for _, tc := range []struct {
		name       string
		optIn      bool
		role       string
		connection string
	}{
		{"no opt-in", false, roleFull, "synthetic-connection"},
		{"restricted role", true, "restricted", "synthetic-connection"},
		{"no connection identity", true, roleFull, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := &Hub{}
			c := &client{role: tc.role, uiConnection: tc.connection,
				urlFeatures: map[string]bool{extwire.FeatureUIStream: tc.optIn},
				uiManagers:  make(map[string]bool), uiRequests: make(chan struct{}, 1)}
			h.forwardUIStream(t.Context(), c, []byte(`{"type":"extension_ui_stream","manager":"synthetic-manager","request":{"request":"open"}}`))
			requireThat(t, len(c.uiManagers) == 0 && len(c.uiRequests) == 0, "capability advertisement bypassed the client/authentication gate")
		})
	}
}

func TestUIStreamUnavailableManagerKeepsCorrelation(t *testing.T) {
	h, srv, _ := newBusHub(t)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	url := "ws" + strings.TrimPrefix(srv.URL, "http") + "/api/v1/ws?token=" + h.cfg.Token + "&features=" + extwire.FeatureUIStream
	ws, _, err := websocket.Dial(ctx, url, &websocket.DialOptions{HTTPHeader: http.Header{"X-Persona-Client-Protocol": {"2"}, "X-Persona-Min-Hub-Protocol": {"1"}}})
	requireNoError(t, err)
	defer ws.CloseNow()
	envelope := wire.UIStreamClientEnvelope{Type: "extension_ui_stream", Manager: "unavailable-manager", Request: &wire.UIStreamRequest{Request: "open", Protocol: 1, RequestID: "pending-page", Extension: "example-page", Contribution: "home", Context: &wire.UIContext{UIVersion: 6, Stream: &wire.UIStreamCapability{Protocol: 1, Components: []string{"text"}}}}}
	raw, err := json.Marshal(envelope)
	requireNoError(t, err)
	requireNoError(t, ws.Write(ctx, websocket.MessageText, raw))
	for {
		_, raw, err := ws.Read(ctx)
		requireNoError(t, err)
		var reply wire.UIStreamServerEnvelope
		if json.Unmarshal(raw, &reply) != nil || reply.Type != "extension_ui_stream" {
			continue
		}
		requireNoError(t, wire.ValidateJSON("UIStreamServerEnvelope", raw))
		requireThat(t, reply.Kind == "error" && reply.RequestID == "pending-page" && reply.Manager == "unavailable-manager", "uncorrelated manager error: %s", raw)
		return
	}
}

type heldHubWriter struct {
	entered chan []byte
	release chan struct{}
}

func (w heldHubWriter) Write(p []byte) (int, error) {
	w.entered <- slices.Clone(p)
	<-w.release
	return len(p), nil
}

func TestUIStreamDetachesManagersIndependently(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := &Hub{}
		h.bus.current = map[string]*busConn{}
		c := &client{hub: h, uiConnection: "old-connection", uiManagers: map[string]bool{}}
		var writers []heldHubWriter
		for _, id := range []string{"manager-a", "manager-b"} {
			w := heldHubWriter{make(chan []byte, 1), make(chan struct{})}
			writers = append(writers, w)
			h.bus.current[id] = &busConn{peer: rpc.New(id, w)}
			c.uiManagers[id] = true
		}
		h.uiConnectionGone(c)
		synctest.Wait()
		for _, w := range writers {
			select {
			case b := <-w.entered:
				requireThat(t, bytes.Contains(b, []byte(extwire.EventUIConnectionGone)) && bytes.Contains(b, []byte(c.uiConnection)), "bad detach: %s", b)
			default:
				t.Error("another manager's stalled write delayed this detach")
			}
		}
		for _, w := range writers {
			close(w.release)
		}
		h.nodeWorkers.Wait()
	})
}

type uiLookupStore struct{ *ownersStore }

func (s uiLookupStore) Setting(ctx context.Context, _ string, _ any) (bool, error) {
	<-ctx.Done()
	return false, ctx.Err()
}

func TestUIStreamLookupTimeoutAndManagerAdmission(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := &Hub{}
		h.bus.idents = uiLookupStore{&ownersStore{}}
		ctx, cancel := context.WithCancel(t.Context())
		c := &client{role: roleFull, uiConnection: "page", cancel: cancel, out: make(chan []byte, 2), uiRequests: make(chan struct{}, 8), uiManagers: map[string]bool{}, urlFeatures: map[string]bool{extwire.FeatureUIStream: true}}
		h.forwardUIStream(ctx, c, []byte(`{"type":"extension_ui_stream","request":{"request_id":"lookup"}}`))
		synctest.Wait()
		requireThat(t, len(c.out) == 0, "lookup did not remain pending")
		synctest.Sleep(25 * time.Second)
		synctest.Wait()
		var reply wire.UIStreamServerEnvelope
		requireThat(t, len(c.out) == 1, "lookup deadline lost the request")
		requireNoError(t, json.Unmarshal(<-c.out, &reply))
		requireThat(t, reply.RequestID == "lookup" && reply.Error != nil && reply.Error.Code == "manager_unavailable", "bad lookup failure: %+v", reply)
		c.mu.Lock()
		for i := range 16 {
			c.uiManagers[strconv.Itoa(i)] = true
		}
		c.mu.Unlock()
		for range cap(c.uiRequests) {
			c.uiRequests <- struct{}{}
		}
		h.forwardUIStream(ctx, c, []byte(`{"type":"extension_ui_stream","manager":"seventeenth"}`))
		synctest.Wait()
		requireNoError(t, ctx.Err())
		h.forwardUIStream(ctx, c, []byte(`{"type":"extension_ui_stream","manager":"0"}`))
		synctest.Wait()
		requireErrorIs(t, ctx.Err(), context.Canceled)
		c.uiWork.Wait()
	})
}
