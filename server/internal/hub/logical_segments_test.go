package hub

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/conversationlog/logwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/proto"
)

type segmentTestDevices struct {
	*mirrorDevices
	rows       map[string][]proto.Session
	clearReads *atomic.Int64
	imageCall  func(machine, method string, raw json.RawMessage) (json.RawMessage, error)
}

func (d *segmentTestDevices) Has(machine string) bool { _, ok := d.rows[machine]; return ok }
func (d *segmentTestDevices) Sessions(machine string) ([]proto.Session, bool) {
	rows, ok := d.rows[machine]
	return slices.Clone(rows), ok
}
func (d *segmentTestDevices) AppendSessions(dst []proto.Session, machine string) ([]proto.Session, bool) {
	rows, ok := d.Sessions(machine)
	return append(dst, rows...), ok
}
func (d *segmentTestDevices) SessionsWhere(machine string, keep func(*proto.Session) bool) ([]proto.Session, bool) {
	rows, ok := d.Sessions(machine)
	out := rows[:0]
	for i := range rows {
		if keep(&rows[i]) {
			out = append(out, rows[i])
		}
	}
	return out, ok
}
func (d *segmentTestDevices) Session(machine, id string) (proto.Session, bool) {
	for _, row := range d.rows[machine] {
		if row.SessionID == id {
			return row, true
		}
	}
	return proto.Session{}, false
}
func (d *segmentTestDevices) Request(ctx context.Context, method string, raw json.RawMessage) (any, bool, error) {
	if method != devicewire.MethodCall {
		return d.mirrorDevices.Request(ctx, method, raw)
	}
	var p devicewire.NodeCall
	if err := json.Unmarshal(raw, &p); err != nil {
		return nil, true, err
	}
	// This is the raw physical transport. The embedded mirror routes through
	// the hub and would recursively re-enter the logical manager in this test.
	out, err := d.CallNode(ctx, p.MachineID, p.Method, p.Params)
	return out, true, err
}
func (d *segmentTestDevices) CallNode(_ context.Context, machine, method string, raw json.RawMessage) (json.RawMessage, error) {
	if d.imageCall != nil && (method == "session.item" || method == "session.image") {
		return d.imageCall(machine, method, raw)
	}
	var p struct {
		Session string `json:"session_id"`
		After   *int   `json:"after_seq"`
		Index   bool   `json:"user_inputs"`
	}
	_ = json.Unmarshal(raw, &p)
	if d.clearReads != nil {
		if machine == "root" && (method == "session.items" || method == "session.item" || method == proto.MethodSessionInputPreviews || method == proto.MethodSessionItemsWindow) {
			d.clearReads.Add(1)
		}
		if method == "session.item" {
			return json.Marshal(proto.Item{ID: "line1#0", Seq: 1, Role: "user", Kind: proto.KindText, Text: "before clear"})
		}
		if method == "session.items" && p.Index {
			index := proto.UserInputIndex{History: "target-history", Inputs: []proto.UserInputPosition{}}
			if machine == "root" {
				index.History, index.Total, index.Inputs = "source-history", 1, []proto.UserInputPosition{{ID: "line1#0", Seq: 1}}
			}
			return json.Marshal(index)
		}
		if method == "session.items" && machine == "target" {
			return json.RawMessage(`{"items":[],"history":"target-history","from_seq":0,"to_seq":0}`), nil
		}
	}
	if method == "session.items" {
		from := 0
		if p.After != nil {
			from = *p.After
		}
		history, text := "source-history", "source"
		if machine == "target" {
			history, text = "target-history", "target"
		}
		items := []proto.Item{}
		if from < 1 {
			items = append(items, proto.Item{ID: "line1#0", Seq: 1, Role: "user", Kind: proto.KindText, Text: text})
		}
		return json.Marshal(map[string]any{"items": items, "history": history, "from_seq": from, "to_seq": 1, "has_more": false})
	}
	return json.RawMessage(`{"ok":true}`), nil
}

