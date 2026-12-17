package pageroutine

import (
	"context"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/conversationhistory"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistant/schedule"
	"github.com/nwverse/persona/server/internal/assistant/sessionauth"
	"github.com/nwverse/persona/server/internal/assistant/views"
	"github.com/nwverse/persona/server/internal/proto"
)

// recordedOrigin is what the fake Host answers of a session's recorded origin.
type recordedOrigin struct{ origin, machine, ref string }

// fakeHost is the component's Host in its tests: the platform's fake, the sessions' recorded origins (a missing one is
// no record, as an unreadable book is), and machines that are one machine under two ids. It has no schedule and no
// views: the tests below reach neither.
type fakeHost struct {
	*platformtest.FakeBase
	origins map[string]recordedOrigin
	same    map[[2]string]bool // pairs of machine ids that name one machine, besides equal ids
	asked   []string           // the sessions SessionOrigin was asked about
}

func (h *fakeHost) CanonicalMachine(machine string) string { return machine }

func (h *fakeHost) GuestOf(context.Context, string, string) ([]string, bool, error) {
	return nil, false, nil
}

func (h *fakeHost) BackgroundSupervisor(context.Context, string) bool { return false }

func (h *fakeHost) OutwardReader(context.Context, string, string) bool { return false }

func (h *fakeHost) PageRoutineRuntime() Runtime { return h }

func (h *fakeHost) AccessChanged(context.Context) {}

func (h *fakeHost) DiscoveryChanged() {}

func (h *fakeHost) Starts() *sessionauth.PageRoutineStartBook {
	return &sessionauth.PageRoutineStartBook{}
}

func (h *fakeHost) StartingCount(string) int { return 0 }

func (h *fakeHost) Session(context.Context, string, string) (proto.Session, bool) {
	return proto.Session{}, false
}

func (h *fakeHost) SameMachine(a, b string) bool {
	return a != "" && b != "" && (a == b || h.same[[2]string{a, b}] || h.same[[2]string{b, a}])
}

func (h *fakeHost) Schedule() *schedule.Component { return nil }

func (h *fakeHost) SessionOrigin(_ context.Context, _ string, session string) (origin, machine, ref string, found bool, err error) {
	h.asked = append(h.asked, session)
	o, ok := h.origins[session]
	return o.origin, o.machine, o.ref, ok, nil
}

func (h *fakeHost) Views() *views.Component { return nil }

func newFake(t *testing.T) (*Component, *fakeHost) {
	h := &fakeHost{FakeBase: platformtest.NewBase(t), origins: map[string]recordedOrigin{}, same: map[[2]string]bool{}}
	return New(h), h
}

// New builds the component on a fake Host alone, so the component's tests compile and run without the assistant's root
// package, which is what a component is for (docs/server/architecture.md "The assistant root package").
func TestNewTakesNoService(t *testing.T) {
	c, _ := newFake(t)
	if c.host.Store() == nil {
		t.Fatal("the component's Host hands it no store")
	}
}

// OriginTaskRef answers a scheduled task's id only for a session the assistant recorded as a task's own conversation,
// on the machine asked about when the record names one.
func TestOriginTaskRefIsATaskOriginOnTheSameMachine(t *testing.T) {
	ctx := context.Background()
	c, h := newFake(t)
	h.origins["run"] = recordedOrigin{origin: conversationhistory.OriginTask, machine: "box", ref: "rt_1"}
	h.origins["anywhere"] = recordedOrigin{origin: conversationhistory.OriginTask, ref: "rt_2"}
	h.origins["owner"] = recordedOrigin{origin: conversationhistory.OriginUser, machine: "box", ref: "rt_3"}
	h.same[[2]string{"box", "box-alias"}] = true
	for _, tc := range []struct {
		name, machine, session string
		ref                    string
		isTask                 bool
	}{
		{"the task's run on its machine", "box", "run", "rt_1", true},
		{"the same machine under another id", "box-alias", "run", "rt_1", true},
		{"any machine when the caller names none", "", "run", "rt_1", true},
		{"another machine", "laptop", "run", "", false},
		{"a record that names no machine", "laptop", "anywhere", "rt_2", true},
		{"the owner's own conversation", "box", "owner", "", false},
		{"no record", "box", "unknown", "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ref, isTask := c.OriginTaskRef(ctx, tc.machine, tc.session)
			if ref != tc.ref || isTask != tc.isTask {
				t.Fatalf("OriginTaskRef(%q, %q) = %q, %v; want %q, %v", tc.machine, tc.session, ref, isTask, tc.ref, tc.isTask)
			}
		})
	}
	h.asked = nil
	if ref, isTask := c.OriginTaskRef(ctx, "box", ""); ref != "" || isTask {
		t.Fatalf("OriginTaskRef with no session = %q, %v; want none", ref, isTask)
	}
	if len(h.asked) != 0 {
		t.Fatalf("OriginTaskRef with no session read the record of %q", h.asked)
	}
}

// The run a grant checks is the task's latest started run in the history: a skipped run, the source conversation's,
// one with no conversation and another task's do not count; while a resumed run is being sent, the task's newer start
// stands for it; with no run in the history, the task's own last run does.
func TestLatestPageRoutineRunIsTheTasksLatestStart(t *testing.T) {
	c, h := newFake(t)
	h.same[[2]string{"box", "box-alias"}] = true
	t0 := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	task := schedule.Task{ID: "rt_1", RunMachineID: "box", RunSessionID: "s-run", LastRun: t0.Add(3 * time.Hour)}
	runs := []schedule.ScheduleRun{
		{RefID: "rt_1", SessionID: "s-old", MachineID: "box", At: t0},
		{RefID: "rt_1", SessionID: "s-run", MachineID: "box-alias", Of: t0.Add(time.Hour)},
		{RefID: "rt_1", SessionID: "s-skipped", Status: schedule.RunSkipped, At: t0.Add(2 * time.Hour)},
		{RefID: "rt_1", SessionID: "s-source", Conversation: "source", At: t0.Add(2 * time.Hour)},
		{RefID: "rt_1", At: t0.Add(2 * time.Hour)},
		{RefID: "rt_other", SessionID: "s-other", At: t0.Add(2 * time.Hour)},
	}
	for _, tc := range []struct {
		name    string
		runs    []schedule.ScheduleRun
		sending bool
		task    schedule.Task
		machine string
		session string
		at      time.Time
		ok      bool
	}{
		{"the latest started run, its start the planned time when it has no run time", runs, false, task, "box-alias", "s-run", t0.Add(time.Hour), true},
		{"a resumed run being sent starts at the task's newer last run", runs, true, task, "box-alias", "s-run", t0.Add(3 * time.Hour), true},
		{"the task's own last run when the history has none", nil, false, schedule.Task{ID: "rt_1", RunMachineID: "box", LastSessionID: "s-last", LastRun: t0}, "box", "s-last", t0, true},
		{"no run at all", nil, false, schedule.Task{ID: "rt_1", RunSessionID: "s-run"}, "", "", time.Time{}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			machine, session, at, ok := c.latestPageRoutineRun(tc.runs, tc.sending, tc.task)
			if machine != tc.machine || session != tc.session || !at.Equal(tc.at) || ok != tc.ok {
				t.Fatalf("latestPageRoutineRun = %q, %q, %v, %v; want %q, %q, %v, %v",
					machine, session, at, ok, tc.machine, tc.session, tc.at, tc.ok)
			}
		})
	}
}
