package hub

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"math/rand/v2"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/coder/websocket"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/proxyproto"
	"github.com/nwverse/persona/server/internal/rpc"
)

func BenchmarkSocketFrameMeter(b *testing.B) {
	h := &Hub{logger: log.New(io.Discard, "", 0)}
	c := &client{hub: h, device: "sample-device", meta: clientMeta{Platform: "iOS-App"}}
	c.startSocketTraffic()
	b.Cleanup(func() { c.rotateSocketTraffic(time.Now(), true); h.flushTraffic(time.Now(), true) })
	for b.Loop() {
		if c.meter != nil {
			c.meter.written.add(512)
		}
	}
}

func BenchmarkResponseFirstWrite(b *testing.B) {
	data := bytes.Repeat([]byte("abcdef0123456789"), 1<<16)
	for _, typ := range []string{"application/octet-stream", "application/json"} {
		b.Run(typ, func(b *testing.B) {
			w := &discardResponse{header: make(http.Header)}
			b.SetBytes(int64(len(data)))
			for b.Loop() {
				clear(w.header)
				w.header.Set("Content-Type", typ)
				g := gzipWriter{ResponseWriter: w, declared: -1}
				if _, err := g.Write(data); err != nil || !g.close() {
					b.Fatal(err)
				}
			}
		})
	}
}

func BenchmarkCodingNegotiation(b *testing.B) {
	for b.Loop() {
		if !acceptsGzip([]string{"br;q=0.7, x-GZip; q=1, *;q=0"}) {
			b.Fatal("unexpected refusal")
		}
	}
}

// broadcastTo sends every app the message b (of type typ); an MCP form or URL request (elicitation) only goes to the
// apps that said they can answer one.
func (h *Hub) broadcastTo(typ string, b []byte, elicitation bool) {
	h.broadcastToApprovalMirror(typ, b, elicitation, false)
}

// HUB-GZIP-SHORT (#2400, #2367), HUB-GZIP-WRAPPER (#2314), and
// HUB-HTTP-FILE-SHORT (#10886). Truncation must survive arbitrary segmentation.
func TestHubWSGzipHistoryFraming(t *testing.T) {
	r := rand.New(rand.NewPCG(2367, 10886))
	for i := range 48 {
		size := gzipMinSize + r.IntN(gzipMinSize)
		payload := bytes.Repeat([]byte("x"), size)
		w := httptest.NewRecorder()
		w.Header().Set("Content-Type", "text/plain")
		declared := size + []int{-1, 0, 0, 1}[i%4]
		w.Header().Set("Content-Length", strconv.Itoa(declared))
		g := gzipWriter{ResponseWriter: w, declared: -1}
		for offset := 0; offset < size; {
			end := min(size, offset+1+r.IntN(gzipMinSize))
			n, err := g.Write(payload[offset:end])
			if n != end-offset || err != nil {
				t.Fatal(n, err)
			}
			offset = end
			if r.IntN(4) == 0 {
				g.Flush()
			}
		}
		if complete := g.close(); complete != (size == declared) || g.written != int64(size) {
			t.Fatalf("size=%d declared=%d written=%d", size, declared, g.written)
		}
		reader, err := gzip.NewReader(w.Body)
		if err != nil {
			t.Fatal(err)
		}
		got, err := io.ReadAll(reader)
		reader.Close()
		if (err == nil) != (size == declared) || err == nil && !bytes.Equal(got, payload) {
			t.Fatalf("invalid stream termination: %v", err)
		}
	}
	w := &shortGzipSink{ResponseRecorder: httptest.NewRecorder()}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Content-Length", strconv.Itoa(gzipMinSize))
	g := gzipWriter{ResponseWriter: w, declared: -1}
	if n, err := g.Write(make([]byte, gzipMinSize)); err == nil || n != 0 || g.written != 0 || g.close() {
		t.Fatalf("failed first write n=%d err=%v written=%d", n, err, g.written)
	}
}

type shortGzipSink struct{ *httptest.ResponseRecorder }

func (w *shortGzipSink) Write(p []byte) (int, error) { return 0, io.ErrClosedPipe }

