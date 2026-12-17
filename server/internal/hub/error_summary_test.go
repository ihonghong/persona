package hub

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/extwire"
)

func TestHubErrorSummary(t *testing.T) {
	const endpoint = "/api/v1/hub/errors/summary"
	const sessionRoute = "GET /api/v1/error-fixtures/{mid}/sessions/{sid}"
	h := newTestHub(t)
	h.cfg.Token = "fixture-full-token"
	h.teeErrors()
	handler := h.routes()
	h.apiMux.HandleFunc(sessionRoute, func(w http.ResponseWriter, r *http.Request) {
		if r.PathValue("sid") == "fixture-client-error" {
			w.WriteHeader(statusClientClosedRequest)
			return
		}
		writeErrorBody(w, http.StatusBadGateway, map[string]any{"error": "fixture-diagnostic: /local/example/path: broken pipe"})
	})
	h.apiMux.HandleFunc("GET /api/v1/error-fixtures/{mid}/todos/{id}", func(http.ResponseWriter, *http.Request) {
		panic("fixture-panic-text")
	})
	call := func(method, path, token string) *httptest.ResponseRecorder {
		t.Helper()
		r := httptest.NewRequest(method, path, nil)
		r.RemoteAddr = "127.0.0.1:1234"
		if token != "" {
			r.Header = http.Header{"Authorization": {"Bearer " + token}, "X-Persona-Client-Protocol": {"2"}, "X-Persona-Min-Hub-Protocol": {"1"}}
		}
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		return w
	}
	if w := call(http.MethodGet, endpoint, ""); w.Code != http.StatusUnauthorized {
		t.Fatalf("anonymous read: %d %s", w.Code, w.Body)
	}
	if w := call(http.MethodPost, endpoint, h.cfg.Token); w.Code != http.StatusMethodNotAllowed {
		t.Fatalf("write: %d %s", w.Code, w.Body)
	}
	if scope := extwire.RouteScopes["GET "+endpoint]; scope != "" {
		t.Fatalf("diagnostics must require full credentials, got extension scope %q", scope)
	}
	if scope := h.scopedDeviceRoute(httptest.NewRequest(http.MethodGet, endpoint, nil)); scope != "" {
		t.Fatalf("diagnostics must require full credentials, got device scope %q", scope)
	}

	for _, sid := range []string{"fixture-session-a", "fixture-session-b", "fixture-client-error"} {
		w := call(http.MethodGet, "/api/v1/error-fixtures/fixture-machine/sessions/"+sid+"?limit=72&token=fixture-query", h.cfg.Token)
		want := http.StatusBadGateway
		if sid == "fixture-client-error" {
			want = statusClientClosedRequest
		}
		if w.Code != want {
			t.Fatalf("fixture request: %d %s", w.Code, w.Body)
		}
	}
	w := call(http.MethodGet, "/api/v1/error-fixtures/fixture-machine/todos/fixture-todo", h.cfg.Token)
	if w.Code != http.StatusInternalServerError {
		t.Fatalf("panic request: %d %s", w.Code, w.Body)
	}
	h.logf("client request failed: context canceled")
	h.logf("websocket write failed: write tcp peer: write: broken pipe")
	h.logf("relay: send failed: broken pipe")
	h.logf("bus: read failed: connection reset by peer")
	h.logf("hub: persist failed for fixture-user-text")

	w = call(http.MethodGet, endpoint, h.cfg.Token)
	if w.Code != http.StatusOK || w.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("summary: %d %s (cache control %q)", w.Code, w.Body, w.Header().Get("Cache-Control"))
	}
	for _, private := range []string{"fixture-machine", "fixture-session-", "fixture-todo", "fixture-query", "limit=", "fixture-diagnostic",
		"fixture-panic-text", "fixture-user-text", "fixture-full-token", "/local/example/path", "broken pipe"} {
		if strings.Contains(w.Body.String(), private) {
			t.Errorf("summary contains %q: %s", private, w.Body)
		}
	}
	var view struct {
		Errors      int              `json:"errors"`
		ErrorsHours int              `json:"errors_hours"`
		Buckets     []map[string]any `json:"buckets"`
	}
	if err := json.NewDecoder(w.Body).Decode(&view); err != nil {
		t.Fatal(err)
	}
	if view.Errors != 7 || view.ErrorsHours != 24 || len(view.Buckets) != 6 {
		t.Fatalf("wrong summary: %+v", view)
	}
	h.upd.loaded = true
	update, _ := getUpdate(t, h.upd)
	if update.Process.Errors != view.Errors || update.Process.ErrorsHours != view.ErrorsHours {
		t.Fatalf("process count %+v disagrees with summary %+v", update.Process, view)
	}
	first := view.Buckets[0]
	if first["category"] != "http_5xx" || first["route"] != sessionRoute || first["status"] != float64(502) || first["count"] != float64(2) {
		t.Fatalf("failed to group request IDs under the same pattern: %v", first)
	}
	categories := map[string]int{}
	for _, b := range view.Buckets {
		category, _ := b["category"].(string)
		categories[category]++
		lastAt, _ := b["last_at"].(string)
		if _, err := time.Parse(time.RFC3339Nano, lastAt); err != nil {
			t.Errorf("invalid last_at: %v", b)
		}
		if category == "panic" && b["route"] != "GET /api/v1/error-fixtures/{mid}/todos/{id}" {
			t.Errorf("wrong panic template: %v", b)
		}
		for field := range b {
			switch field {
			case "category", "route", "status", "count", "last_at":
			default:
				t.Errorf("unexpected summary bucket field %q", field)
			}
		}
	}
	for category, want := range map[string]int{"http_5xx": 2, "panic": 1, "relay": 1, "bus": 1, "other": 1} {
		if categories[category] != want {
			t.Errorf("wrong bucket count for %s: %v", category, categories)
		}
	}
}

