//go:build !assistant_shard || assistant_schedule

package assistant

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/launcherlist"
	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistant/schedule"
	"github.com/nwverse/persona/server/internal/proto"
)

func taskViewFixture(t *testing.T) (*Service, *fakeHub, []schedule.Task) {
	t.Helper()
	f := newFakeHub().withMachine()
	f.ownModels = true // Task views use discovery RPCs only.
	f.sessions["remote"] = nil
	f.devices = []Device{
		{ID: "server", Home: "/home/local", Online: true},
		{ID: "remote", Home: "/home/remote", Online: true},
	}
	f.zshrc = map[string][]proto.Launcher{
		"server": {{Name: "wrap", Agent: "codex", Model: "local-default"}},
		"remote": {{Name: "wrap", Agent: "claude", Model: "remote-default"}},
	}
	s := newTestService(t, f)
	setModel(t, s, "assistant", ModelBinding{Provider: "launcher.wrap", Model: "main-model", Effort: "high"})
	setModel(t, s, "task.remote-pinned", ModelBinding{Provider: "launcher.wrap", Model: "pinned-model", Effort: "low"})
	tasks := []schedule.Task{
		{ID: "local", ExecutionMachineID: "server"},
		{ID: "remote-pinned", ExecutionMachineID: "remote", Cwd: "/work/pinned"},
		{ID: "local-health", ExecutionMachineID: "server", Space: SpaceHealth},
		{ID: "remote", ExecutionMachineID: "remote"},
		{ID: "invalid-space", ExecutionMachineID: "remote", Space: SpaceHealth, Cwd: "/work/invalid"},
	}
	for i := range tasks {
		tasks[i].Repeat, tasks[i].EveryMinutes = schedule.RepeatInterval, 30
	}
	setTasks(s, tasks...)
	return s, f, tasks
}

func taskViewReadsIn(trace []DeviceCall) (devices int, lists map[string]int) {
	lists = map[string]int{}
	for _, call := range trace {
		switch call.Method {
		case DeviceDevicesList:
			devices++
		case DeviceLaunchersList:
			lists[call.Device]++
		}
	}
	return devices, lists
}

func TestTasksViewMemoSharesDiscovery(t *testing.T) {
	s, _, tasks := taskViewFixture(t)
	// Expire the manager cache between reads to exercise the request's reuse (#22219).
	now := time.Now()
	s.models().ModelsConfigState().LauncherLists.UseClock(func() time.Time {
		now = now.Add(2 * launcherlist.CacheTTL)
		return now
	})

	var trace []DeviceCall
	ctx := context.WithValue(t.Context(), deviceCallsForTest{}, &trace)
	got := s.schedule().TasksView(ctx, nil)
	for _, call := range trace {
		if call.Method == DeviceAssistantPrepare {
			t.Fatalf("task view prepared a Space: %+v", call)
		}
	}
	if devices, lists := taskViewReadsIn(trace); devices != 1 || lists["server"] != 1 || lists["remote"] != 1 || len(lists) != 2 {
		t.Errorf("list read devices %d times and launchers %v, want one device read and one catalog per machine", devices, lists)
	}
	if len(got) != len(tasks) {
		t.Fatalf("got %d tasks, want %d", len(got), len(tasks))
	}
	for i, task := range tasks {
		want, err := s.schedule().TaskExecution(t.Context(), task, false)
		view := got[i]
		if view.ID != task.ID {
			t.Fatalf("task %d has id %q, want %q", i, view.ID, task.ID)
		}
		if err != nil {
			if view.Execution != nil || view.ExecutionError != err.Error() {
				t.Errorf("%s: execution = %+v, error = %q, want %q", task.ID, view.Execution, view.ExecutionError, err)
			}
			continue
		}
		if view.Execution == nil || *view.Execution != want || view.ExecutionError != "" {
			t.Errorf("%s: execution = %+v, error = %q, want %+v", task.ID, view.Execution, view.ExecutionError, want)
		}
	}
	pinned := got[1]
	if pinned.Launcher != "wrap" || pinned.Model != "pinned-model" || pinned.Effort != "low" || pinned.ModelRevision != 1 {
		t.Errorf("pinned model record in view = %q, %q, %q, revision %d", pinned.Launcher, pinned.Model, pinned.Effort, pinned.ModelRevision)
	}
}