// HUB-HEARTBEAT-TIMING (#631) and HUB-NOTIFYWS-SLOW-SUBSCRIBER (#2177).
// Even a hello handled by the sole writer with a full output channel is delivered.
func TestHubWSHistoryHeartbeat(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		for i := range 12 {
			ctx, cancel := context.WithCancel(t.Context())
			c := &client{out: make(chan []byte, 1), meta: clientMeta{updates: make(chan heartbeatConfig, 1)}}
			s := &heartbeatSocket{writes: make(chan []byte, 4), pings: make(chan time.Time, 1), pongs: make(chan struct{}, 1)}
			done := make(chan error, 1)
			go func() { done <- c.writeWS(ctx, s, func(heartbeatConfig) { c.out <- []byte(`{"type":"notify"}`) }) }()
			hb := heartbeatConfig{Interval: 12 + i, PongTimeout: 5}
			c.helloAck(hb)
			synctest.Wait()
			checkHelloAck(t, <-s.writes, hb)
			if c.dropped.Load() || string(<-s.writes) != `{"type":"notify"}` {
				t.Fatal("hello evicted a healthy client")
			}
			synctest.Sleep(time.Duration(hb.Interval) * time.Second)
			synctest.Wait()
			if len(s.pings) != 1 {
				t.Fatal("missing ping")
			}
			synctest.Sleep(time.Second)
			c.helloAck(heartbeatConfig{Interval: 30, PongTimeout: 3})
			synctest.Wait()
			synctest.Sleep(2 * time.Second)
			if err := <-done; !errors.Is(err, errDeviceSessionPongTimeout) {
				t.Fatal(err)
			}
			cancel()
		}
	})
}

// HUB-TRAFFIC-TRANSPORT-ATTRIBUTION (#1641). The sums and maximum must remain
// paired with their direction, minute and authenticated identity across rotations.
func TestHubWSHistoryMeter(t *testing.T) {
	h := &Hub{logger: log.New(io.Discard, "", 0)}
	c := &client{hub: h, device: "fixture"}
	c.startSocketTraffic()
	now := time.Now()
	var workers sync.WaitGroup
	for i, d := range []*socketFrameDirection{&c.meter.read, &c.meter.written} {
		workers.Go(func() {
			for n := 1; n <= 2048; n++ {
				d.add(int64((i + 1) * n))
			}
		})
	}
	for n := 1; n <= 32; n++ {
		c.mu.Lock()
		c.meta.Platform = []string{"web", "ios"}[n%2]
		c.mu.Unlock()
		c.rotateSocketTraffic(now.Add(time.Duration(n)*time.Minute), false)
	}
	workers.Wait()
	c.rotateSocketTraffic(now, true)
	defer h.flushTraffic(now, true)
	h.traffic.mu.Lock()
	defer h.traffic.mu.Unlock()
	var rows [2]trafficCount
	for k, row := range h.traffic.rows {
		if k.identity != trafficIdentity(c.device) || row.maxBytes > row.bytes || row.count == 0 {
			t.Fatalf("invalid bucket %+v: %+v", k, row)
		}
		i := 0
		if k.action == "written" {
			i = 1
		}
		rows[i].count += row.count
		rows[i].bytes += row.bytes
		rows[i].maxBytes = max(rows[i].maxBytes, row.maxBytes)
	}
	for i, row := range rows {
		if row.count != 2048 || row.bytes != int64((i+1)*2048*2049/2) || row.maxBytes != int64((i+1)*2048) {
			t.Fatalf("direction %d: %+v", i, row)
		}
	}
}

func TestHubWSHistoryKeepAliveLayers(t *testing.T) {
	for depth := range 8 {
		tcp := &keepAliveConn{}
		var conn net.Conn = &proxyproto.Conn{Conn: tcp}
		for range depth {
			conn = wrappedKeepAliveConn{conn}
		}
		hb := heartbeatConfig{Interval: 20 + depth, PongTimeout: 5, negotiated: true}
		if err := setHeartbeatKeepAlive(conn, hb); err != nil || len(tcp.configs) != 1 || tcp.configs[0].Idle != time.Duration(20+depth)*time.Second {
			t.Fatalf("depth %d: %v %+v", depth, err, tcp.configs)
		}
	}
}

// HUB-HTTP-LENGTH-LIMIT (#2732), HUB-HTTP-REQUEST-BODY (#3259), HUB-HTTP-NULL-JSON (#2325).
func TestHubWSHistoryRequestBoundaries(t *testing.T) {
	r := rand.New(rand.NewPCG(2732, 3259))
	for i := range 64 {
		limit := int64(4 + r.IntN(128))
		size := int(limit) + i%3 - 1
		src := bytes.Repeat([]byte("a"), size)
		req := httptest.NewRequest("POST", "/upload", bytes.NewReader(src))
		req.ContentLength = []int64{-1, 0, limit, 1 << 50}[i%4]
		w := httptest.NewRecorder()
		got, err := readRelayBytes(http.MaxBytesReader(w, req.Body, limit), req.ContentLength)
		if size > int(limit) {
			var large *http.MaxBytesError
			if !errors.As(err, &large) {
				t.Fatal(err)
			}
			writeBodyErr(w, err, err)
			if w.Code != 413 {
				t.Fatal(w.Code)
			}
		} else if err != nil || !bytes.Equal(got, src) {
			t.Fatal(len(got), err)
		}
	}
	h := newTestHub(t)
	h.store = newSentStore()
	pipeNode(t, h, "box", func(context.Context) error { return nil })
	for _, v := range []string{"null", " \nnull ", "{}", "{\"one\":2}"} {
		w, _ := call(t, h.routes(), "POST", "/api/v1/sessions/box/s1/attach", h.cfg.Token, v)
		if (w == 400) != (strings.TrimSpace(v) == "null") {
			t.Fatal(v, w)
		}
	}
}

