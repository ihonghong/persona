package hub

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/hub/reviewshares/reviewtest"
)

func TestShareOriginAndIndependentDispatcher(t *testing.T) {
	for _, origin := range []string{"http://share.example.test:18661", "https://share.example.test"} {
		if canonicalShareOrigin(origin) != origin {
			t.Fatal("configured HTTP/HTTPS rejected")
		}
	}
	for _, origin := range []string{"ftp://share.example.test", "http://user:password@share.example.test", "http://share.example.test/path", "http://share.example.test?token=x", "http://share.example.test#fragment", "http://share.example.test:", "http://share.example.test:70000"} {
		if canonicalShareOrigin(origin) != "" {
			t.Fatal("invalid sharing origin accepted")
		}
	}
	cfg := &Config{PublicURL: "http://share.example.test:18660"}
	cfg.dir = t.TempDir()
	cfg.Sharing = &SharingConfig{PublicOrigin: "http://share.example.test:18661"}
	h := &Hub{cfg: cfg}
	if got, src, dedicated := h.sharingOriginTarget(); got != cfg.Sharing.PublicOrigin || src != "config" || !dedicated {
		t.Fatalf("same host different port = (%q, %q, %v), want (%q, config, true)", got, src, dedicated, cfg.Sharing.PublicOrigin)
	}
	// Explicit same-origin is allowed and runs in same-origin mode (non-share routes stay on the app).
	cfg.PublicURL = cfg.Sharing.PublicOrigin
	if got, src, dedicated := h.sharingOriginTarget(); got != cfg.Sharing.PublicOrigin || src != "config" || dedicated {
		t.Fatalf("same origin config = (%q, %q, %v), want (%q, config, false)", got, src, dedicated, cfg.Sharing.PublicOrigin)
	}
	cfg.PublicURL = "http://share.example.test:18660"
	called := 0
	handler := h.sharingDispatcher(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { called++; w.WriteHeader(204) }))
	for _, p := range []string{"/", "/admin", "/api/v1/health", "/api/v1/auth/tokens", "/api/v1/ws", "/sw.js", "/manifest.webmanifest", "/share/invalid", "/share-assets/missing.js", "/public-share/index.html"} {
		r := httptest.NewRequest("GET", "http://share.example.test:18661"+p, nil)
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		if w.Code != 404 || called != 0 {
			t.Fatalf("public dispatcher fell through: %s %d", p, w.Code)
		}
		for _, key := range []string{"Cache-Control", "Content-Security-Policy", "Referrer-Policy", "X-Content-Type-Options", "X-Robots-Tag", "X-Frame-Options"} {
			if w.Header().Get(key) == "" {
				t.Fatalf("missing %s on error", key)
			}
		}
		if w.Header().Get("Set-Cookie") != "" {
			t.Fatal("public cookies")
		}
	}
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, httptest.NewRequest("GET", "http://share.example.test:18660/", nil))
	if w.Code != 204 || called != 1 {
		t.Fatal("authenticated app dispatcher changed")
	}
	w = httptest.NewRecorder()
	handler.ServeHTTP(w, httptest.NewRequest("GET", "http://share.example.test:18660/share/invalid", nil))
	if w.Code != 404 || called != 1 {
		t.Fatal("app-origin share used authenticated shell")
	}
}

