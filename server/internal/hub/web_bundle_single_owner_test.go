package hub

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/extwire"
)

func TestWebBundleSingleOwnerAPI(t *testing.T) {
	h, srv, store := newBusHub(t)
	ctx := t.Context()
	h.cfg.Token = "fixture-master-token"
	h.public.mu.Lock()
	h.public.id = randomToken() // a fresh issuer in this package's shared database
	h.public.mu.Unlock()
	webBundleManager(t, h, srv, assistantwire.AssistantID)

	const api = "/api/v1/extensions/fixture-single"
	const html = "<main>Example subpage</main>"
	dir := t.TempDir()
	var pages []string
	for _, page := range []string{"device", "master"} {
		root := filepath.Join(dir, "web", "static", page)
		if err := os.MkdirAll(root, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(root, "index.html"), []byte(html), 0o600); err != nil {
			t.Fatal(err)
		}
		pages = append(pages, fmt.Sprintf(`{"id":%q,"title":%q,"placement":"extension_page","web_bundle":{"tier":"static","entry":"index.html","files":[{"path":"index.html","sha256":"%x","bytes":%d}]}}`, page, page, sha256.Sum256([]byte(html)), len(html)))
	}
	manifest := `{"manifest_version":1,"id":"fixture-single","name":"Fixture extension","version":"1.0.0","contributes":{"ui":[` + strings.Join(pages, ",") + `]}}`
	if err := os.WriteFile(extension.ManifestPath(dir), []byte(manifest), 0o600); err != nil {
		t.Fatal(err)
	}
	do := func(want int, method, path, token, body string) map[string]any {
		t.Helper()
		code, out := call(t, srv.Config.Handler, method, path, token, body)
		if code != want {
			t.Fatalf("%s %s: got %d, want %d: %v", method, path, code, want, out)
		}
		return out
	}
	statusFor := func(path, token string) extwire.WebBundleStatus {
		t.Helper()
		request := httptest.NewRequest(http.MethodGet, path, nil)
		request.RemoteAddr = "127.0.0.1:12345"
		request.Header = http.Header{"Authorization": {"Bearer " + token}, "X-Persona-Client-Protocol": {"2"}, "X-Persona-Min-Hub-Protocol": {"1"}}
		response := httptest.NewRecorder()
		srv.Config.Handler.ServeHTTP(response, request)
		var status extwire.WebBundleStatus
		if response.Code != http.StatusOK || json.Unmarshal(response.Body.Bytes(), &status) != nil {
			t.Fatalf("GET %s: %d %s", path, response.Code, response.Body.String())
		}
		return status
	}
	devBody, _ := json.Marshal(map[string]string{"dir": dir})
	do(http.StatusOK, http.MethodPost, "/api/v1/extensions/-/dev", h.cfg.Token, string(devBody))
	web := do(http.StatusOK, http.MethodPost, "/api/v1/auth/tokens", h.cfg.Token, `{"name":"Fixture browser","kind":"web"}`)
	deviceToken, deviceID := web["token"].(string), web["id"].(string)
	if _, err := store.CreateOwnerSubject(ctx, "another-issuer", "Other owner", "fixture-admin", "Test enrollment"); err != nil {
		t.Fatal(err)
	}

	var payloadPath string
	for _, tc := range []struct{ page, ownerToken, otherToken string }{
		{"device", deviceToken, h.cfg.Token}, {"master", h.cfg.Token, deviceToken},
	} {
		ownerPath := api + "/-/web-bundles/" + tc.page
		initial := statusFor(ownerPath, tc.ownerToken)
		if initial.Identity.Owner != "hub:"+h.hubID() || initial.State != extwire.WebBundlePendingOwner || initial.Provenance != extwire.WebBundleUnsigned {
			t.Fatalf("initial status: %v", initial)
		}
		intent, _ := json.Marshal(initial.WebBundleIntent)
		if got := do(http.StatusOK, http.MethodPost, ownerPath+"/authorize", tc.ownerToken, string(intent)); got["state"] != string(extwire.WebBundleEnabled) {
			t.Fatalf("enabled status: %v", got)
		}
		payloadPath = api + "/web-bundles/" + tc.page + "/payload?digest=" + string(initial.Digest)
		for _, token := range []string{tc.ownerToken, tc.otherToken} {
			if got := do(http.StatusOK, http.MethodGet, payloadPath, token, ""); got["html"] != html {
				t.Fatalf("payload: %v", got)
			}
		}
		revoked := do(http.StatusOK, http.MethodPost, ownerPath+"/revoke", tc.ownerToken, string(intent))
		do(http.StatusConflict, http.MethodGet, payloadPath, tc.otherToken, "")
		if tc.page == "master" {
			freshIntent, _ := json.Marshal(map[string]any{"page_revision": revoked["page_revision"], "digest": revoked["digest"]})
			do(http.StatusOK, http.MethodPost, ownerPath+"/authorize", tc.otherToken, string(freshIntent))
		}
	}
	const ownerPath = api + "/-/web-bundles/master"
	makeDevice := func(role, kind string) (string, string) {
		t.Helper()
		token, id := randomToken(), randomToken()
		if err := store.CreateDeviceToken(ctx, db.DeviceToken{ID: id, Role: role, Kind: kind, Name: "Fixture device"}, hashToken(token)); err != nil {
			t.Fatal(err)
		}
		return token, id
	}
	view, _, err := h.mintViewLink(time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	pair := "jp_" + randomToken()
	if err := store.CreatePairToken(ctx, hashToken(pair), time.Now().Add(time.Minute), ""); err != nil {
		t.Fatal(err)
	}
	refused := map[string]string{"view link": view, "pairing code": pair, "extension prefix": extTokenPrefix + randomToken()}
	for _, kind := range []string{"link", "peer", "pair", "master", "manager", "extension"} {
		refused[kind], _ = makeDevice(roleFull, kind)
	}
	for _, role := range []string{roleScoped, roleExtension, rolePeer, roleAnswer, roleLink} {
		refused[role+" role"], _ = makeDevice(role, "other")
	}
	assertRefused := func(method, path, token string) {
		t.Helper()
		if got := do(http.StatusForbidden, method, path, token, ""); got["code"] != extwire.CodeWebBundleOwner {
			t.Fatalf("wrong refusal: %v", got)
		}
	}
	checkRefusals := func() {
		t.Helper()
		for name, token := range refused {
			for _, route := range []struct{ method, path string }{
				{http.MethodGet, ownerPath}, {http.MethodGet, payloadPath}, {http.MethodPost, api + "/web-bundles/master/actions/solve"},
				{http.MethodPost, api + "/web-bundles/master/queries/read"},
			} {
				code, got := call(t, srv.Config.Handler, route.method, route.path, token, "")
				if code != http.StatusForbidden || got["code"] != extwire.CodeWebBundleOwner {
					t.Errorf("%s, %s %s: got %d %v", name, route.method, route.path, code, got)
				}
			}
		}
		center := h.mesh.centerAPI.Load().(http.Handler)
		req := httptest.NewRequest(http.MethodGet, ownerPath, nil)
		req = req.WithContext(context.WithValue(req.Context(), forwardedKey{}, forwardedSource{src: sourceLAN}))
		req.Header = http.Header{"Authorization": {"Bearer " + deviceToken}, "X-Persona-Client-Protocol": {"2"}, "X-Persona-Min-Hub-Protocol": {"1"}}
		resp := httptest.NewRecorder()
		center.ServeHTTP(resp, req)
		if resp.Code != http.StatusForbidden || !strings.Contains(resp.Body.String(), extwire.CodeWebBundleOwner) {
			t.Fatalf("forwarded member request: got %d %s", resp.Code, resp.Body.String())
		}
		h.mesh.mu.Lock()
		h.mesh.running, h.mesh.group.Center = true, "fixture-other-center"
		h.mesh.mu.Unlock()
		defer func() {
			h.mesh.mu.Lock()
			h.mesh.running, h.mesh.group.Center = false, ""
			h.mesh.mu.Unlock()
		}()
		assertRefused(http.MethodGet, ownerPath, deviceToken)
		assertRefused(http.MethodGet, ownerPath, h.cfg.Token)
	}
	checkRefusals()
	staleToken, staleID := makeDevice(roleFull, "web")
	do(http.StatusOK, http.MethodGet, ownerPath, staleToken, "") // warm the HTTP credential cache
	if ok, err := store.RevokeDeviceToken(ctx, staleID); err != nil || !ok {
		t.Fatalf("revoke device in Postgres: %t %v", ok, err)
	}
	assertRefused(http.MethodGet, ownerPath, staleToken)

	owner, err := store.CreateOwnerSubject(ctx, h.hubID(), "Fixture owner", "fixture-admin", "Test enrollment")
	if err != nil {
		t.Fatal(err)
	}
	for _, token := range []string{deviceToken, h.cfg.Token} {
		assertRefused(http.MethodGet, ownerPath, token)
		assertRefused(http.MethodGet, payloadPath, token)
	}
	if _, err := store.EnrollOwner(ctx, h.hubID(), deviceID, owner.Subject, "fixture-admin", "Test enrollment", 0); err != nil {
		t.Fatal(err)
	}
	enrolled := statusFor(ownerPath, deviceToken)
	if enrolled.Identity.Owner != owner.Subject || enrolled.State != extwire.WebBundlePendingOwner || enrolled.Grant != nil {
		t.Fatalf("enrolled owner inherited the personal grant: %v", enrolled)
	}
	checkRefusals()
}
