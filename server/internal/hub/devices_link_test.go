package hub

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/bus"
	"github.com/nwverse/persona/server/internal/buswire"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

const devicesOwner = assistantwire.AssistantID

func TestConfiguredDevicesOwner(t *testing.T) {
	h := newTestHub(t)
	requireEqual(t, h.devicesOwner(), assistantwire.AssistantID, "legacy machine carrier")
	const owner = "devices-peer"
	requireNoError(t, json.Unmarshal([]byte(`{"devices_owner":"devices-peer","machines":[{"id":"computer","kind":"local"}]}`), h.cfg))
	requireEqual(t, h.machineOwner("computer"), owner, "unassigned machine ownership")
	requireEqual(t, newMachine(h, MachineConfig{ID: "computer"}).ownerOrCarrier(), owner, "unreported machine carrier")
	requireEqual(t, h.relayOwner(nil), owner, "unassigned relay carrier")
	requireEqual(t, h.defaultManager(context.Background()), assistantwire.AssistantID, "default assistant manager")
	requireEqual(t, len(h.devicesHello(owner).Machines), 1, "selected carrier handover")
	requireEqual(t, len(h.devicesHello(assistantwire.AssistantID).Machines), 0, "assistant machine handover")
}

func TestDeviceBusInvalidParams(t *testing.T) {
	for _, tc := range []struct {
		method, params, message string
	}{
		{devicewire.MethodConnected, `{"machine_id":1}`, "devices.connected: json: cannot unmarshal number into Go struct field Connected.machine_id of type string"},
		{devicewire.MethodConnectorCred, `{"machine_id":1}`, "json: cannot unmarshal number into Go struct field ConnectorCred.machine_id of type string"},
		{devicewire.MethodConnectorCred, `{"machine_id":"box","fp":1}`, "json: cannot unmarshal number into Go struct field ConnectorCred.fp of type string"},
		{devicewire.MethodConnectorPaired, `{"machine_id":1}`, "json: cannot unmarshal number into Go struct field ConnectorCred.machine_id of type string"},
		{devicewire.MethodRename, `{"machine_id":1}`, "devices.rename: json: cannot unmarshal number into Go struct field Rename.machine_id of type string"},
		{devicewire.MethodRequest, `{"machine_id":1}`, "devices.request: json: cannot unmarshal number into Go struct field NodeCall.machine_id of type string"},
	} {
		_, err := busMethods[tc.method](nil, t.Context(), nil, json.RawMessage(tc.params))
		var re *rpc.Error
		if !errors.As(err, &re) || re.Code != bus.CodeInvalidParams || re.Message != tc.message {
			t.Errorf("%s %s = %v, want invalid_params with %q", tc.method, tc.params, err, tc.message)
		}
	}
}