func TestShareDefaultSameOriginAndZeroCostProtections(t *testing.T) {
	dir := t.TempDir()
	assetsDir := filepath.Join(dir, "web", "public-share", "share-assets")
	if err := os.MkdirAll(assetsDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "web", "public-share", "index.html"), []byte("<!doctype html><title>Persona</title>"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(assetsDir, "viewer.js"), []byte("console.log('isolated');"), 0o644); err != nil {
		t.Fatal(err)
	}

	cfg := &Config{PublicURL: "https://app.example.test", dir: dir}
	h := &Hub{cfg: cfg}
	if got, src, dedicated := h.sharingOriginTarget(); got != "https://app.example.test" || src != "default" || dedicated {
		t.Fatalf("default sharing target = (%q, %q, %v), want (https://app.example.test, default, false)", got, src, dedicated)
	}

	called := 0
	handler := h.sharingDispatcher(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { called++; w.WriteHeader(http.StatusNoContent) }))

	// Non-share app paths keep serving the authenticated app on the hub's own origin.
	for _, p := range []string{"/", "/admin", "/api/v1/health", "/sw.js", "/manifest.webmanifest"} {
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "https://app.example.test"+p, nil))
		if w.Code != http.StatusNoContent {
			t.Fatalf("same-origin app path %s = %d, want 204 pass-through", p, w.Code)
		}
	}
	if called != 5 {
		t.Fatalf("app handler called %d times, want 5", called)
	}

	// Share assets and favicons are served on the hub's own origin with strict CSP, noindex, no-store, and no cookies.
	for _, tc := range []struct {
		path string
		ct   string
	}{
		{"/share-assets/viewer.js", "text/javascript"},
		{"/favicon.ico", "image/x-icon"},
		{"/favicon-light.png", "image/png"},
		{"/favicon-dark.png", "image/png"},
	} {
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "https://app.example.test"+tc.path, nil))
		if w.Code != http.StatusOK || !strings.Contains(w.Header().Get("Content-Type"), tc.ct) {
			t.Fatalf("same-origin %s = %d %q", tc.path, w.Code, w.Header().Get("Content-Type"))
		}
		if !strings.Contains(w.Header().Get("Content-Security-Policy"), "script-src 'self'") ||
			!strings.Contains(w.Header().Get("X-Robots-Tag"), "noindex") ||
			w.Header().Get("Referrer-Policy") != "no-referrer" ||
			w.Header().Get("Cache-Control") != "no-store" ||
			w.Header().Get("X-Frame-Options") != "DENY" ||
			w.Header().Get("Set-Cookie") != "" {
			t.Fatalf("missing zero-cost protections on %s: %v", tc.path, w.Header())
		}
	}

	// Invalid share paths never fall through to the app shell.
	for _, p := range []string{"/share", "/share/invalid", "/share-assets/missing.js", "/public-share/index.html", "/api/public/agent-shares/invalid"} {
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "https://app.example.test"+p, nil))
		if w.Code != http.StatusNotFound || called != 5 {
			t.Fatalf("invalid share path %s = %d (app called=%d), want 404 without fall-through", p, w.Code, called)
		}
		if !strings.Contains(w.Header().Get("Content-Security-Policy"), "default-src 'none'") ||
			!strings.Contains(w.Header().Get("X-Robots-Tag"), "noindex") {
			t.Fatalf("missing security headers on 404 %s: %v", p, w.Header())
		}
	}

	// Private-only addresses and private_network_only mode never produce a default sharing origin.
	for _, raw := range []string{
		"",
		"http://127.0.0.1:18660",
		"http://localhost:18660",
		"http://" + netip.AddrFrom4([4]byte{192, 168, 1, 10}).String() + ":18660",
		"http://" + netip.AddrFrom4([4]byte{10, 0, 0, 5}).String() + ":18660",
		"http://" + netip.AddrFrom4([4]byte{172, 16, 4, 2}).String() + ":18660",
		"http://" + netip.AddrFrom4([4]byte{100, 64, 1, 2}).String() + ":18660",
		"http://[::1]:18660",
		"http://[fd00::1]:18660",
		"http://my-mac:18660",
		"https://my-mac.local",
		"https://hub.internal",
		"https://router.home.arpa",
	} {
		ph := &Hub{cfg: &Config{PublicURL: raw, dir: dir}}
		if got := ph.defaultSharingOrigin(); got != "" {
			t.Fatalf("defaultSharingOrigin(%q) = %q, want empty", raw, got)
		}
		if got := ph.sharingOrigin(); got != "" {
			t.Fatalf("sharingOrigin(%q) = %q, want empty", raw, got)
		}
	}
	privateMode := &Hub{cfg: &Config{PublicURL: "https://app.example.test", dir: dir, Security: SecurityConfig{PrivateNetworkOnly: true}}}
	if got := privateMode.defaultSharingOrigin(); got != "" {
		t.Fatalf("PrivateNetworkOnly defaultSharingOrigin = %q, want empty", got)
	}
	if got := privateMode.sharingOrigin(); got != "" {
		t.Fatalf("PrivateNetworkOnly sharingOrigin = %q, want empty", got)
	}
}
func TestShareLogMasksCapabilityShapes(t *testing.T) {
	for _, p := range []string{"/share/synthetic-secret", "/api/public/agent-shares/synthetic-secret", "/share/synthetic-secret/extra"} {
		if strings.Contains(loggedPath(p), "synthetic-secret") || strings.Contains(routeOf(httptest.NewRequest("GET", p, nil)), "synthetic-secret") {
			t.Fatal("capability in logs")
		}
	}
}
func TestShareIngressBoundedAdmission(t *testing.T) {
	var s shareIngress
	now := time.Now()
	for i := 0; i < 20; i++ {
		done, ok := s.enter("synthetic-source", "synthetic-hash", now)
		if !ok {
			t.Fatal("premature IP limit")
		}
		done()
	}
	if _, ok := s.enter("synthetic-source", "synthetic-hash", now); ok {
		t.Fatal("IP burst not enforced")
	}
	done, ok := s.enter("synthetic-source", "synthetic-hash", now.Add(time.Minute))
	if !ok {
		t.Fatal("rate did not replenish")
	}
	done()
}

