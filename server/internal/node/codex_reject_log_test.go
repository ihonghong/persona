package node

import (
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"
)

// A refused handshake leaves no connection open: before the fix each one stayed in the per-attempt client's idle
// pool, one per 5 s retry, until the computer ran out of local ports.
func TestDialCodexClosesRefusedHandshakes(t *testing.T) {
	for _, code := range []int{http.StatusUnauthorized, http.StatusForbidden} {
		var wg sync.WaitGroup
		srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(code) }))
		srv.Config.ConnState = func(_ net.Conn, s http.ConnState) {
			if s == http.StateNew {
				wg.Add(1)
			} else if s == http.StateClosed || s == http.StateHijacked {
				wg.Done()
			}
		}
		srv.Start()
		const n = 20
		for i := 0; i < n; i++ {
			if _, status, _, err := dialCodexEndpoint(t, "ws://"+srv.Listener.Addr().String()); err == nil || status != code {
				t.Fatalf("dial %d: status %d err %v, want %d and an error", i, status, err, code)
			}
		}
		done := make(chan struct{})
		go func() { wg.Wait(); close(done) }()
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			t.Fatalf("status %d: refused connections stayed open", code)
		}
		srv.Close()
	}
}

// A successful WebSocket survives the cleanup.
func TestDialCodexKeepsAcceptedSocket(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer c.CloseNow()
		typ, b, err := c.Read(r.Context())
		if err == nil {
			_ = c.Write(r.Context(), typ, b)
		}
	}))
	defer srv.Close()
	before := time.Now()
	socket, status, returned, err := dialCodexEndpoint(t, "ws://"+srv.Listener.Addr().String())
	if returned.Before(before) || returned.After(time.Now()) {
		t.Fatalf("returned %v outside the dial", returned)
	}
	if err != nil || status != 0 {
		t.Fatalf("dial: status %d err %v", status, err)
	}
	defer socket.CloseNow()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := socket.Write(ctx, websocket.MessageText, []byte("ping")); err != nil {
		t.Fatal(err)
	}
	if _, b, err := socket.Read(ctx); err != nil || string(b) != "ping" {
		t.Fatalf("echo %q %v", b, err)
	}
}

const testEP = "ws://127.0.0.1:1/"

func lastAt(t *testing.T, line string) string {
	t.Helper()
	i := strings.Index(line, "last_at=")
	if i < 0 {
		t.Fatalf("no last_at in %q", line)
	}
	return line[i+len("last_at="):]
}

func TestCodexRejectFirstAndDue(t *testing.T) {
	r := newCodexRegistry()
	t0 := time.Date(2026, 12, 14, 0, 0, 0, 0, time.UTC)
	lines := r.noteRejected(testEP, 401, t0)
	if len(lines) != 1 || !strings.Contains(lines[0], "status=401 attempts=1 ") || lastAt(t, lines[0]) != t0.Format(time.RFC3339Nano) {
		t.Fatalf("first: %q", lines)
	}
	// Refusals every 5 s, each returning 10 s after its dial started: lines only once 5 minutes have passed.
	var got []string
	var at time.Time
	for i := 1; i <= 62; i++ {
		at = t0.Add(time.Duration(i)*5*time.Second + 10*time.Second)
		got = append(got, r.noteRejected(testEP, 401, at)...)
		if len(got) > 0 {
			break
		}
	}
	if len(got) != 1 {
		t.Fatalf("due: %q", got)
	}
	if gap := at.Sub(t0); gap < codexRejectEvery || gap > codexRejectEvery+15*time.Second {
		t.Fatalf("gap %v", gap)
	}
	if lastAt(t, got[0]) != at.Format(time.RFC3339Nano) || !strings.Contains(got[0], "attempts=58 ") {
		t.Fatalf("due line %q at %v", got[0], at)
	}
}

func TestCodexRejectStatusChangeAndBoundary(t *testing.T) {
	r := newCodexRegistry()
	base := time.Date(2026, 12, 14, 0, 0, 0, 0, time.UTC)
	r.noteRejected(testEP, 401, base) // first line at t=0
	var at time.Time
	for s := 5; s <= 295; s += 5 { // pending 401s, newest at t=295
		at = base.Add(time.Duration(s) * time.Second)
		if l := r.noteRejected(testEP, 401, at); len(l) != 0 {
			t.Fatalf("early line at %v: %q", at, l)
		}
	}
	lines := r.noteRejected(testEP, 503, base.Add(300*time.Second))
	if len(lines) != 2 {
		t.Fatalf("status change: %q", lines)
	}
	if !strings.Contains(lines[0], "status=401 attempts=59 ") || lastAt(t, lines[0]) != at.Format(time.RFC3339Nano) {
		t.Fatalf("flush %q", lines[0])
	}
	if !strings.Contains(lines[1], "status=503 attempts=1 ") || lastAt(t, lines[1]) != base.Add(300*time.Second).Format(time.RFC3339Nano) {
		t.Fatalf("new status %q", lines[1])
	}
	// The 401 flush carries t=295, outside an interval (299, 899]: the evaluator gives it no credit there.
	if !(at.Before(base.Add(299 * time.Second))) {
		t.Fatalf("flush last_at %v inside (299,899]", at)
	}
}

func TestCodexRejectSubSecondLastAt(t *testing.T) {
	r := newCodexRegistry()
	at := time.Date(2026, 12, 14, 0, 10, 0, 100_000_000, time.UTC) // T+100ms
	l := r.noteRejected(testEP, 401, at)
	if lastAt(t, l[0]) != "2026-12-14T00:10:00.1Z" {
		t.Fatalf("last_at %q", lastAt(t, l[0]))
	}
}

func TestCodexRejectSuccessResets(t *testing.T) {
	r := newCodexRegistry()
	t0 := time.Date(2026, 12, 14, 0, 0, 0, 0, time.UTC)
	r.noteRejected(testEP, 401, t0)
	r.noteRejected(testEP, 401, t0.Add(5*time.Second))
	r.noteReached(testEP)
	l := r.noteRejected(testEP, 401, t0.Add(10*time.Second))
	if len(l) != 1 || !strings.Contains(l[0], "attempts=1 ") {
		t.Fatalf("after success: %q", l)
	}
}

// dialCodexEndpoint dials as codexRemote.run does: validateCodexEndpoint's target and client, then dialCodex.
func dialCodexEndpoint(t *testing.T, endpoint string) (*websocket.Conn, int, time.Time, error) {
	t.Helper()
	target, client, err := validateCodexEndpoint(endpoint)
	if err != nil {
		t.Fatalf("endpoint %s: %v", endpoint, err)
	}
	return dialCodex(context.Background(), target, client)
}
