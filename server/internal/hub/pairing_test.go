package hub

import (
	"bytes"
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/nwverse/persona/server/internal/db"
)

type pairStore struct {
	tokenStore
	pairs map[string]db.PairToken
}

func newPairStore() *pairStore {
	return &pairStore{tokenStore: tokenStore{rows: map[string]db.DeviceToken{}, rev: map[string]bool{}}, pairs: map[string]db.PairToken{}}
}

func (s *pairStore) CreatePairToken(_ context.Context, hash string, expires time.Time, machine string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.pairs[hash] = db.PairToken{Hash: hash, CreatedAt: time.Now(), ExpiresAt: expires, MachineID: machine}
	return nil
}

func (s *pairStore) PairTokenByHash(_ context.Context, hash string) (*db.PairToken, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	p, ok := s.pairs[hash]
	if !ok {
		return nil, nil
	}
	return &p, nil
}

func (s *pairStore) RedeemPairToken(_ context.Context, hash string, device db.DeviceToken, tokenHash string) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	p, ok := s.pairs[hash]
	if !ok || p.UsedAt != nil || !time.Now().Before(p.ExpiresAt) {
		return false, nil
	}
	now := time.Now()
	p.UsedAt, p.DeviceID = &now, device.ID
	s.pairs[hash], s.rows[tokenHash] = p, device
	return true, nil
}

func (s *pairStore) RevokeDeviceToken(_ context.Context, id string) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, device := range s.rows {
		if device.ID == id && !s.rev[id] {
			s.rev[id] = true
			now := time.Now()
			for hash, p := range s.pairs {
				if p.DeviceID == id {
					p.ExpiresAt = now
					s.pairs[hash] = p
				}
			}
			return true, nil
		}
	}
	return false, nil
}

// RevokeMachineCredentials is db.DB's: the machine's live credentials revoked, its unused codes expired.
func (s *pairStore) RevokeMachineCredentials(_ context.Context, machine string) ([]string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := time.Now()
	for hash, p := range s.pairs {
		if p.MachineID == machine && p.UsedAt == nil && now.Before(p.ExpiresAt) {
			p.ExpiresAt = now
			s.pairs[hash] = p
		}
	}
	var ids []string
	for _, device := range s.rows {
		if device.MachineID == machine && device.Role == roleLink && !s.rev[device.ID] {
			s.rev[device.ID] = true
			ids = append(ids, device.ID)
		}
	}
	return ids, nil
}

func newPairCode(t *testing.T, h *Hub) pairCode {
	t.Helper()
	w := securityRequest(h.routes(), "POST", "/api/v1/auth/pair-codes", h.cfg.Token, "", "127.0.0.1:1", false)
	requireCode(t, w, 200, "")
	var p pairCode
	if err := json.Unmarshal(w.Body.Bytes(), &p); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestNewPairCodeAddressFamilies(t *testing.T) {
	for _, tc := range []struct {
		name, machine, host string
	}{
		{"app", "", "pair"},
		{"machine", "laptop", "link"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newPublicTestHub(t)
			h.store = newPairStore()
			h.public.endpoints = []Endpoint{
				{URL: "https://[2001:db8::a]:19443", Kind: "ipv6", Scheme: "https"},
				{URL: "https://[2001:db8::b]:19443", Kind: "ipv6", Scheme: "https"},
				{URL: "https://example.com:443", Kind: "name", Scheme: "https"},
				{URL: "https://203.0.113.10:19443", Kind: "ipv4", Scheme: "https"},
			}
			p, err := h.newPairCode(context.Background(), tc.machine)
			if err != nil {
				t.Fatal(err)
			}
			want := []string{"https://[2001:db8::a]:19443", "https://203.0.113.10:19443"}
			if !slices.Equal(p.Alt, want) {
				t.Fatalf("pair code alternates = %v, want %v", p.Alt, want)
			}
			u, err := url.Parse(p.PairURL)
			if err != nil {
				t.Fatal(err)
			}
			if got := u.Query()["alt"]; !slices.Equal(got, want) {
				t.Fatalf("pair URL alternates = %v, want %v", got, want)
			}
			if u.Host != tc.host || p.Machine != tc.machine || u.Query().Get("machine") != tc.machine {
				t.Fatal("pairing target changed")
			}
		})
	}
}