func TestShareIngressCannotBeFloodedShut(t *testing.T) {
	var s shareIngress
	now := time.Now()
	// Thousands of fresh sources fill the table; a new reader still gets in.
	for i := 0; i < 5000; i++ {
		if done, ok := s.enter(fmt.Sprintf("192.0.2.%d-%d", i%250, i), "", now); ok {
			done()
		}
	}
	if len(s.buckets) > 4096 {
		t.Fatalf("bucket table grew to %d", len(s.buckets))
	}
	done, ok := s.enter("198.51.100.7", "synthetic-hash", now)
	if !ok {
		t.Fatal("a full table refused an unrelated reader")
	}
	done()
	// Malformed capabilities never create token buckets.
	var fresh shareIngress
	if done, ok := fresh.enter("198.51.100.8", "", now); ok {
		done()
	}
	for k := range fresh.buckets {
		if strings.HasPrefix(k, "token:") {
			t.Fatal("malformed request created a token bucket")
		}
	}
	if len(fresh.buckets) != 1 {
		t.Fatal("malformed request did not spend its source budget")
	}
}

func TestShareSourceKeyGroupsIPv6Prefix(t *testing.T) {
	a := shareSourceKey("[2001:db8:1:2:aaaa::1]:443")
	b := shareSourceKey("[2001:db8:1:2:bbbb::9]:443")
	c := shareSourceKey("[2001:db8:1:3::1]:443")
	if a != b || a == c {
		t.Fatalf("IPv6 /64 grouping wrong: %q %q %q", a, b, c)
	}
	if shareSourceKey("192.0.2.4:1234") != "192.0.2.4" || shareSourceKey("[::ffff:192.0.2.4]:1") != "192.0.2.4" {
		t.Fatal("IPv4 source key changed")
	}
}

