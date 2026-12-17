package hub

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"testing"

	"github.com/nwverse/persona/server/internal/db"
)

// firstShareHub is a primary hub with no sharing owner yet, as a fresh install is, and one full browser of its owner.
func firstShareHub(t *testing.T) (*Hub, *db.DB, string, string) {
	t.Helper()
	ctx := context.Background()
	store := setupTestDB(t)
	h := newTestHub(t)
	h.store = store
	h.cfg.PublicURL = "https://app.example.test"
	if err := h.initHubID(ctx); err != nil {
		t.Fatal(err)
	}
	tok := "tok-first-" + rand.Text()
	id := "dev-first-" + rand.Text()
	if err := store.CreateDeviceToken(ctx, db.DeviceToken{ID: id, Name: "Owner Laptop", Kind: "web", Role: roleFull}, hashToken(tok)); err != nil {
		t.Fatal(err)
	}
	return h, store, id, tok
}

func shareSiteCall(t *testing.T, h *Hub, method, path, token, lang string, body any) (int, map[string]any) {
	t.Helper()
	var raw []byte
	if body != nil {
		raw, _ = json.Marshal(body)
	}
	r := httptest.NewRequest(method, "https://app.example.test"+path, bytes.NewReader(raw))
	r.Header = http.Header{"Authorization": {"Bearer " + token}, "X-Persona-Client-Protocol": {"2"}, "X-Persona-Min-Hub-Protocol": {"1"}, "Content-Type": {"application/json"}}
	r.Header.Set(ManagerHeader, devicesOwner)
	if lang != "" {
		r.Header.Set("Accept-Language", lang)
	}
	w := httptest.NewRecorder()
	h.routes().ServeHTTP(w, r)
	var out map[string]any
	_ = json.Unmarshal(w.Body.Bytes(), &out)
	return w.Code, out
}

// On a fresh single-owner hub the owner's first share needs no administrator: the device becomes the owner's, the
// owner is created with a default name in the owner's language, and both are audited (#26515).
func TestFirstShareEnrollsOwnerDeviceOnSingleOwnerHub(t *testing.T) {
	ctx := context.Background()
	h, store, id, tok := firstShareHub(t)
	issuer := h.hubID()

	code, out := shareSiteCall(t, h, http.MethodGet, "/api/v1/agent-shares?machine=m1&session_id=s1", tok, "zh-Hans", nil)
	if code == http.StatusForbidden {
		t.Fatalf("first share on a fresh hub = %d %v, want admitted", code, out)
	}
	b, err := store.OwnerBinding(ctx, issuer, id)
	if err != nil || b.Subject == nil {
		t.Fatalf("binding after first share = %+v, %v", b, err)
	}
	subjects, err := store.OwnerSubjects(ctx, issuer)
	if err != nil || len(subjects) != 1 || subjects[0].Label != "主人" { // i18n-ignore: the zh-Hans default owner name
		t.Fatalf("owner after first share = %+v, %v; want one, named in the request's language", subjects, err)
	}
	audits, err := store.OwnerEnrollmentAudits(ctx, issuer)
	if err != nil || len(audits) != 2 {
		t.Fatalf("audits = %+v, %v; want subject_created and auto_enrolled", audits, err)
	}
	for _, a := range audits {
		if a.Administrator != db.OwnerEnrollmentActorAuto {
			t.Fatalf("audit not by the automatic actor: %+v", a)
		}
	}

	// The owner's second device joins the same owner.
	tok2 := "tok-second-" + rand.Text()
	id2 := "dev-second-" + rand.Text()
	if err := store.CreateDeviceToken(ctx, db.DeviceToken{ID: id2, Name: "Owner Phone", Kind: "phone", Role: roleFull}, hashToken(tok2)); err != nil {
		t.Fatal(err)
	}
	if code, out := shareSiteCall(t, h, http.MethodGet, "/api/v1/agent-shares?machine=m1&session_id=s1", tok2, "en", nil); code == http.StatusForbidden {
		t.Fatalf("second device = %d %v", code, out)
	}
	if b2, err := store.OwnerBinding(ctx, issuer, id2); err != nil || b2.Subject == nil || *b2.Subject != *b.Subject {
		t.Fatalf("second device binding = %+v, %v", b2, err)
	}
}