func TestAppPairCodeLANAlternates(t *testing.T) {
	const publicURL = "https://hub.example.com"
	lan4, lan6 := testLocalAddress("lan4"), testLocalAddress("lan6")
	secondLAN := lan4
	secondLAN.Addr = lan4.Addr.Next()
	plain := "http://" + net.JoinHostPort(lan4.Addr.String(), "18660")
	secure := "https://" + net.JoinHostPort(lan4.Addr.String(), "19443")
	for _, tc := range []struct {
		name          string
		primary       string
		listen        string
		tlsListen     string
		mdnsHost      string
		loopbackPlain bool
		container     bool
		advertise     []string
		lanDisabled   bool
		want          []string
	}{
		{name: "public HTTPS with HTTP LAN", want: []string{plain}},
		{name: "mDNS preferred on a wildcard HTTP listener", mdnsHost: "hub-test.local", want: []string{"http://hub-test.local:18660"}},
		{name: "mDNS primary is deduplicated", primary: "http://hub-test.local.:18660/", mdnsHost: "hub-test.local", want: []string{plain}},
		{name: "TLS LAN primary is deduplicated", primary: secure + "/", tlsListen: ":19443",
			want: []string{"https://" + net.JoinHostPort(secondLAN.Addr.String(), "19443")}},
		{name: "TLS LAN takes precedence", tlsListen: ":19443", want: []string{secure}},
		{name: "TLS LAN with plaintext disabled", tlsListen: ":19443", loopbackPlain: true, want: []string{secure}},
		{name: "TLS loopback falls back to HTTP LAN", tlsListen: "127.0.0.1:19443", want: []string{plain}},
		{name: "plaintext policy disallows HTTP", tlsListen: "[::1]:19443", loopbackPlain: true},
		{name: "IPv4 loopback binding", listen: "127.0.0.1:18660", advertise: []string{plain}},
		{name: "IPv6 loopback binding", listen: "[::1]:18660", advertise: []string{plain}},
		{name: "localhost binding", listen: "localhost:18660", advertise: []string{plain}},
		{name: "specific IPv4 binding", listen: net.JoinHostPort(secondLAN.Addr.String(), "18660"), mdnsHost: "hub-test.local",
			want: []string{"http://" + net.JoinHostPort(secondLAN.Addr.String(), "18660")}},
		{name: "container addresses are skipped", container: true},
		{name: "LAN discovery disabled", lanDisabled: true, advertise: []string{plain, secure}},
		{name: "unsafe and duplicate advertisements", tlsListen: ":19443",
			advertise: []string{publicURL + ":443/", "https://localhost.:19443", "https://127.0.0.1:19443",
				"https://[::1]:19443", "https://[fe80::1]:19443", "http://public.example.com:18660",
				"http://" + ip4(169, 254, 2, 3) + ":18660",
				"https://" + net.JoinHostPort(ip4(10, 0, 0, 0), "19443")},
			want: []string{secure}},
		{name: "public alternatives remain bounded with LAN", advertise: []string{
			"https://a.example.com:443", "https://b.example.com:443", "https://z.example.com:443"},
			want: []string{"https://a.example.com:443", "https://b.example.com:443", plain}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newTestHub(t)
			h.store = newPairStore()
			h.admin.container = func() bool { return tc.container }
			h.cfg.PublicURL, h.cfg.Listen = publicURL, ":18660"
			if tc.primary != "" {
				h.cfg.PublicURL = tc.primary
			}
			if tc.listen != "" {
				h.cfg.Listen = tc.listen
			}
			h.cfg.Public.TLSListen, h.cfg.Public.Advertise = tc.tlsListen, tc.advertise
			h.public.mdnsHost = tc.mdnsHost
			if tc.tlsListen != "" {
				h.public.port, h.public.fp = 19443, "test-pin"
			}
			h.cfg.Security.PlaintextLoopbackOnly = tc.loopbackPlain
			if tc.lanDisabled {
				h.cfg.Public.AdvertiseLAN = new(bool)
			}
			h.public.addresses = func() ([]localAddress, error) { return []localAddress{secondLAN, lan6, lan4}, nil }
			if err := h.refreshEndpoints(time.Now()); err != nil {
				t.Fatal(err)
			}
			p := newPairCode(t, h)
			u, err := url.Parse(p.PairURL)
			if err != nil {
				t.Fatal(err)
			}
			if p.URL != h.cfg.PublicURL || u.Query().Get("url") != h.cfg.PublicURL {
				t.Fatalf("JSON and link must retain the primary URL, got %q and %q", p.URL, u.Query().Get("url"))
			}
			if !slices.Equal(p.Alt, tc.want) || !slices.Equal(u.Query()["alt"], tc.want) {
				t.Fatalf("alternate URLs: JSON %v, link %v, want %v", p.Alt, u.Query()["alt"], tc.want)
			}
			if tc.name == "public HTTPS with HTTP LAN" {
				p, err := h.newPairCode(context.Background(), "laptop")
				if err != nil {
					t.Fatal(err)
				}
				if !slices.Equal(p.Alt, []string{publicURL + ":443"}) {
					t.Fatalf("default Link alternatives changed: %v", p.Alt)
				}
			}
		})
	}
}