func TestShareOriginNormalizesUppercaseDefaultPort(t *testing.T) {
	cases := []struct {
		raw  string
		want string
	}{
		{raw: "https://Share.Example.Test:443", want: "https://share.example.test"},
		{raw: "http://Share.Example.Test:80", want: "http://share.example.test"},
		{raw: "https://[2001:DB8::1]:443", want: "https://[2001:db8::1]"},
	}
	for _, tc := range cases {
		if got := canonicalShareOrigin(tc.raw); got != tc.want {
			t.Fatalf("canonicalShareOrigin(%q) = %q, want %q", tc.raw, got, tc.want)
		}
	}

	// Same-origin PublicURL and PublicOrigin differing only by host casing and default port canonicalize together
	// and run in same-origin mode (dedicated=false) so non-share routes stay on the app instead of returning 404.
	for _, pair := range [][2]string{
		{"https://Hub.Example.Test:443", "https://hub.example.test"},
		{"https://hub.example.test", "https://Hub.Example.Test:443"},
		{"http://Hub.Example.Test:80", "http://hub.example.test"},
	} {
		cfg := &Config{
			PublicURL: pair[0],
			Sharing:   &SharingConfig{PublicOrigin: pair[1]},
		}
		h := &Hub{cfg: cfg}
		want := canonicalShareOrigin(pair[1])
		if got, src, dedicated := h.sharingOriginTarget(); got != want || src != "config" || dedicated {
			t.Fatalf("sharingOriginTarget() for PublicURL=%q PublicOrigin=%q = (%q, %q, %v), want (%q, config, false)", pair[0], pair[1], got, src, dedicated, want)
		}
	}

	// A lowercase Host header sent by browsers must match a configured mixed-case default-port PublicOrigin
	// instead of falling through to the authenticated app handler.
	cfg := &Config{
		PublicURL: "https://app.example.test",
		Sharing:   &SharingConfig{PublicOrigin: "https://Share.Example.Test:443"},
	}
	cfg.dir = t.TempDir()
	h := &Hub{cfg: cfg}
	called := 0
	handler := h.sharingDispatcher(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		called++
		w.WriteHeader(http.StatusNoContent)
	}))
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "https://share.example.test/admin", nil))
	if w.Code != http.StatusNotFound || called != 0 {
		t.Fatalf("share origin request fell through to app handler: status=%d called=%d, want 404/0", w.Code, called)
	}
}

func TestInjectSharePageMeta(t *testing.T) {
	baseHTML := []byte(`<!doctype html>
<html lang="en">
  <head>
    <meta charset="UTF-8" />
    <meta name="referrer" content="no-referrer" />
    <meta name="robots" content="noindex, noarchive" />
    <title>Persona</title>
    <meta property="og:title" content="Old default" />
    <meta name="twitter:title" content="Old default" />
  </head>
  <body><main id="viewer"></main></body>
</html>`)

	// Hostile characters and regex $1 sequences must be safely HTML-escaped and kept literal.
	got := string(injectSharePageMeta(baseHTML, "  Fix $1 & <script>\"alert\"</script>\n\tnow  "))
	if !strings.Contains(got, `<title>Fix $1 &amp; &lt;script&gt;&#34;alert&#34;&lt;/script&gt; now — Persona</title>`) {
		t.Fatalf("unexpected document title: %s", got)
	}
	if !strings.Contains(got, `<meta property="og:title" content="Fix $1 &amp; &lt;script&gt;&#34;alert&#34;&lt;/script&gt; now" />`) {
		t.Fatalf("missing escaped og:title: %s", got)
	}
	if !strings.Contains(got, `<meta name="twitter:title" content="Fix $1 &amp; &lt;script&gt;&#34;alert&#34;&lt;/script&gt; now" />`) {
		t.Fatalf("missing escaped twitter:title: %s", got)
	}
	if !strings.Contains(got, `<meta property="og:description" content="A shared read-only conversation on Persona." />`) ||
		!strings.Contains(got, `<meta name="twitter:card" content="summary" />`) ||
		!strings.Contains(got, `<meta name="robots" content="noindex, noarchive" />`) ||
		!strings.Contains(got, `<meta name="referrer" content="no-referrer" />`) {
		t.Fatalf("missing required social/security meta tags: %s", got)
	}
	if strings.Contains(got, "<script>") || strings.Contains(got, "Old default") {
		t.Fatalf("unescaped or duplicate meta remained: %s", got)
	}

	// Empty title falls back cleanly to generic preview metadata.
	fallback := string(injectSharePageMeta(baseHTML, "   \n\t "))
	if !strings.Contains(fallback, `<title>Persona</title>`) ||
		!strings.Contains(fallback, `<meta property="og:title" content="Shared conversation" />`) ||
		!strings.Contains(fallback, `<meta name="twitter:title" content="Shared conversation" />`) {
		t.Fatalf("unexpected fallback metadata: %s", fallback)
	}
}

