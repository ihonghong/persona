package routes

import (
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

// TestHandleWave0ThreadRegistersBothPaths is the peer test for the Wave 0 C-class thread twins (#34278): one
// registration installs the same handler at the legacy /todos pattern and at the /tasks twin. The task entry goes
// through the standard task-item wrapper, so invoking it still reaches the shared handler.
func TestHandleWave0ThreadRegistersBothPaths(t *testing.T) {
	for _, tc := range []struct {
		name   string
		legacy string
		twin   string
	}{
		{"put", assistantwire.RouteTodoThreadPut, assistantwire.RouteTaskThreadPut},
		{"delete", assistantwire.RouteTodoThreadDelete, assistantwire.RouteTaskThreadDelete},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHost(t)
			c := New(h, "")
			calls := 0
			shared := func(http.ResponseWriter, *http.Request) { calls++ }

			c.HandleWave0Thread(tc.legacy, shared)

			patterns := h.Patterns()
			if !slices.Contains(patterns, tc.legacy) || !slices.Contains(patterns, tc.twin) {
				t.Fatalf("patterns %v do not include both %q and %q", patterns, tc.legacy, tc.twin)
			}
			if got := h.Route(tc.legacy); got == nil {
				t.Fatalf("legacy %s not registered", tc.legacy)
			}
			twin := h.Route(tc.twin)
			if twin == nil {
				t.Fatalf("twin %s not registered", tc.twin)
			}

			// The legacy registration is the exact handler; the twin is the task wrapper around it. Drive both and
			// confirm the shared handler runs for each.
			for _, route := range []string{tc.legacy, tc.twin} {
				rec := httptest.NewRecorder()
				req := httptest.NewRequest(http.MethodPut, "/api/v1/tasks/t1/thread", nil)
				if route == tc.legacy {
					req = httptest.NewRequest(http.MethodPut, "/api/v1/todos/t1/thread", nil)
				}
				h.Route(route)(rec, req)
				if rec.Code != http.StatusOK {
					t.Fatalf("%s: status %d", route, rec.Code)
				}
			}
			if calls != 2 {
				t.Fatalf("shared handler ran %d times, want 2 (once per path)", calls)
			}
		})
	}
}