func TestLogicalSessionImagePreviewOwnership(t *testing.T) {
	const (
		conversationID  = "image-chat"
		sourceSegmentID = "image-first"
		targetSegmentID = "image-second"
		targetSessionID = "image-physical-target"
		switchID        = "image-switch"
	)
	h, srv, _ := newBusHub(t)
	database := managerDB(t, h)
	ctx := t.Context()
	h.cfg.Machines = []MachineConfig{{ID: "root", Name: "Root"}, {ID: "target", Name: "Target"}}
	for _, cfg := range h.cfg.Machines {
		registerMachine(h, newManagedMachineForSegmentTest(h, cfg))
	}
	var imageReads atomic.Int64
	raw := &segmentTestDevices{mirrorDevices: newMirrorDevices(h), rows: map[string][]proto.Session{
		"root":   {{SessionID: conversationID, Assistant: true, Agent: "claude", Status: proto.StatusIdle}},
		"target": {{SessionID: targetSessionID, Assistant: true, Agent: "claude", Status: proto.StatusIdle}},
	}}
	raw.imageCall = func(machine, method string, raw json.RawMessage) (json.RawMessage, error) {
		var p struct {
			SessionID string `json:"session_id"`
			ItemID    string `json:"item_id"`
			Preview   int    `json:"preview"`
		}
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, err
		}
		if method == "session.item" {
			seq := 1
			if p.ItemID == "late#0" {
				seq = 2
			}
			return json.Marshal(proto.Item{ID: p.ItemID, Seq: seq, Role: "user", Kind: proto.KindImage})
		}
		imageReads.Add(1)
		if machine != "target" || p.SessionID != targetSessionID || p.ItemID != "line1#0" || p.Preview != 800 {
			t.Errorf("unexpected source image request on %s: %s", machine, raw)
		}
		return json.Marshal(proto.Image{Mime: "image/png", Data: "eA==", Preview: p.Preview, Version: "source-version"})
	}
	if err := database.AdoptConversation(ctx, "root", conversationID, sourceSegmentID, "claude", "source-history"); err != nil {
		t.Fatal(err)
	}
	if err := database.BeginConversationSwitch(ctx, "root", conversationID, db.ConversationSwitch{OperationID: switchID, ExpectedEpoch: 1, SourceSegment: sourceSegmentID, Request: json.RawMessage(`{}`)}); err != nil {
		t.Fatal(err)
	}
	var target logwire.Segment
	target.ID = targetSegmentID
	target.MachineID = "target"
	target.SessionID = targetSessionID
	target.Engine = "claude"
	target.SourceHistory = "target-history"
	if err := database.PrepareConversationSegment(ctx, "root", conversationID, switchID, target, db.SegmentRoute{}, 1); err != nil {
		t.Fatal(err)
	}
	if err := database.ActivateConversationSegment(ctx, "root", conversationID, switchID, 1); err != nil {
		t.Fatal(err)
	}
	dialAssistantWithStore(t, h, srv.URL, false, database, func(o *assistant.BusOptions) { o.Devices = raw; o.Logf = func(string, ...any) {} })
	h.applyDeviceStatesFrom(devicesOwner, devicewire.States{Machines: []devicewire.State{
		{Machine: proto.Machine{ID: "root", Online: true}, Info: proto.NodeInfo{Home: "/home/example"}, Connected: true},
		{Machine: proto.Machine{ID: "target", Online: true}, Info: proto.NodeInfo{Home: "/home/example", Protocol: nodeproto.Version, Capabilities: []string{nodeproto.SessionImagePreview}}, Connected: true},
	}})
	if h.machineByID("root").snapshot().SessionImagePreview || !h.machineByID("target").snapshot().SessionImagePreview {
		t.Fatal("the machine snapshots lost the source node capability")
	}
	get := func(path string) (int, string) {
		t.Helper()
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, srv.URL+"/api/v1/sessions/"+path, nil)
		if err != nil {
			t.Fatal(err)
		}
		req.Header = http.Header{"Authorization": {"Bearer " + h.cfg.Token}, "X-Persona-Client-Protocol": {"2"}, "X-Persona-Min-Hub-Protocol": {"1"}}
		resp, err := srv.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		body, err := io.ReadAll(resp.Body)
		if err != nil {
			t.Fatal(err)
		}
		return resp.StatusCode, string(body)
	}
	const logicalItems = "root/" + conversationID + "/items/"
	if status, body := get(logicalItems + "segment:" + targetSegmentID + ":line1%230/image?preview=800"); status != http.StatusOK || body != "x" || imageReads.Load() != 1 {
		t.Fatalf("visible preview status=%d body=%q source calls=%d", status, body, imageReads.Load())
	}
	for _, path := range []string{logicalItems + "late%230", logicalItems + "segment:image-other:line1%230", "target/" + targetSessionID + "/items/line1%230"} {
		if status, body := get(path + "/image?preview=800"); status < 400 || imageReads.Load() != 1 {
			t.Fatalf("private image %s status=%d body=%q source calls=%d", path, status, body, imageReads.Load())
		}
	}
}

