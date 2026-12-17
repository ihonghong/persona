package hub

import (
	"crypto/tls"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// A source a member has blocked (#28863): what it may still have the center check, and what stops at the member.

func memberAndCenter(t *testing.T) (center, member *testHub) {
	t.Helper()
	center = startTestHub(t, hubB, "Office", nil, nil)
	member = startTestHub(t, hubA, "Cloud", nil, nil)
	joinAtCenter(t, member, center, hubB)
	member.waitReachable(t, hubB)
	return center, member
}

// centerHits counts the requests that reach the center's API over the mesh link.
func centerHits(center *testHub) *atomic.Int64 {
	var hits atomic.Int64
	inner := center.h.mesh.centerAPI.Load().(http.Handler)
	center.h.mesh.centerAPI.Store(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		inner.ServeHTTP(w, r)
	}))
	return &hits
}

// publicRequestWith is publicRequest with headers of its own and no Authorization of the test's.
func publicRequestWith(handler http.Handler, target, addr string, hdr http.Header) *httptest.ResponseRecorder {
	r := httptest.NewRequest(http.MethodGet, target, nil)
	r.RemoteAddr, r.TLS = addr, &tls.ConnectionState{HandshakeComplete: true}
	for k, v := range hdr {
		r.Header[k] = v
	}
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, r)
	return w
}

// blockSource has the center refuse wrong tokens from addr until the member blocks it.
func blockSource(t *testing.T, member *testHub, addr string) {
	t.Helper()
	for range member.h.cfg.Security.failures() {
		requireCode(t, publicRequest(member.srv.Config.Handler, http.MethodGet, "/api/v1/machines", "jd_"+randomHex(24), "", addr), http.StatusUnauthorized, "")
	}
	requireCode(t, publicRequest(member.srv.Config.Handler, http.MethodGet, "/api/v1/machines", "", "", addr), http.StatusTooManyRequests, "rate_limited")
}

// A client that names Authorization hop-by-hop (Connection: Authorization) would have the proxy drop it on the way, so
// the center would see no credential: the owner's would be refused, and a blocked source's would pass the member.
func TestAConnectionHeaderCannotDropTheCredential(t *testing.T) {
	center, member := memberAndCenter(t)
	valid, _ := center.deviceToken(t, roleFull)
	handler := member.srv.Config.Handler
	hopByHop := func(tok string) http.Header {
		return http.Header{"Authorization": {"Bearer " + tok}, "X-Persona-Client-Protocol": {"2"}, "X-Persona-Min-Hub-Protocol": {"1"}, "Connection": {"Keep-Alive, Authorization"}}
	}
	requireCode(t, publicRequestWith(handler, "/api/v1/machines", "198.51.100.60:1", hopByHop(valid)), http.StatusOK, "")
	const blocked = "198.51.100.61:1"
	blockSource(t, member, blocked)
	requireCode(t, publicRequestWith(handler, "/api/v1/machines", blocked, hopByHop("jd_"+randomHex(24))), http.StatusTooManyRequests, "rate_limited")

	hd := http.Header{"Connection": {"Upgrade, Sec-WebSocket-Protocol", "authorization, " + http.CanonicalHeaderKey("x-persona-manager-proof") + ", Keep-Alive"}}
	keepCredentials(hd)
	if got := strings.Join(hd.Values("Connection"), ", "); got != "Upgrade, Keep-Alive" {
		t.Fatalf("Connection after keepCredentials: %q", got)
	}
}