// With two or more owners the boundary stays: a new device needs an administrator, and nothing is written for it.
func TestFirstShareKeepsApprovalOnMultiOwnerHub(t *testing.T) {
	ctx := context.Background()
	h, store, id, tok := firstShareHub(t)
	issuer := h.hubID()
	for _, name := range []string{"Alex", "Sam"} {
		if _, err := store.CreateOwnerSubject(ctx, issuer, name, "admin", "two members"); err != nil {
			t.Fatal(err)
		}
	}
	code, out := shareSiteCall(t, h, http.MethodGet, "/api/v1/agent-shares?machine=m1&session_id=s1", tok, "en", nil)
	if code != http.StatusForbidden || out["code"] != "owner_enrollment_required" {
		t.Fatalf("unapproved device on a multi-owner hub = %d %v, want 403 owner_enrollment_required", code, out)
	}
	if b, err := store.OwnerBinding(ctx, issuer, id); err != nil || b.Subject != nil {
		t.Fatalf("binding on a multi-owner hub = %+v, %v; want none", b, err)
	}
	// Nor can it change the hub's sharing site.
	code, out = shareSiteCall(t, h, http.MethodPut, "/api/v1/sharing/site", tok, "en", map[string]string{"origin": "https://share.example.test"})
	if code != http.StatusForbidden || out["code"] != "site_needs_admin" {
		t.Fatalf("multi-owner PUT sharing site = %d %v, want 403 site_needs_admin", code, out)
	}
	_, view := shareSiteCall(t, h, http.MethodGet, "/api/v1/sharing/site", tok, "en", nil)
	if view["can_edit"] != false || view["reason"] != "needs_admin" {
		t.Fatalf("multi-owner GET sharing site = %v", view)
	}
}