func TestLogicalSegmentWebSocketSubscriptionLiveAndReconnect(t *testing.T) {
	h, srv, _ := newBusHub(t)
	database := managerDB(t, h)
	ctx := t.Context()
	h.cfg.Machines = []MachineConfig{{ID: "root", Name: "Root"}, {ID: "target", Name: "Target"}}
	for _, cfg := range h.cfg.Machines {
		m := newManagedMachineForSegmentTest(h, cfg)
		registerMachine(h, m)
	}
	raw := &segmentTestDevices{mirrorDevices: newMirrorDevices(h), rows: map[string][]proto.Session{
		"root":   {{SessionID: "chat", Cwd: "/home/example/.persona/assistant", Assistant: true, Agent: "claude", Status: proto.StatusIdle, Rev: 1}},
		"target": {{SessionID: "physical-target", Cwd: "/home/example/.persona/assistant", Assistant: true, Agent: "claude", Status: proto.StatusIdle, Rev: 1}},
	}}
	if err := database.AdoptConversation(ctx, "root", "chat", "first", "claude", "source-history"); err != nil {
		t.Fatal(err)
	}
	if err := database.BeginConversationSwitch(ctx, "root", "chat", db.ConversationSwitch{OperationID: "forced-same-engine", ExpectedEpoch: 1, SourceSegment: "first", Request: json.RawMessage(`{}`)}); err != nil {
		t.Fatal(err)
	}
	if err := database.PrepareConversationSegment(ctx, "root", "chat", "forced-same-engine", logwire.Segment{ID: "second", MachineID: "target", SessionID: "physical-target", Engine: "claude", SourceHistory: "target-history"}, db.SegmentRoute{}, 1); err != nil {
		t.Fatal(err)
	}
	if err := database.ActivateConversationSegment(ctx, "root", "chat", "forced-same-engine", 1); err != nil {
		t.Fatal(err)
	}
	mgr := dialAssistantWithStore(t, h, srv.URL, false, database, func(o *assistant.BusOptions) { o.Devices = raw; o.Logf = func(string, ...any) {} })
	// A real Devices.BusUp reports this snapshot before calls are released. This
	// raw fake has no connection lifecycle, so explicitly complete that handshake.
	h.applyDeviceStatesFrom(devicesOwner, devicewire.States{Machines: []devicewire.State{
		{Machine: proto.Machine{ID: "root", Online: true}, Info: proto.NodeInfo{Home: "/home/example"}, Connected: true},
		{Machine: proto.Machine{ID: "target", Online: true}, Info: proto.NodeInfo{Home: "/home/example"}, Connected: true},
	}})
	dial := func() *websocket.Conn {
		conn, _, err := websocket.Dial(ctx, strings.Replace(srv.URL, "http", "ws", 1)+"/api/v1/ws?token="+h.cfg.Token, &websocket.DialOptions{HTTPHeader: http.Header{"X-Persona-Client-Protocol": {"2"}, "X-Persona-Min-Hub-Protocol": {"1"}}})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = conn.CloseNow() })
		return conn
	}
	read := func(stage string, conn *websocket.Conn, predicate func(map[string]any) bool) map[string]any {
		t.Helper()
		wait, cancel := context.WithTimeout(ctx, 10*time.Second)
		defer cancel()
		for {
			_, data, err := conn.Read(wait)
			if err != nil {
				t.Fatalf("%s: %v", stage, err)
			}
			var event map[string]any
			if json.Unmarshal(data, &event) == nil {
				if event["type"] == "error" {
					t.Fatalf("%s: hub refused subscription: %s", stage, data)
				}
				if predicate(event) {
					return event
				}
			}
		}
	}
	conn := dial()
	if err := conn.Write(ctx, websocket.MessageText, []byte(`{"type":"subscribe","machine_id":"root","session_id":"chat","since_seq":1,"history":"source-history"}`)); err != nil {
		t.Fatal(err)
	}
	page := read("initial backlog", conn, func(p map[string]any) bool {
		return p["type"] == "items" && strings.Contains(stringifySegmentEvent(p), "segment:second:line1#0")
	})
	if page["machine_id"] != "root" || page["session_id"] != "chat" || page["from_seq"] != float64(1) || page["to_seq"] != float64(2) {
		t.Fatalf("logical backlog: %+v", page)
	}
	mgr.svc.NodeEvent("target", "session.items", json.RawMessage(`{"session_id":"physical-target","history":"target-history","from_seq":1,"to_seq":2,"items":[{"id":"line2#0","seq":2,"kind":"text","role":"assistant","text":"live-after-switch"}]}`))
	live := read("live target update", conn, func(p map[string]any) bool {
		return p["type"] == "items" && strings.Contains(stringifySegmentEvent(p), "live-after-switch")
	})
	if live["machine_id"] != "root" || live["session_id"] != "chat" || live["from_seq"] != float64(2) || live["to_seq"] != float64(3) {
		t.Fatalf("logical live event: %+v", live)
	}
	// A new socket asks through the same public identity after the first segment.
	reconnect := dial()
	if err := reconnect.Write(ctx, websocket.MessageText, []byte(`{"type":"subscribe","machine_id":"root","session_id":"chat","since_seq":1,"history":"source-history"}`)); err != nil {
		t.Fatal(err)
	}
	read("reconnect backlog", reconnect, func(p map[string]any) bool {
		return p["type"] == "items" && strings.Contains(stringifySegmentEvent(p), "segment:second:line1#0")
	})
}
func newManagedMachineForSegmentTest(h *Hub, cfg MachineConfig) *Machine {
	m := newMachine(h, cfg)
	m.managed = true
	m.owner = devicesOwner
	m.peer = &busNode{h: h, id: cfg.ID, done: make(chan struct{})}
	m.online = true
	m.info = proto.NodeInfo{Home: "/home/example"}
	return m
}
func stringifySegmentEvent(value any) string { data, _ := json.Marshal(value); return string(data) }

