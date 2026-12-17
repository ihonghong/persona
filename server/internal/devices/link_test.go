package devices

import (
	"context"
	"encoding/json"
	"math"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/coder/websocket"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/linkwire"
)

func TestLinkClosesManagerSocketAfterAbruptDisconnect(t *testing.T) {
	d := newTestDevices(t)
	m := newMachine(d, MachineConfig{ID: "lap", Kind: kindLink})
	d.addEntry(m)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ws, err := websocket.Accept(w, r, nil)
		if err != nil {
			t.Error(err)
			return
		}
		defer ws.CloseNow()
		if err := ws.Write(r.Context(), websocket.MessageText, []byte(`{"type":"hello","machine":"lap"}`)); err != nil {
			t.Error(err)
			return
		}
		if _, _, err := ws.Read(r.Context()); err != nil {
			t.Error(err)
		}
	}))
	defer srv.Close()
	var closes atomic.Int32
	tr := &http.Transport{DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
		conn, err := (&net.Dialer{}).DialContext(ctx, network, addr)
		if err != nil {
			return nil, err
		}
		return &countedConn{conn, &closes}, nil
	}}
	defer tr.CloseIdleConnections()
	conn, _, err := websocket.Dial(t.Context(), "ws"+strings.TrimPrefix(srv.URL, "http"), &websocket.DialOptions{HTTPClient: &http.Client{Transport: tr}})
	if err != nil {
		t.Fatal(err)
	}
	defer conn.CloseNow()
	d.acceptLink(conn, devicewire.Accept{MachineID: m.cfg.ID})
	if m.currentLink() != nil || closes.Load() != 1 {
		t.Fatalf("link still attached=%t, transport closes=%d", m.currentLink() != nil, closes.Load())
	}
}

// endpoints carries the hub's heartbeat (hub.json link) only when it sets one: a hub without it sends what it always
// did. A change of heartbeat is something to tell the links again.
func TestLinkEndpointsCarryTheHubsHeartbeat(t *testing.T) {
	d := newTestDevices(t)
	msg := d.linkEndpoints("")
	if b, _ := json.Marshal(msg); msg.PingMS != 0 || msg.PingTimeoutMS != 0 || strings.Contains(string(b), "ping") {
		t.Fatalf("without a heartbeat set: %s", b)
	}
	before := linkSays(d.config())
	setPing := func(pingMS, timeoutMS int) {
		d.mu.Lock()
		d.cfg.LinkPingMS, d.cfg.LinkPingTimeoutMS = pingMS, timeoutMS
		d.mu.Unlock()
	}
	setPing(30000, 90000)
	msg = d.linkEndpoints("")
	if b, _ := json.Marshal(msg); msg.Type != "endpoints" || msg.HubName != "test" ||
		!strings.Contains(string(b), `"ping_ms":30000,"ping_timeout_ms":90000`) {
		t.Fatalf("with the hub's heartbeat: %s", b)
	}
	if linkSays(d.config()) == before {
		t.Fatal("a new heartbeat is not told to the links")
	}
	// Out of range: brought into it, as Persona Link would.
	setPing(1, math.MaxInt)
	if msg := d.linkEndpoints(""); msg.PingMS != 50 || msg.PingTimeoutMS != 600000 {
		t.Fatalf("out of range: %+v", msg)
	}
	// Half of it, or nonsense: none.
	setPing(30000, 0)
	if msg := d.linkEndpoints(""); msg.PingMS != 0 || msg.PingTimeoutMS != 0 {
		t.Fatalf("half a heartbeat: %+v", msg)
	}
}

// endpoints carries the hub's entry hubs as the hub handed them over: none said (an older hub) leaves them out, so
// Persona Link keeps its own; an empty list is said as one. Any change of them is something to tell the links again.
func TestLinkEndpointsCarryTheEntryHubs(t *testing.T) {
	d := newTestDevices(t)
	if b, _ := json.Marshal(d.linkEndpoints("")); strings.Contains(string(b), `"via"`) {
		t.Fatalf("a hub that says nothing of entry hubs: %s", b)
	}
	setVia := func(via *[]linkwire.Entry) string {
		d.mu.Lock()
		d.cfg.LinkVia = via
		d.mu.Unlock()
		return linkSays(d.config())
	}
	none := setVia(nil)
	empty := setVia(&[]linkwire.Entry{})
	if b, _ := json.Marshal(d.linkEndpoints("")); !strings.Contains(string(b), `"via":[]`) || empty == none {
		t.Fatalf("an empty list: %s", b)
	}
	one := setVia(&[]linkwire.Entry{{URL: "https://entry.example.com", FP: "pin"}})
	if b, _ := json.Marshal(d.linkEndpoints("")); !strings.Contains(string(b), `"via":[{"url":"https://entry.example.com","fp":"pin"}]`) || one == empty {
		t.Fatalf("one entry hub: %s", b)
	}
	if other := setVia(&[]linkwire.Entry{{URL: "https://entry.example.com"}}); other == one {
		t.Fatal("a new pin is not told to the links")
	}
}
