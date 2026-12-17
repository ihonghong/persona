package hub

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/extwire"
)

func TestHubExtensionLoopbackCallbackSecurityAndCSP(t *testing.T) {
	h := newTestHub(t)
	var gotParams extwire.LoopbackAuthCallbackParams
	var nextOutcome extwire.LoopbackAuthOutcome
	extTokensOf(t, h).on(extwire.HubExtensionAuthLoopbackCallback, func(raw json.RawMessage) (any, error) {
		if err := json.Unmarshal(raw, &gotParams); err != nil {
			return nil, err
		}
		return extwire.LoopbackAuthCallbackResult{Outcome: nextOutcome}, nil
	})
	routes := h.routes()
	validToken := strings.Repeat("AbCdEf0123_-", 4)

	checkStaticCSP := func(t *testing.T, rec *httptest.ResponseRecorder, forbidden ...string) {
		t.Helper()
		if got := rec.Header().Get("Content-Security-Policy"); got != "default-src 'none'" {
			t.Fatalf("CSP = %q, want default-src 'none'", got)
		}
		if got := rec.Header().Get("X-Content-Type-Options"); got != "nosniff" {
			t.Fatalf("X-Content-Type-Options = %q", got)
		}
		if got := rec.Header().Get("X-Frame-Options"); got != "DENY" {
			t.Fatalf("X-Frame-Options = %q", got)
		}
		if got := rec.Header().Get("Cache-Control"); got != "no-store" {
			t.Fatalf("Cache-Control = %q", got)
		}
		body := rec.Body.String()
		for _, needle := range forbidden {
			if needle != "" && strings.Contains(body, needle) {
				t.Fatalf("HTML response reflected untrusted input %q: %s", needle, body)
			}
		}
	}

	// 1. Valid loopback IPv4, localhost, and IPv6 callbacks succeed with zero reflection.
	for _, tc := range []struct {
		name   string
		remote string
		host   string
	}{
		{"ipv4", "127.0.0.1:51234", "127.0.0.1:7777"},
		{"localhost", "127.0.0.1:51235", "localhost:7777"},
		{"ipv6", "[::1]:51236", "[::1]:7777"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			nextOutcome = extwire.LoopbackOutcomeCompleted
			req := httptest.NewRequest(http.MethodGet,
				extwire.LoopbackCallbackPrefix+validToken+"?code=%3Cscript%3Ealert(1)%3C/script%3E&state=state-123&error=", nil)
			req.RemoteAddr = tc.remote
			req.Host = tc.host
			rec := httptest.NewRecorder()
			routes.ServeHTTP(rec, req)
			if rec.Code != http.StatusOK {
				t.Fatalf("status = %d, want 200 (body=%s)", rec.Code, rec.Body.String())
			}
			if gotParams.Token != validToken || gotParams.Code != "<script>alert(1)</script>" || string(gotParams.State) != "state-123" {
				t.Fatalf("dispatched params = %+v", gotParams)
			}
			checkStaticCSP(t, rec, "<script>", "alert(1)", "state-123", validToken)
		})
	}

	// 2. Error/mismatch/expired outcomes never reflect query inputs.
	for _, tc := range []struct {
		outcome extwire.LoopbackAuthOutcome
		status  int
	}{
		{extwire.LoopbackOutcomeOAuthError, http.StatusBadRequest},
		{extwire.LoopbackOutcomeStateMismatch, http.StatusBadRequest},
		{extwire.LoopbackOutcomeInvalidOrExpired, http.StatusGone},
		{extwire.LoopbackOutcomeFailed, http.StatusBadGateway},
	} {
		nextOutcome = tc.outcome
		req := httptest.NewRequest(http.MethodGet,
			extwire.LoopbackCallbackPrefix+validToken+"?error=%3Cimg+src%3Dx+onerror%3Dalert(1)%3E&state=bad-state-xss", nil)
		req.RemoteAddr = "127.0.0.1:51237"
		req.Host = "127.0.0.1:7777"
		rec := httptest.NewRecorder()
		routes.ServeHTTP(rec, req)
		if rec.Code != tc.status {
			t.Fatalf("outcome %s: status = %d, want %d", tc.outcome, rec.Code, tc.status)
		}
		checkStaticCSP(t, rec, "<img", "onerror", "bad-state-xss", validToken)
	}

	// 3. Non-loopback RemoteAddr (LAN or public) is rejected with 403.
	lanRemote := net.JoinHostPort(netip.AddrFrom4([4]byte{192, 168, 1, 50}).String(), "4321")
	for _, remote := range []string{lanRemote, "203.0.113.10:4321"} {
		req := httptest.NewRequest(http.MethodGet, extwire.LoopbackCallbackPrefix+validToken+"?code=x&state=y", nil)
		req.RemoteAddr = remote
		req.Host = "127.0.0.1:7777"
		rec := httptest.NewRecorder()
		routes.ServeHTTP(rec, req)
		if rec.Code != http.StatusForbidden {
			t.Fatalf("remote %s: status = %d, want 403", remote, rec.Code)
		}
		checkStaticCSP(t, rec, validToken)
	}

	// 4. Non-loopback Host (DNS rebinding) and TLS are rejected with 403.
	req := httptest.NewRequest(http.MethodGet, extwire.LoopbackCallbackPrefix+validToken+"?code=x&state=y", nil)
	req.RemoteAddr = "127.0.0.1:51238"
	req.Host = "evil.example.com:7777"
	rec := httptest.NewRecorder()
	routes.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("non-loopback host: status = %d, want 403", rec.Code)
	}
	checkStaticCSP(t, rec, "evil.example.com", validToken)

	tlsReq := httptest.NewRequest(http.MethodGet, extwire.LoopbackCallbackPrefix+validToken+"?code=x&state=y", nil)
	tlsReq.RemoteAddr = "127.0.0.1:51239"
	tlsReq.Host = "127.0.0.1:7777"
	tlsReq.TLS = &tls.ConnectionState{}
	tlsRec := httptest.NewRecorder()
	routes.ServeHTTP(tlsRec, tlsReq)
	if tlsRec.Code != http.StatusForbidden {
		t.Fatalf("TLS callback: status = %d, want 403", tlsRec.Code)
	}
	checkStaticCSP(t, tlsRec, validToken)

	forwarded := localRequest(http.MethodGet, extwire.LoopbackCallbackPrefix+validToken+"?code=x&state=y")
	forwarded.Host = "localhost:7777"
	forwarded = forwarded.WithContext(context.WithValue(forwarded.Context(), forwardedKey{}, forwardedSource{src: sourceLoopback}))
	forwardedRec := httptest.NewRecorder()
	routes.ServeHTTP(forwardedRec, forwarded)
	if forwardedRec.Code != http.StatusForbidden {
		t.Fatalf("forwarded loopback callback: status = %d, want 403", forwardedRec.Code)
	}
	checkStaticCSP(t, forwardedRec, validToken)
}