func TestTaskViewResolvesOnlyRequestedTask(t *testing.T) {
	s, _, _ := taskViewFixture(t)
	var trace []DeviceCall
	ctx := context.WithValue(t.Context(), deviceCallsForTest{}, &trace)
	view, ok := s.schedule().TaskView(ctx, "local")
	if !ok || view.ID != "local" || view.Execution == nil {
		t.Fatalf("local task view = %+v, found %v", view, ok)
	}
	if devices, lists := taskViewReadsIn(trace); devices != 1 || len(lists) != 1 || lists["server"] != 1 {
		t.Errorf("single task read devices %d times and launchers %v, want one device read and only the local catalog", devices, lists)
	}
	trace = nil
	if _, ok := s.schedule().TaskView(ctx, "missing"); ok || len(trace) != 0 {
		t.Errorf("missing task: found %v, calls %v", ok, trace)
	}
}

func TestTasksViewMemoSkipsLauncherRecovery(t *testing.T) {
	productionWait(t, launcherRecoverySecond)
	s, f, _ := taskViewFixture(t)
	f.setHello(func(h *Hello) {
		h.Models.LauncherRecovery = map[string]LauncherRecovery{
			"remote": {WaitSeconds: 10, Fallbacks: map[string][]string{"wrap": {"codex"}}},
		}
	})
	f.mu.Lock()
	f.zshrc["remote"] = []proto.Launcher{{Name: "codex", Agent: "codex"}}
	f.mu.Unlock()
	setTasks(s, schedule.Task{ID: "remote", Repeat: schedule.RepeatInterval, EveryMinutes: 30, ExecutionMachineID: "remote"})
	if fit := s.models().MainChatFitState(t.Context(), "remote", "wrap", false); fit.Fit != models.MainChatGone || !fit.Transient {
		t.Fatalf("fixture does not need launcher recovery: %+v", fit)
	}

	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	var trace []DeviceCall
	got := s.schedule().TasksView(context.WithValue(ctx, deviceCallsForTest{}, &trace), nil)
	for _, call := range trace {
		if call.Method == DeviceLaunchersList && strings.Contains(string(call.Params), `"refresh":true`) {
			t.Errorf("task view tried fresh launcher discovery on %s", call.Device)
		}
	}
	if ctx.Err() != nil || len(got) != 1 || got[0].Execution == nil || got[0].Execution.Launcher != "codex" || got[0].ExecutionError != "" {
		t.Fatalf("task view did not return the available fallback within the deadline: tasks = %+v, context = %v", got, ctx.Err())
	}

	f.answerNode(DeviceLaunchersList, func(machine string, params json.RawMessage) (any, error) {
		launchers := []proto.Launcher{{Name: "codex", Agent: "codex"}}
		if machine == "remote" && strings.Contains(string(params), `"refresh":true`) {
			launchers = append(launchers, proto.Launcher{Name: "wrap", Agent: "codex"})
		}
		return map[string]any{"launchers": launchers}, nil
	})
	task, _ := taskByID(s, "remote")
	ex, err := s.schedule().TaskExecution(t.Context(), task, true)
	if err != nil || ex.Launcher != "wrap" {
		t.Fatalf("live validation did not use the recovered launcher: execution = %+v, error = %v", ex, err)
	}
}

func TestTasksViewMemoLeavesFailedDiscoveryUnknown(t *testing.T) {
	s, f, _ := taskViewFixture(t)
	advance := launcherListTestClock(s)
	f.mu.Lock()
	remote := f.zshrc["remote"]
	delete(f.zshrc, "remote")
	f.mu.Unlock()

	var trace []DeviceCall
	ctx := context.WithValue(t.Context(), deviceCallsForTest{}, &trace)
	got := s.schedule().TasksView(ctx, func(task schedule.Task) bool { return task.ID == "remote" || task.ID == "remote-pinned" })
	if _, lists := taskViewReadsIn(trace); len(lists) != 1 || lists["remote"] != 1 {
		t.Errorf("failed catalog reads = %v, want one attempt for both rows", lists)
	}
	if len(got) != 2 {
		t.Fatalf("got %d tasks, want 2", len(got))
	}
	for _, task := range got {
		ex := task.Execution
		if task.ExecutionError != "" || ex == nil || ex.Agent != "" || ex.Fingerprint != "" || ex.BindingFingerprint == "" {
			t.Errorf("%s: execution = %+v, error = %q, want only the binding fingerprint", task.ID, ex, task.ExecutionError)
		}
	}

	f.mu.Lock()
	f.zshrc["remote"] = remote
	f.mu.Unlock()
	// The launcher cache remembers the failed read for launcherlist.FailureTTL (#22271), so a view does not wait on a
	// failing computer again; the request memo keeps nothing, so the first request past that window reads it anew.
	advance(launcherlist.FailureTTL)
	view, ok := s.schedule().TaskView(ctx, "remote")
	if !ok || view.Execution == nil || view.Execution.Fingerprint == "" || view.Execution.Agent != "claude" {
		t.Fatalf("next request did not observe the recovered catalog: %+v", view.Execution)
	}
}