func TestDeviceRequestReplyKeepsLegacyWire(t *testing.T) {
	for _, tc := range []struct {
		name  string
		reply any
		want  string
	}{
		{"nil", nil, `null`},
		{"raw nil", json.RawMessage(nil), `null`},
		{"raw JSON", json.RawMessage(` { "z": "<&>", "a": [1, 2] } `), `{"z":"<&>","a":[1,2]}`},
		{"struct", assistantwire.ViewCheckResponse{Reason: "<&>"}, `{"reason":"<&>"}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			driver, hub := net.Pipe()
			defer driver.Close()
			defer hub.Close()
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			client, server := rpc.New("m", driver), rpc.New("h", hub)
			server.OnRequest = func(context.Context, string, json.RawMessage) (any, error) {
				return deviceRequestReply(tc.reply, nil)
			}
			go func() { _ = client.Serve(ctx, driver) }()
			go func() { _ = server.Serve(ctx, hub) }()
			got, err := buswire.Call(ctx, client, devicewire.RequestMethod, devicewire.NodeCall{})
			if err != nil || string(got) != tc.want {
				t.Fatalf("devices.request reply = %s, %v, want %s", got, err, tc.want)
			}
		})
	}
}

func TestDeviceRequestReleasesScope(t *testing.T) {
	h := newTestHub(t)
	m := newMachine(h, MachineConfig{ID: "box"})
	h.fleet.mu.Lock()
	h.byID[m.cfg.ID] = m
	h.fleet.mu.Unlock()
	c := &busConn{}
	request := devicewire.NodeCall{MachineID: m.cfg.ID, Method: assistantwire.MethodViewCheck, Request: "view-check"}
	params, err := json.Marshal(request)
	if err != nil {
		t.Fatal(err)
	}
	key := requestKey(c, request.Request)
	h.requestEnded(key, true)
	out, err := busMethods[devicewire.MethodRequest](h, t.Context(), c, params)
	if err != nil {
		t.Fatal(err)
	}
	if raw, err := rpc.Marshal(out); err != nil || string(raw) != `{}` {
		t.Fatalf("view check reply = %s, %v, want {}", raw, err)
	}
	h.devices.mu.Lock()
	_, pending := h.devices.reqs[key]
	_, ended := h.devices.reqEnded[key]
	h.devices.mu.Unlock()
	if pending || ended {
		t.Fatalf("view check left request state after replying: pending %v, ended before request %v", pending, ended)
	}
}

// The computers are the manager's (devices_link.go): a hub whose manager connects its machine; the apps' lists, calls,
// pushes and streams go through the manager as before; while the manager is gone the machine is offline and its routes
// answer 503 assistant_offline; a new manager connects it again by itself.
func TestMachinesAreTheManagers(t *testing.T) {
	box := newMeshNode("uid-box", "box", "s1")
	box.resident = true
	mh := startTestHub(t, hubA, "Dev", []MachineConfig{{ID: "box", Name: "Box", Kind: "ssh"}}, []*meshNode{box})
	tok, _ := mh.deviceToken(t, roleFull)
	eventually(t, 10*time.Second, "box online through the manager", func() bool {
		m := mh.machines(t, tok)["box"]
		return m.Online && m.Route != nil && m.Route.Via == "ssh" && m.HubID == hubA
	})
	if m := mh.h.machineByID("box"); m == nil || !m.managed {
		t.Fatal("the hub's machine is not the manager's")
	}

	// The sessions (listed right after it connected), an item page, a send.
	var code int
	var b []byte
	eventually(t, 5*time.Second, "its sessions", func() bool {
		code, b = mh.do(t, "GET", "/api/v1/sessions", tok, "")
		return code == 200 && strings.Contains(string(b), `"session_id":"s1"`)
	})
	code, b = mh.do(t, "GET", "/api/v1/sessions/box/s1/items", tok, "")
	if code != 200 || !strings.Contains(string(b), "hi from s1") {
		t.Fatalf("items: %d %s", code, b)
	}
	code, b = mh.do(t, "POST", "/api/v1/sessions/box/s1/messages", tok, `{"text":"经过助手","client_msg_id":"m-1"}`)
	if code != 200 || !strings.Contains(strings.Join(box.sentTexts(), ","), "经过助手") {
		t.Fatalf("send: %d %s, the node got %v", code, b, box.sentTexts())
	}

	// The node's events reach a subscribed app.
	a := dialApp(t, mh, tok)
	a.send(t, map[string]any{"type": "subscribe", "machine_id": "box", "session_id": "s1"})
	a.wait(t, "the backlog", 0, hasItem("hi from s1"))
	box.addItem("s1", "live through the manager")
	a.wait(t, "a live item", 0, hasItem("live through the manager"))

	// A forwarded port: bytes both ways through the hub, the manager and the node.
	echo := echoServer(t)
	code, b = mh.do(t, "POST", "/api/v1/machines/box/ports/"+strconv.Itoa(echo)+"/open", tok, "")
	if code != 200 {
		t.Fatalf("open port: %d %s", code, b)
	}
	if got := portEcho(t, mh, tok, echo, "ping through the manager"); got != "ping through the manager" {
		t.Fatalf("port echo %q", got)
	}

	// A terminal: the app's keys reach the node, the node's frames the app (the node here echoes each key as a frame).
	box.mu.Lock()
	box.onEvent = func(c *meshNodeConn, event string, params json.RawMessage) {
		if event != "terminal.input" {
			return
		}
		var in struct {
			Text string `json:"text"`
		}
		_ = json.Unmarshal(params, &in)
		go func() {
			_ = c.p.Notify("terminal.frame", map[string]any{"session_id": "s1", "epoch": "e1", "seq": 1, "full": true, "cols": 80,
				"rows": 24, "data": in.Text})
		}()
	}
	box.mu.Unlock()
	a.send(t, map[string]any{"type": "terminal_subscribe", "machine_id": "box", "session_id": "s1", "control": map[string]any{"cols": 80, "rows": 24}})
	a.wait(t, "the app drives the terminal", 0, func(m map[string]any) bool { return m["type"] == "terminal_control" && m["state"] == "active" })
	for i := range 3 {
		key := "k" + strconv.Itoa(i)
		a.send(t, map[string]any{"type": "terminal_input", "machine_id": "box", "session_id": "s1", "text": key})
		a.wait(t, "the echo of "+key, 0, func(m map[string]any) bool { return m["type"] == "terminal" && m["data"] == key })
	}

	// The manager goes: offline, saying why; its routes 503 assistant_offline; nothing reaches the node meanwhile.
	mh.mgr.stop()
	eventually(t, 10*time.Second, "box offline without its manager", func() bool {
		m := mh.machines(t, tok)["box"]
		return !m.Online && m.Error == errAssistantOffline.Error()
	})
	a.wait(t, "the terminal ends, saying why", 0, func(m map[string]any) bool {
		return m["type"] == "terminal" && m["error"] == errAssistantOffline.Error()
	})
	for _, path := range []string{"/api/v1/sessions/box/s1/items", "/api/v1/machines/box/fs?path=/"} {
		code, b = mh.do(t, "GET", path, tok, "")
		var e struct {
			Code string `json:"code"`
		}
		_ = json.Unmarshal(b, &e)
		if code != http.StatusServiceUnavailable || e.Code != "assistant_offline" {
			t.Fatalf("%s without the manager: %d %s", path, code, b)
		}
	}
	code, b = mh.do(t, "POST", "/api/v1/machines/box/reconnect", tok, "")
	if code != http.StatusServiceUnavailable || !strings.Contains(string(b), "assistant_offline") {
		t.Fatalf("a route of the manager's without it: %d %s", code, b)
	}
	code, b = mh.do(t, "GET", "/api/v1/sessions", tok, "")
	if code != 200 || !strings.Contains(string(b), `"status":"unknown"`) {
		t.Fatalf("the sessions as last known: %d %s", code, b)
	}

	// A new manager connects it again, nobody doing anything.
	mh.mgr = startTestManager(t, mh.h, mh.srv, map[string]func(context.Context) (net.Conn, error){"box": box.dialer(mh.h)})
	eventually(t, 10*time.Second, "box back with the new manager", func() bool { return mh.machines(t, tok)["box"].Online })
	code, b = mh.do(t, "GET", "/api/v1/sessions/box/s1/items", tok, "")
	if code != 200 || !strings.Contains(string(b), "hi from s1") {
		t.Fatalf("items again: %d %s", code, b)
	}
	// The app watching the session still gets its items: the hub asked the new manager to watch it again.
	box.addItem("s1", "after the manager came back")
	a.wait(t, "a live item after the manager came back", 0, hasItem("after the manager came back"))
}

// A hub that just restarted shows the machines as the manager handed them over, until the manager reports; a call
// meanwhile waits for it instead of failing.
func TestTheHubShowsTheHandOverUntilTheManagerReports(t *testing.T) {
	h := newTestHub(t)
	st := newMeshStore()
	h.store = st
	h.cfg.Machines = []MachineConfig{{ID: "box", Name: "Box", Kind: "ssh"}}
	box := newMeshNode("uid-box", "box", "s1")
	box.resident = true
	box.sessions = append(box.sessions, proto.Session{MachineID: "box", SessionID: "old-archived", Archived: true})
	_ = st.PutSetting(context.Background(), devicesWarmKey, map[string]any{"saved_at": time.Now(), "machines": map[string]any{
		"box": map[string]any{"info": proto.NodeInfo{Hostname: "box", Version: "test"}, "sessions": []proto.Session{{SessionID: "s1", Title: "旧的", Status: proto.StatusIdle}}}},
		"engines": map[string]string{"box": proto.EngineHerdrCore}})
	h.startDevices(context.Background())
	m := h.machineByID("box")
	if s := m.snapshot(); !s.Online || s.Hostname != "box" || len(m.sessionList()) != 1 || s.Engine != proto.EngineHerdrCore {
		t.Fatalf("before the manager: %+v %v", s, m.sessionList())
	}
	var got struct {
		Path string `json:"path"`
	}
	res := make(chan error, 1)
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		res <- m.call(ctx, "fs.list", map[string]any{"path": "/"}, &got)
	}()
	select {
	case err := <-res:
		t.Fatalf("the call did not wait for the manager: %v", err)
	case <-time.After(200 * time.Millisecond):
	}
	srv := newHubServer(t, h)
	startTestManager(t, h, srv, map[string]func(context.Context) (net.Conn, error){"box": box.dialer(h)})
	select {
	case err := <-res:
		if err != nil || got.Path != "/home/user" {
			t.Fatalf("the call once the manager is there: %v %+v", err, got)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the call never went")
	}
	st.mu.Lock()
	_, left := st.settings[devicesWarmKey]
	st.mu.Unlock()
	if left {
		t.Fatal("the hand-over was read, not taken")
	}
	// Stopping, the hub hands the next process what the manager reported (its own settings, not the manager's).
	// An online hand-over can precede the live list and its separate archive report.
	waitFor(t, "the manager reports the live and archived sessions", func() bool {
		live, ok := m.session("s1")
		archived, found := m.session("old-archived")
		return m.snapshot().Online && ok && live.Title == "task s1" && found && archived.Archived && len(m.keptSessions()) == 1
	})
	h.saveDevicesWarm(context.Background())
	next := newTestHub(t)
	next.store = st
	next.cfg.Machines = h.cfg.Machines
	next.startDevices(context.Background())
	// One row in its list; sessionList, the manager's whole list, has the archived row too.
	if s := next.machineByID("box").snapshot(); !s.Online || s.Hostname != "box" || len(next.machineByID("box").keptSessions()) != 1 ||
		len(next.machineByID("box").sessionList()) != 2 {
		t.Fatalf("the next hub process: %+v", s)
	}
	if s, ok := next.machineByID("box").session("old-archived"); !ok || !s.Archived {
		t.Fatalf("the next hub process lost the archived rows: %v %+v", ok, s)
	}
	// It stops again before its manager reported: what it still shows from the hand-over is handed on.
	next.saveDevicesWarm(context.Background())
	third := newTestHub(t)
	third.store = st
	third.cfg.Machines = h.cfg.Machines
	third.startDevices(context.Background())
	if s := third.machineByID("box").snapshot(); !s.Online || len(third.machineByID("box").keptSessions()) != 1 {
		t.Fatalf("a second quick restart: %+v", s)
	}
	if _, ok := third.machineByID("box").session("old-archived"); !ok {
		t.Fatal("a second quick restart lost the archived rows")
	}
	// ... with the first hand-over's deadline, not a new one: restarts in a row do not keep it shown for ever.
	nm, tm := next.machineByID("box"), third.machineByID("box")
	nm.mu.Lock()
	first := nm.warmUntil
	nm.mu.Unlock()
	tm.mu.Lock()
	again := tm.warmUntil
	tm.mu.Unlock()
	if again.After(first) {
		t.Fatalf("the deadline moved on: %v, first %v", again, first)
	}
}

// echoServer is a TCP server on this machine that writes back what it reads: a port an agent listens on.
func echoServer(t *testing.T) int {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func() { defer c.Close(); _, _ = io.Copy(c, c) }()
		}
	}()
	return ln.Addr().(*net.TCPAddr).Port
}

// portEcho sends text through a forwarded port's WebSocket and returns what came back.
func portEcho(t *testing.T, mh *testHub, tok string, port int, text string) string {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	c, _, err := websocket.Dial(ctx, "wss"+strings.TrimPrefix(mh.srv.URL, "https")+"/api/v1/machines/box/ports/"+strconv.Itoa(port)+"/connect",
		&websocket.DialOptions{HTTPClient: mh.srv.Client(), HTTPHeader: http.Header{"Authorization": {"Bearer " + tok}, "X-Persona-Client-Protocol": {"2"}, "X-Persona-Min-Hub-Protocol": {"1"}}})
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	defer c.CloseNow()
	if err := c.Write(ctx, websocket.MessageBinary, []byte(text)); err != nil {
		t.Fatal(err)
	}
	var out []byte
	for len(out) < len(text) {
		_, b, err := c.Read(ctx)
		if err != nil {
			t.Fatalf("read: %v (got %q)", err, out)
		}
		out = append(out, b...)
	}
	return string(out)
}

// persona_settings (the hub's own tool) blocks a Claude config directory on a machine through the manager, whose setting
// it is now, only after the phone approves, and removes it the same way.
func TestSelfSettingsBlocksClaudeDirsThroughTheManager(t *testing.T) {
	box := newMeshNode("uid-box", "box", "s1")
	box.resident = true
	mh := startTestHub(t, hubA, "Dev", []MachineConfig{{ID: "box", Name: "Box", Kind: "ssh"}}, []*meshNode{box})
	h := mh.h
	eventually(t, 10*time.Second, "box online", func() bool { m := h.machineByID("box"); return m != nil && m.isOnline() })
	m := h.machineByID("box")
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	run := func(args string) string {
		t.Helper()
		done := make(chan string, 1)
		go func() {
			out, err := h.toolPersonaSettings(ctx, assistantwire.AssistantID, m, "s1", json.RawMessage(args), nil)
			if err != nil {
				out = "error: " + err.Error()
			}
			done <- out
		}()
		for ctx.Err() == nil {
			if pending := h.pendingInteractions(); len(pending) == 1 {
				allow := true
				_ = h.resolve(pending[0].ID, proto.Resolution{Allow: &allow})
				break
			}
			select {
			case out := <-done:
				return out
			case <-time.After(5 * time.Millisecond):
			}
		}
		return <-done
	}
	if out := run(`{"action":"get","key":"agents.blocked_claude_dirs"}`); !strings.Contains(out, "/home/user/.automation/claude-a (listed") {
		t.Fatalf("get: %s", out)
	}
	if out := run(`{"action":"add","key":"agents.blocked_claude_dirs","value":{"machine":"box","pattern":"~/.automation/*"}}`); !strings.HasPrefix(out, "Blocked") {
		t.Fatalf("add: %s", out)
	}
	if got := m.claudeDirsState(ctx).Blocked; len(got) != 1 || got[0] != "~/.automation/*" {
		t.Fatalf("the manager keeps %v", got)
	}
	if out := run(`{"action":"remove","key":"agents.blocked_claude_dirs","id":"box:~/.automation/*"}`); !strings.HasPrefix(out, "Unblocked") {
		t.Fatalf("remove: %s", out)
	}
	if got := m.claudeDirsState(ctx).Blocked; len(got) != 0 {
		t.Fatalf("still blocked: %v", got)
	}
}

// A send the node is still on when the time runs out or the manager's connection drops may have been typed: its
// outcome is unknown, never "not sent" — the same message id is not sent again.
func TestASendCutShortIsUnknown(t *testing.T) {
	box := newMeshNode("uid-box", "box", "s1")
	box.resident = true
	typing := make(chan struct{})
	box.hold = map[string]chan struct{}{"session.send": typing}
	mh := startTestHub(t, hubA, "Dev", []MachineConfig{{ID: "box", Name: "Box", Kind: "ssh"}}, []*meshNode{box})
	t.Cleanup(func() { close(typing) })
	tok, _ := mh.deviceToken(t, roleFull)
	eventually(t, 10*time.Second, "box online", func() bool { return mh.machines(t, tok)["box"].Online })
	m := mh.h.machineByID("box")

	// The time runs out: the manager gives up a moment before the hub and says so (devicewire.CodeDeadline).
	ctx, cancel := context.WithTimeout(context.Background(), 600*time.Millisecond)
	err := m.call(ctx, "session.send", map[string]any{"session_id": "s1", "text": "slow"}, nil)
	cancel()
	var ne *nodeError
	if !errors.As(err, &ne) || !errors.Is(err, context.DeadlineExceeded) || sendOutcome(err) != sendUnknown {
		t.Fatalf("a send that ran out of time: %v (outcome %q)", err, sendOutcome(err))
	}

	// The manager's connection drops with the send out.
	res := make(chan string, 1)
	go func() {
		code, b := mh.do(t, "POST", "/api/v1/sessions/box/s1/messages", tok, `{"text":"cut","client_msg_id":"m-cut"}`)
		res <- strconv.Itoa(code) + " " + string(b)
	}()
	eventually(t, 5*time.Second, "the node has the send", func() bool { return box.heldCalls("session.send") == 2 })
	mh.mgr.stop()
	var got string
	select {
	case got = <-res:
	case <-time.After(10 * time.Second):
		t.Fatal("no answer after the manager went")
	}
	if !strings.Contains(got, `"delivered":"unknown"`) {
		t.Fatalf("a send cut short by the manager going: %s", got)
	}
	code, b := mh.do(t, "POST", "/api/v1/sessions/box/s1/messages", tok, `{"text":"cut","client_msg_id":"m-cut"}`)
	if !strings.Contains(string(b), `"delivered":"unknown"`) || box.heldCalls("session.send") != 2 {
		t.Fatalf("the same message again: %d %s, the node had %d", code, b, box.heldCalls("session.send"))
	}
}

// The manager's coded errors come back as the hub's own; what may have reached the node never reads as offline.
func TestDeviceErrorsKeepWhatMayHaveBeenDone(t *testing.T) {
	for _, c := range []struct {
		name    string
		err     error
		outcome string
		offline bool
	}{
		{"the bus dropped with the call out", fmt.Errorf("assistant: %w", errBusDropped), sendUnknown, false},
		{"no bus", fmt.Errorf("assistant: %w", errBusOffline), "", true},
		{"its node's connection dropped", &rpc.Error{Code: devicewire.CodeNodeClosed, Message: "dropped"}, sendUnknown, false},
		{"the manager's time ran out", &rpc.Error{Code: devicewire.CodeDeadline, Message: "deadline"}, sendUnknown, false},
		{"pre-start deadline none", &rpc.Error{Code: devicewire.CodeDeadline, Message: "prep", Data: json.RawMessage(`{"delivered":"none","retryable":true,"stage":"preparation_timeout"}`)}, "", false},
		{"the machine offline", &rpc.Error{Code: devicewire.CodeMachineOffline, Message: "offline"}, "", true},
		{"the connection reconnecting", &rpc.Error{Code: devicewire.CodeNodeReconnecting, Message: "reconnecting"}, "", true},
		{"the node's refusal", &rpc.Error{Code: "input_draft", Message: "draft"}, "", false},
	} {
		err := deviceError("box", c.err)
		if got := sendOutcome(err); got != c.outcome || errors.Is(err, errOffline) != c.offline {
			t.Errorf("%s: %v reads as outcome %q offline %v", c.name, err, got, errors.Is(err, errOffline))
		}
	}
	reconnectingErr := deviceError("box", &rpc.Error{Code: devicewire.CodeNodeReconnecting, Message: "reconnecting"})
	if !errors.Is(reconnectingErr, apierr.ErrReconnecting) {
		t.Fatalf("CodeNodeReconnecting did not unwrap to apierr.ErrReconnecting: %v", reconnectingErr)
	}
	if code, b := callErrBytes("", reconnectingErr); code != http.StatusServiceUnavailable ||
		!strings.Contains(string(b), `"code":"node_reconnecting"`) || !strings.Contains(string(b), `"delivered":"none"`) || !strings.Contains(string(b), `"retryable":true`) {
		t.Errorf("CodeNodeReconnecting HTTP response = %d %s, want 503 node_reconnecting delivered=none retryable=true", code, b)
	}
	if !errors.Is(deviceError("box", fmt.Errorf("assistant: %w", errBusOffline)), errManagerOffline) {
		t.Error("no bus is the manager offline")
	}
	// The bus dropping with the call out: the app is told the manager is gone (503 assistant_offline), a send that
	// was out is unknown (above).
	if code, b := callErrBytes("", deviceError("box", fmt.Errorf("assistant: %w", errBusDropped))); code != http.StatusServiceUnavailable ||
		!strings.Contains(string(b), "assistant_offline") {
		t.Errorf("a read cut short by the manager going: %d %s", code, b)
	}
	for left, want := range map[time.Duration]time.Duration{30 * time.Second: 29500 * time.Millisecond, time.Second: 900 * time.Millisecond,
		0: time.Millisecond} {
		if got := managerTimeout(left); got != want {
			t.Errorf("managerTimeout(%v) = %v, want %v", left, got, want)
		}
	}
}

// A machine the manager shows as before its restart (warm) is online for the apps, but not connected: the hub's
// self-update waits for its node to be back, and only then has the nodes updated.
func TestAWarmMachineIsNotConnectedYet(t *testing.T) {
	h := newTestHub(t)
	report := func(s devicewire.State) {
		s.Machine.ID, s.Machine.Name, s.Machine.Kind = "box", "Box", "ssh"
		h.applyDeviceStates(devicewire.States{Machines: []devicewire.State{s}})
	}
	report(devicewire.State{Machine: proto.Machine{Online: true}, WarmUntil: time.Now().Add(time.Minute)})
	m := h.machineByID("box")
	if !m.snapshot().Online {
		t.Fatal("the apps see a warm machine as before the restart")
	}
	if got := h.upd.offline([]string{"box"}); len(got) != 1 {
		t.Fatalf("a warm machine counts as back: %v", got)
	}
	report(devicewire.State{Machine: proto.Machine{Online: true}, Connected: true, ConnectedAt: time.Now()})
	if got := h.upd.offline([]string{"box"}); len(got) != 0 || !m.snapshot().Online {
		t.Fatalf("its node back: offline %v", got)
	}
	report(devicewire.State{Machine: proto.Machine{Online: false}})
	if m.snapshot().Online || len(h.upd.offline([]string{"box"})) != 1 {
		t.Fatal("its node gone")
	}
}

// A manager's devices.list is about its own report, not the carrier's: complete only once it has reported, and its
// machines reachable while the carrier is away (#6795).
func TestAManagersViewIsItsOwnReport(t *testing.T) {
	h, srv, _ := newBusHub(t)
	h.cfg.Machines = []MachineConfig{{ID: "ma", Name: "ma", Kind: "local"}, {ID: "mb", Name: "mb", Kind: "local"}}
	a := connectGuardManager(t, h, srv.URL, assistantwire.AssistantID, nodeAnswers)
	b := connectGuardManager(t, h, srv.URL, "m-0b0b0b", nodeAnswers)
	if _, err := h.moveMachine(context.Background(), "mb", "m-0b0b0b"); err != nil {
		t.Fatal(err)
	}
	a.report(t, devicewire.State{Machine: proto.Machine{ID: "ma", Name: "ma"}})
	eventually(t, 5*time.Second, "the carrier", h.devicesUp)
	type view struct {
		Devices  []assistantwire.Device `json:"devices"`
		Complete bool                   `json:"complete"`
	}
	listOf := func(f *guardManager) view {
		t.Helper()
		var v view
		if err := f.call(t, assistantwire.MethodDevice, assistantwire.DeviceCall{Device: assistantwire.DeviceAll, Method: assistantwire.DeviceDevicesList}, &v); err != nil {
			t.Fatal(err)
		}
		return v
	}
	reaches := func(v view, id string) bool {
		for _, d := range v.Devices {
			if d.ID == id {
				return d.Reachable
			}
		}
		return false
	}
	// B is connected but has not reported: its list is not complete, whatever the carrier did.
	if v := listOf(b); v.Complete || len(v.Devices) != 0 {
		t.Fatalf("B's list before its report: %+v", v)
	}
	if v := listOf(a); !v.Complete || !reaches(v, "ma") {
		t.Fatalf("the carrier's list: %+v", v)
	}
	b.report(t, devicewire.State{Machine: proto.Machine{ID: "mb", Name: "mb"}})
	eventually(t, 5*time.Second, "B reported", func() bool { return h.devicesUpFor("m-0b0b0b") })
	if v := listOf(b); !v.Complete || !reaches(v, "mb") {
		t.Fatalf("B's list once it reported: %+v", v)
	}
	// The carrier's connection ends: its machines are unreachable, B's view is as it was.
	c := h.busConnOf(assistantwire.AssistantID)
	if c == nil {
		t.Fatal("no carrier connection")
	}
	_ = c.ws.CloseNow()
	eventually(t, 5*time.Second, "the carrier gone", func() bool { return !h.devicesUp() && !h.localMachine("ma").reachable() })
	if v := listOf(b); !v.Complete || !reaches(v, "mb") || !h.devicesUpFor("m-0b0b0b") {
		t.Fatalf("B's list while the carrier is away: %+v", v)
	}
}

// A machine nobody is known to carry (the ownership setting could not be read: unknownMachineOwner) is offline at once,
// hub start or not: there is no manager to wait for (#6795).
func TestNoWaitForAMachineNobodyIsKnownToCarry(t *testing.T) {
	h := newTestHub(t)
	h.cfg.Machines = []MachineConfig{{ID: "own", Name: "Own", Kind: "local", OwnerRequired: true}}
	h.startDevices(context.Background()) // the start's window is open, nobody has reported
	m := h.machineByID("own")
	if o := m.ownerOrCarrier(); o != unknownMachineOwner {
		t.Fatalf("own's manager: %q", o)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	began := time.Now()
	if err := m.call(ctx, "fs.list", map[string]any{"path": "/"}, nil); !errors.Is(err, errManagerOffline) || time.Since(began) > time.Second {
		t.Fatalf("a call to a machine nobody carries: %v after %v", err, time.Since(began))
	}
	if h.devicesUpFor(unknownMachineOwner) {
		t.Fatal("nobody is up")
	}
}

// The end of a manager's connection forgets its up state only when no newer connection is there: one that connected
// and reported before the old end was handled keeps it (#6795).
func TestAGoneConnectionDoesNotForgetTheNewOnesUp(t *testing.T) {
	h := newTestHub(t)
	const b = "m-0b0b0b"
	h.devicesConnected(b)
	h.applyDeviceStatesFrom(b, devicewire.States{})
	d := &h.devices
	d.mu.Lock()
	conns := d.conns[b]
	d.mu.Unlock()
	// The next connection's handshake and report land before the old one's end is handled.
	h.devicesConnected(b)
	h.applyDeviceStatesFrom(b, devicewire.States{})
	h.upGone(b, conns)
	if !h.devicesUpFor(b) {
		t.Fatal("the new connection's up state went with the old connection")
	}
	// Nothing newer: the end forgets it, and a call waits for a new connection (the start's window) or fails.
	d.mu.Lock()
	conns = d.conns[b]
	d.mu.Unlock()
	h.upGone(b, conns)
	if h.devicesUpFor(b) {
		t.Fatal("the up state outlived its connection")
	}
}

// A report from a manager removed from the roster (sent before it was hung up) does not make it up: nothing of its
// counts any more, as its entries do not (machine_entries.go).
func TestAReportAfterLeavingTheRosterIsNotUp(t *testing.T) {
	h := newTestHub(t)
	h.cfg.Machines = []MachineConfig{{ID: "box", Name: "Box", Kind: "ssh"}}
	h.startDevices(context.Background())
	h.forgetMachineEntries("m-0b0b0b") // removed from the roster
	h.applyDeviceStatesFrom("m-0b0b0b", devicewire.States{})
	if h.devicesUpFor("m-0b0b0b") {
		t.Fatal("a manager that left the roster is up")
	}
	h.applyDeviceStatesFrom(devicesOwner, devicewire.States{})
	if !h.devicesUp() {
		t.Fatal("the carrier's report")
	}
}

// A hub that just restarted waits for the machine's own manager: a call to another manager's warm machine before that
// manager reports waits for it, not for the carrier, instead of failing at once; once it reported and went, a call
// fails at once as the carrier's do (#6795).
func TestACallToAnotherManagersWarmMachineWaitsForIt(t *testing.T) {
	h, srv, store := newBusHub(t)
	ctx := context.Background()
	h.cfg.Machines = []MachineConfig{{ID: "ma", Name: "ma", Kind: "local"}, {ID: "mb", Name: "mb", Kind: "local"}}
	bTok := busToken(t, h, "m-0b0b0b", "m-0b0b0b") // in the roster: its machine's move is kept at the start
	if err := store.PutSetting(ctx, machineOwnersKey, map[string]string{"mb": "m-0b0b0b"}); err != nil {
		t.Fatal(err)
	}
	if err := store.PutSetting(ctx, devicesWarmKey, map[string]any{"saved_at": time.Now(), "machines": map[string]any{
		"mb": map[string]any{"info": proto.NodeInfo{Hostname: "mb", Version: "test"}, "sessions": []proto.Session{}}}}); err != nil {
		t.Fatal(err)
	}
	h.startDevices(ctx)
	m := h.localMachine("mb")
	if m == nil || m.ownerOrCarrier() != "m-0b0b0b" || !m.snapshot().Online {
		t.Fatalf("mb before its manager: %+v", m)
	}
	res := make(chan error, 1)
	go func() {
		cctx, cancel := context.WithTimeout(ctx, 20*time.Second)
		defer cancel()
		res <- m.call(cctx, "fs.list", map[string]any{"path": "/"}, nil)
	}()
	select {
	case err := <-res:
		t.Fatalf("the call did not wait for mb's manager: %v", err)
	case <-time.After(300 * time.Millisecond):
	}
	// The carrier reporting is not it.
	a := connectGuardManager(t, h, srv.URL, assistantwire.AssistantID, nodeAnswers)
	a.report(t, devicewire.State{Machine: proto.Machine{ID: "ma", Name: "ma"}})
	eventually(t, 5*time.Second, "the carrier", h.devicesUp)
	select {
	case err := <-res:
		t.Fatalf("the carrier's report ended the wait for mb's manager: %v", err)
	case <-time.After(300 * time.Millisecond):
	}
	b := connectGuardManagerWith(t, srv.URL, "m-0b0b0b", bTok, nodeAnswers)
	// A manager's own call waits for its first report too, just as the carrier's does.
	ownRes := make(chan error, 1)
	go func() {
		ownRes <- b.call(t, assistantwire.MethodDevice, assistantwire.DeviceCall{Device: "mb", Method: "panes.list", Params: json.RawMessage(`{}`)}, nil)
	}()
	select {
	case err := <-ownRes:
		t.Fatalf("B's own call did not wait for its report: %v", err)
	case <-time.After(300 * time.Millisecond):
	}
	select {
	case err := <-res:
		t.Fatalf("B connecting ended the wait for its report: %v", err)
	case <-time.After(300 * time.Millisecond):
	}
	b.report(t, devicewire.State{Machine: proto.Machine{ID: "mb", Name: "mb"}})
	select {
	case err := <-res:
		if err != nil {
			t.Fatalf("the call once mb's manager reported: %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the call never went")
	}
	select {
	case err := <-ownRes:
		if err != nil {
			t.Fatalf("B's own call once it reported: %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("B's own call never went")
	}
	if !strings.Contains(b.log(), `"method":"fs.list"`) || !strings.Contains(b.log(), `"method":"panes.list"`) || strings.Contains(a.log(), "fs.list") {
		t.Fatalf("the call went to the wrong manager; the carrier saw\n%s\nB saw\n%s", a.log(), b.log())
	}
	// Its start is over: without it a call fails at once, as the carrier's do.
	c := h.busConnOf("m-0b0b0b")
	if c == nil {
		t.Fatal("no connection of B's")
	}
	_ = c.ws.CloseNow()
	eventually(t, 5*time.Second, "B gone", func() bool { return !h.devicesUpFor("m-0b0b0b") })
	cctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	began := time.Now()
	if err := m.call(cctx, "fs.list", map[string]any{"path": "/"}, nil); !errors.Is(err, errManagerOffline) || time.Since(began) > time.Second {
		t.Fatalf("a call to mb after its manager went: %v after %v", err, time.Since(began))
	}
}

// #6372: a chat subscribed through a node restart keeps getting its items. A node watches per connection, so the
// manager tells the new connection to watch again.
func TestLiveItemsAfterTheNodeReconnects(t *testing.T) {
	box := newMeshNode("uid-box", "box", "s1")
	box.resident, box.pushWatchedOnly = true, true
	mh := startTestHub(t, hubA, "Dev", []MachineConfig{{ID: "box", Name: "Box", Kind: "ssh"}}, []*meshNode{box})
	tok, _ := mh.deviceToken(t, roleFull)
	eventually(t, 10*time.Second, "online", func() bool { return mh.machines(t, tok)["box"].Online })
	a := dialApp(t, mh, tok)
	a.send(t, map[string]any{"type": "subscribe", "machine_id": "box", "session_id": "s1"})
	a.wait(t, "backlog", 0, hasItem("hi from s1"))
	box.addItem("s1", "before the restart")
	a.wait(t, "live before the restart", 0, hasItem("before the restart"))
	box.mu.Lock()
	first := box.connects
	box.mu.Unlock()
	_ = box.current().c.Close() // the node restarts
	eventually(t, 15*time.Second, "watched on the new connection", func() bool {
		box.mu.Lock()
		defer box.mu.Unlock()
		return box.connects > first && len(box.conns) == 1 && box.conns[0].watching["s1"]
	})
	box.addItem("s1", "after the restart")
	a.wait(t, "live after the restart", 0, hasItem("after the restart"))
}

// … and when the restarted node refuses the first watch (still starting), the chat still gets its items.
func TestLiveItemsAfterTheRestartedNodeRefusesTheFirstWatch(t *testing.T) {
	box := newMeshNode("uid-box", "box", "s1")
	box.resident, box.pushWatchedOnly = true, true
	mh := startTestHub(t, hubA, "Dev", []MachineConfig{{ID: "box", Name: "Box", Kind: "ssh"}}, []*meshNode{box})
	tok, _ := mh.deviceToken(t, roleFull)
	eventually(t, 10*time.Second, "online", func() bool { return mh.machines(t, tok)["box"].Online })
	a := dialApp(t, mh, tok)
	a.send(t, map[string]any{"type": "subscribe", "machine_id": "box", "session_id": "s1"})
	a.wait(t, "backlog", 0, hasItem("hi from s1"))
	box.mu.Lock()
	first := box.connects
	box.failWatch = map[string]int{"s1": 1}
	box.mu.Unlock()
	_ = box.current().c.Close()
	eventually(t, 15*time.Second, "connected again", func() bool {
		box.mu.Lock()
		defer box.mu.Unlock()
		return box.connects > first && len(box.conns) == 1
	})
	eventually(t, 15*time.Second, "watched on the new connection after the refusal", func() bool {
		box.mu.Lock()
		defer box.mu.Unlock()
		return len(box.conns) == 1 && box.conns[0].watching["s1"]
	})
	box.addItem("s1", "after the refusal")
	a.wait(t, "live after the refusal", 0, hasItem("after the refusal"))
}

// A manager that is new is asked to watch again what the apps watch, a few at a time: a computer slow to answer does
// not hold up the others' items.
func TestWatchedAgainAtOnceWithANewManager(t *testing.T) {
	box, lap := newMeshNode("uid-box", "box", "s1"), newMeshNode("uid-lap", "lap", "s2")
	box.resident, lap.resident = true, true
	mh := startTestHub(t, hubA, "Dev", []MachineConfig{{ID: "box", Name: "Box", Kind: "ssh"}, {ID: "lap", Name: "Lap", Kind: "ssh"}},
		[]*meshNode{box, lap})
	tok, _ := mh.deviceToken(t, roleFull)
	eventually(t, 10*time.Second, "both online", func() bool { ms := mh.machines(t, tok); return ms["box"].Online && ms["lap"].Online })
	a := dialApp(t, mh, tok)
	a.send(t, map[string]any{"type": "subscribe", "machine_id": "box", "session_id": "s1"})
	a.wait(t, "box's backlog", 0, hasItem("hi from s1"))
	a.send(t, map[string]any{"type": "subscribe", "machine_id": "lap", "session_id": "s2"})
	a.wait(t, "lap's backlog", 0, hasItem("hi from s2"))
	slow := make(chan struct{})
	box.mu.Lock()
	box.hold = map[string]chan struct{}{"session.watch": slow}
	box.mu.Unlock()
	t.Cleanup(func() { close(slow) })
	watched := func() int { lap.mu.Lock(); defer lap.mu.Unlock(); return lap.watched["s2"] }
	before := watched()
	mh.mgr.stop()
	mh.mgr = startTestManager(t, mh.h, mh.srv, map[string]func(context.Context) (net.Conn, error){"box": box.dialer(mh.h), "lap": lap.dialer(mh.h)})
	eventually(t, 5*time.Second, "lap watched again while box is slow to answer", func() bool { return watched() > before })
	lap.addItem("s2", "after the new manager")
	a.wait(t, "lap's live item", 0, hasItem("after the new manager"))
}
