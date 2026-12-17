//go:build !assistant_shard || assistant_task

package assistant

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/repositorywire"
	"github.com/nwverse/persona/server/internal/taskworkspace"
)

func TestPlanStartTimeout(t *testing.T) {
	ordinary := PlanTask{}
	if got := ordinary.planStartTimeout(); got != taskStartTimeout {
		t.Errorf("ordinary task timeout = %v, want %v", got, taskStartTimeout)
	}
	perRepo := repositorywire.MirrorEnsureTimeout + taskworkspace.GitTimeout + taskworkspace.ColdFetchTimeout
	// Prepare, cancel and acquire each reserve the ordinary RPC budget, and prepare also has planning time.
	base := taskStartTimeout + 3*taskworkspace.RPCTimeout + time.Minute
	workspaces := map[string]PlanTask{
		"resolved": {WorkspaceResolved: &TaskWorkspaceResolved{Repositories: make([]BackendLaunchRepository, 2)}},
		"selected": {Workspace: &TaskWorkspace{
			Mode:      workspaceContainer,
			Container: &ContainerWorkspaceSelection{SelectedRepoIDs: []string{"repo_web", "repo_api"}},
		}},
	}
	for name, task := range workspaces {
		if got, want := task.planStartTimeout(), base+2*perRepo; got != want {
			t.Errorf("%s workspace timeout = %v, want %v for two mirrors, direct fetches, workspace RPCs and the agent start", name, got, want)
		}
	}
	saved := PlanTask{Workspace: &TaskWorkspace{
		Mode:    workspaceBackend,
		Backend: &BackendWorkspaceSelection{OperationID: "op_saved"},
	}}
	if got, want := saved.planStartTimeout(), base+repositorywire.MaxTaskRepositories*perRepo; got != want {
		t.Errorf("unresolved saved workspace timeout = %v, want %v for the full repository limit", got, want)
	}
	saved.WorkspaceResolved = &TaskWorkspaceResolved{OperationID: "op_saved"}
	if got := saved.planStartTimeout(); got != taskStartTimeout {
		t.Errorf("resolved empty workspace timeout = %v, want %v", got, taskStartTimeout)
	}
}

// shortTaskStartAdopt shortens only the search for the session of a start that did not answer (100 ms, quick polls),
// for a test whose fake lists none, its start failing at once or timing out. The start keeps its budget: what it reads
// before it asks the node (the plan, the model configuration in Postgres) is not squeezed into milliseconds (#14158).
func shortTaskStartAdopt(t *testing.T) {
	t.Helper()
	shorten(t, &taskStartAdoptWait, 100*time.Millisecond)
	shorten(t, &taskStartAdoptPoll, 15*time.Millisecond)
}

// reconcileHub is a fake hub with the given machines (no sessions yet) whose session.start always spends the
// caller's wait, like a node whose link is stuck while it builds the tab: in a synctest bubble, through ctxStartHub.
func reconcileHub(t *testing.T, inBubble bool, machines ...string) (*Service, *fakeHub) {
	t.Helper()
	shortTaskStartReconcile(t)
	f := newFakeHub()
	devs := make([]Device, 0, len(machines))
	for _, id := range machines {
		f.sessions[id] = nil
		devs = append(devs, Device{ID: id, Name: id, Home: "/home/me", Online: true, Reachable: true})
	}
	f.devices = devs
	f.settings, f.ownModels = &Settings{Timezone: "Asia/Shanghai"}, true // no model server: its accept loop would hold a bubble's clock
	f.slowStart = true
	if !inBubble { // the fake's own slowStart, which holds every device call until the start's context ends
		return newStorelessService(t, f), f
	}
	return newServiceOnOpts(t, f, nil, Options{Hub: ctxStartHub(f)}), f
}

// ctxStartHub returns f with a slowStart session.start that waits out its context outside the fake's lock: a goroutine queued on
// that lock (tellInboxNeedsYou's Tell) is not durably blocked, so a bubble's clock would never reach the deadline.
func ctxStartHub(f Hub) *hubOver {
	return &hubOver{Hub: f, deviceCall: func(ctx context.Context, p DeviceCall) (json.RawMessage, error) {
		if p.Method != DeviceSessionStart {
			return f.DeviceCall(ctx, p)
		}
		spent, cancel := context.WithCancel(ctx)
		cancel() // the fake records the start and runs onStart; a slowStart then answers at once, with spent's own error
		if out, err := f.DeviceCall(spent, p); err != spent.Err() {
			return out, err
		}
		<-ctx.Done()
		return nil, ctx.Err()
	}}
}