func TestShareUnavailablePagesAndFavicons(t *testing.T) {
	cfg := &Config{
		PublicURL: "https://app.example.com",
		dir:       t.TempDir(),
		Sharing:   &SharingConfig{PublicOrigin: "https://share.example.com"},
	}
	h := &Hub{cfg: cfg}
	handler := h.sharingDispatcher(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}))

	// Browser requests on invalid share-origin paths and app-origin /share paths return branded localized 404 HTML.
	for _, tc := range []struct {
		url      string
		lang     string
		wantText string
		wantIcon string
	}{
		{"https://share.example.com/", "en-US,en;q=0.9", "Link unavailable — Persona", `href="/favicon-light.png"`},
		{"https://share.example.com/share/truncated", "zh-CN,zh;q=0.9", "链接不存在或已失效", `href="/favicon.ico"`},
		{"https://share.example.com/share/", "ja-JP,ja;q=0.9", "リンクは無効です — Persona", `href="/favicon-dark.png"`},
		{"https://app.example.com/share", "en-US", "Link unavailable — Persona", `href="/app-icon-64.png"`},
		{"https://app.example.com/share/truncated", "zh-CN", "链接已失效 — Persona", `href="/app-icon-dark-64.png"`},
	} {
		req := httptest.NewRequest(http.MethodGet, tc.url, nil)
		req.Header.Set("Accept", "text/html,application/xhtml+xml,*/*;q=0.8")
		req.Header.Set("Accept-Language", tc.lang)
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, req)
		if w.Code != http.StatusNotFound {
			t.Fatalf("%s status = %d, want 404", tc.url, w.Code)
		}
		if ct := w.Header().Get("Content-Type"); !strings.HasPrefix(ct, "text/html") {
			t.Fatalf("%s Content-Type = %q, want text/html", tc.url, ct)
		}
		body := w.Body.String()
		if !strings.Contains(body, tc.wantText) || !strings.Contains(body, tc.wantIcon) {
			t.Fatalf("%s body missing %q or %q: %s", tc.url, tc.wantText, tc.wantIcon, body)
		}
		if strings.Contains(body, "Read-only snapshot") || strings.Contains(body, "只读快照") {
			t.Fatalf("%s unavailable footer must not mention Read-only snapshot", tc.url)
		}
	}

	// JSON requests and API paths keep returning JSON 404.
	for _, tc := range []struct {
		method string
		url    string
		accept string
	}{
		{http.MethodGet, "https://share.example.com/", "application/json"},
		{http.MethodGet, "https://share.example.com/share/truncated", "application/json, */*;q=0.8"},
		{http.MethodGet, "https://share.example.com/api/v1/health", "text/html"},
		{http.MethodGet, "https://app.example.com/api/public/agent-shares/invalid", "text/html"},
		{http.MethodPost, "https://share.example.com/share/truncated", "text/html"},
	} {
		req := httptest.NewRequest(tc.method, tc.url, nil)
		req.Header.Set("Accept", tc.accept)
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, req)
		if w.Code != http.StatusNotFound || !strings.HasPrefix(w.Header().Get("Content-Type"), "application/json") {
			t.Fatalf("%s %s (Accept: %s) = %d %q, want 404 JSON", tc.method, tc.url, tc.accept, w.Code, w.Header().Get("Content-Type"))
		}
	}

	// Share origin serves light, dark, and ICO Persona favicons with HTTP 200 and same-origin CSP.
	for _, tc := range []struct {
		path string
		ct   string
	}{
		{"/favicon.ico", "image/x-icon"},
		{"/favicon-light.png", "image/png"},
		{"/favicon-dark.png", "image/png"},
	} {
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "https://share.example.com"+tc.path, nil))
		if w.Code != http.StatusOK || w.Header().Get("Content-Type") != tc.ct || w.Body.Len() == 0 {
			t.Fatalf("favicon %s: status=%d ct=%q len=%d", tc.path, w.Code, w.Header().Get("Content-Type"), w.Body.Len())
		}
		if !strings.Contains(w.Header().Get("Content-Security-Policy"), "img-src 'self'") {
			t.Fatalf("share CSP must allow same-origin favicons: %s", w.Header().Get("Content-Security-Policy"))
		}
	}
}