// What has no credential's shape (an empty or one-letter value, a bare ?sig, a header value with control bytes) is
// answered at the member for a blocked source: the center is not asked.
func TestABlockedSourcesJunkStopsAtTheMember(t *testing.T) {
	center, member := memberAndCenter(t)
	hits := centerHits(center)
	const blocked = "198.51.100.62:1"
	blockSource(t, member, blocked)
	before := hits.Load()
	for _, tc := range []struct {
		target string
		hdr    http.Header
	}{
		{"/api/v1/machines", http.Header{"Authorization": {"x"}}},
		{"/api/v1/machines", http.Header{"Authorization": {"Bearer a"}}},
		{"/api/v1/machines?sig", nil},
		{"/api/v1/machines?sig=", nil},
		{"/api/v1/machines?sig=v1..", nil},
		{"/api/v1/machines?token=a", nil},
	} {
		requireCode(t, publicRequestWith(member.srv.Config.Handler, tc.target, blocked, tc.hdr), http.StatusTooManyRequests, "rate_limited")
	}
	if n := hits.Load() - before; n != 0 {
		t.Fatalf("%d junk credentials from a blocked source reached the center", n)
	}
	// From a source that is not blocked, a subprotocol token with control bytes is the center's to refuse: 401, not a
	// 502 from a header the member could not send.
	front := publicFront(t, member, "198.51.100.65:1")
	if _, status := dialWS(t, front, subprotocolAuth("jd_"+randomHex(24)+"\r\nX-Injected: yes")); status != http.StatusUnauthorized {
		t.Fatalf("a subprotocol token with control bytes: %d", status)
	}
}

// A blocked source has the center check a few credentials it has not seen accepted, then none for a while; the ones
// the center accepted through this member go on as often as they come, over HTTP and on the socket.
func TestABlockedSourceReachesTheCenterOnlyAFewTimes(t *testing.T) {
	center, member := memberAndCenter(t)
	handler := member.srv.Config.Handler
	owner, _ := center.deviceToken(t, roleFull)
	second, _ := center.deviceToken(t, roleFull)
	const blocked = "198.51.100.63:1"
	requireCode(t, publicRequest(handler, http.MethodGet, "/api/v1/machines", owner, "", blocked), http.StatusOK, "")
	blockSource(t, member, blocked)
	hits := centerHits(center)
	// A valid token not seen here yet is one of the few checks, and accepted from then on.
	requireCode(t, publicRequest(handler, http.MethodGet, "/api/v1/machines", second, "", blocked), http.StatusOK, "")
	limit := blockedCheckLimits(member.h.cfg.Security).failures()
	for i := range 40 {
		w := publicRequest(handler, http.MethodGet, "/api/v1/machines", "jd_"+randomHex(24), "", blocked)
		requireCode(t, w, http.StatusTooManyRequests, "rate_limited")
		if i == 0 && w.Header().Get("Retry-After") == "" {
			t.Fatal("no Retry-After")
		}
	}
	if n := hits.Load(); n > int64(limit) {
		t.Fatalf("a blocked source had the center check %d credentials, more than %d", n, limit)
	}
	for _, tok := range []string{owner, second} {
		requireCode(t, publicRequest(handler, http.MethodGet, "/api/v1/machines", tok, "", blocked), http.StatusOK, "")
	}
	if proto, status := dialWS(t, publicFront(t, member, blocked), subprotocolAuth(owner)); status != http.StatusSwitchingProtocols || proto != wsAuthSubprotocol {
		t.Fatalf("the owner's socket from a blocked source: %d %q", status, proto)
	}
}

// The owner's first contact after the block is the web app's socket: the center's verdict on the 101 alone has the
// member take the token for accepted (finishUpgrade), so it goes on past the few checks a blocked source gets, over
// HTTP and on the socket.
func TestAnUpgradeAloneVouchesForTheCredential(t *testing.T) {
	center, member := memberAndCenter(t)
	handler := member.srv.Config.Handler
	owner, _ := center.deviceToken(t, roleFull)
	const blocked = "198.51.100.67:1"
	blockSource(t, member, blocked)
	front := publicFront(t, member, blocked)
	if proto, status := dialWS(t, front, subprotocolAuth(owner)); status != http.StatusSwitchingProtocols || proto != wsAuthSubprotocol {
		t.Fatalf("the owner's first socket from a blocked source: %d %q", status, proto)
	}
	if !member.h.devtok.vouched.has(owner, time.Now()) {
		t.Fatal("the center accepted the socket's token, but the member did not take it for accepted")
	}
	for range 2 * blockedCheckLimits(member.h.cfg.Security).failures() {
		requireCode(t, publicRequest(handler, http.MethodGet, "/api/v1/machines", "jd_"+randomHex(24), "", blocked), http.StatusTooManyRequests, "rate_limited")
	}
	requireCode(t, publicRequest(handler, http.MethodGet, "/api/v1/machines", owner, "", blocked), http.StatusOK, "")
	if proto, status := dialWS(t, front, subprotocolAuth(owner)); status != http.StatusSwitchingProtocols || proto != wsAuthSubprotocol {
		t.Fatalf("the owner's socket after the checks ran out: %d %q", status, proto)
	}
}

