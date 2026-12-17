package hub

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/extwire"
)

func TestCapabilityCatalogRelayAndRosterAreManagerScoped(t *testing.T) {
	h := newTestHub(t)
	h.bus.idents = newMemManagerStore()
	srv := httptest.NewServer(h.routes())
	t.Cleanup(srv.Close)

	const primary, other = assistantwire.AssistantID, "m-other"
	const path = assistantwire.CapabilitiesCatalogPath
	var primaryReads atomic.Int32
	extensions := fakeExtOf(h)
	connect := func(id string, supports bool) *rawBus {
		t.Helper()
		peer := dialRawBusWith(t, srv, busToken(t, h, id, id), func(ctx context.Context, method string, params json.RawMessage) (any, error) {
			if id == primary {
				if out, handled, err := extensions.Request(ctx, method, params); handled {
					return out, err
				}
			}
			if method == assistantwire.MethodTools {
				return json.RawMessage(`{"tools":[]}`), nil
			}
			var req assistantwire.HTTPRequest
			if err := json.Unmarshal(params, &req); method != assistantwire.MethodHTTP || err != nil {
				return nil, fmt.Errorf("unexpected %s request: %v", method, err)
			}
			if !strings.HasPrefix(req.Path, path) {
				return assistantwire.HTTPResponse{Status: http.StatusOK, Body: []byte(`{}`)}, nil
			}
			if id == primary {
				primaryReads.Add(1)
			}
			if http.Header(req.Header).Get(assistantwire.RoleHeader) == roleExtension && req.Path == path {
				return assistantwire.HTTPResponse{Status: http.StatusOK, Body: []byte(`{"guest_conversations":true}`)}, nil
			}
			if !supports || strings.HasSuffix(req.Path, "/missing") {
				return assistantwire.HTTPResponse{Status: http.StatusNotFound, Body: []byte(`{"code":"missing"}`)}, nil
			}
			if strings.HasSuffix(req.Path, "/other-manager") {
				return assistantwire.HTTPResponse{Status: http.StatusForbidden, Body: []byte(`{"code":"other_manager"}`)}, nil
			}
			if strings.HasSuffix(req.Path, "/unavailable") {
				return assistantwire.HTTPResponse{Status: http.StatusServiceUnavailable, Body: []byte(`{"code":"unavailable"}`)}, nil
			}
			query, err := url.ParseQuery(req.Query)
			if err != nil || query.Get("manager") != id || query.Get("lang") != "ja" {
				return nil, fmt.Errorf("lost request selectors for %s: %s", id, req.Query)
			}
			item := assistantwire.CapabilityCatalogItem{Ref: assistantwire.CapabilityRef{Manager: assistantwire.CapabilityManagerID(id), Kind: "extension", ID: "shared"}}
			var body []byte
			if req.Path == path {
				body, err = json.Marshal(assistantwire.CapabilityCatalog{Items: []assistantwire.CapabilityCatalogItem{item}})
			} else {
				body, err = json.Marshal(assistantwire.CapabilityDetail{Item: item})
			}
			return assistantwire.HTTPResponse{Status: http.StatusOK, Body: body}, err
		})
		caps := []string{assistantwire.CapabilityConfigOwn}
		if supports {
			caps = append(caps, assistantwire.CapabilityCatalogV1)
		}
		if err := peer.call(assistantwire.MethodHello, busManagerHello{ID: id, Capabilities: caps}, nil); err != nil {
			t.Fatal(err)
		}
		return peer
	}
	assertRoster := func(otherSupports bool) {
		t.Helper()
		var roster struct {
			Managers []managerInfo `json:"managers"`
		}
		if code := managersDo(t, h, srv, http.MethodGet, "/api/v1/managers", nil, &roster); code != http.StatusOK || len(roster.Managers) != 2 {
			t.Fatalf("roster HTTP %d: %+v", code, roster)
		}
		for _, manager := range roster.Managers {
			if manager.CapabilitiesCatalogV1 != (manager.ID == primary || manager.ID == other && otherSupports) {
				t.Errorf("unexpected capability on manager %+v", manager)
			}
		}
	}
	get := func(token, urlPath string, status int) []byte {
		t.Helper()
		req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, srv.URL+urlPath, nil)
		if err != nil {
			t.Fatal(err)
		}
		req.Header = http.Header{"Authorization": {"Bearer " + token}, "X-Persona-Client-Protocol": {"2"}, "X-Persona-Min-Hub-Protocol": {"1"}}
		req.Header.Set(assistantwire.RoleHeader, "full") // A client header must never elevate a scoped token.
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		out, err := io.ReadAll(resp.Body)
		if err != nil || resp.StatusCode != status {
			t.Fatalf("%s: HTTP %d, want %d: %s (%v)", urlPath, resp.StatusCode, status, out, err)
		}
		return out
	}
	connect(primary, true)
	old := connect(other, false)
	assertRoster(false)
	query := "?manager=" + other + "&lang=ja"
	get(h.cfg.Token, path+"/extension/shared"+query, http.StatusNotFound)
	if err := old.ws.CloseNow(); err != nil {
		t.Fatal(err)
	}
	eventually(t, 5*time.Second, "old manager disconnected", func() bool { return h.busConnOf(other) == nil })
	peer := connect(other, true)
	assertRoster(true)
	for _, route := range []string{path, path + "/extension/shared"} {
		if out := get(h.cfg.Token, route+query, http.StatusOK); !strings.Contains(string(out), `"manager":"m-other"`) {
			t.Fatalf("lost the selected manager for %s: %s", route, out)
		}
	}
	for _, tc := range []struct {
		key    string
		status int
		code   string
	}{{"missing", 404, "missing"}, {"other-manager", 403, "other_manager"}, {"unavailable", 503, "unavailable"}} {
		if out := get(h.cfg.Token, path+"/extension/"+tc.key+query, tc.status); string(out) != fmt.Sprintf(`{"code":%q}`, tc.code) {
			t.Fatalf("manager %s's response was altered: %s", other, out)
		}
	}
	if err := peer.peer.Notify(assistantwire.EventManagerStatus, assistantwire.ManagerStatus{Capabilities: []string{}}); err != nil {
		t.Fatal(err)
	}
	if err := peer.call("ping", nil, nil); err != nil {
		t.Fatal(err)
	}
	assertRoster(false)
	if err := peer.ws.CloseNow(); err != nil {
		t.Fatal(err)
	}
	eventually(t, 5*time.Second, "new manager disconnected", func() bool { return h.busConnOf(other) == nil })
	get(h.cfg.Token, path+query, http.StatusServiceUnavailable)
	get(h.cfg.Token, path+"?manager=m-unknown", http.StatusNotFound)
	if reads := primaryReads.Load(); reads != 0 {
		t.Fatalf("targeted requests were relayed to the default manager %d times", reads)
	}
	scoped := extensions.issue("example", "Example", []string{extwire.ScopeAssistantAsk})
	if got := get(scoped, path, http.StatusOK); strings.TrimSpace(string(got)) != `{"guest_conversations":true}` {
		t.Fatalf("scoped caller saw more than the guest probe: %s", got)
	}
	get(scoped, path+"/extension/shared", http.StatusForbidden)
	if reads := primaryReads.Load(); reads != 1 {
		t.Fatalf("scoped detail reached the manager: it saw %d requests", reads)
	}
}
