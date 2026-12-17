package t3codestatus

import (
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

func TestOf(t *testing.T) {
	none, one := 0, 1
	for _, c := range []struct {
		status  string
		items   int
		pending *int
		read    bool
		want    string
	}{
		{"idle", 0, nil, false, proto.StatusIdle},
		{"idle", 3, nil, false, proto.StatusDone},
		{"starting", 0, nil, false, proto.StatusWorking},
		{"running", 4, &none, false, proto.StatusWorking},
		// A run that asks keeps running in T3 Code: only the count says it waits on the user.
		{"running", 4, &one, false, proto.StatusBlocked},
		{"queued", 4, &one, false, proto.StatusBlocked},
		// "waiting" is background work the run still holds, not the user's turn.
		{"waiting", 4, &none, false, proto.StatusWorking},
		{"waiting", 4, &one, false, proto.StatusBlocked},
		// A server that does not count: "waiting" is the only sign left.
		{"waiting", 3, nil, false, proto.StatusBlocked},
		{"completed", 3, nil, false, proto.StatusDone},
		{"failed", 3, nil, false, proto.StatusDone},
		{"rolled_back", 0, nil, false, proto.StatusDone},
		{"interrupted", 3, nil, false, proto.StatusInterrupted},
		// Read in T3 Code since its latest run ended: a finished thread is idle, not done…
		{"completed", 3, nil, true, proto.StatusIdle},
		{"failed", 3, nil, true, proto.StatusIdle},
		{"rolled_back", 0, nil, true, proto.StatusIdle},
		{"idle", 3, nil, true, proto.StatusIdle},
		{"idle", 0, nil, true, proto.StatusIdle},
		// …and any other is what it was: its earlier run was read, the one that goes on is not over.
		{"running", 4, &none, true, proto.StatusWorking},
		{"running", 4, &one, true, proto.StatusBlocked},
		{"completed", 4, &one, true, proto.StatusBlocked},
		{"waiting", 3, nil, true, proto.StatusBlocked},
		{"interrupted", 3, nil, true, proto.StatusInterrupted},
		{"cancelled", 3, nil, true, proto.StatusInterrupted},
	} {
		if got := Of(c.status, c.items, c.pending, c.read); got != c.want {
			t.Errorf("Of(%q, %d, %v, %v) = %q, want %q", c.status, c.items, c.pending, c.read, got, c.want)
		}
	}
}
