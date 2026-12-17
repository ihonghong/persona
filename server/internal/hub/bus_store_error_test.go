package hub

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/bus"
	"github.com/nwverse/persona/server/internal/db"
)

// flakyIdents is memIdents whose lookups fail while down is set (Postgres restarting).
type flakyIdents struct {
	memIdents
	down atomic.Bool
}

func (f *flakyIdents) BusIdentityByHash(ctx context.Context, hash string) (*db.BusIdentity, error) {
	if f.down.Load() {
		return nil, errors.New("connection refused")
	}
	return f.memIdents.BusIdentityByHash(ctx, hash)
}

// Transient lookup failures retry. Only explicit revocation stops the manager.
func TestBusStoreErrorIsNotARevokedToken(t *testing.T) {
	h := newTestHub(t)
	idents := &flakyIdents{}
	h.bus.idents = idents
	mux := http.NewServeMux()
	h.busRoutes(mux)
	srv := httptest.NewServer(mux)
	defer srv.Close()
	tok := busToken(t, h, "m-abc123", "工作")
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	idents.down.Store(true)
	req, _ := http.NewRequest("GET", srv.URL+bus.Path, nil)
	req.Header = http.Header{"Authorization": {"Bearer " + tok}, "X-Persona-Client-Protocol": {"2"}, "X-Persona-Min-Hub-Protocol": {"1"}}
	resp, err := http.DefaultClient.Do(req)
	requireNoError(t, err)
	var body struct{ Code string }
	_ = json.NewDecoder(resp.Body).Decode(&body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusServiceUnavailable || body.Code != bus.CodeStoreUnavailable {
		t.Fatalf("store down: %d %q", resp.StatusCode, body.Code)
	}
	if _, err := bus.Dial(ctx, srv.URL, tok, nil); err == nil || errors.Is(err, bus.ErrRejected) {
		t.Fatalf("a dial while the store is down: %v", err)
	}

	c := &bus.Client{Hub: srv.URL, Token: tok, HelloMethod: busHello, StopWhenRevoked: true,
		HelloParams: func() any { return map[string]any{"id": "m-abc123"} },
		Backoff:     10 * time.Millisecond, MaxBackoff: 50 * time.Millisecond}
	ran := make(chan error, 1)
	go func() { ran <- c.Run(ctx) }()
	time.Sleep(300 * time.Millisecond) // several refused dials
	select {
	case err := <-ran:
		t.Fatalf("the client stopped while the store was down: %v", err)
	default:
	}
	idents.down.Store(false)
	requireNoError(t, c.Wait(ctx))

	// Revoked: hung up with 4002, then 401 token_revoked: the client stops.
	requireNoError(t, resultError(h.revokeBusToken(ctx, "m-abc123")))
	select {
	case err := <-ran:
		requireThat(t, errors.Is(err, bus.ErrRevoked), "Run after the revoke: %v", err)
	case <-time.After(10 * time.Second):
		t.Fatal("the client went on after its token was revoked")
	}
	wantDialError(t, ctx, srv.URL, tok, bus.ErrRevoked)
	if _, err := bus.Dial(ctx, srv.URL, "not-a-bus-token", nil); !errors.Is(err, bus.ErrRejected) || errors.Is(err, bus.ErrRevoked) {
		t.Fatalf("another shape of token: %v", err)
	}
}

// A store outage charges no authentication failures and bounds lookups and logging.
func TestBusStoreErrorIsThrottled(t *testing.T) {
	h := newTestHub(t)
	idents := &countingIdents{}
	idents.down.Store(true)
	h.bus.idents = idents
	h.cfg.Security.AuthFailures = 3
	var lines atomic.Int32
	h.logger = log.New(writerFunc(func(p []byte) (int, error) {
		if strings.Contains(string(p), "connection refused") { // flakyIdents' error
			lines.Add(1)
		}
		return len(p), nil
	}), "", 0)
	mux := http.NewServeMux()
	h.busRoutes(mux)
	for i := range 20 { // two managers, ten dials each, from one address
		w := securityRequest(mux, "GET", bus.Path, "jb_000"+string(rune('a'+i%2)), "", "198.51.100.1:1", true)
		if w.Code != http.StatusServiceUnavailable {
			t.Fatalf("dial %d: %d %s", i, w.Code, w.Body.String())
		}
	}
	requireEqual(t, idents.lookups.Load(), 1, "identity store lookups")
	requireEqual(t, lines.Load(), 1, "store-outage log lines")
	r := httptest.NewRequest("GET", bus.Path, nil)
	r.RemoteAddr = "198.51.100.1:1"
	if retry := h.devtok.failures.retry(authSourceKey(r), time.Now(), h.cfg.Security); retry > 0 {
		t.Fatalf("the address is locked out of the apps' API for %s", retry)
	}
}

// countingIdents is flakyIdents counting its lookups.
type countingIdents struct {
	flakyIdents
	lookups atomic.Int32
}

func (c *countingIdents) BusIdentityByHash(ctx context.Context, hash string) (*db.BusIdentity, error) {
	c.lookups.Add(1)
	return c.flakyIdents.BusIdentityByHash(ctx, hash)
}

type writerFunc func([]byte) (int, error)

func (f writerFunc) Write(p []byte) (int, error) { return f(p) }

// slowIdents is memIdents whose lookups take a moment and give up when their context ends, as pgx does.
type slowIdents struct {
	memIdents
	cancelled atomic.Int32
}

func (s *slowIdents) BusIdentityByHash(ctx context.Context, hash string) (*db.BusIdentity, error) {
	select {
	case <-time.After(150 * time.Millisecond):
		return s.memIdents.BusIdentityByHash(ctx, hash)
	case <-ctx.Done():
		s.cancelled.Add(1)
		return nil, ctx.Err()
	}
}

// A disconnected caller must not cancel or poison the shared lookup.
func TestBusHangUpMidLookupIsNotAStoreError(t *testing.T) {
	h := newTestHub(t)
	idents := &slowIdents{}
	h.bus.idents = idents
	mux := http.NewServeMux()
	h.busRoutes(mux)
	srv := httptest.NewServer(mux)
	defer srv.Close()
	tok := busToken(t, h, "m-abc123", "工作")
	addr := strings.TrimPrefix(srv.URL, "http://")
	for range 5 {
		conn, err := net.Dial("tcp", addr)
		requireNoError(t, err)
		_, _ = conn.Write([]byte("GET " + bus.Path + " HTTP/1.1\r\nHost: " + addr + "\r\nUpgrade: websocket\r\nConnection: Upgrade\r\n" +
			"Sec-WebSocket-Version: 13\r\nSec-WebSocket-Key: dGhlIHNhbXBsZSBub25jZQ==\r\nAuthorization: Bearer " + tok + "\r\n\r\n"))
		time.Sleep(20 * time.Millisecond) // the lookup has begun
		_ = conn.(*net.TCPConn).SetLinger(0)
		_ = conn.Close()
	}
	time.Sleep(300 * time.Millisecond) // every lookup ran to its end
	requireEqual(t, idents.cancelled.Load(), 0, "canceled identity lookups")
	requireThat(t, h.bus.storeDown.Load() == 0, "a hang-up set the store-down answer")
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	ws, err := bus.Dial(ctx, srv.URL, tok, nil)
	requireThat(t, err == nil, "a manager's dial right after: %v", err)
	_ = ws.CloseNow()
}