// HUB-HTTP-CLIENT-CANCEL (#22262) and HUB-BUS-REASON-RELAY (#5499).
// Wire error codes reach clients, while a canceled read records exactly 499.
func TestHubWSHistoryCanceledReads(t *testing.T) {
	for _, code := range []string{"node_busy", "changed", "route_unavailable"} {
		for _, abandoned := range []bool{false, true} {
			ctx, cancel := context.WithCancel(t.Context())
			if abandoned {
				cancel()
			}
			req := httptest.NewRequest("GET", "/read", nil).WithContext(ctx)
			w := httptest.NewRecorder()
			callErr(w, req, &rpc.Error{Code: code, Message: "fixture reason"})
			if abandoned {
				if w.Code != 499 || w.Body.Len() != 0 {
					t.Fatal(w.Code, w.Body)
				}
			} else if !strings.Contains(w.Body.String(), "fixture reason") {
				t.Fatal(w.Body)
			}
			cancel()
		}
	}
}

// HUB-HEARTBEAT-FRAMES (#17833, #20864). A bounded rewrite budget produces
// a resumable reset at the last sequence, including when individual rows fit.
func TestHubWSHistoryRewriteBudget(t *testing.T) {
	r := rand.New(rand.NewPCG(17833, 20864))
	for range 24 {
		n := 8 + r.IntN(8)
		items := make([]proto.Item, n)
		for i := range items {
			items[i] = proto.Item{ID: strconv.Itoa(i + 1), Seq: i + 1, Kind: proto.KindText, Text: strings.Repeat("x", 50+r.IntN(150))}
		}
		zero := 0
		opts := itemsFrameOpts{machineID: "m", sessionID: "s", items: items, span: itemSpan{FromSeq: &zero, ToSeq: &n, History: "revision"}}
		frames, reset, err := marshalItemsFramesWithLimits(opts, 640, 900, 2)
		if err != nil || !reset || len(frames) != 1 {
			t.Fatal(err, reset, len(frames))
		}
		var msg struct {
			From    int `json:"from_seq"`
			To      int `json:"to_seq"`
			History string
			Items   []proto.Item
		}
		if json.Unmarshal(frames[0], &msg) != nil || msg.From != n || msg.To != n || len(msg.Items) != 0 || msg.History != "revision" {
			t.Fatal(string(frames[0]))
		}
	}
}

// HUB-HERDRCLIENT-ALIAS (#5202). Remove the view during the node open,
// including a full-queue abort. A late open still receives a second close.
func TestHubWSHistoryTerminalOpenClose(t *testing.T) {
	for _, drop := range []bool{false, true} {
		t.Run(strconv.FormatBool(drop), func(t *testing.T) {
			entered, release := make(chan string, 1), make(chan struct{})
			closeEvents := make(chan string, 4)
			m := wireNodeRPC(t, func(_ context.Context, method string, raw json.RawMessage) (any, error) {
				var p struct {
					ID string `json:"client_id"`
				}
				_ = json.Unmarshal(raw, &p)
				if method == "herdr.client.open" {
					entered <- p.ID
					<-release
				}
				return map[string]any{}, nil
			})
			h := newTestHub(t)
			m.cfg.ID = "m"
			h.byID = map[string]*Machine{"m": m}
			h.devices.absorbed = map[string]string{"alias": "m"}
			// Intercept node events while retaining the real RPC call for open.
			m.peer = &historyNodeEvents{nodeCaller: m.peer, events: closeEvents}
			c := termClient(h, roleFull)
			c.out = make(chan []byte, 1)
			h.herdrOpen(t.Context(), c, "alias", "view", "", 80, 24, false)
			id := <-entered
			if drop {
				c.out <- []byte("{}")
				h.onHerdrClientData("wrong", dataMsg(id, b64("x")))
				if views(h) != 1 {
					t.Fatal("foreign machine affected view")
				}
				h.onHerdrClientData("m", dataMsg(id, b64("x")))
			} else {
				h.fullDrop(c)
			}
			if got := <-closeEvents; got != id {
				t.Fatal(got)
			}
			close(release)
			select {
			case got := <-closeEvents:
				if got != id {
					t.Fatal(got)
				}
			case <-time.After(time.Second):
				t.Fatal("late open left a PTY")
			}
			if c.dropped.Load() || views(h) != 0 {
				t.Fatal("terminal ended the app")
			}
		})
	}
}