func TestInjectSharePageMetaUnicodeCaseFold(t *testing.T) {
	baseHTML := []byte(`<!doctype html>
<html lang="en">
  <head>
    <meta charset="UTF-8" />
    <title>Persona</title>
  </head>
  <body><main id="viewer"></main></body>
</html>`)

	upperHeadHTML := []byte(`<!doctype html>
<html lang="en">
  <HEAD>
    <meta charset="UTF-8" />
    <title>Persona</title>
  </HEAD>
  <body><main id="viewer"></main></body>
</html>`)

	cases := []struct {
		name     string
		doc      []byte
		title    string
		headTag  string
		wantBody string
	}{
		{
			name:     "expanding_runes_do_not_panic_past_doc_end",
			doc:      baseHTML,
			title:    strings.Repeat("Ⱥ", 60),
			headTag:  "</head>",
			wantBody: `<body><main id="viewer"></main></body>`,
		},
		{
			name:     "expanding_runes_do_not_inject_into_body",
			doc:      baseHTML,
			title:    strings.Repeat("Ⱥ", 10),
			headTag:  "</head>",
			wantBody: `<body><main id="viewer"></main></body>`,
		},
		{
			name:     "shrinking_turkish_dotted_I_does_not_corrupt_title",
			doc:      baseHTML,
			title:    "İstanbul " + strings.Repeat("İ", 20),
			headTag:  "</head>",
			wantBody: `<body><main id="viewer"></main></body>`,
		},
		{
			name:     "shrinking_kelvin_sign_preserves_utf8_and_title",
			doc:      baseHTML,
			title:    strings.Repeat("K", 10),
			headTag:  "</head>",
			wantBody: `<body><main id="viewer"></main></body>`,
		},
		{
			name:     "uppercase_closing_head_tag_with_turkish_I",
			doc:      upperHeadHTML,
			title:    "İstanbul " + strings.Repeat("İ", 15),
			headTag:  "</HEAD>",
			wantBody: `<body><main id="viewer"></main></body>`,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := string(injectSharePageMeta(tc.doc, tc.title))
			if !utf8.ValidString(got) {
				t.Fatalf("output contains invalid UTF-8: %q", got)
			}
			wantTitle := "<title>" + tc.title + " — Persona</title>"
			if !strings.Contains(got, wantTitle) {
				t.Fatalf("title tag corrupted; want %q in:\n%s", wantTitle, got)
			}
			if !strings.Contains(got, tc.wantBody) {
				t.Fatalf("body corrupted; want %q in:\n%s", tc.wantBody, got)
			}
			ogIdx := strings.Index(got, `<meta property="og:title"`)
			headCloseIdx := strings.Index(got, tc.headTag)
			if ogIdx < 0 || headCloseIdx < 0 || ogIdx > headCloseIdx {
				t.Fatalf("og:title (idx=%d) must be injected before %s (idx=%d):\n%s", ogIdx, tc.headTag, headCloseIdx, got)
			}
			titleCloseIdx := strings.Index(got, "</title>")
			if titleCloseIdx < 0 || ogIdx < titleCloseIdx {
				t.Fatalf("og:title (idx=%d) must appear after </title> (idx=%d):\n%s", ogIdx, titleCloseIdx, got)
			}
		})
	}
}

type fakeReviewHubStore struct {
	Store
	*reviewtest.Memory
}

func newTestReviewHub(t *testing.T) (*Hub, reviewtest.Fixture) {
	t.Helper()
	mem := reviewtest.NewMemory()
	h := &Hub{
		cfg:    &Config{dir: reviewtest.SiteDir(t), PublicURL: "https://hub.example.test", Token: "master-secret-token"},
		store:  &fakeReviewHubStore{Memory: mem},
		logger: log.New(io.Discard, "", 0),
	}
	return h, reviewtest.Fixture{
		Handler: withProtocol2(h.routes()), Token: h.cfg.Token, Store: mem,
		Flush: func(window time.Duration) (int, error) {
			return h.review.digests.Flush(t.Context(), mem, reviewHost{h}, window)
		},
	}
}