func startReconcileTask(t *testing.T, s *Service, machine, policy string) Todo {
	t.Helper()
	ctx := context.Background()
	todo, err := s.createTodo(ctx, "超时对账", "把活干完", "conv1", "plan_x")
	if err != nil {
		t.Fatal(err)
	}
	s.startPlanTask("plan_x", "conv1", 0, PlanTask{
		Title: todo.Title, Prompt: "把活干完", Machine: machine, Cwd: "/code/app",
		Permission: "bypassPermissions", TodoID: todo.ID, MachinePolicy: policy,
	}, false)
	return todo
}

// lateSessionAfterTheWait has the node on machine show the task's session only after the hub stopped waiting for the
// start and listed the machine once without it: the session appears from the second sessions.list after
// session.start, as a tab the node creates after the hub's wait ran out (#6540). slowStart holds the fake until the
// start's context ends, so every list after the start comes after the wait.
func lateSessionAfterTheWait(f *fakeHub, machine string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	started, lists := false, 0
	f.onStart = func(*fakeHub, map[string]any) { started = true }
	f.onList = func(f *fakeHub, m string) {
		if m != machine || !started {
			return
		}
		if lists++; lists == 2 {
			f.sessions[machine] = []proto.Session{builtSession(machine, "s-late")}
		}
	}
}

// The node spends the hub's whole wait but creates the tab afterwards: the hub reconciles the session from the
// machine's own list and links it to the task — no failure, no receipt, no second start (#6540).
func TestTaskStartAdoptsTheSessionThatStartedLate(t *testing.T) {
	s, f := reconcileHub(t, false, "box")
	lateSessionAfterTheWait(f, "box")
	todo := startReconcileTask(t, s, "box", machineFixed)
	waitFor(t, "the late session to be linked", func() bool { return len(todoNow(s, todo.ID).Agents) == 1 })

	got := todoNow(s, todo.ID)
	if got.DoneAt != nil || got.StartError != "" {
		t.Fatalf("an adopted start was recorded as a failure: %+v", got)
	}
	if len(got.Agents) != 1 || got.Agents[0].MachineID != "box" || got.Agents[0].SessionID != "s-late" {
		t.Fatalf("the late session is not linked: %+v", got.Agents)
	}
	if starts := taskStartMachines(f); len(starts) != 1 || starts[0] != "box" {
		t.Fatalf("the start was attempted %v, want exactly one on box", starts)
	}
	if strings.Contains(feedKinds(s, "conv1"), "receipt") {
		t.Fatal("an adopted start produced a failure receipt")
	}
}

// An adopted late session is linked on a detached context: by the time the reconciliation succeeds the start's own
// context has spent taskStartTimeout, and a database (pgx) refuses every write on it, which would fail the task
// although its agent is running. The link store below rejects spent contexts like pgx does (#6540).
func TestTaskStartAdoptionLinksOnADetachedContext(t *testing.T) {
	shortTaskStartReconcile(t)
	f := newFakeHub()
	f.sessions["box"] = nil
	f.devices = []Device{{ID: "box", Name: "box", Home: "/home/me", Online: true, Reachable: true}}
	f.settings = &Settings{Timezone: "Asia/Shanghai"}
	f.slowStart = true
	st := newCtxAwareLinkStore()
	s := newServiceOn(t, f, st)
	lateSessionAfterTheWait(f, "box")
	todo := startReconcileTask(t, s, "box", machineFixed)
	waitFor(t, "the late session to be linked through the store", func() bool {
		return st.linkCount() == 1 && len(todoNow(s, todo.ID).Agents) == 1
	})

	got := todoNow(s, todo.ID)
	if got.DoneAt != nil || got.StartError != "" {
		t.Fatalf("the reconciled start was recorded as a failure on the spent context: %+v", got)
	}
	if got.Agents[0].SessionID != "s-late" {
		t.Fatalf("the late session is not linked: %+v", got.Agents)
	}
	if starts := taskStartMachines(f); len(starts) != 1 || starts[0] != "box" {
		t.Fatalf("the start was attempted %v, want exactly one on box", starts)
	}
	if strings.Contains(feedKinds(s, "conv1"), "receipt") {
		t.Fatal("an adopted start produced a failure receipt")
	}
}

// The wait ends and the machine keeps answering with no matching session: the task still fails, exactly once, with
// no start anywhere else.
func TestTaskStartUnknownAndNothingStartedStillFails(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s, f := reconcileHub(t, true, "box")
		todo := startReconcileTask(t, s, "box", machineFixed)
		waitFor(t, "the task to end as a failed start", func() bool { return todoNow(s, todo.ID).DoneAt != nil })

		got := todoNow(s, todo.ID)
		if !strings.Contains(got.StartError, "deadline") || len(got.Agents) != 0 {
			t.Fatalf("nothing started but the task did not fail: %+v", got)
		}
		if starts := taskStartMachines(f); len(starts) != 1 || starts[0] != "box" {
			t.Fatalf("starts %v, want exactly one on box", starts)
		}
		if !strings.Contains(feedKinds(s, "conv1"), "receipt") {
			t.Fatal("the failed start has no receipt")
		}
	})
}

