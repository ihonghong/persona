package hub

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/extwire"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestViewLinkMintAndReadOnlyEnforcement(t *testing.T) {
	h := newTestHub(t)
	h.cfg.PublicURL = "https://hub.example.test"
	h.cfg.Security.AllowReadOnlySessions = false // off on purpose: DM view links do not require admin readonly switch
	store := newReadOnlyTestStore()
	h.store = store
	h.bus.idents = &memIdents{}
	m := readOnlyFakeNode(t, time.Now().UTC())
	m.hub = h
	m.sessions = []proto.Session{{SessionID: "s1", MachineID: "m1", Title: "Main chat", Assistant: true}}
	h.machines = []*Machine{m}
	h.byID["m1"] = m
	mux := h.routes()
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)

	connectGuardManager(t, h, srv.URL, "assistant", func(method string, _ json.RawMessage) (any, error) {
		if method == assistantwire.MethodHTTP {
			return assistantwire.HTTPResponse{
				Status: http.StatusOK,
				Header: map[string][]string{"Content-Type": {"application/json"}},
				Body:   []byte(`{"ok":true}`),
			}, nil
		}
		return nil, fmt.Errorf("test manager does not handle %s", method)
	})

	// Mint via the internal AppHub bus call (same path extmgr uses).
	raw, handled, err := h.extAppCall(context.Background(), assistantwire.AssistantID, assistantwire.AppCall{
		AppID:  extwire.AppHub,
		Method: extwire.HubViewLinkMint,
		Params: json.RawMessage(`{}`),
	})
	if err != nil || !handled {
		t.Fatalf("extAppCall(%s): handled=%v err=%v", extwire.HubViewLinkMint, handled, err)
	}
	var minted viewLinkMintResponse
	if err := json.Unmarshal(raw, &minted); err != nil {
		t.Fatalf("decode view link reply: %v (%s)", err, raw)
	}
	if !strings.HasPrefix(minted.Token, viewLinkPrefix) {
		t.Fatalf("token = %q, want prefix %q", minted.Token, viewLinkPrefix)
	}
	if time.Until(minted.ExpiresAt) <= 3*time.Hour || time.Until(minted.ExpiresAt) > viewLinkMaxTTL+time.Minute {
		t.Fatalf("expires_at = %v, want ~4h from now", minted.ExpiresAt)
	}

	// View link is ephemeral in-memory: never written to device_tokens.
	if list, err := store.DeviceTokens(context.Background()); err != nil || len(list) != 0 {
		t.Fatalf("device_tokens polluted: len=%d err=%v", len(list), err)
	}

	// Read-only allowed routes work even when security.allow_readonly_sessions is false.
	for _, path := range []string{
		"/api/v1/machines",
		"/api/v1/assistant",
		"/api/v1/assistant/conversations/s1/feed",
		"/api/v1/sessions/m1/s1/items",
		"/api/v1/todos",
	} {
		rec := doReadOnlyReq(t, mux, http.MethodGet, path, minted.Token, "", "127.0.0.1:41001", nil, nil)
		if rec.Code == http.StatusUnauthorized || rec.Code == http.StatusForbidden {
			t.Fatalf("GET %s with view link: got %d %s, want allowed", path, rec.Code, rec.Body.String())
		}
	}

	// Cannot exchange for a permanent credential or write anything.
	for _, tc := range []struct{ method, path string }{
		{http.MethodPost, "/api/v1/auth/tokens"},
		{http.MethodPost, "/api/v1/auth/pair-codes"},
		{http.MethodPost, "/api/v1/sessions/m1/s1/messages"},
		{http.MethodPost, "/api/v1/todos"},
		{http.MethodPost, "/api/v1/interactions/ix1/resolve"},
		{http.MethodGet, "/api/v1/auth/tokens"},
		{http.MethodGet, "/api/v1/machines/m1/files/list"},
		{http.MethodGet, "/api/v1/mail/accounts"},
	} {
		rec := doReadOnlyReq(t, mux, tc.method, tc.path, minted.Token, `{}`, "127.0.0.1:41001", nil, nil)
		if rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), "readonly_forbidden") {
			t.Fatalf("%s %s with view link: got %d %s, want 403 readonly_forbidden", tc.method, tc.path, rec.Code, rec.Body.String())
		}
	}

	// Invalid TTL rejected.
	if _, _, err := h.extAppCall(context.Background(), assistantwire.AssistantID, assistantwire.AppCall{
		AppID:  extwire.AppHub,
		Method: extwire.HubViewLinkMint,
		Params: json.RawMessage(`{"ttl_seconds":999999}`),
	}); err == nil {
		t.Fatal("expected error for TTL above maximum")
	}
}

