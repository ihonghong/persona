package hub

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/extwire"
)

func TestExternalSourceRoutesRequireFullCredentials(t *testing.T) {
	registered := routePatterns(t)
	for _, pattern := range []string{
		assistantwire.ExternalBindingsListRoute, assistantwire.ExternalBindingsCreateRoute,
		assistantwire.ExternalBindingsUpdateRoute, assistantwire.ExternalBindingsDeleteRoute,
		assistantwire.ExternalBindingsLookupRoute, assistantwire.ExternalBindingsSummaryRoute,
		assistantwire.ExternalPoliciesReadRoute, assistantwire.ExternalPoliciesBatchReadRoute,
		assistantwire.ExternalPoliciesWriteRoute, assistantwire.ExternalPolicyEffectiveRoute,
	} {
		if !slices.Contains(registered, pattern) {
			t.Errorf("%s is not relayed", pattern)
		}
		if scope := extwire.RouteScopes[pattern]; scope != "" {
			t.Errorf("%s grants extension scope %q", pattern, scope)
		}
		method, path, _ := strings.Cut(pattern, " ")
		for _, role := range []string{roleAnswer, roleLink, rolePeer, roleLinkPair, rolePeerPair} {
			if allowed(principal{Role: role}, method, strings.ReplaceAll(path, "{id}", "fixture")) {
				t.Errorf("%s can call %s", role, pattern)
			}
		}
	}
}

func TestExternalSourcePolicyRelaysToManager(t *testing.T) {
	h, srv, _ := newBusHub(t)
	got := make(chan assistantwire.HTTPRequest, 1)
	helloAssistant(t, h, srv, func(_ context.Context, method string, params json.RawMessage) (any, error) {
		if method == assistantwire.MethodTools {
			return struct {
				Tools []string `json:"tools"`
			}{Tools: []string{}}, nil
		}
		var r assistantwire.HTTPRequest
		if method != assistantwire.MethodHTTP || json.Unmarshal(params, &r) != nil {
			return nil, errors.New("unexpected route dispatch")
		}
		got <- r
		return assistantwire.HTTPResponse{Status: http.StatusOK, Body: []byte(`{"policy":{}}`)}, nil
	})
	query := url.Values{"external_ref": {`{"provider":"lark"}`}}.Encode()
	for _, tc := range []struct{ method, path, query, body string }{
		{http.MethodPut, assistantwire.ExternalPoliciesPath, query, `{"mode":"off"}`},
		{http.MethodPost, assistantwire.ExternalPoliciesPath + "/batch", "", `{"external_refs":[{"provider":"lark"}]}`},
	} {
		t.Run(tc.method, func(t *testing.T) {
			req, err := http.NewRequestWithContext(t.Context(), tc.method, srv.URL+tc.path, strings.NewReader(tc.body))
			if err != nil {
				t.Fatal(err)
			}
			req.URL.RawQuery = tc.query
			req.Header = http.Header{"Authorization": {"Bearer " + h.cfg.Token}, "X-Persona-Client-Protocol": {"2"}, "X-Persona-Min-Hub-Protocol": {"1"}}
			res, err := http.DefaultClient.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			res.Body.Close()
			if res.StatusCode != http.StatusOK {
				t.Fatalf("policy request: %d", res.StatusCode)
			}
			select {
			case r := <-got:
				if r.Method != tc.method || r.Path != tc.path || r.Query != tc.query || string(r.Body) != tc.body ||
					!slices.Equal(r.Header[assistantwire.RoleHeader], []string{roleFull}) {
					t.Fatalf("unexpected request relayed to the manager: %+v", r)
				}
			default:
				t.Fatal("no request reached the manager")
			}
		})
	}
}