func TestHubErrorSummaryRouteRedaction(t *testing.T) {
	h := &Hub{apiMux: http.NewServeMux()}
	h.apiMux.HandleFunc("GET /api/v1/files/{path...}", func(http.ResponseWriter, *http.Request) {})
	for _, tc := range []struct{ method, path, want string }{
		{"GET", "/api/v1/files/local/fixture%20file?path=fixture-query", "GET /api/v1/files/{path...}"},
		{"HEAD", "/api/v1/files/local/fixture-file", "GET /api/v1/files/{path...}"},
		{"GET", "/api/v1/fixture-unknown/fixture-user-text", ""},
		{"POST", "/api/v1/files/local/fixture-file", ""},
		{"GET", "/i/<code>/docker", "GET /i/{code}/docker"},
		{"GET", "/i/<code>/fixture-private-tail", "GET /i/{code}"},
		{"GET", "/share/fixture-capability", "GET /share/{capability}"},
		{"GET", publicSharePrefix + "<capability>/fixture-private-tail", "GET " + publicSharePrefix + "{capability}"},
	} {
		if got := h.errorRoute(tc.method, tc.path); got != tc.want {
			t.Errorf("%s %s: got %q, want %q", tc.method, tc.path, got, tc.want)
		}
	}
}

func TestHubErrorSummaryBucketLimitAndWindow(t *testing.T) {
	var c errorCount
	now := time.Date(2026, 11, 30, 8, 15, 0, 0, time.UTC)
	oldest := now.Add(-23*time.Hour - 10*time.Minute)
	for status := 500; status < 500+hubErrorBucketLimit; status++ {
		c.add(oldest, errorBucketKey{category: errorHTTP5xx, status: status})
	}
	repeated := errorBucketKey{category: errorHTTP5xx, status: 500}
	overflow := errorBucketKey{category: errorRelay}
	c.add(now, repeated)
	c.add(now, overflow)

	view := c.summary(now)
	if view.Errors != hubErrorBucketLimit+2 || len(c.buckets) != hubErrorBucketLimit || len(view.Buckets) != hubErrorBucketLimit {
		t.Fatalf("wrong capacity: %d errors, %d groups, %d rows", view.Errors, len(c.buckets), len(view.Buckets))
	}
	if first := view.Buckets[0]; first.Status != 500 || first.Count != 2 || !first.LastAt.Equal(now) {
		t.Fatalf("wrong repeated group: %+v", first)
	}
	later := now.Add(time.Hour)
	view = c.summary(later)
	if view.Errors != 2 || len(c.buckets) != 1 || len(view.Buckets) != 1 || view.Buckets[0].Count != 1 || !view.Buckets[0].LastAt.Equal(now) {
		t.Fatalf("oldest hour did not expire consistently: %+v", view)
	}
	c.add(later, overflow)
	view = c.summary(later)
	if view.Errors != 3 || len(view.Buckets) != 2 || view.Buckets[0].Category != errorRelay || view.Buckets[0].Count != 1 {
		t.Fatalf("expired groups did not free capacity: %+v", view)
	}
	if empty := c.summary(later.Add(24 * time.Hour)); empty.Errors != 0 || len(c.buckets) != 0 || len(empty.Buckets) != 0 {
		t.Fatalf("expired window is not empty: %+v", empty)
	}
}
