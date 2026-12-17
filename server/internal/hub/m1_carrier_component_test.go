package hub

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/bus"
	"github.com/nwverse/persona/server/internal/buswire"
	"github.com/nwverse/persona/server/internal/carrier"
	"github.com/nwverse/persona/server/internal/component"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/link"
	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

func TestConfiguredDevicesOwnerRole(t *testing.T) {
	h := newTestHub(t)
	store := newMemManagerStore()
	h.bus.idents = store
	h.cfg.DevicesOwner = "owner"
	requireNoError(t, h.validateDevicesOwner(t.Context())) // enrollment can follow startup
	requireNoError(t, store.SaveBusIdentity(t.Context(), db.BusIdentity{ID: "owner", Role: bus.RoleComponent}, "hash"))
	if err := h.validateDevicesOwner(t.Context()); err == nil {
		t.Fatal("Hub accepted a component as devices_owner")
	}
	c := &busConn{ident: db.BusIdentity{ID: "owner", Role: bus.RoleComponent}, helloed: make(chan struct{})}
	_, err := h.componentHello(t.Context(), c, json.RawMessage(`{"id":"owner","prefixes":["reports"]}`))
	requireEqual(t, rpcCode(err), bus.CodeWrongIdentity, "component hello for devices_owner")
	if h.busConnOf("owner") != nil {
		t.Fatal("component joined as devices_owner")
	}
	requireNoError(t, store.SaveBusIdentity(t.Context(), db.BusIdentity{ID: "owner", Role: bus.RoleManager}, "new-hash"))
	requireNoError(t, h.validateDevicesOwner(t.Context()))
	h.cfg.DevicesOwner = "../owner"
	if err := h.validateDevicesOwner(t.Context()); err == nil {
		t.Fatal("Hub accepted an invalid devices_owner ID")
	}
}