func TestAppPairCodeOnIPv6LAN(t *testing.T) {
	const defaultURL = "http://hub-test:18660"
	lan := testLocalAddress("lan6")
	second := lan
	second.Addr = lan.Addr.Next()
	otherSubnet := lan
	otherSubnet.Addr = netip.MustParseAddr("fd00:0:0:1::1")
	lanURL := "http://" + net.JoinHostPort(lan.Addr.String(), "18660")
	for _, tc := range []struct {
		name      string
		addresses []localAddress
		configure func(*Config)
		want      string
		wantAlt   []string
		envURL    string
		container bool
		remote    string
	}{
		{name: "IPv6 LAN", addresses: []localAddress{lan}, want: lanURL},
		{name: "one subnet", addresses: []localAddress{second, lan}, want: lanURL},
		{name: "separate subnets", addresses: []localAddress{lan, otherSubnet}, want: defaultURL},
		{name: "dual stack", addresses: []localAddress{lan, testLocalAddress("lan4")}, want: defaultURL,
			wantAlt: []string{"http://" + net.JoinHostPort(endpointTestAddress("lan4").String(), "18660")}},
		{name: "only global IPv6", addresses: []localAddress{testLocalAddress("ipv6")}, want: defaultURL},
		{name: "IPv4 listener", addresses: []localAddress{lan}, configure: func(c *Config) { c.Listen = "0.0.0.0:18660" }, want: defaultURL},
		{name: "different port", addresses: []localAddress{lan}, configure: func(c *Config) { c.Listen = ":19443" }, want: defaultURL},
		{name: "TLS configured", addresses: []localAddress{lan}, configure: func(c *Config) { c.Public.TLSListen = ":19443" }, want: defaultURL},
		{name: "proxy protocol", addresses: []localAddress{lan}, configure: func(c *Config) { c.Security.ProxyProtocol = &ProxyProtocolConfig{} }, want: defaultURL},
		{name: "LAN opted out", addresses: []localAddress{lan}, configure: func(c *Config) { c.Public.AdvertiseLAN = new(bool) }, want: defaultURL},
		{name: "LAN alternate configured", configure: func(c *Config) { c.Public.Advertise = []string{lanURL} }, want: defaultURL},
		{name: "custom URL", addresses: []localAddress{lan}, configure: func(c *Config) { c.PublicURL = "https://hub.example.com/persona" }, want: "https://hub.example.com/persona"},
		{name: "environment override", addresses: []localAddress{lan}, envURL: defaultURL, want: defaultURL},
		{name: "container", addresses: []localAddress{lan}, container: true, want: defaultURL},
		{name: "remote device", addresses: []localAddress{lan}, remote: "[fd00::2]:1", want: defaultURL},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("PERSONA_PUBLIC_URL", tc.envURL)
			h := newTestHub(t)
			h.store = newPairStore()
			h.hostname = func() (string, error) { return "hub-test", nil }
			h.admin.container = func() bool { return tc.container }
			h.cfg.PublicURL = defaultURL
			if tc.configure != nil {
				tc.configure(h.cfg)
			}
			h.public.addresses = func() ([]localAddress, error) { return tc.addresses, nil }
			if err := h.refreshEndpoints(time.Now()); err != nil {
				t.Fatal(err)
			}
			mux := h.routes()
			token, remote := h.cfg.Token, "127.0.0.1:1"
			if tc.remote != "" {
				status, device := call(t, mux, "POST", "/api/v1/auth/tokens", token, `{"kind":"phone"}`)
				if status != 200 {
					t.Fatalf("create device token: HTTP %d", status)
				}
				token, remote = device["token"].(string), tc.remote
			}
			w := securityRequest(mux, "POST", "/api/v1/auth/pair-codes", token, `{"web":"http://hub-test:18660/settings"}`, remote, false)
			requireCode(t, w, 200, "")
			p := pairCodeReply{pairCode: &pairCode{}}
			if err := json.Unmarshal(w.Body.Bytes(), &p); err != nil {
				t.Fatal(err)
			}
			u, err := url.Parse(p.PairURL)
			if err != nil {
				t.Fatal(err)
			}
			if p.URL != tc.want || u.Query().Get("url") != tc.want {
				t.Fatalf("app QR URL = %q, response URL = %q, want %q", u.Query().Get("url"), p.URL, tc.want)
			}
			if u.Host != "pair" || u.Query().Get("token") != p.Token {
				t.Fatal("unexpected app pairing QR parameters")
			}
			if !slices.Equal(p.Alt, tc.wantAlt) || !slices.Equal(u.Query()["alt"], tc.wantAlt) {
				t.Fatalf("alternate URLs: JSON %v, link %v, want %v", p.Alt, u.Query()["alt"], tc.wantAlt)
			}
			if p.WebURL != "http://hub-test:18660/settings#token="+p.Token {
				t.Fatal("browser sign-in URL changed")
			}
			requireCode(t, securityRequest(mux, "GET", "/api/v1/machines", p.Token, "", "[fd00::2]:1", false), 200, "")
			link, err := h.newPairCode(context.Background(), "computer")
			if err != nil || link.URL != h.cfg.PublicURL {
				t.Fatalf("Link pairing did not retain public_url: %v", err)
			}
		})
	}
}

func TestPairTokenLifecycle(t *testing.T) {
	h := newTestHub(t)
	s := newPairStore()
	h.store = s
	h.cfg.PublicURL = "http://example.com:18660"
	p := newPairCode(t, h)
	if !strings.HasPrefix(p.Token, "jp_") || len(p.Token) != 67 || p.Token == h.cfg.Token {
		t.Fatal("bad pairing credential")
	}
	if left := time.Until(p.ExpiresAt); left > pairLifetime || left < pairLifetime-time.Second {
		t.Fatal("bad expiry")
	}
	if len(s.pairs) != 1 || s.pairs[hashToken(p.Token)].Hash != hashToken(p.Token) {
		t.Fatal("pair credential not persisted by hash")
	}
	u, err := url.Parse(p.PairURL)
	if err != nil || u.Query().Get("token") != p.Token || u.Query().Get("url") != h.cfg.PublicURL {
		t.Fatal("bad pairing URL")
	}
	for _, key := range []string{"hub", "fp", "tls", "alt"} {
		if u.Query().Has(key) {
			t.Fatalf("empty %s must be omitted", key)
		}
	}
	if who, ok := h.authenticate(context.Background(), p.Token); !ok || who.ID == "" || who.PairHash == "" {
		t.Fatal("pair token impersonated master")
	}
	// A new hub instance uses the persisted credential, including over public TLS.
	restarted := newTestHub(t)
	restarted.store = s
	mux := restarted.routes()
	requireCode(t, securityRequest(mux, "GET", "/api/v1/machines", p.Token, "", "198.51.100.1:1", true), 200, "")
	requireCode(t, securityRequest(mux, "POST", "/api/v1/devices", p.Token, `{"device_id":"phone","name":"小王的手机"}`, "127.0.0.1:1", false), 200, "")
	// Old iOS connects WS before exchanging credentials, and may still use the token during grace.
	srv := httptest.NewServer(mux)
	defer srv.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	conn, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(srv.URL, "http")+"/api/v1/ws?token="+p.Token, &websocket.DialOptions{HTTPHeader: http.Header{"X-Persona-Client-Protocol": {"2"}, "X-Persona-Min-Hub-Protocol": {"1"}}})
	if err != nil {
		t.Fatal(err)
	}
	defer conn.CloseNow()
	if _, _, err := conn.Read(ctx); err != nil {
		t.Fatal(err)
	}
	code, device := call(t, mux, "POST", "/api/v1/auth/tokens", p.Token, `{"name":"小王的手机","kind":"phone"}`)
	if code != 200 || device["role"] != roleFull {
		t.Fatalf("exchange %d %v", code, device)
	}
	requireCode(t, securityRequest(mux, "GET", "/api/v1/machines", p.Token, "", "127.0.0.1:1", false), 200, "")
	requireCode(t, securityRequest(mux, "POST", "/api/v1/auth/tokens", p.Token, `{}`, "127.0.0.1:1", false), 401, "")
	requireCode(t, securityRequest(mux, "POST", "/api/v1/auth/pair-codes", p.Token, "", "127.0.0.1:1", false), 403, "")
	s.mu.Lock()
	pt := s.pairs[hashToken(p.Token)]
	if pt.DeviceID != device["id"] || pt.UsedAt == nil {
		t.Fatal("redemption not recorded")
	}
	past := time.Now().Add(-pairGrace - time.Second)
	pt.UsedAt = &past
	s.pairs[pt.Hash] = pt
	s.mu.Unlock()
	requireCode(t, securityRequest(mux, "GET", "/api/v1/machines", p.Token, "", "127.0.0.1:1", false), 401, "")
	requireCode(t, securityRequest(mux, "GET", "/api/v1/machines", device["token"].(string), "", "198.51.100.1:1", true), 200, "")
}