func readOnlyReviewRoutes(hub *Hub) http.Handler {
	return reviewRoutesAs(hub, principal{ID: "dev1", Role: roleReadOnly})
}

func reviewRoutesAs(hub *Hub, caller principal) http.Handler {
	mux := http.NewServeMux()
	hub.reviewOwnerRoutes(mux)
	return http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		ctx := context.WithValue(request.Context(), principalKey{}, caller)
		mux.ServeHTTP(writer, request.WithContext(ctx))
	})
}

func TestReviewOwnerRejectsPairedAndExtensionCredentials(t *testing.T) {
	for _, caller := range []principal{{Role: roleFull, PairHash: "paired"}, {Role: roleFull, Extension: "extension"}} {
		response := httptest.NewRecorder()
		request := httptest.NewRequest(http.MethodGet, "/api/v1/review-shares", nil)
		reviewRoutesAs(new(Hub), caller).ServeHTTP(response, request)
		if response.Code != http.StatusForbidden || !strings.Contains(response.Body.String(), "permission_denied") {
			t.Fatalf("expected denial before store access, got %d %s", response.Code, response.Body)
		}
	}
}

func reviewNotifications(t *testing.T, hub *Hub) <-chan []byte {
	hub.push = newPusher(t.TempDir(), nil, t.Logf)
	disablePushGradingForTest(t, hub.push)
	phone := &client{device: "phone", out: make(chan []byte, 8), meta: clientMeta{features: map[string]bool{"ws_notify": true}}}
	hub.clients = map[*client]struct{}{phone: {}}
	return phone.out
}

func TestReviewRedactionInLogsAndRoutes(t *testing.T) {
	tok := "abcdefghijklmnopqrstuvwxyz0123456789ABCD"
	for _, p := range []string{
		"/r/" + tok,
		"/api/public/reviews/" + tok,
		"/api/public/reviews/" + tok + "/comments",
		"/api/public/reviews/" + tok + "/assets/asset12345",
	} {
		if got := loggedPath(p); strings.Contains(got, tok) || strings.Contains(got, "asset12345") {
			t.Fatalf("loggedPath(%q) leaked secret/id: %q", p, got)
		}
		if got := routeOf(httptest.NewRequest(http.MethodGet, p, nil)); strings.Contains(got, tok) {
			t.Fatalf("routeOf(%q) leaked secret: %q", p, got)
		}
	}

	h, _ := newTestReviewHub(t)
	var logBuf bytes.Buffer
	h.logger = log.New(&logBuf, "", 0)
	panicking := recoverPanics(h, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		panic("sensitive-panic-token-" + tok)
	}))
	w := httptest.NewRecorder()
	panicking.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/public/reviews/"+tok, nil))
	if w.Code != http.StatusInternalServerError {
		t.Fatalf("panic status = %d", w.Code)
	}
	reviewtest.AssertHeaders(t, w)
	if strings.Contains(w.Body.String(), tok) || strings.Contains(logBuf.String(), tok) {
		t.Fatal("panic response or log leaked token")
	}
}

func TestReviewLifecyclePasscodeLockRevokeAndIdentityIsolation(t *testing.T) {
	_, fixture := newTestReviewHub(t)
	reviewtest.CheckLifecycle(t, fixture)
}

func TestReviewExpirationSharingOriginAndAuthIsolation(t *testing.T) {
	hub, fixture := newTestReviewHub(t)
	hub.cfg.Sharing = &SharingConfig{PublicOrigin: "https://share.example.test"}
	fixture.Handler = withProtocol2(hub.routes())
	reviewtest.CheckExpiration(t, fixture, readOnlyReviewRoutes(hub))
}

func TestReviewQuoteAnchors(t *testing.T) {
	_, fixture := newTestReviewHub(t)
	reviewtest.CheckQuoteAnchors(t, fixture)
}