func TestExternalWatchesRoutesRequireFullCredentialsAndRelayToSelectedManager(t *testing.T) {
	registered := routePatterns(t)
	for _, pattern := range []string{
		assistantwire.ExternalWatchesListRoute,
		assistantwire.ExternalWatchesPauseRoute,
		assistantwire.ExternalWatchesResumeRoute,
		assistantwire.ExternalWatchesDeleteRoute,
	} {
		if !slices.Contains(registered, pattern) {
			t.Errorf("%s is not relayed", pattern)
		}
		if scope := extwire.RouteScopes[pattern]; scope != "" {
			t.Errorf("%s grants extension scope %q", pattern, scope)
		}
		method, path, _ := strings.Cut(pattern, " ")
		for _, role := range []string{roleAnswer, roleLink, rolePeer, roleLinkPair, rolePeerPair} {
			if allowed(principal{Role: role}, method, strings.ReplaceAll(path, "{id}", "watch_1")) {
				t.Errorf("%s can call %s", role, pattern)
			}
		}
	}

	h, srv, _ := newBusHub(t)
	got := make(chan assistantwire.HTTPRequest, 1)
	helloAssistant(t, h, srv, func(_ context.Context, method string, params json.RawMessage) (any, error) {
		if method == assistantwire.MethodTools {
			return struct {
				Tools []string `json:"tools"`
			}{Tools: []string{}}, nil
		}
		var r assistantwire.HTTPRequest
		if method != assistantwire.MethodHTTP || json.Unmarshal(params, &r) != nil {
			return nil, errors.New("unexpected route dispatch")
		}
		got <- r
		if r.Method == http.MethodDelete {
			return assistantwire.HTTPResponse{Status: http.StatusNoContent}, nil
		}
		return assistantwire.HTTPResponse{Status: http.StatusOK, Body: []byte(`{"watches":[],"counts":{"active":0,"paused":0,"completed":0,"total":0}}`)}, nil
	})
	for _, tc := range []struct {
		method, path, query string
		wantStatus          int
	}{
		{http.MethodGet, assistantwire.ExternalWatchesPath, "status=active", http.StatusOK},
		{http.MethodPost, assistantwire.ExternalWatchesPath + "/watch_1/pause", "", http.StatusOK},
		{http.MethodPost, assistantwire.ExternalWatchesPath + "/watch_1/resume", "", http.StatusOK},
		{http.MethodDelete, assistantwire.ExternalWatchesPath + "/watch_1", "", http.StatusNoContent},
	} {
		t.Run(tc.method+" "+tc.path, func(t *testing.T) {
			req, err := http.NewRequestWithContext(t.Context(), tc.method, srv.URL+tc.path, nil)
			if err != nil {
				t.Fatal(err)
			}
			req.URL.RawQuery = tc.query
			req.Header = http.Header{"Authorization": {"Bearer " + h.cfg.Token}, "X-Persona-Client-Protocol": {"2"}, "X-Persona-Min-Hub-Protocol": {"1"}}
			res, err := http.DefaultClient.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			res.Body.Close()
			if res.StatusCode != tc.wantStatus {
				t.Fatalf("status = %d, want %d", res.StatusCode, tc.wantStatus)
			}
			select {
			case r := <-got:
				if r.Method != tc.method || r.Path != tc.path || r.Query != tc.query ||
					!slices.Equal(r.Header[assistantwire.RoleHeader], []string{roleFull}) {
					t.Fatalf("unexpected relayed watch request: %+v", r)
				}
			default:
				t.Fatal("no request reached the manager")
			}
		})
	}
}

func TestAssistantWatchesBroadcastReachesAppsAndStampsManager(t *testing.T) {
	h, a, b := pathsHub(t, quiet, quiet)
	h.keepExtReport(assistantwire.AssistantID, &extwire.Report{EventsDeclared: true})
	h.keepExtReport("m-0b0b0b", &extwire.Report{EventsDeclared: true})
	app := wsApp(t, h)
	msg, err := json.Marshal(assistantwire.ExternalWatchesChangedEvent{Type: assistantwire.EventExternalWatchesChanged})
	if err != nil {
		t.Fatal(err)
	}
	gotA := broadcastsTo(t, app, a, string(msg))
	if !slices.ContainsFunc(gotA, func(m map[string]json.RawMessage) bool {
		_, hasMgr := m["manager"]
		return string(m["type"]) == `"`+string(assistantwire.EventExternalWatchesChanged)+`"` && !hasMgr
	}) {
		t.Fatalf("default assistant_watches did not reach app cleanly: %v", gotA)
	}
	gotB := broadcastsTo(t, app, b, string(msg))
	if !slices.ContainsFunc(gotB, func(m map[string]json.RawMessage) bool {
		return string(m["type"]) == `"`+string(assistantwire.EventExternalWatchesChanged)+`"` && string(m["manager"]) == `"m-0b0b0b"`
	}) {
		t.Fatalf("secondary manager assistant_watches missing manager stamp: %v", gotB)
	}
}