// A fresh hub with a public address shares on its own address by default; an optional separate sharing address can be
// set from the app (checked, persisted in Postgres, applied at once with dedicated isolation, and reverted to default
// when cleared). hub.json still wins when it sets one.
func TestSharingSiteSetInApp(t *testing.T) {
	ctx := context.Background()
	h, store, id, tok := firstShareHub(t)

	code, view := shareSiteCall(t, h, http.MethodGet, "/api/v1/sharing/site", tok, "en", nil)
	if code != http.StatusOK || view["origin"] != "https://app.example.test" || view["default_origin"] != "https://app.example.test" ||
		view["source"] != "default" || view["ready"] != h.publicShareBuildExists() || view["private_network"] == true || view["can_edit"] != true {
		t.Fatalf("fresh public hub sharing site = %d %v", code, view)
	}
	if h.sharingOrigin() != "https://app.example.test" {
		t.Fatalf("default sharing origin = %q, want https://app.example.test", h.sharingOrigin())
	}
	if h.publicShareBuildExists() {
		if got := h.devicesConfigFor(devicesOwner).SharePublicOrigin; got != "https://app.example.test" {
			t.Fatalf("managers handed default origin %q", got)
		}
	}

	lanHost := netip.AddrFrom4([4]byte{192, 168, 1, 10}).String()
	cgnatHost := netip.AddrFrom4([4]byte{100, 64, 1, 2}).String()
	for _, tc := range []struct{ origin, code string }{
		{"not a url at all", "site_invalid"},
		{"https://share.example.test/path", "site_invalid"},
		{"ftp://share.example.test", "site_invalid"},
		{"http://" + lanHost + ":18660", "site_private_address"},
		{"http://127.0.0.1:18660", "site_private_address"},
		{"http://localhost:18660", "site_private_address"},
		{"http://" + cgnatHost + ":18660", "site_private_address"},
		{"https://my-mac.local", "site_private_address"},
		{"https://hub.internal", "site_private_address"},
		{"http://myhost:18660", "site_private_address"},
	} {
		code, out := shareSiteCall(t, h, http.MethodPut, "/api/v1/sharing/site", tok, "en", map[string]string{"origin": tc.origin})
		if code != http.StatusBadRequest || out["code"] != tc.code {
			t.Fatalf("PUT %q = %d %v, want 400 %s", tc.origin, code, out, tc.code)
		}
		if msg, _ := out["error"].(string); msg == "" {
			t.Fatalf("PUT %q has no message: %v", tc.origin, out)
		}
	}
	if h.sharingOrigin() != "https://app.example.test" {
		t.Fatalf("a refused sharing site changed the default: %q", h.sharingOrigin())
	}

	// Setting an optional separate sharing address applies dedicated isolation at once.
	code, view = shareSiteCall(t, h, http.MethodPut, "/api/v1/sharing/site", tok, "en", map[string]string{"origin": " share.example.test/ "})
	if code != http.StatusOK || view["origin"] != "https://share.example.test" || view["default_origin"] != "https://app.example.test" ||
		view["source"] != "settings" || view["can_edit"] != true {
		t.Fatalf("PUT sharing site = %d %v", code, view)
	}
	if got, src, dedicated := h.sharingOriginTarget(); got != "https://share.example.test" || src != "settings" || !dedicated {
		t.Fatalf("sharing origin target = (%q, %q, %v)", got, src, dedicated)
	}
	if b, err := store.OwnerBinding(ctx, h.hubID(), id); err != nil || b.Subject == nil {
		t.Fatalf("setting the site did not make the device the owner's: %+v, %v", b, err)
	}
	// Dedicated separate host returns 404 on non-share paths (never reaches the app).
	called := false
	handler := h.sharingDispatcher(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { called = true }))
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "https://share.example.test/", nil))
	if called || w.Code != http.StatusNotFound {
		t.Fatalf("new sharing host fell through to the app: %d", w.Code)
	}
	if h.publicShareBuildExists() {
		if got := h.devicesConfigFor(devicesOwner).SharePublicOrigin; got != "https://share.example.test" {
			t.Fatalf("managers are handed %q", got)
		}
	}

	// A restart reads it back as dedicated.
	h2 := newTestHub(t)
	h2.store = store
	h2.cfg.PublicURL = h.cfg.PublicURL
	h2.loadSharingSite(ctx)
	if got, src, dedicated := h2.sharingOriginTarget(); got != "https://share.example.test" || src != "settings" || !dedicated {
		t.Fatalf("after a restart the sharing origin is (%q, %q, %v)", got, src, dedicated)
	}

	// Clearing it reverts to the hub's own public address by default.
	if code, view := shareSiteCall(t, h, http.MethodPut, "/api/v1/sharing/site", tok, "en", map[string]string{"origin": ""}); code != http.StatusOK ||
		view["origin"] != "https://app.example.test" || view["source"] != "default" {
		t.Fatalf("clear = %d %v", code, view)
	}
	if got, src, dedicated := h.sharingOriginTarget(); got != "https://app.example.test" || src != "default" || dedicated {
		t.Fatalf("after clear target = (%q, %q, %v)", got, src, dedicated)
	}

	// Setting the hub's own public address explicitly is allowed and stays same-origin (never locks out /).
	if code, view := shareSiteCall(t, h, http.MethodPut, "/api/v1/sharing/site", tok, "en", map[string]string{"origin": "app.example.test"}); code != http.StatusOK ||
		view["origin"] != "https://app.example.test" || view["source"] != "settings" {
		t.Fatalf("PUT own app origin = %d %v", code, view)
	}
	called = false
	w = httptest.NewRecorder()
	handler.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "https://app.example.test/", nil))
	if !called {
		t.Fatal("same-origin setting locked out the app root")
	}

	// hub.json wins and is changed there.
	h.cfg.Sharing = &SharingConfig{PublicOrigin: "https://links.example.test"}
	_, view = shareSiteCall(t, h, http.MethodGet, "/api/v1/sharing/site", tok, "en", nil)
	if view["origin"] != "https://links.example.test" || view["source"] != "config" || view["can_edit"] != false || view["reason"] != "config" {
		t.Fatalf("hub.json sharing site view = %v", view)
	}
	if code, out := shareSiteCall(t, h, http.MethodPut, "/api/v1/sharing/site", tok, "en", map[string]string{"origin": "https://share.example.test"}); code != http.StatusForbidden || out["code"] != "site_config" {
		t.Fatalf("PUT over hub.json = %d %v", code, out)
	}
	h.cfg.Sharing = nil

	// Private network mode refuses public links altogether.
	h.cfg.Security.PrivateNetworkOnly = true
	if _, code := h.checkSharingSite("https://share.example.test", nil); code != "site_private_network" {
		t.Fatalf("sharing site in private network mode = %q, want site_private_network", code)
	}
	r := httptest.NewRequest(http.MethodGet, "https://app.example.test/api/v1/sharing/site", nil)
	r.Header = http.Header{"Authorization": {"Bearer " + tok}, "X-Persona-Client-Protocol": {"2"}, "X-Persona-Min-Hub-Protocol": {"1"}}
	if ok, reason := h.sharingSiteEditor(ctx, r, false); ok || reason != "private_network" {
		t.Fatalf("editor in private network mode = %v %q", ok, reason)
	}
	pv := h.sharingSiteView(ctx, r)
	if pv.Origin != "" || pv.Ready || !pv.PrivateNetwork || pv.CanEdit || pv.Reason != "private_network" {
		t.Fatalf("private network mode view = %+v", pv)
	}
	h.cfg.Security.PrivateNetworkOnly = false

	// Published pages' origin can't be reused.
	h.cfg.Artifacts = &ArtifactsConfig{PublicOrigin: "https://pages.example.test"}
	if code, out := shareSiteCall(t, h, http.MethodPut, "/api/v1/sharing/site", tok, "en", map[string]string{"origin": "https://pages.example.test"}); code != http.StatusBadRequest || out["code"] != "site_conflict" {
		t.Fatalf("PUT over the published pages' origin = %d %v", code, out)
	}
}