func TestM1CarrierAndComponentWithoutAssistant(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	const carrierID, componentID, machine = "carrier", "reports", "computer"
	const prefix = "/api/v1/reports"
	const event = "reports.updated"

	h := newTestHub(t)
	h.cfg.Assistant.External = true
	h.cfg.DevicesOwner = carrierID
	h.cfg.Machines = []MachineConfig{{ID: machine, Kind: "link"}}
	h.store = newPairStore()
	store := newMemManagerStore()
	h.bus.idents = store
	carrierToken, err := h.createBusToken(ctx, carrierID, "Carrier")
	requireNoError(t, err)
	componentToken := busTokenPrefix + "test-reports"
	requireNoError(t, store.SaveBusIdentity(ctx, db.BusIdentity{ID: componentID, Role: bus.RoleComponent}, hashToken(componentToken)))
	requireNoError(t, h.validateDevicesOwner(ctx))
	h.startDevices(ctx)

	// Run the Hub's real HTTP server and WebSocket endpoints over in-memory connections.
	const base = "http://hub.example"
	disablePushGradingForTest(t, h.push)
	mux := h.routes()
	server := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r.RemoteAddr = "127.0.0.1:12345"
		mux.ServeHTTP(w, r)
	})}
	transport := &http.Transport{DialContext: func(context.Context, string, string) (net.Conn, error) {
		out, in := net.Pipe()
		go func() { _ = server.Serve(newOneConnListener(in)) }()
		return out, nil
	}}
	defer server.Close()
	defer transport.CloseIdleConnections()
	client := &http.Client{Transport: transport}
	start := func(run func(context.Context) error) {
		runCtx, stop := context.WithCancel(ctx)
		done := make(chan error, 1)
		go func() { done <- run(runCtx) }()
		t.Cleanup(func() {
			stop()
			select {
			case err := <-done:
				requireEqual(t, err, context.Canceled, "service stopped")
			case <-time.After(6 * time.Second):
				t.Error("service did not stop")
			}
		})
	}
	c, err := carrier.New(carrier.Configure(base, carrierToken, carrierID).WithHTTPClient(client))
	requireNoError(t, err)
	start(c.Run)
	eventually(t, 4*time.Second, "carrier reported its machines", h.devicesUp)
	requireEqual(t, h.machineOwner(machine), carrierID, "configured owner")
	requireEqual(t, h.busConnOf(carrierID).ident.Role, bus.RoleManager, "carrier role")

	streamMore := make(chan struct{})
	handlers := http.NewServeMux()
	handlers.HandleFunc("GET "+prefix+"/list", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, map[string]string{"query": r.URL.Query().Get("q")})
	})
	handlers.HandleFunc("GET "+prefix+"/events", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, "data: first\n\n")
		_ = http.NewResponseController(w).Flush()
		select {
		case <-streamMore:
			_, _ = io.WriteString(w, "data: second\n\n")
		case <-r.Context().Done():
		}
	})
	handlers.HandleFunc("GET "+prefix+"/socket", func(w http.ResponseWriter, r *http.Request) {
		ws, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer ws.CloseNow()
		if typ, message, err := ws.Read(r.Context()); err == nil {
			_ = ws.Write(r.Context(), typ, message)
		}
	})
	declaration := component.Declaration{ID: componentID, Prefixes: []string{"reports"}, WSEvents: []string{event},
		Capabilities: []string{"export"}, UIEntries: []component.UIEntry{{ID: "reports", Title: "Reports", Path: "/reports"}}}
	sdk, err := component.New(base, componentToken, declaration, handlers, component.WithHTTPClient(client))
	requireNoError(t, err)
	start(sdk.Run)
	eventually(t, 4*time.Second, "component registered", func() bool { return h.componentOwner("reports") == componentID })

	get := func(path, token string) *http.Response {
		t.Helper()
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+path, nil)
		requireNoError(t, err)
		req.Header = http.Header{"Authorization": {"Bearer " + token}, "X-Persona-Client-Protocol": {"2"}, "X-Persona-Min-Hub-Protocol": {"1"}}
		resp, err := client.Do(req)
		requireNoError(t, err)
		t.Cleanup(func() { resp.Body.Close() })
		return resp
	}
	registry := get("/api/v1/components", h.cfg.Token)
	requireEqual(t, registry.StatusCode, http.StatusOK, "discovery")
	var entries struct {
		Components []component.Declaration `json:"components"`
	}
	requireNoError(t, json.NewDecoder(registry.Body).Decode(&entries))
	requireEqual(t, len(entries.Components), 1, "registered component count")
	got := entries.Components[0]
	requireEqual(t, got.ID, declaration.ID, "registered ID")
	requireEqual(t, strings.Join(got.Prefixes, ","), "reports", "registered prefixes")
	requireEqual(t, strings.Join(got.WSEvents, ","), event, "registered events")
	requireEqual(t, strings.Join(got.Capabilities, ","), "export", "registered capabilities")
	requireEqual(t, len(got.UIEntries), 1, "registered UI entries")
	requireEqual(t, got.UIEntries[0], declaration.UIEntries[0], "registered UI entry")
	requireEqual(t, get("/api/v1/components", componentToken).StatusCode, http.StatusUnauthorized, "component token outside notify")

	list := get(prefix+"/list?q=recent", h.cfg.Token)
	requireEqual(t, list.StatusCode, http.StatusOK, "relayed HTTP")
	var values map[string]string
	requireNoError(t, json.NewDecoder(list.Body).Decode(&values))
	requireEqual(t, values["query"], "recent", "relayed query")
	sse := get(prefix+"/events", h.cfg.Token)
	requireEqual(t, sse.Header.Get("Content-Type"), "text/event-stream", "SSE content type")
	reader := bufio.NewReader(sse.Body)
	first, err := reader.ReadString('\n')
	requireNoError(t, err)
	requireEqual(t, first, "data: first\n", "SSE frame arrived while handler was still open")
	close(streamMore)
	more, err := io.ReadAll(reader)
	requireNoError(t, err)
	requireEqual(t, string(more), "\ndata: second\n\n", "rest of SSE response")

	dial := func(path, token string) *websocket.Conn {
		t.Helper()
		ws, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(base, "http")+path,
			&websocket.DialOptions{HTTPClient: client, HTTPHeader: http.Header{"Authorization": {"Bearer " + token}, "X-Persona-Client-Protocol": {"2"}, "X-Persona-Min-Hub-Protocol": {"1"}}})
		requireNoError(t, err)
		t.Cleanup(func() { _ = ws.CloseNow() })
		return ws
	}
	socket := dial(prefix+"/socket", h.cfg.Token)
	requireNoError(t, socket.Write(ctx, websocket.MessageText, []byte("echo")))
	_, echo, err := socket.Read(ctx)
	requireNoError(t, err)
	requireEqual(t, string(echo), "echo", "relayed WebSocket")

	app := dial("/api/v1/ws", h.cfg.Token)
	requireNoError(t, app.Write(ctx, websocket.MessageText, []byte(`{"type":"client_hello","features":["ws_notify"]}`)))
	nextAppEvent := func(kind string) map[string]any {
		t.Helper()
		for {
			var message map[string]any
			requireNoError(t, wsjson.Read(ctx, app, &message))
			if message["type"] == kind {
				return message
			}
		}
	}
	nextAppEvent("client_hello_ack")
	requireNoError(t, sdk.Broadcast(event, "ready"))
	update := nextAppEvent(event)
	requireEqual(t, update["payload"], "ready", "component event payload")
	requireEqual(t, update[ManagerQuery], componentID, "component event sender")
	result, err := sdk.Notify(ctx, component.NotifyRequest{Title: "Report ready", Route: "/reports"})
	requireNoError(t, err)
	requireEqual(t, result.Sent, true, "component notification accepted")
	alert := nextAppEvent("notify")
	requireEqual(t, alert["route"], "/reports", "notification route")

	// Connect a test node through the same two sockets a Persona Link opens.
	nodeToken, _ := linkToken(t, h, machine)
	control := dial(link.Path, nodeToken)
	requireNoError(t, wsjson.Write(ctx, control, link.Message{Type: "hello", Machine: machine, Version: "test"}))
	var open link.Message
	for open.Type != "open" {
		requireNoError(t, wsjson.Read(ctx, control, &open))
	}
	stream := dial(link.StreamPath+"?"+url.Values{"id": {open.ID}}.Encode(), nodeToken)
	line := websocket.NetConn(ctx, stream, websocket.MessageBinary)
	node := rpc.New("n", line)
	node.OnRequest = func(_ context.Context, method string, _ json.RawMessage) (any, error) {
		switch method {
		case "node.info":
			return proto.NodeInfo{Hostname: "test-node", OS: "linux", Arch: "amd64"}, nil
		case "sessions.list":
			return map[string]any{"sessions": []proto.Session{}}, nil
		default:
			return map[string]string{"method": method}, nil
		}
	}
	go func() { _ = node.Serve(ctx, line) }()
	m := h.machineByID(machine)
	eventually(t, 4*time.Second, "carrier reported the online node", func() bool { return m.snapshot().Online })
	for _, method := range []string{"ping", "file.copy", nodeproto.StopIfIdle} {
		var reply map[string]string
		requireNoError(t, m.call(ctx, method, nil, &reply))
		requireEqual(t, reply["method"], method, "node call through carrier")
	}
	var info proto.NodeInfo
	requireNoError(t, m.call(ctx, "node.info", nil, &info))
	requireEqual(t, info.Hostname, "test-node", "read RPC through carrier")
	requireNoError(t, node.Notify("sessions.revs", map[string]any{"revs": map[string]int{"test-session": 7}}))
	nextAppEvent("revs")

	caller := h.managerCaller(h.machineOwner(machine))
	choice := proto.EngineHostsOf(proto.EngineHerdr)
	_, err = buswire.Call(ctx, caller, devicewire.EnginePutMethod, devicewire.MachineEngine{MachineID: machine, Choice: &choice})
	requireNoError(t, err)
	engine, err := buswire.Call(ctx, caller, devicewire.EngineGetMethod, devicewire.MachineRef{MachineID: machine})
	requireNoError(t, err)
	if engine.Choice == nil {
		t.Fatal("carrier did not keep the engine choice")
	}
	requireEqual(t, engine.Choice.Default, choice.Default, "carrier engine choice")
	_, err = buswire.Call(ctx, caller, devicewire.MachinesGetMethod, devicewire.MachineRef{MachineID: machine})
	requireEqual(t, rpcCode(err), devicewire.CodeNotOwnList, "carrier without a manager.json still handles machines.get")

	code, body := call(t, mux, http.MethodDelete, "/api/v1/managers/"+carrierID+"?drop_machines=1", h.cfg.Token, "")
	requireEqual(t, code, http.StatusConflict, "cannot delete configured devices owner")
	requireEqual(t, body["code"], "devices_owner", "configured owner conflict code")
	if h.busConnOf(assistantwire.AssistantID) != nil {
		t.Fatal("an Assistant was connected")
	}
	_, err = buswire.Call(ctx, caller, devicewire.ReconnectMethod, devicewire.ReconnectRequest{MachineID: machine})
	requireNoError(t, err)
}