func TestHubRelayForwardsLoopbackOriginOnlyForLocalPlaintext(t *testing.T) {
	var gotOrigin string
	mux := http.NewServeMux()
	mux.HandleFunc("POST /api/v1/extensions/example/-/auth/loopback", func(w http.ResponseWriter, r *http.Request) {
		gotOrigin = r.Header.Get(extwire.HeaderLoopbackOrigin)
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"ok":true}`))
	})
	h, _, srv := relayTestHubVia(t, mux, nil)
	routes := h.routes()
	_, devTok := relayDevice(t, srv, h.cfg.Token, "Browser", "web")

	// Local plaintext loopback gets trusted X-Persona-Loopback-Origin (client spoofed value stripped).
	req := httptest.NewRequest(http.MethodPost, "/api/v1/extensions/example/-/auth/loopback", strings.NewReader(`{}`))
	req.RemoteAddr = "127.0.0.1:55555"
	req.Host = "localhost:7777"
	req.Header = http.Header{"Authorization": {"Bearer " + devTok}, "X-Persona-Client-Protocol": {"2"}, "X-Persona-Min-Hub-Protocol": {"1"}}
	req.Header.Set(extwire.HeaderLoopbackOrigin, "http://127.0.0.1:9999")
	rec := httptest.NewRecorder()
	routes.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || gotOrigin != "http://localhost:7777" {
		t.Fatalf("loopback relay: code=%d gotOrigin=%q, want http://localhost:7777", rec.Code, gotOrigin)
	}

	// Remote LAN request with spoofed Host and spoofed X-Persona-Loopback-Origin gets empty header.
	gotOrigin = "stale"
	req = httptest.NewRequest(http.MethodPost, "/api/v1/extensions/example/-/auth/loopback", strings.NewReader(`{}`))
	req.RemoteAddr = net.JoinHostPort(netip.AddrFrom4([4]byte{192, 168, 1, 42}).String(), "55556")
	req.Host = "127.0.0.1:7777"
	req.Header.Set("Authorization", "Bearer "+devTok)
	req.Header.Set("X-Persona-Client-Protocol", "2")
	req.Header.Set("X-Persona-Min-Hub-Protocol", "1")
	req.Header.Set(extwire.HeaderLoopbackOrigin, "http://127.0.0.1:7777")
	rec = httptest.NewRecorder()
	routes.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || gotOrigin != "" {
		t.Fatalf("LAN relay must strip loopback origin: code=%d gotOrigin=%q", rec.Code, gotOrigin)
	}
}