// A center refuses an extension's token without its manager's proof with 403 extension_token_local_only and says
// so (peerAuthRefused): the member counts it, in the extensions' bucket, and answers 429 once the source is blocked.
func TestMemberCountsARefusedExtensionProof(t *testing.T) {
	center, member := memberAndCenter(t)
	center.h.mesh.centerAPI.Store(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.Header.Get("Authorization"), "Bearer "+extTokenPrefix) {
			notePeerAuthRefused(r.Context()) // what the center's auth layer does (http.go authFailure)
			writeErrCode(w, http.StatusForbidden, "extension_token_local_only", errors.New("invalid token"))
			return
		}
		writeJSON(w, map[string]any{"machines": []any{}})
	}))
	const addr, key = "198.51.100.64:1", "198.51.100.64"
	ext := extTokenPrefix + randomToken()
	handler := member.srv.Config.Handler
	for range member.h.cfg.Security.failures() {
		requireCode(t, publicRequest(handler, http.MethodGet, "/api/v1/machines", ext, "", addr), http.StatusForbidden, "extension_token_local_only")
	}
	member.h.devtok.extFailures.mu.Lock()
	extCount := member.h.devtok.extFailures.buckets[key].failures
	member.h.devtok.extFailures.mu.Unlock()
	if extCount != member.h.cfg.Security.failures() || sourceFailures(member.h, key) != 0 {
		t.Fatalf("extension failures %d, device failures %d", extCount, sourceFailures(member.h, key))
	}
	requireCode(t, publicRequest(handler, http.MethodGet, "/api/v1/machines", ext, "", addr), http.StatusTooManyRequests, "rate_limited")
	// The extensions' failures do not lock out the address's other requests (http.go auth keeps them apart too).
	requireCode(t, publicRequest(handler, http.MethodGet, "/api/v1/machines", "", "", addr), http.StatusOK, "")
}

// The center's side of it, with a real extension token and no proof.
func TestCenterSaysWhenItRefusedAProof(t *testing.T) {
	f := newProofTestHub(t)
	r := httptest.NewRequest(http.MethodGet, "/api/v1/machines", nil)
	r.Header.Set(hdrPeerTTL, "3")
	r.Header.Set(hdrPeerSource, "public 198.51.100.66 tls")
	r.Header.Set("Authorization", "Bearer "+f.bTok)
	w := httptest.NewRecorder()
	f.h.servePeerHTTP(w, r)
	requireCode(t, w, http.StatusForbidden, "extension_token_local_only")
	if v := w.Header().Get(hdrPeerAuth); v != peerAuthRefused {
		t.Fatalf("verdict %q", v)
	}
}

// An informational answer (103 Early Hints) before the final one does not hide the final one's verdict.
func TestCodeWriterLooksPastInformationalAnswers(t *testing.T) {
	rec := httptest.NewRecorder()
	refusals := 0
	cw := &codeWriter{ResponseWriter: rec, onRefused: func() bool { refusals++; return false }}
	cw.WriteHeader(http.StatusEarlyHints)
	cw.Header().Set(hdrPeerAuth, peerAuthRefused)
	cw.WriteHeader(http.StatusUnauthorized)
	if refusals != 1 || cw.code != http.StatusUnauthorized {
		t.Fatalf("refusals %d, code %d", refusals, cw.code)
	}
}