// The machine cannot answer the reconciliation lists (the pre-start snapshot included): nothing can be confirmed,
// so the existing failure behavior stands, and nothing is started elsewhere.
func TestTaskStartUnknownWithUnreachableNodeKeepsFailure(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s, f := reconcileHub(t, true, "box")
		f.mu.Lock()
		f.sessionsFail["box"] = 10000
		f.mu.Unlock()
		todo := startReconcileTask(t, s, "box", machineFixed)
		waitFor(t, "the task to end as a failed start", func() bool { return todoNow(s, todo.ID).DoneAt != nil })

		got := todoNow(s, todo.ID)
		if got.StartError == "" || len(got.Agents) != 0 {
			t.Fatalf("an unreachable machine reconciled a session: %+v", got)
		}
		if starts := taskStartMachines(f); len(starts) != 1 || starts[0] != "box" {
			t.Fatalf("starts %v, want exactly one on box", starts)
		}
	})
}

// An unknown result never moves a flexible task to another computer, whether the late session is reconciled or not:
// the node can still be creating the first session, so a reroute would open a duplicate agent there (#6540).
func TestUnknownTaskStartNeverReroutesAFlexibleTask(t *testing.T) {
	t.Run("late session adopted on the fixed target", func(t *testing.T) {
		s, f := reconcileHub(t, false, "box", "alt")
		ctx := context.Background()
		// box carries a failing record (what used to justify the detour); alt is healthy and has the directory.
		s.models().RecordHealth(ctx, "box", "claude", models.HealthResult{Err: "context deadline exceeded", Source: models.HealthSourceStart})
		s.models().RecordHealth(ctx, "alt", "claude", models.HealthResult{Ok: true, Source: models.HealthSourceCheck})
		lateSessionAfterTheWait(f, "box")
		todo := startReconcileTask(t, s, "box", machineFlexible)
		waitFor(t, "the late session to be linked", func() bool { return len(todoNow(s, todo.ID).Agents) == 1 })

		got := todoNow(s, todo.ID)
		if got.DoneAt != nil || got.StartError != "" || len(got.Agents) != 1 || got.Agents[0].SessionID != "s-late" {
			t.Fatalf("the late flexible start was not adopted on box: %+v", got)
		}
		if starts := taskStartMachines(f); len(starts) != 1 || starts[0] != "box" {
			t.Fatalf("a flexible unknown start left its machine: %v", starts)
		}
	})

	t.Run("nothing confirmed still fails on the same machine", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			s, f := reconcileHub(t, true, "box", "alt")
			ctx := context.Background()
			s.models().RecordHealth(ctx, "box", "claude", models.HealthResult{Err: "context deadline exceeded", Source: models.HealthSourceStart})
			s.models().RecordHealth(ctx, "alt", "claude", models.HealthResult{Ok: true, Source: models.HealthSourceCheck})
			todo := startReconcileTask(t, s, "box", machineFlexible)
			waitFor(t, "the task to end as a failed start", func() bool { return todoNow(s, todo.ID).DoneAt != nil })

			if got := todoNow(s, todo.ID); got.StartError == "" || len(got.Agents) != 0 {
				t.Fatalf("the unconfirmed flexible start did not fail: %+v", got)
			}
			if starts := taskStartMachines(f); len(starts) != 1 || starts[0] != "box" {
				t.Fatalf("an unconfirmed flexible start was rerouted: %v", starts)
			}
		})
	})
}

func TestDelegatedLateTaskStart(t *testing.T) {
	s, f := newQuietServiceOn(t, todoTestDB(t))
	s.SetExtensions(readExtension{&extToolsBoundaryExt{guestExt: &guestExt{}}})
	lateSessionAfterTheWait(f, "box")
	s.hub = &hubOver{Hub: f, deviceCall: func(ctx context.Context, p DeviceCall) (json.RawMessage, error) {
		data, err := f.DeviceCall(ctx, p)
		if p.Method == DeviceSessionStart && err == nil {
			return nil, context.DeadlineExceeded
		}
		return data, err
	}}
	_, todo := roleContractStartGeneral(t, s, "conv1", "worker", "", "extx_find")
	if a := todo.Agents[0]; a.SessionID != "s-late" {
		t.Fatalf("unexpected agent: %+v", a)
	}
	checkWorkerRead(t, s, "box", "s-late", true)
}