// A hub configured only with a private address reports private_network=true and no default origin; saving the public
// reverse-proxy address the owner opened Persona with enables sharing in same-origin mode without locking out "/".
func TestSharingSitePrivateNetworkHubAndOneClickFix(t *testing.T) {
	ctx := context.Background()
	h, store, _, tok := firstShareHub(t)
	lanURL := "http://" + netip.AddrFrom4([4]byte{192, 168, 1, 10}).String() + ":18660"
	h.cfg.PublicURL = lanURL

	r := httptest.NewRequest(http.MethodGet, lanURL+"/api/v1/sharing/site", nil)
	r.RemoteAddr = netip.AddrFrom4([4]byte{192, 168, 1, 20}).String() + ":12345"
	r.Header = http.Header{"Authorization": {"Bearer " + tok}, "X-Persona-Client-Protocol": {"2"}, "X-Persona-Min-Hub-Protocol": {"1"}}
	w := httptest.NewRecorder()
	h.routes().ServeHTTP(w, r)
	var view map[string]any
	_ = json.Unmarshal(w.Body.Bytes(), &view)
	if w.Code != http.StatusOK || view["origin"] != "" || view["ready"] != false || view["private_network"] != true || view["can_edit"] != true {
		t.Fatalf("private hub GET sharing site = %d %v", w.Code, view)
	}

	// Saving the owner's public reverse-proxy address succeeds and stays same-origin (also after restart).
	putReq := httptest.NewRequest(http.MethodPut, "https://proxy.example.test/api/v1/sharing/site", bytes.NewReader([]byte(`{"origin":"https://proxy.example.test"}`)))
	putReq.Header = http.Header{"Authorization": {"Bearer " + tok}, "X-Persona-Client-Protocol": {"2"}, "X-Persona-Min-Hub-Protocol": {"1"}, "Origin": {"https://proxy.example.test"}, "Content-Type": {"application/json"}}
	pw := httptest.NewRecorder()
	h.routes().ServeHTTP(pw, putReq)
	var out map[string]any
	_ = json.Unmarshal(pw.Body.Bytes(), &out)
	if pw.Code != http.StatusOK || out["origin"] != "https://proxy.example.test" || out["source"] != "settings" || out["private_network"] == true {
		t.Fatalf("PUT reverse-proxy origin = %d %v", pw.Code, out)
	}
	if got, src, dedicated := h.sharingOriginTarget(); got != "https://proxy.example.test" || src != "settings" || dedicated {
		t.Fatalf("reverse-proxy target = (%q, %q, %v), want same-origin", got, src, dedicated)
	}
	appCalled := false
	disp := h.sharingDispatcher(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { appCalled = true; w.WriteHeader(http.StatusNoContent) }))
	rw := httptest.NewRecorder()
	disp.ServeHTTP(rw, httptest.NewRequest(http.MethodGet, "https://proxy.example.test/", nil))
	if !appCalled || rw.Code != http.StatusNoContent {
		t.Fatalf("same-origin reverse-proxy app root = %d (called=%v), want 204", rw.Code, appCalled)
	}

	// After a restart, the saved SameOrigin flag keeps "/" serving the app.
	h2 := newTestHub(t)
	h2.store = store
	h2.cfg.PublicURL = h.cfg.PublicURL
	h2.loadSharingSite(ctx)
	if got, src, dedicated := h2.sharingOriginTarget(); got != "https://proxy.example.test" || src != "settings" || dedicated {
		t.Fatalf("after restart reverse-proxy target = (%q, %q, %v), want same-origin", got, src, dedicated)
	}
}