func TestPairTokenRevocationEndsGrace(t *testing.T) {
	h := newTestHub(t)
	s := newPairStore()
	h.store = s
	p := newPairCode(t, h)
	unrelated := newPairCode(t, h)
	mux := h.routes()
	code, device := call(t, mux, "POST", "/api/v1/auth/tokens", p.Token, `{"kind":"phone"}`)
	if code != 200 {
		t.Fatalf("exchange %d %v", code, device)
	}
	pt, err := s.PairTokenByHash(context.Background(), hashToken(p.Token))
	if err != nil || pt == nil || pt.UsedAt == nil || !time.Now().Before(pt.UsedAt.Add(pairGrace)) {
		t.Fatalf("expected redeemed token within grace: %+v %v", pt, err)
	}
	requireCode(t, securityRequest(mux, "GET", "/api/v1/machines", p.Token, "", "127.0.0.1:1", false), 200, "")
	requireCode(t, securityRequest(mux, "DELETE", "/api/v1/auth/tokens/"+device["id"].(string), h.cfg.Token, "", "127.0.0.1:1", false), 200, "")

	// Revocation persists across hub restarts, without waiting for the redemption grace to elapse.
	restarted := newTestHub(t)
	restarted.store = s
	for _, hub := range []*Hub{h, restarted} {
		for _, path := range []string{"/api/v1/machines", "/api/v1/ws", "/api/v1/auth/tokens", "/api/v1/auth/pair-codes"} {
			method := "GET"
			if strings.HasPrefix(path, "/api/v1/auth/") {
				method = "POST"
			}
			requireCode(t, securityRequest(hub.routes(), method, path, p.Token, `{}`, "127.0.0.1:1", false), 401, "")
		}
		requireCode(t, securityRequest(hub.routes(), "GET", "/api/v1/machines", unrelated.Token, "", "127.0.0.1:1", false), 200, "")
	}
}

func TestPairTokenExpiredAndOneUse(t *testing.T) {
	h := newTestHub(t)
	s := newPairStore()
	h.store = s
	p := newPairCode(t, h)
	s.mu.Lock()
	pt := s.pairs[hashToken(p.Token)]
	pt.ExpiresAt = time.Now().Add(-time.Second)
	s.pairs[pt.Hash] = pt
	s.mu.Unlock()
	for _, path := range []string{"/api/v1/machines", "/api/v1/ws", "/api/v1/auth/tokens"} {
		method := "GET"
		if strings.HasSuffix(path, "tokens") {
			method = "POST"
		}
		requireCode(t, securityRequest(h.routes(), method, path, p.Token, `{}`, "127.0.0.1:1", false), 401, "")
	}
	p = newPairCode(t, h)
	var wg sync.WaitGroup
	results := make(chan int, 8)
	mux := h.routes()
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			results <- securityRequest(mux, "POST", "/api/v1/auth/tokens", p.Token, `{}`, "127.0.0.1:1", false).Code
		}()
	}
	wg.Wait()
	close(results)
	success := 0
	for status := range results {
		if status == 200 {
			success++
		} else if status != 401 {
			t.Fatalf("status %d", status)
		}
	}
	if success != 1 || len(s.rows) != 1 {
		t.Fatalf("issued %d credentials", success)
	}
}

func TestPairCodesRequireLoopbackMasterOrAFullDevice(t *testing.T) {
	h := newTestHub(t)
	h.store = newPairStore()
	h.cfg.Security.TrustedCIDRs = []string{"192.0.2.0/24"}
	_, watch := call(t, h.routes(), "POST", "/api/v1/auth/tokens", h.cfg.Token, `{"kind":"watch"}`)
	pair := newPairCode(t, h).Token
	before := len(h.store.(*pairStore).pairs)
	for _, tc := range []struct {
		remote, token, body string
		tls                 bool
	}{
		// The master token only over loopback.
		{"192.0.2.1:1", h.cfg.Token, "", false},
		{"198.51.100.1:1", h.cfg.Token, "", true},
		// Not the watch's answer-only token, nor a pairing code making another one.
		{"127.0.0.1:1", watch["token"].(string), "", false},
		{"198.51.100.1:1", pair, "", true},
	} {
		requireCode(t, securityRequest(h.routes(), "POST", "/api/v1/auth/pair-codes", tc.token, tc.body, tc.remote, tc.tls), 403, "")
	}
	if len(h.store.(*pairStore).pairs) != before {
		t.Fatal("forbidden request created pairing code")
	}
	// IPv6 loopback is accepted too.
	requireCode(t, securityRequest(h.routes(), "POST", "/api/v1/auth/pair-codes", h.cfg.Token, "", "[::1]:1", false), 200, "")
}

