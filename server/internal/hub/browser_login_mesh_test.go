package hub

import (
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/passwordpake"
)

func meshJSONCall(t *testing.T, mh *testHub, method, path, token string, body any, headers map[string]string) (int, http.Header, map[string]any) {
	t.Helper()
	var reader io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		reader = strings.NewReader(string(b))
	}
	req, err := http.NewRequest(method, mh.srv.URL+path, reader)
	if err != nil {
		t.Fatal(err)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	req.Header.Set("X-Persona-Client-Protocol", "2")
	req.Header.Set("X-Persona-Min-Hub-Protocol", "1")
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	resp, err := mh.srv.Client().Do(req)
	if err != nil {
		t.Fatalf("%s %s: %v", method, path, err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	var out map[string]any
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &out); err != nil {
			t.Fatalf("%s %s: status=%d decode %q: %v", method, path, resp.StatusCode, string(raw), err)
		}
	}
	return resp.StatusCode, resp.Header, out
}

func TestMeshMemberBrowserQRSignInAndHubName(t *testing.T) {
	center := startTestHub(t, hubA, "Home Studio", nil, nil)
	member := startTestHub(t, hubB, "Entry Hub", nil, nil)
	joinAtCenter(t, member, center, center.id())

	// Issue a phone full-device credential on center (the owner's phone).
	code, _, phone := meshJSONCall(t, center, http.MethodPost, "/api/v1/auth/tokens", center.h.cfg.Token,
		map[string]any{"name": "Owner Phone", "kind": "phone"}, nil)
	if code != http.StatusOK {
		t.Fatalf("create phone token: %d %+v", code, phone)
	}
	phoneToken := phone["token"].(string)

	// 1. GET /api/v1/auth/password/state through member forwards to center and returns center's hub_name and hub_id.
	code, hdr, state := meshJSONCall(t, member, http.MethodGet, "/api/v1/auth/password/state", "", nil, nil)
	if code != http.StatusOK {
		t.Fatalf("member password state: status=%d body=%+v", code, state)
	}
	if state["hub_name"] != "Home Studio" || state["hub_id"] != center.id() || state["enabled"] != false {
		t.Fatalf("member password state = %+v, want hub_name=Home Studio hub_id=%s enabled=false", state, center.id())
	}
	if got := hdr.Values("Cache-Control"); !slices.Equal(got, []string{"no-store"}) {
		t.Fatalf("Cache-Control = %v, want single [no-store]", got)
	}
	if got := hdr.Values("Referrer-Policy"); !slices.Equal(got, []string{"no-referrer"}) {
		t.Fatalf("Referrer-Policy = %v, want single [no-referrer]", got)
	}

	// 2. Full Browser QR sign-in via member hub, approved by phone via member hub.
	memberOrigin := map[string]string{
		"Origin":         member.srv.URL,
		"Sec-Fetch-Site": "same-origin",
	}
	code, hdr, start := meshJSONCall(t, member, http.MethodPost, "/api/v1/auth/browser-login/start", "",
		map[string]any{"name": "Web (Chrome · Entry)"}, memberOrigin)
	if code != http.StatusOK {
		t.Fatalf("member browser-login start: status=%d body=%+v", code, start)
	}
	if got := hdr.Values("Cache-Control"); !slices.Equal(got, []string{"no-store"}) {
		t.Fatalf("start Cache-Control = %v, want single [no-store]", got)
	}
	qrURL, _ := start["url"].(string)
	parsedURL, err := url.Parse(qrURL)
	if err != nil {
		t.Fatalf("parse qr url %q: %v", qrURL, err)
	}
	if parsedURL.Query().Get("hub") != center.id() {
		t.Fatalf("qr url hub = %q, want center hub id %q (url=%q)", parsedURL.Query().Get("hub"), center.id(), qrURL)
	}
	qrMap, _ := start["qr"].(map[string]any)
	qrRows, _ := qrMap["rows"].([]any)
	if len(qrRows) == 0 {
		t.Fatalf("expected non-empty qr.rows, got %+v", start["qr"])
	}

	reqID := start["id"].(string)
	secret := start["secret"].(string)

	code, _, poll := meshJSONCall(t, member, http.MethodPost, "/api/v1/auth/browser-login/poll", "",
		map[string]any{"id": reqID, "secret": secret}, memberOrigin)
	if code != http.StatusOK || poll["state"] != "pending" {
		t.Fatalf("member poll pending: %d %+v", code, poll)
	}

	// Member hub master token must NOT be allowed to approve browser sign-in.
	code, _, deniedMaster := meshJSONCall(t, member, http.MethodPost, "/api/v1/auth/browser-login/approve", member.h.cfg.Token,
		map[string]any{"id": reqID, "hub": center.id(), "allow": true, "show_number": true}, nil)
	if code != http.StatusForbidden {
		t.Fatalf("member master token approve should be 403, got %d %+v", code, deniedMaster)
	}

	// Phone inspects and allows via member hub.
	code, _, inspect := meshJSONCall(t, member, http.MethodPost, "/api/v1/auth/browser-login/approve", phoneToken,
		map[string]any{"id": reqID, "hub": center.id()}, nil)
	if code != http.StatusOK || inspect["state"] != "scanned" {
		t.Fatalf("member phone inspect: %d %+v", code, inspect)
	}
	code, _, allowed := meshJSONCall(t, member, http.MethodPost, "/api/v1/auth/browser-login/approve", phoneToken,
		map[string]any{"id": reqID, "hub": center.id(), "allow": true, "show_number": true}, nil)
	if code != http.StatusOK || allowed["state"] != "confirm" {
		t.Fatalf("member phone allow: %d %+v", code, allowed)
	}
	number, _ := allowed["number"].(string)
	if !regexp.MustCompile(`^[1-9][0-9]$`).MatchString(number) {
		t.Fatalf("unexpected confirmation number %q", number)
	}

	// Browser confirms via member hub and receives a full web credential for the center owner.
	code, _, confirmed := meshJSONCall(t, member, http.MethodPost, "/api/v1/auth/browser-login/confirm", "",
		map[string]any{"id": reqID, "secret": secret, "number": number}, memberOrigin)
	if code != http.StatusOK || confirmed["state"] != "approved" {
		t.Fatalf("member confirm: %d %+v", code, confirmed)
	}
	webToken, _ := confirmed["token"].(string)
	webID, _ := confirmed["id"].(string)
	if !strings.HasPrefix(webToken, "jd_") || webID == "" {
		t.Fatalf("unexpected issued web credential: %+v", confirmed)
	}

	// Issued web credential works on BOTH member and center hubs (same owner).
	for _, tc := range []struct {
		label string
		mh    *testHub
	}{{"member", member}, {"center", center}} {
		code, _, toks := meshJSONCall(t, tc.mh, http.MethodGet, "/api/v1/auth/tokens", webToken, nil, nil)
		if code != http.StatusOK || toks["current"] != webID {
			t.Fatalf("%s auth/tokens with issued browser token: %d %+v", tc.label, code, toks)
		}
	}

	// 3. Browser QR started on member can also be approved directly by a phone talking to center.
	code, _, start2 := meshJSONCall(t, member, http.MethodPost, "/api/v1/auth/browser-login/start", "",
		map[string]any{"name": "Web (Safari · Entry)"}, memberOrigin)
	if code != http.StatusOK {
		t.Fatalf("second member start: %d %+v", code, start2)
	}
	code, _, allowed2 := meshJSONCall(t, center, http.MethodPost, "/api/v1/auth/browser-login/approve", phoneToken,
		map[string]any{"id": start2["id"], "hub": center.id(), "allow": true, "show_number": true}, nil)
	if code != http.StatusOK || allowed2["state"] != "confirm" {
		t.Fatalf("center phone allow for member-started QR: %d %+v", code, allowed2)
	}
	code, _, confirmed2 := meshJSONCall(t, member, http.MethodPost, "/api/v1/auth/browser-login/confirm", "",
		map[string]any{"id": start2["id"], "secret": start2["secret"], "number": allowed2["number"]}, memberOrigin)
	if code != http.StatusOK || confirmed2["state"] != "approved" {
		t.Fatalf("member confirm after center approval: %d %+v", code, confirmed2)
	}

	// 4. Cross-origin and cross-site writes are rejected at member ingress before forwarding.
	for _, tc := range []struct {
		name    string
		path    string
		headers map[string]string
	}{
		{"browser-login bad origin", "/api/v1/auth/browser-login/start", map[string]string{"Origin": "https://evil.example"}},
		{"browser-login cross-site", "/api/v1/auth/browser-login/start", map[string]string{"Origin": member.srv.URL, "Sec-Fetch-Site": "cross-site"}},
		{"password bad origin", "/api/v1/auth/password/start", map[string]string{"Origin": "https://evil.example"}},
	} {
		code, _, body := meshJSONCall(t, member, http.MethodPost, tc.path, "", map[string]any{"name": "Bad"}, tc.headers)
		if code != http.StatusForbidden || body["code"] != "csrf" {
			t.Fatalf("%s: got %d %+v, want 403 csrf", tc.name, code, body)
		}
	}

	// 5. Plaintext non-loopback password/state is rejected at member ingress with 403 tls_required.
	plainReq := httptest.NewRequest(http.MethodGet, "/api/v1/auth/password/state", nil)
	plainReq.RemoteAddr = "198.51.100.20:1234"
	plainW := httptest.NewRecorder()
	member.h.routes().ServeHTTP(plainW, plainReq)
	if plainW.Code != http.StatusForbidden || !strings.Contains(plainW.Body.String(), `"tls_required"`) {
		t.Fatalf("member non-TLS password state: %d %s", plainW.Code, plainW.Body.String())
	}
}