func TestReviewSignedInvitesLifecycleAndVerification(t *testing.T) {
	hub, fixture := newTestReviewHub(t)
	reviewtest.CheckInvites(t, fixture, readOnlyReviewRoutes(hub), func() []byte {
		restarted := &Hub{cfg: &Config{dir: hub.cfg.dir, Token: "different-fallback"}, logger: log.New(io.Discard, "", 0)}
		return restarted.reviewInviteKey()
	})
}

func TestReviewDigestBatchingCoalescingAndManualFlush(t *testing.T) {
	hub, fixture := newTestReviewHub(t)
	reviewtest.CheckBatching(t, fixture, reviewNotifications(t, hub))
}

func reviewManagers(t *testing.T) (*Hub, reviewtest.Fixture) {
	hub, fixture := newTestReviewHub(t)
	hub.cfg.Machines = []MachineConfig{{ID: "m-a"}, {ID: "m-b"}}
	hub.devices.assign = map[string]string{"m-a": assistantwire.AssistantID, "m-b": "mgr-b"}
	return hub, fixture
}

func TestAssistantAppReviewsBridge(t *testing.T) {
	hub, fixture := reviewManagers(t)
	reviewtest.CheckBridge(t, fixture, hub.assistantAppCall, hub.reviewInviteKey())
}

func TestAssistantAppReviewsSecondaryManagerIsolationAndPreLimitScope(t *testing.T) {
	hub, fixture := reviewManagers(t)
	reviewtest.CheckManagerScope(t, fixture, hub.assistantAppCall)
}

func TestReviewSectionLabelsSeenAndPersistentEcho(t *testing.T) {
	h, fixture := newTestReviewHub(t)
	h.store = &fakeReviewHubStore{Store: newPairStore(), Memory: fixture.Store}
	h.devices.assign = map[string]string{"m-1": assistantwire.AssistantID}
	messages := reviewNotifications(t, h)
	mgr, _ := connectInboxManager(t, h)
	var gotQuiet assistantwire.HTTPRequest
	mgr.mu.Lock()
	mgr.http = func(_ context.Context, r assistantwire.HTTPRequest) (any, error) {
		mgr.mu.Lock()
		gotQuiet = r
		mgr.mu.Unlock()
		return assistantwire.HTTPResponse{Status: http.StatusAccepted, Body: json.RawMessage(`{"kept":true}`)}, nil
	}
	mgr.mu.Unlock()

	reviewtest.CheckEcho(t, fixture, reviewSectionLabels, messages, func() (assistantwire.InboxRound, assistantwire.HTTPRequest) {
		mgr.mu.Lock()
		defer mgr.mu.Unlock()
		if len(mgr.rounds) != 1 {
			t.Fatalf("got %d inbox rounds", len(mgr.rounds))
		}
		return mgr.rounds[0], gotQuiet
	})
}

func TestReviewCenterOwnerReplyResolutionAndAnchorRecovery(t *testing.T) {
	_, fixture := newTestReviewHub(t)
	reviewtest.CheckResolution(t, fixture)
}

func TestOwnerReviewAssetEndpoint(t *testing.T) {
	_, fixture := newTestReviewHub(t)
	reviewtest.CheckOwnerAsset(t, fixture)
}

func TestReviewDigestFitsByteBudgetAndDoesNotBlockNextBatch(t *testing.T) {
	_, fixture := newTestReviewHub(t)
	reviewtest.CheckByteBudget(t, fixture, db.ReviewSnapshot{
		Title:    strings.Repeat("架构评审文档", 30),
		Markdown: "# " + strings.Repeat("重要章节标题内容", 20),
	}, db.ReviewComment{
		SectionKey:   "sec-1",
		SectionLabel: strings.Repeat("核心架构章节", 8),
		AuthorName:   "评审者",
		AuthorRole:   "reviewer",
		Visibility:   "public",
		QuoteText:    strings.Repeat("关键条款<&>", 10),
		Body:         strings.Repeat("中文多字节意见<>\"", 40),
		IPHash:       strings.Repeat("a", 64),
	})
}
