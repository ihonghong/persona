package hub

import (
	"context"
	"crypto/tls"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"
)

// A member hub whose center runs another build (#28863): the member counts only the failures the center says are
// failed credentials, a valid token is served even from a source that tripped the limit, the web app's socket
// works against a center older than its sign-in subprotocol, and /healthz says how the hub is.

// subprotocolAuth is what the web app offers on /api/v1/ws (web/src/lib/ws-auth.ts): the token only there.
func subprotocolAuth(tok string) []string {
	return []string{wsAuthSubprotocol, wsAuthTokenPrefix + base64.RawURLEncoding.EncodeToString([]byte(tok))}
}

// olderCenter answers like a center built before #27877: it reads a token from the Authorization header or ?token=
// only, has no url-sign route, names no subprotocol when it takes a socket, and gives no verdict when it refuses.
func olderCenter(valid string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		tok := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
		if tok == "" {
			tok = r.URL.Query().Get("token")
		}
		if tok != valid {
			writeErrCode(w, http.StatusUnauthorized, "", errors.New("invalid token"))
			return
		}
		switch r.URL.Path {
		case "/api/v1/ws":
			c, err := websocket.Accept(w, r, &websocket.AcceptOptions{InsecureSkipVerify: true})
			if err != nil {
				return
			}
			defer c.CloseNow()
			_ = wsjson.Write(r.Context(), c, map[string]any{"type": "hello", "features": []string{}})
			_ = c.Close(websocket.StatusNormalClosure, "")
		case "/api/v1/machines":
			writeJSON(w, map[string]any{"machines": []any{}})
		default:
			http.NotFound(w, r)
		}
	})
}

// publicFront serves mh's routes as if every connection came from addr on the internet over TLS, so a real
// WebSocket can be dialed through a member as a public client.
func publicFront(t *testing.T, mh *testHub, addr string) string {
	t.Helper()
	front := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r.RemoteAddr = addr
		r.TLS = &tls.ConnectionState{HandshakeComplete: true}
		mh.srv.Config.Handler.ServeHTTP(w, r)
	}))
	t.Cleanup(front.Close)
	return "ws" + strings.TrimPrefix(front.URL, "http")
}

// dialWS opens /api/v1/ws as the web app does and reads the hello: the subprotocol the hub named, and the HTTP
// status when the handshake was refused.
func dialWS(t *testing.T, base string, protocols []string) (string, int) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	c, resp, err := websocket.Dial(ctx, base+"/api/v1/ws", &websocket.DialOptions{Subprotocols: protocols, HTTPHeader: http.Header{"X-Persona-Client-Protocol": {"2"}, "X-Persona-Min-Hub-Protocol": {"1"}}})
	if err != nil {
		if resp == nil {
			t.Fatalf("dial: %v", err)
		}
		return "", resp.StatusCode
	}
	defer c.CloseNow()
	if v := resp.Header.Get(hdrPeerAuth); v != "" {
		t.Fatalf("the center's verdict reached the client in the 101: %q", v)
	}
	var hello map[string]any
	if err := wsjson.Read(ctx, c, &hello); err != nil || hello["type"] != "hello" {
		t.Fatalf("no hello: %v %v", hello, err)
	}
	return c.Subprotocol(), http.StatusSwitchingProtocols
}

// publicRequest sends a request from addr over TLS, with no Authorization header at all when token is empty.
func publicRequest(handler http.Handler, method, target, token, body, addr string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, target, strings.NewReader(body))
	r.RemoteAddr, r.TLS = addr, &tls.ConnectionState{HandshakeComplete: true}
	if token != "" {
		r.Header = http.Header{"Authorization": {"Bearer " + token}, "X-Persona-Client-Protocol": {"2"}, "X-Persona-Min-Hub-Protocol": {"1"}}
	}
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, r)
	return w
}

func sourceFailures(h *Hub, key string) int {
	h.devtok.failures.mu.Lock()
	defer h.devtok.failures.mu.Unlock()
	return h.devtok.failures.buckets[key].failures
}