func TestLogicalTransportAliasesReleaseOwnershipWithTheSnapshot(t *testing.T) {
	h := newPerManagerHub(t, false)
	states := []devicewire.State{
		{Machine: proto.Machine{ID: "mb"}, Connected: true},
		{Machine: proto.Machine{ID: "retained-root"}, TransportFor: "mb", Derived: true, Connected: true},
		{Machine: proto.Machine{ID: "ma"}, TransportFor: "mb", Derived: true, Connected: true},
	}
	h.applyDeviceStatesFrom(perManagerOther, devicewire.States{Machines: states})
	if h.machineOwner("retained-root") != perManagerOther || h.localMachine("retained-root") == nil {
		t.Fatal("logical root lost its owning transport")
	}
	if h.machineOwner("ma") != devicesOwner {
		t.Fatal("alias took another manager's configured machine")
	}
	h.applyDeviceStatesFrom(perManagerOther, devicewire.States{Machines: states[:1]})
	h.devices.mu.Lock()
	retained := h.devices.transportOwners["retained-root"]
	h.devices.mu.Unlock()
	if retained != "" || h.localMachine("retained-root") != nil {
		t.Fatal("deleted logical root retained transport ownership")
	}
}

func TestDirectionClearFloorTransports(t *testing.T) {
	h, srv, _ := newBusHub(t)
	database := managerDB(t, h)
	ctx := t.Context()
	var sourceReads atomic.Int64
	h.cfg.Machines = []MachineConfig{{ID: "root", Name: "Root"}, {ID: "target", Name: "Target"}}
	for _, cfg := range h.cfg.Machines {
		registerMachine(h, newManagedMachineForSegmentTest(h, cfg))
	}
	raw := &segmentTestDevices{mirrorDevices: newMirrorDevices(h), clearReads: &sourceReads, rows: map[string][]proto.Session{
		"root":   {{SessionID: "clear-chat", Assistant: true, Agent: "claude", Status: proto.StatusIdle}},
		"target": {{SessionID: "empty-chat", Assistant: true, Agent: "claude", Status: proto.StatusIdle}},
	}}
	if err := database.AdoptConversation(ctx, "root", "clear-chat", "clear-first", "claude", "source-history"); err != nil {
		t.Fatal(err)
	}
	if err := database.BeginConversationSwitch(ctx, "root", "clear-chat", db.ConversationSwitch{OperationID: "clear", ExpectedEpoch: 1, SourceSegment: "clear-first", Request: json.RawMessage(`{"direction_clear":{}}`)}); err != nil {
		t.Fatal(err)
	}
	var target logwire.Segment
	target.ID, target.MachineID, target.SessionID = "clear-second", "target", "empty-chat"
	target.Engine, target.SourceHistory = "claude", "target-history"
	if err := database.PrepareConversationSegment(ctx, "root", "clear-chat", "clear", target, db.SegmentRoute{}, 2); err != nil {
		t.Fatal(err)
	}
	if err := database.ActivateConversationSegment(ctx, "root", "clear-chat", "clear", 1); err != nil {
		t.Fatal(err)
	}
	dialAssistantWithStore(t, h, srv.URL, false, database, func(o *assistant.BusOptions) { o.Devices = raw; o.Logf = func(string, ...any) {} })
	h.applyDeviceStatesFrom(devicesOwner, devicewire.States{Machines: []devicewire.State{
		{Machine: proto.Machine{ID: "root", Online: true}, Info: proto.NodeInfo{Home: "/home/example"}, Connected: true},
		{Machine: proto.Machine{ID: "target", Online: true}, Info: proto.NodeInfo{Home: "/home/example"}, Connected: true},
	}})
	get := func(t *testing.T, path string) map[string]any {
		t.Helper()
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, srv.URL+"/api/v1/sessions/root/clear-chat/items"+path, nil)
		if err != nil {
			t.Fatal(err)
		}
		req.Header = http.Header{"Authorization": {"Bearer " + h.cfg.Token}, "X-Persona-Client-Protocol": {"2"}, "X-Persona-Min-Hub-Protocol": {"1"}}
		resp, err := srv.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		var data map[string]any
		if err := json.NewDecoder(resp.Body).Decode(&data); err != nil || resp.StatusCode != http.StatusOK {
			t.Fatalf("GET %s returned %d: %v (%v)", path, resp.StatusCode, data, err)
		}
		return data
	}
	checkEmpty := func(t *testing.T, data map[string]any, field string, start int64) {
		t.Helper()
		items, ok := data[field].([]any)
		if !ok || len(items) != 0 || data["clear_floor_seq"] != float64(2) || sourceReads.Load() != start {
			t.Fatalf("default %s read %d old pages or indexes: %v", field, sourceReads.Load()-start, data)
		}
	}
	t.Run("HTTP page", func(t *testing.T) {
		start := sourceReads.Load()
		checkEmpty(t, get(t, "?turns=2"), "items", start)
	})
	t.Run("HTTP navigation index", func(t *testing.T) {
		start := sourceReads.Load()
		checkEmpty(t, get(t, "?user_inputs=1&meta_only=1"), "inputs", start)
	})
	webSocketRead := func(t *testing.T, since int) {
		start := sourceReads.Load()
		conn, _, err := websocket.Dial(ctx, strings.Replace(srv.URL, "http", "ws", 1)+"/api/v1/ws?token="+h.cfg.Token, &websocket.DialOptions{HTTPHeader: http.Header{"X-Persona-Client-Protocol": {"2"}, "X-Persona-Min-Hub-Protocol": {"1"}}})
		if err != nil {
			t.Fatal(err)
		}
		defer conn.CloseNow()
		request, err := json.Marshal(map[string]any{"type": "subscribe", "machine_id": "root", "session_id": "clear-chat", "since_seq": since})
		if err != nil {
			t.Fatal(err)
		}
		if err := conn.Write(ctx, websocket.MessageText, request); err != nil {
			t.Fatal(err)
		}
		deadline, cancel := context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
		for {
			_, msg, err := conn.Read(deadline)
			if err != nil {
				t.Fatal(err)
			}
			var data map[string]any
			if json.Unmarshal(msg, &data) == nil && data["type"] == "items" && data["session_id"] == "clear-chat" {
				checkEmpty(t, data, "items", start)
				break
			}
		}
	}
	t.Run("WebSocket snapshot", func(t *testing.T) { webSocketRead(t, 0) })
	t.Run("WebSocket catch-up with an old cursor", func(t *testing.T) { webSocketRead(t, 1) })
	t.Run("older page and deep link", func(t *testing.T) {
		start := sourceReads.Load()
		page := get(t, "?include_before_clear=1&before_seq=2")
		if !strings.Contains(stringifySegmentEvent(page), "line1#0") || sourceReads.Load() <= start {
			t.Fatalf("older page did not traverse the boundary: %v", page)
		}
		full := get(t, "/line1%230/full")
		if !strings.Contains(stringifySegmentEvent(full), "before clear") {
			t.Fatalf("old deep link was lost: %v", full)
		}
	})
}