// A signed-in device with full access pairs another one from anywhere it can reach the hub (#2731): an app code
// with its QR code, and with {"web"} the link that signs a browser in.
func TestPairCodesFromADevice(t *testing.T) {
	h := newTestHub(t)
	s := newPairStore()
	h.store = s
	h.cfg.PublicURL = "https://hub.example.com"
	_, phone := call(t, h.routes(), "POST", "/api/v1/auth/tokens", h.cfg.Token, `{"name":"我的手机","kind":"phone"}`)
	tok := phone["token"].(string)

	w := securityRequest(h.routes(), "POST", "/api/v1/auth/pair-codes", tok, `{"web":"https://hub.example.com/settings"}`, "198.51.100.1:1", true)
	requireCode(t, w, 200, "")
	if w.Header().Get("Cache-Control") != "no-store" {
		t.Fatal("a pairing code must not be cached")
	}
	var reply struct {
		pairCode
		QR     qrImage `json:"qr"`
		WebURL string  `json:"web_url"`
		WebQR  qrImage `json:"web_qr"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &reply); err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(reply.Token, "jp_") || s.pairs[hashToken(reply.Token)].Hash == "" {
		t.Fatal("no one-time pairing code made")
	}
	if !strings.HasPrefix(reply.PairURL, "persona://pair?") || reply.QR.Size == 0 || len(reply.QR.Rows) != reply.QR.Size {
		t.Fatalf("app pairing link / QR: %q %d", reply.PairURL, reply.QR.Size)
	}
	if reply.WebURL != "https://hub.example.com/settings#token="+reply.Token || len(reply.WebQR.Rows) == 0 {
		t.Fatalf("web sign-in link %q", reply.WebURL)
	}
	// The code pairs a new device once, like one from `personad hub pair`.
	code, device := call(t, h.routes(), "POST", "/api/v1/auth/tokens", reply.Token, `{"name":"另一台电脑","kind":"web"}`)
	if code != 200 || !strings.HasPrefix(device["token"].(string), "jd_") {
		t.Fatalf("exchange %d %v", code, device)
	}
	requireCode(t, securityRequest(h.routes(), "POST", "/api/v1/auth/tokens", reply.Token, `{}`, "198.51.100.1:1", true), 401, "")

	// No body: just the app code.
	w = securityRequest(h.routes(), "POST", "/api/v1/auth/pair-codes", tok, "", "198.51.100.1:1", true)
	requireCode(t, w, 200, "")
	if strings.Contains(w.Body.String(), "web_url") {
		t.Fatal("web sign-in link without being asked")
	}

	pairs := len(s.pairs)
	// A device makes no code for a computer already confirmed (machines_add_test.go has the ones it may make); web
	// must be a page address for the token's #.
	h.cfg.Machines = append(h.cfg.Machines, MachineConfig{ID: "laptop", Kind: kindLink})
	requireCode(t, securityRequest(h.routes(), "POST", "/api/v1/auth/pair-codes", tok, `{"machine":"laptop"}`, "198.51.100.1:1", true), 409, "not_pending")
	for _, web := range []string{"javascript:alert(1)", "/settings", "https://hub.example.com/#x", "https://me:pw@hub.example.com/"} {
		body, _ := json.Marshal(map[string]string{"web": web})
		requireCode(t, securityRequest(h.routes(), "POST", "/api/v1/auth/pair-codes", tok, string(body), "198.51.100.1:1", true), 400, "")
	}
	if len(s.pairs) != pairs {
		t.Fatal("refused request created pairing code")
	}
}

func TestPairContextExpires(t *testing.T) {
	h := newTestHub(t)
	h.store = newPairStore()
	ctx, cancel := h.pairContext(context.Background(), principal{PairHash: "unknown", PairExpires: time.Now().Add(20 * time.Millisecond)})
	defer cancel()
	select {
	case <-ctx.Done():
	case <-time.After(2 * time.Second):
		t.Fatal("pair WS context did not expire")
	}
}

func TestPairGraceDoesNotExtendExpiry(t *testing.T) {
	now := time.Now()
	used := now.Add(-pairGrace)
	p := &db.PairToken{ExpiresAt: now.Add(time.Hour), UsedAt: &used}
	if !pairExpires(p).Equal(now) {
		t.Fatal("redemption grace ignored")
	}
	p.ExpiresAt = now.Add(-time.Second)
	if !pairExpires(p).Equal(p.ExpiresAt) {
		t.Fatal("grace extended original expiry")
	}
}

// redeemCountingStore counts the redemption transactions the hub starts.
type redeemCountingStore struct {
	*pairStore
	redeems int
}

func (s *redeemCountingStore) RedeemPairToken(ctx context.Context, hash string, device db.DeviceToken, tokenHash string) (bool, error) {
	s.mu.Lock()
	s.redeems++
	s.mu.Unlock()
	return s.pairStore.RedeemPairToken(ctx, hash, device, tokenHash)
}

func (s *redeemCountingStore) redeemed() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.redeems
}

// A pairing code traded again is a failed credential: counted against the source, refused 429 once the source is
// blocked (failure blocks apply after the credential is checked, #25557), and never another redemption transaction.
func TestPairRepeatedRedemptionIsRateLimited(t *testing.T) {
	h := newTestHub(t)
	s := &redeemCountingStore{pairStore: newPairStore()}
	h.store = s
	h.cfg.Security.AuthFailures = 1
	p := newPairCode(t, h)
	mux := h.routes()
	requireCode(t, securityRequest(mux, "POST", "/api/v1/auth/tokens", p.Token, `{}`, "198.51.100.1:1", true), 200, "")
	requireCode(t, securityRequest(mux, "POST", "/api/v1/auth/tokens", p.Token, `{}`, "198.51.100.1:1", true), 401, "")
	for range 3 {
		requireCode(t, securityRequest(mux, "POST", "/api/v1/auth/tokens", p.Token, `{}`, "198.51.100.1:1", true), 429, "rate_limited")
	}
	if n := s.redeemed(); n != 1 {
		t.Fatalf("redemption transactions: %d, want only the one that traded the code", n)
	}
	// Another address is not blocked: its replay is an ordinary 401, still without a transaction.
	requireCode(t, securityRequest(mux, "POST", "/api/v1/auth/tokens", p.Token, `{}`, "198.51.100.2:1", true), 401, "")
	if n := s.redeemed(); n != 1 {
		t.Fatalf("redemption transactions after another address's replay: %d", n)
	}
}

// Through an HTTP proxy on this machine (loopback with X-Forwarded-For) a replayed pairing code counts against the
// source #25557 keys on (the proxy and the rightmost address), and against the proxy's total; a forged address to
// its left does not reset the block, and a blocked source starts no redemption transaction.
func TestPairRedemptionThroughAProxyIsRateLimited(t *testing.T) {
	h := newTestHub(t)
	s := &redeemCountingStore{pairStore: newPairStore()}
	h.store = s
	h.cfg.Security.AuthFailures = 1
	p := newPairCode(t, h)
	mux := h.routes()
	viaProxy := func(xff string) *httptest.ResponseRecorder {
		r := httptest.NewRequest("POST", "/api/v1/auth/tokens", strings.NewReader(`{}`))
		r.RemoteAddr = "127.0.0.1:1234"
		r.Header = http.Header{"Authorization": {"Bearer " + p.Token}, "X-Persona-Client-Protocol": {"2"}, "X-Persona-Min-Hub-Protocol": {"1"}, "X-Forwarded-For": {xff}, "X-Forwarded-Proto": {"https"}}
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, r)
		return w
	}
	failures := func(l *authLimiter, key string) int {
		l.mu.Lock()
		defer l.mu.Unlock()
		return l.buckets[key].failures
	}
	requireCode(t, viaProxy("198.51.100.24, 203.0.113.9"), 200, "")
	requireCode(t, viaProxy("203.0.113.9"), 401, "")
	if n := failures(&h.devtok.failures, "127.0.0.1|203.0.113.9"); n != 1 {
		t.Fatalf("the proxied source's failures: %d, want 1", n)
	}
	w := viaProxy("198.51.100.25, 203.0.113.9")
	requireCode(t, w, 429, "rate_limited")
	if w.Header().Get("Retry-After") == "" {
		t.Fatal("429 without Retry-After")
	}
	// Another client behind the same proxy has its own budget; the proxy's total counts both clients' failures.
	requireCode(t, viaProxy("203.0.113.10"), 401, "")
	if n := failures(&h.devtok.proxyFailures, "127.0.0.1"); n != 2 {
		t.Fatalf("the proxy's total: %d failures, want 2", n)
	}
	if n := s.redeemed(); n != 1 {
		t.Fatalf("redemption transactions: %d, want only the one that traded the code", n)
	}
}

// Exercise the real migration and transaction through the HTTP flow, using only the lane's test database.
func TestPairTokenDatabaseFlow(t *testing.T) {
	dsn := os.Getenv("PERSONA_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("PERSONA_TEST_DATABASE_URL not set")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	store, err := db.Open(ctx, dsn, db.HubSet)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	h := newTestHub(t)
	h.store = store
	p := newPairCode(t, h)
	if row, err := store.PairTokenByHash(ctx, hashToken(p.Token)); err != nil || row == nil || row.UsedAt != nil {
		t.Fatalf("pair row %v %v", row, err)
	}
	restarted := newTestHub(t)
	restarted.store = store
	mux := restarted.routes()
	requireCode(t, securityRequest(mux, "GET", "/api/v1/machines", p.Token, "", "127.0.0.1:1", false), 200, "")
	code, device := call(t, mux, "POST", "/api/v1/auth/tokens", p.Token, `{"name":"小王的手机","kind":"phone"}`)
	if code != 200 {
		t.Fatalf("exchange %d %v", code, device)
	}
	requireCode(t, securityRequest(mux, "POST", "/api/v1/auth/tokens", p.Token, `{}`, "127.0.0.1:1", false), 401, "")
	requireCode(t, securityRequest(mux, "GET", "/api/v1/machines", p.Token, "", "127.0.0.1:1", false), 200, "")
	requireCode(t, securityRequest(mux, "GET", "/api/v1/machines", device["token"].(string), "", "198.51.100.1:1", true), 200, "")
	if ok, err := store.RevokeDeviceToken(ctx, device["id"].(string)); err != nil || !ok {
		t.Fatalf("revoke %v %v", ok, err)
	}
	requireCode(t, securityRequest(mux, "GET", "/api/v1/machines", p.Token, "", "127.0.0.1:1", false), 401, "")
}

func setTestMeshView(h *Hub, hubs map[string]*viewHub) {
	self := h.hubID()
	h.mesh.mu.Lock()
	h.mesh.running = true
	h.mesh.group = meshGroup{Center: self, Term: 1}
	h.mesh.mu.Unlock()
	if hubs == nil {
		hubs = map[string]*viewHub{}
	}
	if hubs[self] == nil {
		hubs[self] = &viewHub{rec: &hubRecord{HubID: self, Center: self}, reachable: true}
	}
	h.mesh.view.Store(&meshView{self: self, hubs: hubs})
}

func TestNewPairCodeViaSelectionAndCaps(t *testing.T) {
	const (
		centerID = "00000000-0000-4000-8000-000000000001"
		otherID  = "99999999-0000-4000-8000-000000000099"
	)

	t.Run("standalone and no members keep JSON and URL byte-for-byte identical", func(t *testing.T) {
		for _, withEmptyMesh := range []bool{false, true} {
			h := newPublicTestHub(t)
			h.store = newPairStore()
			h.public.id = centerID
			h.public.port, h.public.fp = 19443, "test-pin"
			h.public.endpoints = []Endpoint{
				{URL: "https://center.example.com:19443", Kind: "name", Scheme: "https"},
			}
			if withEmptyMesh {
				setTestMeshView(h, nil)
			}
			w := securityRequest(h.routes(), "POST", "/api/v1/auth/pair-codes", h.cfg.Token, "", "127.0.0.1:1", false)
			requireCode(t, w, 200, "")
			if bytes.Contains(w.Body.Bytes(), []byte(`"via"`)) || bytes.Contains(w.Body.Bytes(), []byte(`"via_fp"`)) {
				t.Fatalf("withEmptyMesh=%t: unexpected via/via_fp key in JSON: %s", withEmptyMesh, w.Body.String())
			}
			var got pairCode
			if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
				t.Fatal(err)
			}
			if got.Via != nil || got.ViaFP != nil {
				t.Fatalf("withEmptyMesh=%t: Via=%v ViaFP=%v, want nil", withEmptyMesh, got.Via, got.ViaFP)
			}
			u, err := url.Parse(got.PairURL)
			if err != nil {
				t.Fatal(err)
			}
			if u.Query().Has("via") || u.Query().Has("via_fp") {
				t.Fatalf("withEmptyMesh=%t: unexpected via/via_fp param in %q", withEmptyMesh, got.PairURL)
			}
			// Compare exact pair_url and pairCode JSON against a baseline pairCode with no Via.
			baseline := pairCode{
				Token: got.Token, ExpiresAt: got.ExpiresAt, URL: got.URL, HubID: got.HubID,
				FP: got.FP, TLSPort: got.TLSPort, Alt: got.Alt,
			}
			baseline.PairURL = baseline.pairURL()
			if got.PairURL != baseline.PairURL {
				t.Fatalf("withEmptyMesh=%t: pair_url = %q, want %q", withEmptyMesh, got.PairURL, baseline.PairURL)
			}
			gotJSON, _ := json.Marshal(got)
			baseJSON, _ := json.Marshal(baseline)
			if !bytes.Equal(gotJSON, baseJSON) {
				t.Fatalf("withEmptyMesh=%t: JSON mismatch\ngot:  %s\nwant: %s", withEmptyMesh, gotJSON, baseJSON)
			}
		}
	})

	t.Run("online member picks public HTTPS ordered name ipv6 ipv4 capped at 2 and preserves alt", func(t *testing.T) {
		h := newPublicTestHub(t)
		h.store = newPairStore()
		h.public.id = centerID
		h.public.port, h.public.fp = 19443, "test-pin"
		h.public.endpoints = []Endpoint{
			{URL: "https://[2001:db8::a]:19443", Kind: "ipv6", Scheme: "https"},
			{URL: "https://center.example.com:443", Kind: "name", Scheme: "https"},
			{URL: "https://203.0.113.10:19443", Kind: "ipv4", Scheme: "https"},
		}
		setTestMeshView(h, map[string]*viewHub{
			"member-1": {reachable: true, rec: &hubRecord{
				HubID: "member-1", Center: centerID, TLSPort: 18662, FP: "AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA",
				Endpoints: []string{
					"http://member1.example.com:18660",
					"https://" + ip4(192, 168, 1, 5) + ":18662",
					"https://203.0.113.20:18662",
					"https://[2001:db8::20]:18662",
					"https://Member1.Example.com:443/",
				},
			}},
		})
		p, err := h.newPairCode(context.Background(), "")
		if err != nil {
			t.Fatal(err)
		}
		wantAlt := []string{"https://[2001:db8::a]:19443", "https://203.0.113.10:19443"}
		wantVia := []string{"https://member1.example.com:443", "https://[2001:db8::20]:18662"}
		wantViaFP := []string{"", "AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA"}
		if !slices.Equal(p.Alt, wantAlt) || !slices.Equal(p.Via, wantVia) || !slices.Equal(p.ViaFP, wantViaFP) {
			t.Fatalf("alt=%v via=%v via_fp=%v", p.Alt, p.Via, p.ViaFP)
		}
		u, err := url.Parse(p.PairURL)
		if err != nil || !slices.Equal(u.Query()["via"], wantVia) || !slices.Equal(u.Query()["via_fp"], wantViaFP) || !slices.Equal(u.Query()["alt"], wantAlt) {
			t.Fatalf("pair_url err=%v via=%v via_fp=%v alt=%v", err, u.Query()["via"], u.Query()["via_fp"], u.Query()["alt"])
		}
		raw, err := json.Marshal(p)
		if err != nil {
			t.Fatal(err)
		}
		var decoded struct {
			Via   []string `json:"via"`
			ViaFP []string `json:"via_fp"`
		}
		if err := json.Unmarshal(raw, &decoded); err != nil || !slices.Equal(decoded.Via, wantVia) || !slices.Equal(decoded.ViaFP, wantViaFP) {
			t.Fatalf("JSON via=%v via_fp=%v (%v)", decoded.Via, decoded.ViaFP, err)
		}
		// A computer's code names the same entry hubs, for its Persona Link to tunnel to the center's tunnel address.
		linkCode, err := h.newPairCode(context.Background(), "laptop")
		if err != nil || !slices.Equal(linkCode.Via, wantVia) || !slices.Equal(linkCode.ViaFP, wantViaFP) ||
			!slices.Contains(linkCode.Alt, "https://"+centerID+".persona.invalid:19443") {
			t.Fatalf("computer pair code err=%v via=%v via_fp=%v alt=%v", err, linkCode.Via, linkCode.ViaFP, linkCode.Alt)
		}
		lu, err := url.Parse(linkCode.PairURL)
		if err != nil || lu.Host != "link" || !slices.Equal(lu.Query()["via"], wantVia) || !slices.Equal(lu.Query()["via_fp"], wantViaFP) {
			t.Fatalf("computer pair URL: %s (%v)", linkCode.PairURL, err)
		}
	})

	t.Run("offline, wrong-center, and non-public members are excluded", func(t *testing.T) {
		h := newPublicTestHub(t)
		h.store = newPairStore()
		h.public.id = centerID
		setTestMeshView(h, map[string]*viewHub{
			"member-offline": {
				reachable: false,
				rec: &hubRecord{
					HubID:     "member-offline",
					Center:    centerID,
					Endpoints: []string{"https://offline.example.com:18662"},
				},
			},
			"member-other-center": {
				reachable: true,
				rec: &hubRecord{
					HubID:     "member-other-center",
					Center:    otherID,
					Endpoints: []string{"https://other.example.com:18662"},
				},
			},
			"member-no-tls": {
				reachable: true,
				rec: &hubRecord{
					HubID:          "member-no-tls",
					Center:         centerID,
					PlainEndpoints: []string{"http://plain.example.com:18660"},
				},
			},
			"member-non-public": {
				reachable: true,
				rec: &hubRecord{
					HubID:  "member-non-public",
					Center: centerID,
					Endpoints: []string{
						"http://plain.example.com:18660",
						"https://" + ip4(192, 168, 1, 5) + ":18662",
						"https://" + ip4(10, 0, 0, 5) + ":18662",
						"https://" + ip4(172, 16, 0, 5) + ":18662",
						"https://127.0.0.1:18662",
						"https://[::1]:18662",
						"https://[::ffff:" + ip4(192, 168, 1, 5) + "]:18662",
						"https://[fd00::1]:18662",
						"https://[fe80::1]:18662",
						"https://[2001:db8::1%25eth0]:18662",
						"https://" + ip4(169, 254, 1, 5) + ":18662",
						"https://0.0.0.0:18662",
						"https://" + ip4(100, 64, 0, 5) + ":18662",
						"https://localhost:18662",
						"https://sub.localhost:18662",
						"https://mac.local:18662",
						"https://mac.local.:18662",
						"https://nas.home.arpa:18662",
						"https://hub.internal:18662",
						"https://my-nas:18662",
						"https://user:pass@bad.example.com:18662",
						"https://bad.example.com:18662?q=1",
						"https://bad.example.com:18662#frag",
						"https://bad.example.com:99999",
					},
				},
			},
		})
		p, err := h.newPairCode(context.Background(), "")
		if err != nil {
			t.Fatal(err)
		}
		if p.Via != nil {
			t.Fatalf("unexpected via = %v", p.Via)
		}
		u, _ := url.Parse(p.PairURL)
		if u.Query().Has("via") {
			t.Fatalf("unexpected via param in %q", p.PairURL)
		}
		raw, _ := json.Marshal(p)
		if bytes.Contains(raw, []byte(`"via"`)) {
			t.Fatalf("unexpected via key in JSON: %s", raw)
		}
	})

	t.Run("members sorted by hub_id, deduplicated, capped at 2 per member and 4 total", func(t *testing.T) {
		h := newPublicTestHub(t)
		h.store = newPairStore()
		h.public.id = centerID
		setTestMeshView(h, map[string]*viewHub{
			"member-c": {
				reachable: true,
				rec: &hubRecord{
					HubID:  "member-c",
					Center: centerID,
					Endpoints: []string{
						"https://c1.example.com:443",
						"https://c2.example.com:443",
					},
				},
			},
			"member-a": {
				reachable: true,
				rec: &hubRecord{
					HubID:  "member-a",
					Center: centerID,
					Endpoints: []string{
						"https://203.0.113.1:18662",
						"https://[2001:db8::a1]:18662",
						"https://a.example.com:443",
					},
				},
			},
			"member-b": {
				reachable: true,
				rec: &hubRecord{
					HubID:  "member-b",
					Center: centerID,
					Endpoints: []string{
						"https://a.example.com:443", // duplicate across members: skipped without using a slot
						"https://b1.example.com:443",
						"https://203.0.113.2:18662",
						"https://[2001:db8::b1]:18662",
					},
				},
			},
		})
		p, err := h.newPairCode(context.Background(), "")
		if err != nil {
			t.Fatal(err)
		}
		want := []string{
			"https://a.example.com:443",
			"https://[2001:db8::a1]:18662",
			"https://b1.example.com:443",
			"https://[2001:db8::b1]:18662",
		}
		if !slices.Equal(p.Via, want) {
			t.Fatalf("via = %v, want %v", p.Via, want)
		}

		// When earlier members contribute fewer than 2 each, later members fill up to 4.
		setTestMeshView(h, map[string]*viewHub{
			"member-a": {
				reachable: true,
				rec: &hubRecord{
					HubID:     "member-a",
					Center:    centerID,
					Endpoints: []string{"https://a.example.com:443"},
				},
			},
			"member-b": {
				reachable: true,
				rec: &hubRecord{
					HubID:     "member-b",
					Center:    centerID,
					Endpoints: []string{"https://b1.example.com:443", "https://b2.example.com:443"},
				},
			},
			"member-c": {
				reachable: true,
				rec: &hubRecord{
					HubID:     "member-c",
					Center:    centerID,
					Endpoints: []string{"https://c1.example.com:443", "https://c2.example.com:443"},
				},
			},
		})
		p2, err := h.newPairCode(context.Background(), "")
		if err != nil {
			t.Fatal(err)
		}
		want2 := []string{
			"https://a.example.com:443",
			"https://b1.example.com:443",
			"https://b2.example.com:443",
			"https://c1.example.com:443",
		}
		if !slices.Equal(p2.Via, want2) || p2.ViaFP != nil {
			t.Fatalf("via=%v via_fp=%v, want %v / nil", p2.Via, p2.ViaFP, want2)
		}
	})
}