func TestCenterSaysWhenItRefusedACredential(t *testing.T) {
	center := startTestHub(t, hubB, "Office", nil, nil)
	valid, _ := center.deviceToken(t, roleFull)
	forwarded := func(target, token string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(http.MethodGet, target, nil)
		r.Header.Set(hdrPeerTTL, "3")
		r.Header.Set(hdrPeerSource, "public 198.51.100.31 tls")
		if token != "" {
			r.Header.Set("Authorization", "Bearer "+token)
			r.Header.Set("X-Persona-Client-Protocol", "2")
			r.Header.Set("X-Persona-Min-Hub-Protocol", "1")
		}
		w := httptest.NewRecorder()
		center.h.servePeerHTTP(w, r)
		return w
	}
	for _, tc := range []struct {
		name, target, token string
		status              int
		refused             bool
	}{
		{"unknown token", "/api/v1/machines", "jd_" + randomHex(24), http.StatusUnauthorized, true},
		{"signature that does not verify", "/api/v1/machines?sig=v1.e30.AAAA", "", http.StatusUnauthorized, true},
		// What the center did not see is not a guess: a credential in a form it cannot read looks the same.
		{"no credential", "/api/v1/machines", "", http.StatusUnauthorized, false},
		{"valid token", "/api/v1/machines", valid, http.StatusOK, false},
	} {
		w := forwarded(tc.target, tc.token)
		verdict := w.Header().Get(hdrPeerAuth)
		if w.Code != tc.status || (verdict == peerAuthRefused) != tc.refused {
			t.Fatalf("%s: %d, verdict %q; want %d, refused %t", tc.name, w.Code, verdict, tc.status, tc.refused)
		}
		if _, ok := decodePeerAuth(peerAuthRefused); ok {
			t.Fatal("a refusal decodes as a principal")
		}
	}
	if n := sourceFailures(center.h, "198.51.100.31"); n != 0 {
		t.Fatalf("the center counted %d forwarded failures; the member counts them", n)
	}
}

// The incident: a member as new as its web app, a center that answers like an older build. Nothing it refuses for
// lack of a feature is counted, the socket opens, and the phone's valid token keeps working.
func TestMemberWithOlderCenterLocksNobodyOut(t *testing.T) {
	center := startTestHub(t, hubB, "Office", nil, nil)
	member := startTestHub(t, hubA, "Cloud", nil, nil)
	joinAtCenter(t, member, center, hubB)
	member.waitReachable(t, hubB)
	valid := "jd_" + randomHex(24)
	center.h.mesh.centerAPI.Store(olderCenter(valid))

	const addr, key = "198.51.100.40:4242", "198.51.100.40"
	front := publicFront(t, member, addr)
	limit := member.h.cfg.Security.failures()
	for i := range limit + 5 {
		proto, status := dialWS(t, front, subprotocolAuth(valid))
		if status != http.StatusSwitchingProtocols || proto != wsAuthSubprotocol {
			t.Fatalf("socket %d: status %d, subprotocol %q", i, status, proto)
		}
	}
	// The older center has no url-sign: 404, and the web app falls back (web/src/lib/url-sign.ts).
	requireCode(t, publicRequest(member.srv.Config.Handler, http.MethodPost, "/api/v1/auth/url-sign", valid, `{"urls":[]}`, addr), http.StatusNotFound, "")
	// Its 401 carries no verdict, so a member cannot tell a wrong token from one it did not read: none is counted.
	for range limit + 5 {
		requireCode(t, publicRequest(member.srv.Config.Handler, http.MethodGet, "/api/v1/machines", "jd_"+randomHex(24), "", addr), http.StatusUnauthorized, "")
	}
	requireCode(t, publicRequest(member.srv.Config.Handler, http.MethodGet, "/api/v1/machines", valid, "", addr), http.StatusOK, "")
	if n := sourceFailures(member.h, key); n != 0 {
		t.Fatalf("the member counted %d failures the older center never called failed credentials", n)
	}
}

