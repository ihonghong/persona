package hub

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/extwire"
)

// quiet_external_messages is a manager capability, not something a non-default manager or extension report can promise.
func TestQuietExternalMessagesFollowTheDefaultManager(t *testing.T) {
	const feature = assistantwire.CapabilityExternalQuietMessages
	h, srv, _ := newBusHub(t)
	a := connectStateManager(t, h, srv, assistantwire.AssistantID)
	b := connectStateManager(t, h, srv, "m-0d0d0d")
	hello := func(m *stateManager, enabled bool) {
		t.Helper()
		caps := []string{assistantwire.CapabilityConfigOwn}
		if enabled {
			caps = append(caps, feature)
		}
		if err := m.call(t, busHello, map[string]any{"id": m.id, "capabilities": caps}, nil); err != nil {
			t.Fatal(err)
		}
	}
	listed := func() bool { return slices.Contains(h.features(), feature) }
	if listed() {
		t.Fatal("listed before any manager named quiet_external_messages")
	}
	hello(b, true)
	if listed() {
		t.Fatal("listed for a non-default manager")
	}
	hello(a, true)
	if !listed() {
		t.Fatal("default manager named quiet_external_messages, but the hub did not list it")
	}

	hello(a, false)
	a.notify(t, extwire.EventReport, extwire.Report{Features: []string{feature, "quiet-report-control"}})
	eventually(t, 5*time.Second, "extension report", func() bool { return slices.Contains(h.features(), "quiet-report-control") })
	if listed() {
		t.Fatal("an extension report added quiet_external_messages")
	}
	hello(a, true)
	if err := a.ws.CloseNow(); err != nil {
		t.Fatal(err)
	}
	eventually(t, 5*time.Second, "default manager offline", func() bool { return h.busConnOf(a.id) == nil })
	if listed() {
		t.Fatal("listed while the default manager is offline")
	}
}

func TestQuietMessagesRouteScopeAndNamedOnly(t *testing.T) {
	pattern := assistantwire.RouteConversationQuietMessages
	if !slices.Contains(routePatterns(t), pattern) {
		t.Fatalf("assistantwire.Routes does not relay %s", pattern)
	}
	if scope := extwire.RouteScopes[pattern]; scope != extwire.ScopeConversationsQuietWrite {
		t.Fatalf("RouteScopes[%q] = %q, want %q", pattern, scope, extwire.ScopeConversationsQuietWrite)
	}
	if extension.InEveryScope(extension.ScopeConversationsQuietWrite) {
		t.Fatal("conversations.quiet_write must be named-only (excluded from extension.InEveryScope)")
	}
	if !deviceAgentScope(extwire.ScopeConversationsQuietWrite) {
		t.Fatal("conversations.quiet_write must be assignable to scoped device tokens")
	}
	data, err := os.ReadFile("testdata/route_scopes.txt")
	if err != nil {
		t.Fatal(err)
	}
	line := fmt.Sprintf("%-20s %s", extwire.ScopeConversationsQuietWrite, pattern)
	if !strings.Contains(string(data), line) {
		t.Fatalf("route_scopes.txt lacks row %q", line)
	}
}

func TestQuietMessagesRouteRelaysAndChecksScopedToken(t *testing.T) {
	h, srv := healthIntakeHub(t)
	got := make(chan assistantwire.HTTPRequest, 2)
	helloAssistant(t, h, srv, func(_ context.Context, method string, params json.RawMessage) (any, error) {
		if method == assistantwire.MethodTools {
			return map[string]any{"tools": []any{}}, nil
		}
		var req assistantwire.HTTPRequest
		if method != assistantwire.MethodHTTP || json.Unmarshal(params, &req) != nil {
			return nil, errors.New("unexpected " + method)
		}
		got <- req
		return assistantwire.HTTPResponse{
			Status: http.StatusAccepted,
			Header: map[string][]string{"Content-Type": {"application/json"}},
			Body:   []byte(`{"kept":true,"deduplicated":false,"conversation_id":"conv-lead","queued_count":1}`),
		}, nil
	})

	mint := func(scope string) string {
		t.Helper()
		req, err := http.NewRequest(http.MethodPost, srv.URL+"/api/v1/auth/tokens", strings.NewReader(`{"name":"Bookkeeper","kind":"other","scopes":["`+scope+`"]}`))
		if err != nil {
			t.Fatal(err)
		}
		req.Header = http.Header{"Authorization": {"Bearer " + h.cfg.Token}, "X-Persona-Client-Protocol": {"2"}, "X-Persona-Min-Hub-Protocol": {"1"}, "Content-Type": {"application/json"}}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		raw, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		var out map[string]any
		if resp.StatusCode != http.StatusOK || json.Unmarshal(raw, &out) != nil || out["role"] != roleScoped {
			t.Fatalf("mint %s: %d %s", scope, resp.StatusCode, raw)
		}
		return out["token"].(string)
	}
	quietTok := mint(extwire.ScopeConversationsQuietWrite)
	agentsTok := mint(extwire.ScopeAgentsRead)

	post := func(token, body string) (int, string) {
		t.Helper()
		req, err := http.NewRequest(http.MethodPost, srv.URL+"/api/v1/assistant/conversations/conv-lead/quiet-messages", strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		req.Header = http.Header{"Authorization": {"Bearer " + token}, "X-Persona-Client-Protocol": {"2"}, "X-Persona-Min-Hub-Protocol": {"1"}, "Content-Type": {"application/json"}}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		raw, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		return resp.StatusCode, string(raw)
	}

	// Missing scope is refused with 403 and never reaches the manager.
	if code, body := post(agentsTok, `{"text":"hello"}`); code != http.StatusForbidden || !strings.Contains(body, extwire.ScopeConversationsQuietWrite) {
		t.Fatalf("missing scope: got %d %s", code, body)
	}
	select {
	case req := <-got:
		t.Fatalf("refused scoped request reached manager: %+v", req)
	default:
	}

	// Scoped token with conversations.quiet_write is relayed with roleScoped.
	if code, body := post(quietTok, `{"text":"summary"}`); code != http.StatusAccepted || !strings.Contains(body, `"kept":true`) {
		t.Fatalf("granted scope: got %d %s", code, body)
	}
	fwd := <-got
	if fwd.Method != http.MethodPost || fwd.Path != "/api/v1/assistant/conversations/conv-lead/quiet-messages" ||
		http.Header(fwd.Header).Get(assistantwire.RoleHeader) != roleScoped {
		t.Fatalf("unexpected forwarded request: %+v", fwd)
	}

	// Full token is relayed with roleFull.
	if code, _ := post(h.cfg.Token, `{"text":"owner note"}`); code != http.StatusAccepted {
		t.Fatalf("full token: got %d", code)
	}
	fwdFull := <-got
	if http.Header(fwdFull.Header).Get(assistantwire.RoleHeader) != roleFull {
		t.Fatalf("full forwarded role = %q", http.Header(fwdFull.Header).Get(assistantwire.RoleHeader))
	}
}
