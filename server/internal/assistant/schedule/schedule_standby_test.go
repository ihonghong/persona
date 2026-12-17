package schedule

import (
	"context"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
)

// countingHub is the fake hub counting its hellos: each turn of scheduleLoop asks for one. The root's Service reads
// the user's language and time zone from the hub's hello too (Service.lang, Service.settings), so a Lang or a Location
// counts as the hello it is there.
type countingHub struct {
	*serviceHost
	hellos atomic.Int32
}

func (h *countingHub) Hello(ctx context.Context) assistantwire.Hello {
	h.hellos.Add(1)
	return h.serviceHost.Hello(ctx)
}

func (h *countingHub) Lang(ctx context.Context) i18n.Lang {
	h.hellos.Add(1)
	return h.serviceHost.Lang(ctx)
}

func (h *countingHub) Location(ctx context.Context) *time.Location {
	h.hellos.Add(1)
	return h.serviceHost.Location(ctx)
}

// A mesh member leaves its tasks to the center (docs/server/mesh.md), so a one-off already past stays past: the loop must
// still sleep, not wake every 50 ms for as long as the hub is a member. The loop runs its 1.5 s in a synctest bubble, in
// virtual time. So a loop that never blocks would hang to the binary's timeout, and the wake-up channel its first read
// makes is the bubble's: a goroutine outside the bubble that wakes this schedule (WakeSchedule) would crash the binary.
func TestStandbyScheduleLoopDoesNotSpinOnAPastTask(t *testing.T) {
	f := newFakeHub().withMachine()
	f.hello.Assistant.Standby = true
	h := &countingHub{serviceHost: f}
	s := newServiceVia(t, h, f, nil)
	synctest.Test(t, func(t *testing.T) {
		setTasks(s, Task{ID: "fu_1", Repeat: RepeatOnce, At: time.Now().Add(-time.Minute), Prompt: "x", Enabled: true})

		ctx, cancel := context.WithTimeout(context.Background(), 1500*time.Millisecond)
		defer func() { cancel(); synctest.Wait() }()
		s.ScheduleLoop(ctx)

		// setTasks and one loop turn: the root's limit was 3 because its New asked for a hello too (newServiceVia).
		if n := h.hellos.Load(); n > 2 {
			t.Fatalf("the standby loop woke %d times in 1.5 s; it should sleep until the idle wake-up", n)
		}
		if got, _ := taskByID(s, "fu_1"); !got.Enabled || !got.LastRun.IsZero() {
			t.Fatalf("a member hub does not run the task: %+v", got)
		}
	})
}
