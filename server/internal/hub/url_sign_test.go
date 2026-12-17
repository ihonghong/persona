package hub

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/compat"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestURLSignRoundTripAndScoping(t *testing.T) {
	store := newReadOnlyTestStore()
	h := newTestHub(t)
	h.store = store
	devToken := "jd_urlsign_device_token_1234567890"
	devID := "dev_urlsign1"
	if err := store.CreateDeviceToken(context.Background(), db.DeviceToken{
		ID: devID, Name: "Browser", Kind: "web", Role: roleFull,
	}, hashToken(devToken)); err != nil {
		t.Fatal(err)
	}
	routes := h.routes()

	sign := func(bearer string, urls []string) *httptest.ResponseRecorder {
		body, _ := json.Marshal(map[string]any{"urls": urls})
		req := httptest.NewRequest(http.MethodPost, "/api/v1/auth/url-sign", bytes.NewReader(body))
		req.RemoteAddr = "127.0.0.1:41001"
		req.Header = http.Header{"Authorization": {"Bearer " + bearer}, "X-Persona-Client-Protocol": {"2"}, "X-Persona-Min-Hub-Protocol": {"1"}, "X-Persona-Client": {"web/1"}}
		req.Header.Set("X-Persona-Client-Protocol", "2")
		req.Header.Set("X-Persona-Min-Hub-Protocol", "1")
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		routes.ServeHTTP(rec, req)
		return rec
	}

	target := "/api/v1/machines?a=1&b=hello+world"
	rec := sign(devToken, []string{target, "/api/v1/sessions"})
	if rec.Code != http.StatusOK {
		t.Fatalf("POST /api/v1/auth/url-sign: got %d %s", rec.Code, rec.Body.String())
	}
	if cc := rec.Header().Get("Cache-Control"); cc != "no-store" {
		t.Fatalf("Cache-Control = %q, want no-store", cc)
	}
	var resp struct {
		URLs      []string `json:"urls"`
		ExpiresAt string   `json:"expires_at"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if len(resp.URLs) != 2 || resp.ExpiresAt == "" {
		t.Fatalf("unexpected response: %+v", resp)
	}
	signedTarget := resp.URLs[0]
	if strings.Contains(signedTarget, devToken) || strings.Contains(signedTarget, "token=") {
		t.Fatalf("signed URL must not contain device token: %s", signedTarget)
	}
	if !strings.Contains(signedTarget, "&sig=v1.") {
		t.Fatalf("signed URL missing v1 sig: %s", signedTarget)
	}

	// Neither a replay header nor an arbitrary client declaration may replace the signed facts.
	for _, method := range []string{http.MethodGet, http.MethodHead} {
		got := admissionRequest(routes, method, signedTarget, "", http.Header{"X-Persona-Min-Hub-Protocol": {"99"}})
		if got.Code != http.StatusOK {
			t.Fatalf("%s signed URL: got %d %s", method, got.Code, got.Body)
		}
	}
	p, ok, err := h.verifySignedURL(httptest.NewRequest(http.MethodGet, signedTarget, nil))
	if err != nil || !ok || !p.signed.Web || p.signed.ClientProtocol != 2 || p.signed.MinHubProtocol != 1 || p.signed.Build != 0 {
		t.Fatalf("signed web declaration: %+v, %v", p.signed, err)
	}

	// A signed request must pass the current policy even with compatible replay headers.
	newer, _, err := h.signURLForPrincipal(principal{Role: roleFull}, requestClient{ClientProtocol: 2, MinHubProtocol: proto.Protocol + 1}, target, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if got := admissionRequest(routes, http.MethodGet, newer, "", admissionHeaders()); got.Code != http.StatusConflict || errorResponse(t, got)["code"] != "hub_too_old" {
		t.Fatalf("replaced signed Hub requirement: %d %s", got.Code, got.Body)
	}
	if got := admissionRequest(routes, http.MethodGet, signedTarget, devToken, http.Header{"X-Persona-Min-Hub-Protocol": {"99"}}); got.Code != http.StatusConflict {
		t.Fatalf("signature overrode bearer: %d", got.Code)
	}

	// Tampering with path, query, or HTTP method must fail closed with 401.
	u, _ := url.Parse(signedTarget)
	sig := u.Query().Get("sig")
	tampered := []struct {
		name   string
		method string
		url    string
	}{
		{"wrong_path", http.MethodGet, "/api/v1/sessions?sig=" + url.QueryEscape(sig)},
		{"added_query", http.MethodGet, signedTarget + "&extra=1"},
		{"changed_query", http.MethodGet, strings.Replace(signedTarget, "a=1", "a=2", 1)},
		{"dropped_query", http.MethodGet, "/api/v1/machines?a=1&sig=" + url.QueryEscape(sig)},
		{"duplicate_sig", http.MethodGet, signedTarget + "&sig=" + url.QueryEscape(sig)},
		{"post_method", http.MethodPost, signedTarget},
		{"delete_method", http.MethodDelete, signedTarget},
		{"bad_sig", http.MethodGet, "/api/v1/machines?sig=v1.abc.def"},
		{"tampered_claims", http.MethodGet, func() string {
			parts := strings.Split(sig, ".")
			tamperedPayload := base64.RawURLEncoding.EncodeToString([]byte(`{"e":9999999999,"r":"full"}`))
			return "/api/v1/machines?a=1&b=hello+world&sig=" + url.QueryEscape(parts[0]+"."+tamperedPayload+"."+parts[2])
		}()},
		{"resign_attempt", http.MethodPost, "/api/v1/auth/url-sign?sig=" + url.QueryEscape(sig)},
	}
	for _, tc := range tampered {
		req := httptest.NewRequest(tc.method, tc.url, nil)
		req.RemoteAddr = "127.0.0.1:41001"
		w := httptest.NewRecorder()
		routes.ServeHTTP(w, req)
		if w.Code != http.StatusUnauthorized {
			t.Errorf("%s: got %d %s, want 401", tc.name, w.Code, w.Body.String())
		}
	}

	// Invalid inputs to POST /api/v1/auth/url-sign must return 400.
	badInputs := [][]string{
		{},
		{"https://example.com/api/v1/machines"},
		{"//example.com/api/v1/machines"},
		{"/machines"},
		{"/api/v1/auth/tokens"},
		{"/api/v1/admin/devices"},
		{"/api/v1/machines/../auth/tokens"},
		{"/api/v1/machines?token=abc"},
		{"/api/v1/machines?sig=abc"},
		{"/api/v1/machines#frag"},
	}
	for _, bad := range badInputs {
		w := sign(devToken, bad)
		if w.Code != http.StatusBadRequest {
			t.Errorf("sign(%v): got %d %s, want 400", bad, w.Code, w.Body.String())
		}
	}

	// Revoking the device immediately invalidates previously minted signed URLs.
	store.mu.Lock()
	store.revokedIDs[devID] = true
	store.mu.Unlock()
	h.revoked(devID)

	revokedRec := admissionRequest(routes, http.MethodGet, signedTarget, "", nil)
	if revokedRec.Code != http.StatusUnauthorized {
		t.Fatalf("GET signed URL after device revocation: got %d %s, want 401", revokedRec.Code, revokedRec.Body.String())
	}
}

func TestURLSignExpiryAndReadOnlyEnforcement(t *testing.T) {
	store := newReadOnlyTestStore()
	h := newTestHub(t)
	h.store = store
	h.cfg.Security.AllowReadOnlySessions = true
	routes := h.routes()

	// Expired signed URL fails with 401.
	expiredURL, _, err := h.signURLForPrincipal(principal{Role: roleFull}, requestClient{}, "/api/v1/machines", time.Now().UTC().Add(-urlSignTTL-time.Minute))
	if err != nil {
		t.Fatalf("sign expired URL: %v", err)
	}
	rec := admissionRequest(routes, http.MethodGet, expiredURL, "", nil)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("expired signed URL: got %d %s, want 401", rec.Code, rec.Body.String())
	}

	// Master-token signed URL is still rejected over public internet.
	masterSigned, _, err := h.signURLForPrincipal(principal{Role: roleFull}, requestClient{}, "/api/v1/machines", time.Now().UTC())
	if err != nil {
		t.Fatalf("sign master URL: %v", err)
	}
	pubReq := httptest.NewRequest(http.MethodGet, masterSigned, nil)
	pubReq.RemoteAddr = "203.0.113.5:55555"
	pubRec := httptest.NewRecorder()
	routes.ServeHTTP(pubRec, pubReq)
	if pubRec.Code != http.StatusForbidden {
		t.Fatalf("master signed URL from public IP: got %d %s, want 403", pubRec.Code, pubRec.Body.String())
	}

	// Temporary view link (roleReadOnly) can sign allowed GET routes, cannot sign file/download.
	viewTok, _, err := h.mintViewLink(10 * time.Minute)
	if err != nil {
		t.Fatalf("mintViewLink: %v", err)
	}
	signAs := func(tok string, targets []string) *httptest.ResponseRecorder {
		body, _ := json.Marshal(map[string]any{"urls": targets})
		r := httptest.NewRequest(http.MethodPost, "/api/v1/auth/url-sign", bytes.NewReader(body))
		r.RemoteAddr = "127.0.0.1:41002"
		r.Header = http.Header{"Authorization": {"Bearer " + tok}, "X-Persona-Client-Protocol": {"2"}, "X-Persona-Min-Hub-Protocol": {"1"}, "Content-Type": {"application/json"}}
		w := httptest.NewRecorder()
		routes.ServeHTTP(w, r)
		return w
	}

	okSign := signAs(viewTok, []string{"/api/v1/machines"})
	if okSign.Code != http.StatusOK {
		t.Fatalf("view link sign allowed GET: got %d %s", okSign.Code, okSign.Body.String())
	}
	var okResp struct {
		URLs []string `json:"urls"`
	}
	if err := json.Unmarshal(okSign.Body.Bytes(), &okResp); err != nil || len(okResp.URLs) != 1 {
		t.Fatalf("decode okSign: %v %s", err, okSign.Body.String())
	}
	roRec := admissionRequest(routes, http.MethodGet, okResp.URLs[0], "", nil)
	if roRec.Code != http.StatusOK {
		t.Fatalf("GET view-link signed URL: got %d %s", roRec.Code, roRec.Body.String())
	}

	deniedSign := signAs(viewTok, []string{"/api/v1/machines/m1/file/download?path=%2Fetc%2Fhosts"})
	if deniedSign.Code != http.StatusForbidden {
		t.Fatalf("view link sign forbidden file/download: got %d %s, want 403", deniedSign.Code, deniedSign.Body.String())
	}
}

func TestRelayQueryStripsSigAndToken(t *testing.T) {
	got := relayQuery("path=%2Fa.png&token=secret&sig=v1.abc.def&inline=1")
	if got != "path=%2Fa.png&inline=1" {
		t.Fatalf("relayQuery = %q, want %q", got, "path=%2Fa.png&inline=1")
	}
}

func TestWSSubprotocolAuthDoesNotLeakTokenInURLOrResponse(t *testing.T) {
	store := newReadOnlyTestStore()
	h := newTestHub(t)
	h.store = store
	devToken := "jd_ws_subproto_test_token_abcdef"
	if err := store.CreateDeviceToken(context.Background(), db.DeviceToken{
		ID: "dev_ws1", Name: "Web", Kind: "web", Role: roleFull,
	}, hashToken(devToken)); err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(h.routes())
	defer srv.Close()

	wsURL := "ws" + strings.TrimPrefix(srv.URL, "http") + "/api/v1/ws?features=sessions_list&client_protocol=2&min_hub_protocol=1"
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	authProto := wsAuthTokenPrefix + base64.RawURLEncoding.EncodeToString([]byte(devToken))
	conn, resp, err := websocket.Dial(ctx, wsURL, &websocket.DialOptions{
		Subprotocols: []string{wsAuthSubprotocol, authProto},
	})
	if err != nil {
		t.Fatalf("websocket dial with subprotocol auth failed: %v", err)
	}
	defer conn.CloseNow()

	if got := resp.Header.Get("Sec-WebSocket-Protocol"); got != wsAuthSubprotocol {
		t.Fatalf("Sec-WebSocket-Protocol response = %q, want %q", got, wsAuthSubprotocol)
	}
	if strings.Contains(resp.Header.Get("Sec-WebSocket-Protocol"), devToken) {
		t.Fatalf("response subprotocol leaked token")
	}
	hello := readFrame(t, ctx, conn)
	var features []string
	if frameType(hello) != "hello" || json.Unmarshal(hello["features"], &features) != nil || !slices.Contains(features, "url_sign") {
		t.Fatalf("hello missing url_sign: %s", hello["features"])
	}

	// Malformed persona-auth subprotocol fails closed (does not fall back to ?token=).
	badConn, badResp, badErr := websocket.Dial(ctx, wsURL+"&token="+url.QueryEscape(devToken), &websocket.DialOptions{
		Subprotocols: []string{wsAuthSubprotocol, wsAuthTokenPrefix + "!!!invalid!!!"},
	})
	if badErr == nil {
		badConn.CloseNow()
		t.Fatalf("malformed subprotocol unexpectedly succeeded")
	}
	if badResp != nil && badResp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("malformed subprotocol status = %d, want 401", badResp.StatusCode)
	}
}

func TestSessionImageRedirectResignsSignedURL(t *testing.T) {
	store := newReadOnlyTestStore()
	m := readOnlyFakeNode(t, time.Now().UTC())
	h := newTestHub(t)
	h.store = store
	h.machines = []*Machine{m}
	h.byID = map[string]*Machine{m.cfg.ID: m}
	devToken := "jd_img_redirect_token_123456"
	if err := store.CreateDeviceToken(context.Background(), db.DeviceToken{
		ID: "dev_img1", Name: "Web", Kind: "web", Role: roleFull,
	}, hashToken(devToken)); err != nil {
		t.Fatal(err)
	}
	routes := h.routes()

	// readOnlyFakeNode returns Image{Mime: "image/png", Data: ...} with Preview: 0, Version: ""
	// so requesting ?preview=256 triggers the redirect fallback to the original URL.
	signedPreview, expires, err := h.signURLForPrincipal(principal{
		ID: "dev_img1", Role: roleFull, Kind: "web", registeredDevice: true,
	}, requestClient{ClientProtocol: 2, MinHubProtocol: 1, Build: 17}, "/api/v1/sessions/m1/s1/items/i1/image?preview=256&v=old", time.Now().Add(-time.Minute))
	if err != nil {
		t.Fatalf("sign preview URL: %v", err)
	}
	rec := admissionRequest(routes, http.MethodGet, signedPreview, "", nil)
	if rec.Code != http.StatusFound {
		t.Fatalf("preview fallback status = %d %s, want 302", rec.Code, rec.Body.String())
	}
	loc := rec.Header().Get("Location")
	if strings.Contains(loc, "token=") || !strings.Contains(loc, "sig=v1.") || strings.Contains(loc, "preview=") {
		t.Fatalf("unexpected redirect Location: %s", loc)
	}
	// Follow the re-signed redirect URL — it must authenticate and return 200 image/png!
	followReq := httptest.NewRequest(http.MethodGet, loc, nil)
	followReq.RemoteAddr = "127.0.0.1:41003"
	p, ok, err := h.verifySignedURL(followReq)
	if err != nil || !ok || *p.signed != (signedClient{Exp: expires.Unix(), ClientProtocol: 2, MinHubProtocol: 1, Build: 17}) {
		t.Fatalf("redirect changed signed declaration or expiry: %+v, %v", p.signed, err)
	}
	followRec := admissionRequest(routes, http.MethodGet, loc, "", nil)
	if followRec.Code != http.StatusOK {
		t.Fatalf("follow re-signed redirect: got %d %s, want 200", followRec.Code, followRec.Body.String())
	}
	if ct := followRec.Header().Get("Content-Type"); ct != "image/png" {
		t.Fatalf("follow Content-Type = %q, want image/png", ct)
	}
	if cc := followRec.Header().Get("Cache-Control"); cc != signedNoStoreHeader {
		t.Fatalf("follow Cache-Control = %q, want %q", cc, signedNoStoreHeader)
	}
}

func TestURLSignRejectsManagerHeaderReplay(t *testing.T) {
	t.Run("rejects_manager_headers_on_signed_request", func(t *testing.T) {
		h := newTestHub(t)
		routes := h.routes()
		signed, _, err := h.signURLForPrincipal(principal{Role: roleFull}, requestClient{}, "/api/v1/machines", time.Now().UTC())
		if err != nil {
			t.Fatalf("sign: %v", err)
		}
		for name, hdr := range map[string]map[string]string{
			"manager_header":        {ManagerHeader: "m-0a0b0c"},
			"default_manager":       {ManagerHeader: assistantwire.AssistantID},
			"legacy_manager_header": {compat.HeaderName(ManagerHeader): "m-0a0b0c"},
		} {
			req := httptest.NewRequest(http.MethodGet, signed, nil)
			req.RemoteAddr = "127.0.0.1:41005"
			for k, v := range hdr {
				req.Header.Set(k, v)
			}
			rec := httptest.NewRecorder()
			routes.ServeHTTP(rec, req)
			if rec.Code != http.StatusUnauthorized {
				t.Fatalf("%s: got %d %s, want 401", name, rec.Code, rec.Body.String())
			}
		}
	})

	t.Run("two_managers_bus_routing", func(t *testing.T) {
		h, srv, _ := newBusHub(t)
		_ = connectFakeManager(t, h, srv, assistantwire.AssistantID)
		_ = connectFakeManager(t, h, srv, "m-0a0b0c")

		sign := func(target string) string {
			t.Helper()
			signed, _, err := h.signURLForPrincipal(principal{Role: roleFull}, requestClient{}, target, time.Now().UTC())
			if err != nil {
				t.Fatalf("sign %s: %v", target, err)
			}
			return signed
		}
		doSigned := func(rawURL string, headers map[string]string) (int, map[string]any) {
			t.Helper()
			req, err := http.NewRequest(http.MethodGet, srv.URL+rawURL, nil)
			if err != nil {
				t.Fatal(err)
			}
			for k, v := range headers {
				req.Header.Set(k, v)
			}
			resp, err := srv.Client().Do(req)
			if err != nil {
				t.Fatal(err)
			}
			defer resp.Body.Close()
			var body map[string]any
			_ = json.NewDecoder(resp.Body).Decode(&body)
			return resp.StatusCode, body
		}

		defaultSigned := sign("/api/v1/assistant")
		if code, out := doSigned(defaultSigned, nil); code != http.StatusOK || out["who"] != assistantwire.AssistantID {
			t.Fatalf("signed default manager: code=%d body=%v", code, out)
		}
		for name, hdr := range map[string]map[string]string{
			"other_manager_header":   {ManagerHeader: "m-0a0b0c"},
			"default_manager_header": {ManagerHeader: assistantwire.AssistantID},
			"legacy_manager_header":  {compat.HeaderName(ManagerHeader): "m-0a0b0c"},
		} {
			if code, out := doSigned(defaultSigned, hdr); code != http.StatusUnauthorized {
				t.Fatalf("%s: got %d %v, want 401", name, code, out)
			}
		}

		// Query-selected manager is bound by the MAC and works without a manager header.
		otherSigned := sign("/api/v1/assistant?manager=m-0a0b0c")
		if code, out := doSigned(otherSigned, nil); code != http.StatusOK || out["who"] != "m-0a0b0c" {
			t.Fatalf("signed query manager: code=%d body=%v", code, out)
		}
		if code, out := doSigned(otherSigned, map[string]string{ManagerHeader: assistantwire.AssistantID}); code != http.StatusUnauthorized {
			t.Fatalf("query-signed replay with manager header: got %d %v, want 401", code, out)
		}
		tampered := strings.Replace(otherSigned, "manager=m-0a0b0c", "manager="+assistantwire.AssistantID, 1)
		if code, out := doSigned(tampered, nil); code != http.StatusUnauthorized {
			t.Fatalf("tampered query manager: got %d %v, want 401", code, out)
		}
	})
}

func TestURLSignCacheControlPrivateNoStore(t *testing.T) {
	// 1. file/download and file/thumb (both 200 and 304) must return Cache-Control: private, no-store on signed requests,
	// while Bearer requests preserve private, max-age=86400 on thumbnails.
	f := &downloadNode{data: []byte("hello signed file"), mime: "image/png", name: "photo.png"}
	h, _ := downloadFixture(t, f)
	routes := h.routes()
	p := principal{Role: roleFull}

	do := func(target string, bearer string, extraHeaders map[string]string) *httptest.ResponseRecorder {
		headers := make(http.Header)
		headers.Set("X-Persona-Client-Protocol", "2")
		headers.Set("X-Persona-Min-Hub-Protocol", "1")
		for k, v := range extraHeaders {
			headers.Set(k, v)
		}
		return admissionRequest(routes, http.MethodGet, target, bearer, headers)
	}

	signedDL, _, err := h.signURLForPrincipal(p, requestClient{ClientProtocol: 2, MinHubProtocol: 1}, "/api/v1/machines/m1/file/download?path=photo.png&cwd=/work&inline=1", time.Now().UTC())
	if err != nil {
		t.Fatalf("sign download: %v", err)
	}
	dlRec := do(signedDL, "", nil)
	if dlRec.Code != http.StatusOK || dlRec.Header().Get("Cache-Control") != signedNoStoreHeader {
		t.Fatalf("signed download: status=%d Cache-Control=%q, want 200 %q", dlRec.Code, dlRec.Header().Get("Cache-Control"), signedNoStoreHeader)
	}
	if rec := do(signedDL, "", map[string]string{"Range": "bytes=0-4"}); rec.Code != http.StatusPartialContent || rec.Body.String() != "hello" || rec.Header().Get("Cache-Control") != signedNoStoreHeader {
		t.Fatalf("signed range: %d %q", rec.Code, rec.Body.String())
	}
	// Two-machine swap: replaying m1's signature against m2 must fail with 401.
	swappedMachine := strings.Replace(signedDL, "/machines/m1/", "/machines/m2/", 1)
	if swapRec := do(swappedMachine, "", nil); swapRec.Code != http.StatusUnauthorized {
		t.Fatalf("machine-swapped signed download: status=%d, want 401", swapRec.Code)
	}

	thumbTarget := "/api/v1/machines/m1/file/thumb?path=photo.png&cwd=/work&size=256"
	signedThumb, _, err := h.signURLForPrincipal(p, requestClient{ClientProtocol: 2, MinHubProtocol: 1}, thumbTarget, time.Now().UTC())
	if err != nil {
		t.Fatalf("sign thumb: %v", err)
	}
	if rec := do(signedThumb, "", nil); rec.Code != http.StatusOK || rec.Header().Get("Cache-Control") != signedNoStoreHeader {
		t.Fatalf("signed thumb 200: status=%d Cache-Control=%q, want 200 %q", rec.Code, rec.Header().Get("Cache-Control"), signedNoStoreHeader)
	}
	if rec := do(signedThumb, "", map[string]string{"If-None-Match": `"r1-256"`}); rec.Code != http.StatusNotModified || rec.Header().Get("Cache-Control") != signedNoStoreHeader {
		t.Fatalf("signed thumb 304: status=%d Cache-Control=%q, want 304 %q", rec.Code, rec.Header().Get("Cache-Control"), signedNoStoreHeader)
	}
	if rec := do(thumbTarget, h.cfg.Token, nil); rec.Code != http.StatusOK || rec.Header().Get("Cache-Control") != "private, max-age=86400" {
		t.Fatalf("bearer thumb 200: status=%d Cache-Control=%q, want 200 private, max-age=86400", rec.Code, rec.Header().Get("Cache-Control"))
	}

	// 2. session image must return private, no-store on signed requests while Bearer keeps immutable caching.
	imgNode := readOnlyFakeNode(t, time.Now().UTC())
	hImg := newTestHub(t)
	hImg.machines = []*Machine{imgNode}
	hImg.byID = map[string]*Machine{imgNode.cfg.ID: imgNode}
	imgRoutes := hImg.routes()
	imgTarget := "/api/v1/sessions/m1/s1/items/i1/image"
	signedImg, _, err := hImg.signURLForPrincipal(p, requestClient{ClientProtocol: 2, MinHubProtocol: 1}, imgTarget, time.Now().UTC())
	if err != nil {
		t.Fatalf("sign session image: %v", err)
	}
	signedImgRec := admissionRequest(imgRoutes, http.MethodGet, signedImg, "", nil)
	if signedImgRec.Code != http.StatusOK || signedImgRec.Header().Get("Cache-Control") != signedNoStoreHeader {
		t.Fatalf("signed session image: status=%d Cache-Control=%q, want 200 %q", signedImgRec.Code, signedImgRec.Header().Get("Cache-Control"), signedNoStoreHeader)
	}
	bearerImgRec := admissionRequest(imgRoutes, http.MethodGet, imgTarget, hImg.cfg.Token, http.Header{"X-Persona-Client-Protocol": {"2"}, "X-Persona-Min-Hub-Protocol": {"1"}})
	if bearerImgRec.Code != http.StatusOK || bearerImgRec.Header().Get("Cache-Control") != "private, max-age=31536000, immutable" {
		t.Fatalf("bearer session image: status=%d Cache-Control=%q, want 200 immutable", bearerImgRec.Code, bearerImgRec.Header().Get("Cache-Control"))
	}

	// 3. Forwarded manager media route (/api/v1/remote-image) whose manager answers Cache-Control: private, max-age=86400
	// must be rewritten to private, no-store on signed requests while Bearer keeps the manager's Cache-Control.
	t.Run("remote_image_forwarded", func(t *testing.T) {
		hb, srv, _ := newBusHub(t)
		busTok := busToken(t, hb, assistantwire.AssistantID, assistantwire.AssistantID)
		mgrBus := dialRawBusWith(t, srv, busTok, func(ctx context.Context, method string, params json.RawMessage) (any, error) {
			if method == assistantwire.MethodHTTP {
				return assistantwire.HTTPResponse{
					Status: http.StatusOK,
					Header: map[string][]string{
						"Content-Type":  {"image/png"},
						"Cache-Control": {"private, max-age=86400"},
					},
					Body: []byte("png"),
				}, nil
			}
			return nil, nil
		})
		if err := mgrBus.call("manager.hello", map[string]any{"id": assistantwire.AssistantID}, nil); err != nil {
			t.Fatal(err)
		}
		remoteTarget := "/api/v1/remote-image?size=512&url=" + url.QueryEscape("https://example.com/pic.png")
		signedRemote, _, err := hb.signURLForPrincipal(p, requestClient{ClientProtocol: 2, MinHubProtocol: 1}, remoteTarget, time.Now().UTC())
		if err != nil {
			t.Fatalf("sign remote-image: %v", err)
		}
		signedRemoteResp, err := srv.Client().Get(srv.URL + signedRemote)
		if err != nil {
			t.Fatal(err)
		}
		defer signedRemoteResp.Body.Close()
		if signedRemoteResp.StatusCode != http.StatusOK || signedRemoteResp.Header.Get("Cache-Control") != signedNoStoreHeader {
			t.Fatalf("signed remote-image: status=%d Cache-Control=%q, want 200 %q", signedRemoteResp.StatusCode, signedRemoteResp.Header.Get("Cache-Control"), signedNoStoreHeader)
		}

		bearerRemoteReq, _ := http.NewRequest(http.MethodGet, srv.URL+remoteTarget, nil)
		bearerRemoteReq.Header = http.Header{"Authorization": {"Bearer " + hb.cfg.Token}, "X-Persona-Client-Protocol": {"2"}, "X-Persona-Min-Hub-Protocol": {"1"}}
		bearerRemoteResp, err := srv.Client().Do(bearerRemoteReq)
		if err != nil {
			t.Fatal(err)
		}
		defer bearerRemoteResp.Body.Close()
		if bearerRemoteResp.StatusCode != http.StatusOK || bearerRemoteResp.Header.Get("Cache-Control") != "private, max-age=86400" {
			t.Fatalf("bearer remote-image: status=%d Cache-Control=%q, want 200 private, max-age=86400", bearerRemoteResp.StatusCode, bearerRemoteResp.Header.Get("Cache-Control"))
		}
	})
}