type historyNodeEvents struct {
	nodeCaller
	events chan string
}

func (m *historyNodeEvents) Notify(event string, v any) error {
	if event == "herdr.client.close" {
		m.events <- v.(map[string]any)["client_id"].(string)
		return nil
	}
	return m.nodeCaller.Notify(event, v)
}

// HUB-HTTP-READLOOP-FSWATCH (#7981), HUB-HTTP-READLOOP-WATCH (#5927).
// A held remote call never prevents the next app ping. Only the newest FS
// subscription needs to follow the held call.
func TestHubWSHistorySubscriptionProgress(t *testing.T) {
	t.Run("folder watches", func(t *testing.T) {
		f := newFSReadLoopFixture(t)
		defer f.node.release()
		f.watch(t, "/first")
		_ = f.node.next(t)
		for i := range 9 {
			f.watch(t, "/dir-"+strconv.Itoa(i))
		}
		f.app.pongWithin(t, "folders", "while the node watch was held")
		f.node.release()
		if got := onlyPath(f.node.next(t)); got != "/dir-8" {
			t.Fatal(got)
		}
		waitHubWorkers(t, f.hub)
		if len(f.node.snapshot()) != 2 {
			t.Fatal("uncoalesced folder sets")
		}
	})
	t.Run("session watch", func(t *testing.T) {
		mh, box, tok := subscribeBox(t)
		release := holdAnswers(t, box, "session.watch")
		defer release()
		app := dialApp(t, mh, tok)
		app.send(t, map[string]any{"type": "subscribe", "machine_id": "box", "session_id": "s1"})
		eventually(t, time.Second, "watch reached the node", func() bool { return box.heldCalls("session.watch") == 1 })
		for i := range 4 {
			app.pongWithin(t, strconv.Itoa(i), "while the session watch was held")
		}
	})
}

// HUB-HTTP-READLOOP-PERSISTENCE (#8086). Arbitrarily many hello updates
// coalesce behind one held store write without delaying the app.
func TestHubWSHistoryRegistrationWrites(t *testing.T) {
	h := newTestHub(t)
	store := newHelloStore()
	h.store = store
	defer store.release()
	c := &client{hub: h, device: "device", role: roleFull, out: make(chan []byte, 32)}
	addTestClient(h, c)
	send := func(name string) {
		h.onClientMessage(t.Context(), c, []byte(fmt.Sprintf(`{"type":"register_phone","device_id":"phone","tools":[{"name":%q}]}`, name)))
	}
	send("phone_device_info")
	<-store.toolsStarted
	for i := range 13 {
		send([]string{"phone_contacts", "phone_reminders_list"}[i%2])
	}
	h.onAppPing(c, []byte(`{"id":"done"}`))
	if h.phoneClient("phone_contacts") != c {
		t.Fatal("held persistence delayed live tools")
	}
	store.release()
	waitHelloWrites(t, h)
	got := store.savedRegistrations()
	if len(got) != 2 || got[1].Tools[0].Name != "phone_contacts" {
		t.Fatalf("saved %v", got)
	}
}