func TestViewLinkWebSocketHelloAndExpiry(t *testing.T) {
	h := newTestHub(t)
	h.cfg.Security.AllowReadOnlySessions = false
	h.store = newReadOnlyTestStore()
	mux := h.routes()
	srv := httptest.NewServer(mux)
	defer srv.Close()

	tok, _, err := h.mintViewLink(400 * time.Millisecond)
	if err != nil {
		t.Fatalf("mintViewLink: %v", err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	wsURL := "ws" + strings.TrimPrefix(srv.URL, "http") + "/api/v1/ws?token=" + tok
	conn, _, err := websocket.Dial(ctx, wsURL, &websocket.DialOptions{HTTPHeader: http.Header{"X-Persona-Client-Protocol": {"2"}, "X-Persona-Min-Hub-Protocol": {"1"}}})
	if err != nil {
		t.Fatalf("dial ws with view link: %v", err)
	}
	defer conn.CloseNow()

	_, data, err := conn.Read(ctx)
	if err != nil {
		t.Fatalf("read hello: %v", err)
	}
	var hello struct {
		Type      string `json:"type"`
		ReadOnly  bool   `json:"read_only"`
		ExpiresAt string `json:"expires_at"`
	}
	if err := json.Unmarshal(data, &hello); err != nil {
		t.Fatalf("unmarshal hello: %v", err)
	}
	if hello.Type != "hello" || !hello.ReadOnly || hello.ExpiresAt == "" {
		t.Fatalf("hello = %+v, want read_only=true and non-empty expires_at", hello)
	}

	// Wait for expiry close code 4001.
	for {
		_, _, err = conn.Read(ctx)
		if err != nil {
			if code := websocket.CloseStatus(err); code != wsCloseReadOnlyExpired {
				t.Fatalf("expired view link WS close code = %d (%v), want %d", code, err, wsCloseReadOnlyExpired)
			}
			break
		}
	}

	// After expiry, HTTP requests with the same token return 401.
	rec := doReadOnlyReq(t, mux, http.MethodGet, "/api/v1/machines", tok, "", "127.0.0.1:41002", nil, nil)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("expired view link HTTP status = %d, want 401", rec.Code)
	}
}

func TestViewLinkSurvivesReadOnlySessionsSwitchOff(t *testing.T) {
	h := newTestHub(t)
	h.cfg.Security.AllowReadOnlySessions = true
	h.store = newReadOnlyTestStore()
	mux := h.routes()
	srv := httptest.NewServer(mux)
	defer srv.Close()

	adminRO := mintReadOnlySession(t, mux, h.cfg.Token, `{"label":"admin-ro"}`)
	viewTok, _, err := h.mintViewLink(10 * time.Minute)
	if err != nil {
		t.Fatalf("mintViewLink: %v", err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	dial := func(tok string) *websocket.Conn {
		t.Helper()
		c, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(srv.URL, "http")+"/api/v1/ws?token="+tok, &websocket.DialOptions{HTTPHeader: http.Header{"X-Persona-Client-Protocol": {"2"}, "X-Persona-Min-Hub-Protocol": {"1"}}})
		if err != nil {
			t.Fatalf("dial ws: %v", err)
		}
		if _, _, err := c.Read(ctx); err != nil {
			t.Fatalf("read hello: %v", err)
		}
		return c
	}
	adminWS := dial(adminRO.Token)
	defer adminWS.CloseNow()
	viewWS := dial(viewTok)
	defer viewWS.CloseNow()

	// Disable allow_readonly_sessions: admin readonly session disconnects, DM view link stays alive.
	h.cfg.Security.AllowReadOnlySessions = false
	h.disconnectReadOnlyClients()

	recAdmin := doReadOnlyReq(t, mux, http.MethodGet, "/api/v1/machines", adminRO.Token, "", "127.0.0.1:41003", nil, nil)
	if recAdmin.Code != http.StatusForbidden {
		t.Fatalf("admin readonly after switch-off: %d, want 403", recAdmin.Code)
	}
	recView := doReadOnlyReq(t, mux, http.MethodGet, "/api/v1/machines", viewTok, "", "127.0.0.1:41003", nil, nil)
	if recView.Code != http.StatusOK {
		t.Fatalf("view link after switch-off: %d %s, want 200", recView.Code, recView.Body.String())
	}
	if err := viewWS.Write(ctx, websocket.MessageText, []byte(`{"type":"ping"}`)); err != nil {
		t.Fatalf("view link WS closed unexpectedly: %v", err)
	}
}
