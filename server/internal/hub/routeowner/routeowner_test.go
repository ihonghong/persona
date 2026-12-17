package routeowner

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// PathValues reads the values the API mux will set, before it serves the request.
func TestPathValues(t *testing.T) {
	r := httptest.NewRequest(http.MethodPut, "/api/v1/todos/t1/spaces/m%20a/dir/sub", nil)
	route, v := PathValues("PUT /api/v1/todos/{id}/spaces/{mid}/{space...}", r)
	if route != "/api/v1/todos/{id}/spaces/{mid}/{space...}" || v["id"] != "t1" || v["mid"] != "m a" || v["space"] != "dir/sub" {
		t.Fatalf("%q %v", route, v)
	}
	if _, v := PathValues("GET /api/v1/machines/{mid}/herdr", httptest.NewRequest(http.MethodGet, "/api/v1/machines/ma/herdr", nil)); v["mid"] != "ma" {
		t.Fatalf("%v", v)
	}
}

func TestNamesExecutionMachine(t *testing.T) {
	for pattern, want := range map[string]bool{
		"GET /api/v1/execution/catalog":   true,
		"POST /api/v1/execution/validate": true,
		"GET /api/v1/execution/channels":  false,
		"GET /api/v1/machines/{mid}/fs":   false,
	} {
		if got := NamesExecutionMachine(pattern); got != want {
			t.Errorf("%s: %v, want %v", pattern, got, want)
		}
	}
}

func TestTodoOwnerRoute(t *testing.T) {
	for pattern, want := range map[string]bool{
		"PUT /api/v1/todos/{id}/thread":    true,
		"DELETE /api/v1/todos/{id}/thread": true,
		"PUT /api/v1/todos/{id}":           true,
		"PATCH /api/v1/todos/{id}":         true,
		"GET /api/v1/todos/{id}/decisions": true,
		"PUT /api/v1/tasks/{id}/thread":    true, // Wave 0 twin keeps the {id} owner routing
		"DELETE /api/v1/tasks/{id}/thread": true,
		"PUT /api/v1/tasks/{id}":           false, // other task routes use their own selector
		"GET /api/v1/tasks/{id}/timeline":  false,
		"POST /api/v1/todos":               false, // the collection has no {id}
	} {
		if got := TodoOwnerRoute(pattern); got != want {
			t.Errorf("%s: %v, want %v", pattern, got, want)
		}
	}
}

// The machine comes from the catalog's query or the verdict's body, and the body is forwarded byte for byte after it
// was read, whether it named one, was not JSON, or was longer than what is read.
func TestExecutionMachine(t *testing.T) {
	long := `{"spec":{"runtime":"claude"},"note":"` + strings.Repeat("x", executionBodyPeek) + `","machine":"mb"}`
	for _, c := range []struct{ name, method, target, body, want string }{
		{"catalog query", http.MethodGet, "/api/v1/execution/catalog?machine=mb", "", "mb"},
		{"catalog without", http.MethodGet, "/api/v1/execution/catalog", "", ""},
		{"verdict body", http.MethodPost, "/api/v1/execution/validate", `{"spec":{"runtime":"claude"},"machine":"mb","purpose":"assistant"}`, "mb"},
		{"verdict without", http.MethodPost, "/api/v1/execution/validate", `{"spec":{"runtime":"claude"}}`, ""},
		{"verdict not JSON", http.MethodPost, "/api/v1/execution/validate", `machine=mb`, ""},
		{"verdict empty", http.MethodPost, "/api/v1/execution/validate", "", ""},
		{"verdict too long", http.MethodPost, "/api/v1/execution/validate", long, ""},
		{"verdict query ignored", http.MethodPost, "/api/v1/execution/validate?machine=ma", `{"machine":"mb"}`, "mb"},
	} {
		t.Run(c.name, func(t *testing.T) {
			var body io.Reader
			if c.body != "" {
				body = strings.NewReader(c.body)
			}
			r := httptest.NewRequest(c.method, c.target, body)
			if got := ExecutionMachine(r); got != c.want {
				t.Fatalf("machine %q, want %q", got, c.want)
			}
			if c.method == http.MethodGet {
				return
			}
			rest, err := io.ReadAll(r.Body)
			if err != nil || string(rest) != c.body || r.Body.Close() != nil {
				t.Fatalf("forwarded body: %d bytes of %d, %v", len(rest), len(c.body), err)
			}
		})
	}
}