func TestMemberCountsOnlyTheCentersRefusals(t *testing.T) {
	center := startTestHub(t, hubB, "Office", nil, nil)
	member := startTestHub(t, hubA, "Cloud", nil, nil)
	joinAtCenter(t, member, center, hubB)
	member.waitReachable(t, hubB)
	valid, _ := center.deviceToken(t, roleFull)
	handler := member.srv.Config.Handler
	limit := member.h.cfg.Security.failures()

	// Requests without a credential are refused but guess nothing.
	const quiet = "198.51.100.41:1"
	for range limit + 3 {
		requireCode(t, publicRequest(handler, http.MethodGet, "/api/v1/machines", "", "", quiet), http.StatusUnauthorized, "")
	}
	if n := sourceFailures(member.h, "198.51.100.41"); n != 0 {
		t.Fatalf("%d requests without a credential counted as failures", n)
	}

	// Wrong tokens the center refused count, up to the block.
	const guesser, key = "198.51.100.42:1", "198.51.100.42"
	for range limit {
		requireCode(t, publicRequest(handler, http.MethodGet, "/api/v1/machines", "jd_"+randomHex(24), "", guesser), http.StatusUnauthorized, "")
	}
	if n := sourceFailures(member.h, key); n != limit || sourceFailures(center.h, key) != 0 {
		t.Fatalf("member counted %d, center %d; want %d and 0", n, sourceFailures(center.h, key), limit)
	}
	// Blocked: a refused token is answered 429 in the center's stead, and nothing without a credential reaches it...
	w := publicRequest(handler, http.MethodGet, "/api/v1/machines", "jd_"+randomHex(24), "", guesser)
	requireCode(t, w, http.StatusTooManyRequests, "rate_limited")
	if w.Header().Get("Retry-After") == "" || w.Header().Get(hdrPeerAuth) != "" {
		t.Fatalf("429 headers: %v", w.Header())
	}
	requireCode(t, publicRequest(handler, http.MethodGet, "/api/v1/machines", "", "", guesser), http.StatusTooManyRequests, "rate_limited")
	// ...but the owner's valid token from the same address is served, over HTTP and on the socket.
	requireCode(t, publicRequest(handler, http.MethodGet, "/api/v1/machines", valid, "", guesser), http.StatusOK, "")
	front := publicFront(t, member, guesser)
	if proto, status := dialWS(t, front, subprotocolAuth(valid)); status != http.StatusSwitchingProtocols || proto != wsAuthSubprotocol {
		t.Fatalf("valid socket from a blocked source: status %d, subprotocol %q", status, proto)
	}
	// A wrong token on the socket from another source is the center's refusal too.
	other := publicFront(t, member, "198.51.100.43:1")
	if _, status := dialWS(t, other, subprotocolAuth("jd_"+randomHex(24))); status != http.StatusUnauthorized {
		t.Fatalf("wrong socket token: %d", status)
	}
	if n := sourceFailures(member.h, "198.51.100.43"); n != 1 {
		t.Fatalf("wrong socket token counted %d times", n)
	}
}

// A refusal kept for a voice fallback that did not happen still reaches memberForward's codeWriter, which strips it.
func TestReplayKeepsTheRefusalForTheMember(t *testing.T) {
	rec := httptest.NewRecorder()
	refusals := 0
	cw := &codeWriter{ResponseWriter: rec, onRefused: func() bool { refusals++; return false }}
	writeReplay(cw, http.StatusUnauthorized, http.Header{hdrPeerAuth: {peerAuthRefused}, "Content-Type": {"application/json"}}, []byte(`{}`))
	if refusals != 1 || rec.Header().Get(hdrPeerAuth) != "" || rec.Code != http.StatusUnauthorized {
		t.Fatalf("refusals %d, header %q, status %d", refusals, rec.Header().Get(hdrPeerAuth), rec.Code)
	}
	rec = httptest.NewRecorder()
	writeReplay(rec, http.StatusOK, http.Header{hdrPeerAuth: {encodePeerAuth(principal{Role: roleFull, ID: "dev_1"})}}, nil)
	if rec.Header().Get(hdrPeerAuth) != "" {
		t.Fatal("a principal verdict reached the client")
	}
}

func TestHealthzIsTheHubsReadiness(t *testing.T) {
	center := startTestHub(t, hubB, "Office", nil, nil)
	member := startTestHub(t, hubA, "Cloud", nil, nil)
	joinAtCenter(t, member, center, hubB)
	member.waitReachable(t, hubB)
	readiness := func(mh *testHub) (int, map[string]any) {
		status, body := mh.do(t, http.MethodGet, "/healthz", "", "")
		var out map[string]any
		if err := json.Unmarshal(body, &out); err != nil {
			t.Fatalf("/healthz on %s is not the hub's answer (%d): %.80s", mh.h.cfg.Name, status, body)
		}
		return status, out
	}
	for _, mh := range []*testHub{center, member} {
		if status, out := readiness(mh); status != http.StatusOK || out["ready"] != true {
			t.Fatalf("%s: %d %v", mh.h.cfg.Name, status, out)
		}
	}
	center.stop()
	eventually(t, 20*time.Second, "the member's /healthz says it cannot reach the center", func() bool {
		status, out := readiness(member)
		return status == http.StatusServiceUnavailable && out["reason"] == "center_unreachable"
	})

	h := newTestHub(t)
	h.healthMon.probeHubPG = func(context.Context) (bool, string) { return false, "connection refused" }
	w := httptest.NewRecorder()
	r := httptest.NewRequest(http.MethodGet, "/healthz", nil)
	r.RemoteAddr = "198.51.100.44:1"
	h.healthz(w, r)
	var out map[string]any
	_ = json.Unmarshal(w.Body.Bytes(), &out)
	if w.Code != http.StatusServiceUnavailable || out["ready"] != false || out["stage"] != nil {
		t.Fatalf("database down: %d %v", w.Code, out)
	}
}