func TestMeshMemberPasswordLoginFlow(t *testing.T) {
	center := startTestHub(t, hubA, "Home Studio", nil, nil)
	member := startTestHub(t, hubB, "Entry Hub", nil, nil)
	joinAtCenter(t, member, center, center.id())

	// Seed an enabled OPAQUE client password record directly on the center store.
	const testPassword = "correct-horse-battery-staple"
	server, keys, err := passwordpake.NewServer(center.id())
	if err != nil {
		t.Fatal(err)
	}
	client, err := passwordpake.Configuration().Client()
	if err != nil {
		t.Fatal(err)
	}
	regReq, err := client.RegistrationInit([]byte(testPassword))
	if err != nil {
		t.Fatal(err)
	}
	credID := []byte("cred-mesh-test")
	regResp, err := server.RegistrationResponse(regReq, credID, nil)
	if err != nil {
		t.Fatal(err)
	}
	record, _, err := client.RegistrationFinalize(regResp, passwordpake.ClientIdentity, []byte(passwordpake.ServerIdentity(center.id())))
	if err != nil {
		t.Fatal(err)
	}
	ok, _, err := center.store.SaveClientPassword(t.Context(), db.ClientPassword{
		Enabled:      true,
		Revision:     "rev-1",
		CredentialID: credID,
		ServerKeys:   keys,
		Record:       record.Serialize(),
	}, "", false)
	if err != nil || !ok {
		t.Fatalf("seed client password: ok=%v err=%v", ok, err)
	}

	// Member reports enabled=true and center's hub_name / hub_id.
	code, _, state := meshJSONCall(t, member, http.MethodGet, "/api/v1/auth/password/state", "", nil, nil)
	if code != http.StatusOK || state["enabled"] != true || state["hub_name"] != "Home Studio" || state["hub_id"] != center.id() {
		t.Fatalf("member password state (enabled): %d %+v", code, state)
	}

	// Run full OPAQUE login through the member hub.
	memberOrigin := map[string]string{
		"Origin":         member.srv.URL,
		"Sec-Fetch-Site": "same-origin",
	}
	loginClient, err := passwordpake.Configuration().Client()
	if err != nil {
		t.Fatal(err)
	}
	ke1, err := loginClient.GenerateKE1([]byte(testPassword))
	if err != nil {
		t.Fatal(err)
	}
	code, _, start := meshJSONCall(t, member, http.MethodPost, "/api/v1/auth/password/start", "", map[string]any{
		"message": ke1.Serialize(),
		"name":    "Web (Entry Password)",
		"kind":    "web",
	}, memberOrigin)
	if code != http.StatusOK {
		t.Fatalf("member password start: %d %+v", code, start)
	}
	ke2Raw, err := base64.StdEncoding.DecodeString(start["message"].(string))
	if err != nil {
		t.Fatal(err)
	}
	ke2, err := loginClient.Deserialize.KE2(ke2Raw)
	if err != nil {
		t.Fatal(err)
	}
	ke3, _, _, err := loginClient.GenerateKE3(ke2, passwordpake.ClientIdentity, []byte(start["identity"].(string)))
	if err != nil {
		t.Fatal(err)
	}
	code, _, finish := meshJSONCall(t, member, http.MethodPost, "/api/v1/auth/password/finish", "", map[string]any{
		"session": start["session"],
		"message": ke3.Serialize(),
	}, memberOrigin)
	if code != http.StatusOK {
		t.Fatalf("member password finish: %d %+v", code, finish)
	}
	webToken, _ := finish["token"].(string)
	webID, _ := finish["id"].(string)
	if !strings.HasPrefix(webToken, "jd_") || finish["hub_id"] != center.id() {
		t.Fatalf("unexpected password finish payload: %+v", finish)
	}

	// The password-issued device token authenticates on both member and center hubs.
	for _, tc := range []struct {
		label string
		mh    *testHub
	}{{"member", member}, {"center", center}} {
		code, _, toks := meshJSONCall(t, tc.mh, http.MethodGet, "/api/v1/auth/tokens", webToken, nil, nil)
		if code != http.StatusOK || toks["current"] != webID {
			t.Fatalf("%s auth/tokens with password-issued token: %d %+v", tc.label, code, toks)
		}
	}
}
