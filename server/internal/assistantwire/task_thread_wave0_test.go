package assistantwire

import (
	"slices"
	"testing"
)

// TestWave0ThreadTwinsAreRelayedAndMapped keeps the C-class thread twins (#34278) in the plain relay roster and
// mapped from their legacy patterns exactly once, so the hub forwards them and the root registrar installs both.
func TestWave0ThreadTwinsAreRelayedAndMapped(t *testing.T) {
	for _, pattern := range []string{RouteTaskThreadPut, RouteTaskThreadDelete} {
		if !slices.Contains(Routes, pattern) {
			t.Errorf("Routes does not contain relay pattern %q", pattern)
		}
		if n := countRoute(Routes, pattern); n != 1 {
			t.Errorf("Routes contains %q %d times, want 1", pattern, n)
		}
	}
	for legacy, twin := range Wave0ThreadTaskTwin {
		if legacy != RouteTodoThreadPut && legacy != RouteTodoThreadDelete {
			t.Errorf("unexpected legacy key %q", legacy)
		}
		if twin != RouteTaskThreadPut && twin != RouteTaskThreadDelete {
			t.Errorf("%q maps to unexpected twin %q", legacy, twin)
		}
	}
	if Wave0ThreadTaskTwin[RouteTodoThreadPut] != RouteTaskThreadPut ||
		Wave0ThreadTaskTwin[RouteTodoThreadDelete] != RouteTaskThreadDelete {
		t.Fatalf("thread twin map is %v", Wave0ThreadTaskTwin)
	}
}

func countRoute(routes []string, want string) int {
	n := 0
	for _, p := range routes {
		if p == want {
			n++
		}
	}
	return n
}