// HUB-HUB-EDGE-DESCRIPTOR (#7804, #1467). A live child inherits none of
// the hub's ordinary listeners. Closing the parent releases each address.
func TestHubWSHistoryListenerDescriptor(t *testing.T) {
	const child = "PERSONA_TEST_HUB_DESCRIPTOR_CHILD"
	if os.Getenv(child) == "1" {
		_, _ = os.Stdout.Write([]byte{'R'})
		_, _ = io.Copy(io.Discard, os.Stdin)
		return
	}
	h := &Hub{}
	var listeners []net.Listener
	for range 3 {
		l, _, err := h.listen("127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		defer l.Close()
		listeners = append(listeners, l)
	}
	peer, err := net.Dial("tcp", listeners[0].Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer peer.Close()
	accepted, err := listeners[0].Accept()
	if err != nil {
		t.Fatal(err)
	}
	defer accepted.Close()
	cmd := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestHubWSHistoryListenerDescriptor$")
	cmd.Env = append(os.Environ(), child+"=1", "GORACE=atexit_sleep_ms=0")
	in, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() {
		in.Close()
		if err := cmd.Wait(); err != nil {
			t.Error(err)
		}
	}()
	var ready [1]byte
	if _, err := io.ReadFull(out, ready[:]); err != nil || ready[0] != 'R' {
		t.Fatal(err)
	}
	accepted.Close()
	_ = peer.SetReadDeadline(time.Now().Add(time.Second))
	var byteRead [1]byte
	if _, err := peer.Read(byteRead[:]); err != io.EOF {
		t.Fatalf("child retained accepted socket: %v", err)
	}
	for _, l := range listeners {
		addr := l.Addr().String()
		l.Close()
		again, _, err := h.listen(addr)
		if err != nil {
			t.Fatal("child retained listener", err)
		}
		again.Close()
	}
}

// HUB-PROXY-PROTOCOL-FIXTURE-PORT (historical_bugs.json). Keep multiple
// simultaneous reservations alive until their own hub starts serving.
func TestHubWSHistoryProxyPorts(t *testing.T) {
	for range 3 {
		h, _, plain, _, _ := proxyTestHub(t, nil)
		if h.cfg.Listen == "" {
			t.Fatal("unreserved address")
		}
		if p := mustGet(t, http.DefaultClient, plain+"/api/v1/health", ""); p.status != 200 {
			t.Fatal(p.status)
		}
	}
}

// HUB-HUB-EDGE-HIJACKED-SHUTDOWN (#631). A resumed socket can consume the
// complete replay and a large pending snapshot before orderly shutdown joins it.
func TestHubWSHistoryResumeBurstAndShutdown(t *testing.T) {
	h, srv := bodyHub(t)
	h.reported.interactions = map[string]proto.Interaction{}
	for i := range 570 {
		id := strconv.Itoa(i)
		h.reported.interactions[id] = proto.Interaction{ID: id}
	}
	h.events = newEventLog()
	for range 300 {
		h.events.add([]byte(`{"type":"notice"}`), false, time.Now())
	}
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	ws, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(srv.URL, "http")+"/api/v1/ws?token="+h.cfg.Token+"&event_stream="+h.events.stream+"&event_seq=0", &websocket.DialOptions{HTTPHeader: http.Header{"X-Persona-Client-Protocol": {"2"}, "X-Persona-Min-Hub-Protocol": {"1"}}})
	if err != nil {
		t.Fatal(err)
	}
	defer ws.CloseNow()
	var events, cards int
	for {
		_, b, err := ws.Read(ctx)
		if err != nil {
			t.Fatal(err)
		}
		var v struct {
			Type string
			Seq  int `json:"event_seq"`
		}
		if err = json.Unmarshal(b, &v); err != nil {
			t.Fatal(err)
		}
		switch v.Type {
		case "notice":
			events++
			if v.Seq != events {
				t.Fatal(v.Seq, events)
			}
		case "interaction":
			cards++
		}
		if v.Type == "desktops" {
			break
		}
	}
	if cards != 570 || events != 300 {
		t.Fatal(cards, events)
	}
	ws.CloseRead(ctx)
	if err := h.stopWebSockets(ctx); err != nil {
		t.Fatal(err)
	}
	if h.enterWS() {
		t.Fatal("shutdown admitted another socket")
	}
}

// HUB-HTTP-FILE-SHORT (#10886). A truncated 206 bypasses gzip, and the client
// observes the short range even when its successful prefix exceeds gzipMinSize.
func TestHubWSHistoryShortRanges(t *testing.T) {
	h := gzipResponses(t.Logf, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n, _ := strconv.Atoi(r.URL.Query().Get("n"))
		w.Header().Set("Content-Type", "text/plain")
		w.Header().Set("Content-Range", fmt.Sprintf("bytes 0-%d/%d", n-1, n+128))
		w.Header().Set("Content-Length", strconv.Itoa(n))
		w.WriteHeader(206)
		_, _ = w.Write(bytes.Repeat([]byte("x"), n-1))
	}))
	s := httptest.NewServer(h)
	defer s.Close()
	for _, n := range []int{2, gzipMinSize + 1, gzipMinSize * 4} {
		req, _ := http.NewRequestWithContext(t.Context(), "GET", s.URL+"?n="+strconv.Itoa(n), nil)
		req.Header.Set("Accept-Encoding", "gzip")
		res, err := s.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		got, err := io.ReadAll(res.Body)
		res.Body.Close()
		if res.StatusCode != 206 || res.Header.Get("Content-Encoding") != "" || len(got) != n-1 || !errors.Is(err, io.ErrUnexpectedEOF) {
			t.Fatal(n, len(got), err)
		}
	}
}
