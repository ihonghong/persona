//go:build !assistant_shard || assistant_task

package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

func TestTaskWorkspaceScratchJSONRoundTrip(t *testing.T) {
	for _, raw := range []string{`"scratch"`, `"new"`, `"none"`, `{"existing":"/code/app"}`, `{"existing":"/code/app","queue":true}`, `{"new":{"branch":"task/demo"}}`} {
		var cur TaskWorkspace
		if err := json.Unmarshal([]byte(raw), &cur); err != nil {
			t.Fatalf("unmarshal %s: %v", raw, err)
		}
		if raw == `"scratch"` && cur.Mode != workspaceScratch {
			t.Fatalf("mode = %q, want %q", cur.Mode, workspaceScratch)
		}
		out, err := json.Marshal(cur)
		if err != nil || string(out) != raw {
			t.Fatalf("roundtrip %s -> %s, %v", raw, out, err)
		}
	}
	var space TaskWorkspace
	spaceRaw := `{"mode":"space","space":"example-space","target_subpath":"trips"}`
	if err := json.Unmarshal([]byte(spaceRaw), &space); err != nil || space.Mode != workspaceSpace ||
		space.Space != "example-space" || space.TargetSubpath != "trips" {
		t.Fatalf("unmarshal space: %+v %v", space, err)
	}
	if out, err := json.Marshal(space); err != nil || string(out) != spaceRaw {
		t.Fatalf("marshal space = %s, %v", out, err)
	}
	var bad TaskWorkspace
	if err := json.Unmarshal([]byte(`"unknown"`), &bad); err == nil {
		t.Fatal("accepted unknown string workspace mode")
	}
}
func TestTaskWorkspaceScratchPlanPreviewAndDispatch(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s, f, calls := scratchTaskService(t)
		worktreeStatusCalled := false
		f.nodes["worktree.status"] = func(string, json.RawMessage) (any, error) {
			worktreeStatusCalled = true
			return proto.WorktreeStatus{}, nil
		}
		args := `{"tasks":[{"title":"Web research","prompt":"Investigate ecosystem options","role":"worker","machine":"box","workspace":"scratch","readonly":false,"permission":"bypassPermissions","user_requested":false,"why":"No local repository needed","done_when":["Summary produced"]}]}`
		_, err := s.toolTaskPlan(context.Background(), "scratch-chat", json.RawMessage(args))
		if err != nil {
			t.Fatalf("task_plan scratch failed: %v", err)
		}
		p := readonlyFeedPlan(t, s, "scratch-chat")
		if len(*calls) != 1 || !(*calls)[0].DryRun {
			t.Fatalf("preview calls = %+v, want single dry_run call", *calls)
		}
		if worktreeStatusCalled {
			t.Fatal("scratch workspace should not probe worktree.status")
		}
		if len(f.starts) != 0 {
			t.Fatal("waiting plan preview must not start an agent")
		}
		pt := p.Tasks[0]
		wantPath := "/home/me/.persona/scratch/" + pt.ReservedTodoID
		if pt.Workspace == nil || pt.Workspace.Mode != workspaceScratch || pt.WorkspaceResolved == nil ||
			pt.WorkspaceResolved.Path != wantPath || pt.WorkspaceResolved.Created || pt.WorkspaceResolved.Reused {
			t.Fatalf("unexpected preview resolution: %+v", pt)
		}
		started, err := s.startPlan(context.Background(), p.ID, nil, false)
		if err != nil {
			t.Fatalf("startPlan: %v", err)
		}
		synctest.Wait()
		saved, err := s.loadPlan(context.Background(), started.ID)
		if err != nil {
			t.Fatal(err)
		}
		var realCalls int
		for _, c := range *calls {
			if !c.DryRun {
				realCalls++
			}
		}
		if realCalls != 1 {
			t.Fatalf("real scratch prepare calls = %d, want 1 (all=%+v)", realCalls, *calls)
		}
		if len(f.starts) != 1 || f.starts[0]["cwd"] != wantPath {
			t.Fatalf("starts = %+v, want cwd %s", f.starts, wantPath)
		}
		if saved.Tasks[0].Cwd != wantPath || saved.Tasks[0].WorkspaceResolved == nil || !saved.Tasks[0].WorkspaceResolved.Created ||
			saved.Tasks[0].MachinePolicy != machineFixed || onlyTodo(s).Agents[0].Cwd != wantPath {
			t.Fatalf("saved task=%+v todo=%+v", saved.Tasks[0], onlyTodo(s))
		}
	})
}
func TestTaskWorkspaceScratchReuseForSameTodo(t *testing.T) {
	s, _, calls := scratchTaskService(t)
	ctx := context.Background()
	todo, err := s.createTodo(ctx, "Research task", "", "scratch-chat", "")
	if err != nil {
		t.Fatal(err)
	}
	task := PlanTask{TodoID: todo.ID, Machine: "box", MachinePolicy: machineFlexible, Workspace: &TaskWorkspace{Mode: workspaceScratch}}
	if err := s.admitTaskWorkspace(ctx, &task); err != nil {
		t.Fatalf("first admit: %v", err)
	}
	wantPath := "/home/me/.persona/scratch/" + todo.ID
	if task.Cwd != wantPath || !task.WorkspaceResolved.Created || task.WorkspaceResolved.Reused || task.MachinePolicy != machineFixed {
		t.Fatalf("first admit state = %+v (resolved=%+v)", task, task.WorkspaceResolved)
	}
	retryTask := PlanTask{TodoID: todo.ID, Machine: "box", MachinePolicy: machineFixed,
		Workspace: &TaskWorkspace{Mode: workspaceScratch}, WorkspaceResolved: task.WorkspaceResolved}
	if err := s.admitTaskWorkspace(ctx, &retryTask); err != nil {
		t.Fatalf("second admit (reuse): %v", err)
	}
	if retryTask.Cwd != wantPath || retryTask.WorkspaceResolved.Created || !retryTask.WorkspaceResolved.Reused {
		t.Fatalf("reuse state = %+v (resolved=%+v)", retryTask, retryTask.WorkspaceResolved)
	}
	if len(*calls) != 2 || (*calls)[0].DryRun || (*calls)[1].DryRun {
		t.Fatalf("calls = %+v, want two non-dry-run calls", *calls)
	}
	moved := retryTask
	moved.Machine = "other-box"
	if err := s.admitTaskWorkspace(ctx, &moved); err == nil || !strings.Contains(err.Error(), "cannot move") {
		t.Fatalf("expected machine_local refusal, got %v", err)
	}
}
func TestTaskWorkspaceScratchGuardrailsAndValidation(t *testing.T) {
	s, f, _ := scratchTaskService(t)
	f.devices = []Device{{ID: "box", Name: "Box", Home: "/home/me", DataDir: "/state", Online: true, Reachable: true, ScratchWorkspace: true}}
	ctx := context.Background()
	for _, cwd := range []string{"~/.persona/assistant", "/state/assistant", "/home/me/.persona/assistant-m-abc"} {
		args, _ := json.Marshal(map[string]any{
			"tasks": []any{map[string]any{
				"title": "Bad", "prompt": "Test", "role": "worker", "machine": "box",
				"cwd": cwd, "workspace": "scratch", "readonly": true, "user_requested": true, "why": "test", "goal": "test",
			}},
		})
		_, err := s.toolTaskPlan(ctx, "guard-chat", args)
		var msg *i18n.Message
		if !errors.As(err, &msg) || msg.Key != "rpc-errors.agent_assistant_workspace" {
			t.Fatalf("cwd=%q with scratch: got %v, want rpc-errors.agent_assistant_workspace", cwd, err)
		}
	}
	argsWithCwd := `{"tasks":[{"title":"Bad","prompt":"Test","role":"worker","machine":"box","cwd":"/code/app","workspace":"scratch","readonly":true,"user_requested":true,"why":"test","goal":"test"}]}`
	if _, err := s.toolTaskPlan(ctx, "guard-chat", json.RawMessage(argsWithCwd)); err == nil || !strings.Contains(err.Error(), "cannot be combined with cwd") {
		t.Fatalf("scratch+cwd: got %v, want cannot be combined with cwd", err)
	}
	argsNoCwd := `{"tasks":[{"title":"Bad","prompt":"Test","role":"worker","machine":"box","readonly":true,"user_requested":true,"why":"test","goal":"test"}]}`
	if _, err := s.toolTaskPlan(ctx, "guard-chat", json.RawMessage(argsNoCwd)); err == nil || !strings.Contains(err.Error(), "title, prompt and cwd are required") {
		t.Fatalf("missing cwd without scratch: got %v, want title, prompt and cwd are required", err)
	}
	f.nodes[nodeproto.MethodWorkspaceScratchPrepare] = func(string, json.RawMessage) (any, error) {
		return nodeproto.ScratchWorkspaceResult{Path: "/state/assistant", Created: true}, nil
	}
	argsScratch := `{"tasks":[{"title":"Research","prompt":"Test","role":"worker","machine":"box","workspace":"scratch","readonly":true,"user_requested":true,"why":"test","goal":"test"}]}`
	_, err := s.toolTaskPlan(ctx, "guard-chat", json.RawMessage(argsScratch))
	var msg *i18n.Message
	if !errors.As(err, &msg) || msg.Key != "rpc-errors.agent_assistant_workspace" {
		t.Fatalf("misbehaving node returning assistant dir: got %v, want rpc-errors.agent_assistant_workspace", err)
	}
	if len(f.starts) != 0 {
		t.Fatalf("expected no starts, got %v", f.starts)
	}
}
func TestTaskWorkspaceScratchOldNodeCompatibility(t *testing.T) {
	ctx := context.Background()
	for _, name := range []string{"capability_absent", "unknown_method_rpc"} {
		t.Run(name, func(t *testing.T) {
			s, f, calls := scratchTaskService(t)
			if name == "capability_absent" {
				f.devices[0].ScratchWorkspace = false
			} else {
				f.nodes[nodeproto.MethodWorkspaceScratchPrepare] = func(string, json.RawMessage) (any, error) {
					return nil, errors.New("unknown method workspace.scratch.prepare")
				}
			}
			args := `{"tasks":[{"title":"Research","prompt":"Investigate","role":"worker","machine":"box","workspace":"scratch","readonly":true,"user_requested":true,"why":"test","goal":"test"}]}`
			_, err := s.toolTaskPlan(ctx, "old-node-chat", json.RawMessage(args))
			var re *rpc.Error
			if !errors.As(err, &re) || re.Code != "scratch_unsupported" || len(*calls) != 0 || len(f.starts) != 0 {
				t.Fatalf("old node err=%v calls=%v starts=%v", err, *calls, f.starts)
			}
		})
	}
}

func TestTaskWorkspaceScratchAutoPlacementAndOldNodeFiltering(t *testing.T) {
	for _, tc := range []struct{ name, machine, home string }{
		{"skips_old_node_and_places_on_capable_node", "linux-heavy", "/home/linux"},
		{"hub_fallback_succeeds_for_scratch", "hub-1", "/home/hub"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			env := newPlacementTestEnv(t)
			for i, d := range env.f.Hub.(*fakeHub).devices {
				env.f.Hub.(*fakeHub).devices[i].ScratchWorkspace = d.ID == tc.machine
			}
			prefix := tc.home + "/.persona/scratch/"
			env.f.Hub.(*fakeHub).nodes = map[string]nodeAnswer{
				nodeproto.MethodWorkspaceScratchPrepare: func(machine string, raw json.RawMessage) (any, error) {
					var req nodeproto.ScratchWorkspaceRequest
					_ = json.Unmarshal(raw, &req)
					return nodeproto.ScratchWorkspaceResult{Path: prefix + string(req.TodoID), Created: !req.DryRun}, nil
				},
			}
			ctx := context.Background()
			args := `{"tasks":[{"title":"Ecosystem scan","prompt":"Read docs online","role":"worker","workspace":"scratch","readonly":true,"user_requested":true,"why":"No local checkout","goal":"Summarize docs"}]}`
			if _, err := env.s.toolTaskPlanFrom(ctx, "hub-1", "conv_pub", json.RawMessage(args)); err != nil {
				t.Fatalf("task_plan auto scratch: %v", err)
			}
			env.s.sweepPendingPlacement(ctx)
			waitFor(t, "scratch auto-placed agent started", func() bool {
				return env.s.taskStarting.Load() == 0 && len(onlyTodo(env.s).Agents) == 1
			})
			agent := onlyTodo(env.s).Agents[0]
			if agent.MachineID != tc.machine || !strings.HasPrefix(agent.Cwd, prefix+"todo_") {
				t.Fatalf("got %q on %q, want managed scratch on %q", agent.Cwd, agent.MachineID, tc.machine)
			}
		})
	}
	t.Run("all_old_nodes_refused_and_directory_diagnostics_preserved", func(t *testing.T) {
		env := newPlacementTestEnv(t)
		ctx := context.Background()
		args := `{"tasks":[{"title":"No scratch nodes","prompt":"Read docs","role":"worker","workspace":"scratch","readonly":true,"user_requested":true,"why":"No repo","goal":"Read"}]}`
		if _, err := env.s.toolTaskPlanFrom(ctx, "hub-1", "conv_pub", json.RawMessage(args)); err != nil {
			t.Fatalf("task_plan: %v", err)
		}
		todo := onlyTodo(env.s)
		rec := env.doReq(http.MethodPost, "/api/v1/assistant/placement/"+todo.ID+"/assign", roleExtension, "sched-ext", `{"machine":"linux-idle","version":1}`)
		if rec.Code != http.StatusUnprocessableEntity || !strings.Contains(rec.Body.String(), "scratch_unsupported") {
			t.Fatalf("assign old node = %d %s, want 422 scratch_unsupported", rec.Code, rec.Body.String())
		}
		env.s.sweepPendingPlacement(ctx)
		p, idx, pt, found := env.s.findPendingPlacementTask(ctx, todo.ID)
		if !found || pt.Queue == nil || pt.Queue.Key != pendingPlacementQueueKey || pt.Placement == nil {
			t.Fatalf("expected queued task with placement diagnostics: plan=%+v idx=%d pt=%+v", p, idx, pt)
		}
		var sawHit bool
		for _, c := range pt.Placement.Candidates {
			for _, h := range c.Hits {
				if h.Key == "scratch_unsupported" {
					sawHit = true
				}
			}
		}
		if !sawHit {
			t.Fatalf("expected scratch_unsupported candidate hit, got %+v", pt.Placement.Candidates)
		}
		env.f.Hub.(*fakeHub).nodes = map[string]nodeAnswer{
			"fs.stat": func(string, json.RawMessage) (any, error) {
				return map[string]any{"stats": []any{}}, nil
			},
		}
		argsMissing := `{"tasks":[{"title":"Missing dir","prompt":"Read code","role":"worker","cwd":"/does/not/exist","readonly":true,"user_requested":true,"why":"Repo","goal":"Read"}]}`
		if _, err := env.s.toolTaskPlanFrom(ctx, "hub-1", "conv_pub", json.RawMessage(argsMissing)); err != nil {
			t.Fatalf("task_plan missing cwd: %v", err)
		}
		var missingTodoID string
		for _, td := range env.s.todosOf(ctx, "*") {
			if td.Title == "Missing dir" {
				missingTodoID = td.ID
			}
		}
		assertAssignRefusal := func(code string) {
			t.Helper()
			rec := env.doReq(http.MethodPost, "/api/v1/assistant/placement/"+missingTodoID+"/assign", roleExtension, "sched-ext", `{"machine":"linux-idle","version":1}`)
			if rec.Code != http.StatusUnprocessableEntity || !strings.Contains(rec.Body.String(), code) {
				t.Fatalf("directory assign = %d %s, want 422 %s", rec.Code, rec.Body.String(), code)
			}
		}
		assertAssignRefusal("directory_unknown")
		env.f.mu.Lock()
		env.f.Hub.(*fakeHub).nodes["fs.stat"] = func(_ string, raw json.RawMessage) (any, error) {
			return directoryStats(statRequestPath(t, raw), "missing"), nil
		}
		env.f.mu.Unlock()
		assertAssignRefusal("directory_missing")
	})
}
func TestTaskWorkspaceScratchFlexibleHealthDetour(t *testing.T) {
	s, f := rerouteHub(t)
	for i := range f.devices {
		switch f.devices[i].ID {
		case "l4", "box":
			f.devices[i].ScratchWorkspace = true
		case "server":
			f.devices[i].ScratchWorkspace = false
		}
	}
	blockWorkLauncher(s, "l4")
	pl := newPlacement("l4", "enforce")
	ctx := context.WithValue(context.Background(), placementKey{}, pl)
	task := PlanTask{
		Machine:       "l4",
		MachinePolicy: machineFlexible,
		Launcher:      "work",
		Role:          "worker",
		Workspace:     &TaskWorkspace{Mode: workspaceScratch},
	}
	moved := s.healthyPlace(ctx, &task)
	if !moved || task.Machine != "box" || task.Cwd != "" || task.WorkspaceResolved != nil {
		t.Fatalf("healthyPlace moved=%v task=%+v, want box with empty cwd", moved, task)
	}
	var skippedOld bool
	for _, c := range pl.Candidates {
		if c.Machine == "server" {
			for _, h := range c.Hits {
				if h.Key == "scratch_unsupported" {
					skippedOld = true
				}
			}
		}
	}
	if !skippedOld {
		t.Fatalf("expected server to be skipped with scratch_unsupported hit, got %+v", pl.Candidates)
	}
}

func TestSpaceWorkspaceFallsBackToScratchOnTheSameHost(t *testing.T) {
	s, f, calls := scratchTaskService(t)
	f.devices[0].SpaceWorkspace = false
	task := PlanTask{
		TodoID: "todo_space_old_node", Machine: "box",
		Workspace: &TaskWorkspace{Mode: workspaceSpace, Space: "example-space",
			SpaceDir: "/home/me/.persona/tracks/example-space", TargetSubpath: "trips"},
	}
	res, err := s.prepareSpaceWorkspace(context.Background(), &task, false)
	if err != nil {
		t.Fatalf("same-host scratch fallback: %v", err)
	}
	if len(*calls) != 1 || (*calls)[0].TodoID != "todo_space_old_node" {
		t.Fatalf("scratch calls = %+v, want one on box", *calls)
	}
	if res.Path != "/home/me/.persona/scratch/todo_space_old_node" || res.SpaceDir != task.Workspace.SpaceDir ||
		res.TargetDir != "/home/me/.persona/tracks/example-space/trips" {
		t.Fatalf("fallback result = %+v", res)
	}
}

func TestSpaceWorkspaceForgedSelectionRejectedWithoutCaller(t *testing.T) {
	s, _, _ := scratchTaskService(t)
	task := PlanTask{Machine: "box", Workspace: &TaskWorkspace{
		Mode: workspaceSpace, Space: "other-space", TargetSubpath: "trips",
	}}
	if err := s.normalizeDispatchWorkspace(context.Background(), "box", "unknown-conversation", &task); err == nil {
		t.Fatal("accepted a forged Space selection from a conversation with no Space caller")
	}
}

type spacePendingTrust struct{ pending []string }

func (s spacePendingTrust) PendingMachineIDs(context.Context) ([]string, error) {
	return s.pending, nil
}

func TestSpaceWorkspaceMachineSelection(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s, f, calls := scratchTaskService(t)
		ctx := context.Background()
		const host, remote, chat = "host-a", "remote-b", "space-chat"
		f.devices = append(f.devices, f.devices[0])
		f.devices[0].ID, f.devices[0].Name = host, host
		f.devices[1].ID, f.devices[1].Name = remote, remote
		f.sessions[host] = []proto.Session{{SessionID: chat, Assistant: true, Space: "example-space"}}
		f.sessions[remote] = nil
		s.trackReg.mu.Lock()
		s.trackReg.list, s.trackReg.at = []trackEntry{{Slug: "example-space", DirName: "tracks/example-space"}}, time.Now()
		s.trackReg.mu.Unlock()
		plan := func(fields string) error {
			args := `{"tasks":[{"title":"Research","prompt":"Read docs","role":"worker","why":"Research","goal":"Summarize",` + fields + `}]}`
			_, err := s.toolTaskPlanFrom(ctx, host, chat, json.RawMessage(args))
			return err
		}
		wantError := func(err error, key string) {
			t.Helper()
			var msg *i18n.Message
			if !errors.As(err, &msg) || msg.Key != "assistant-tasks_workspace."+key {
				t.Fatalf("got %v, want %s", err, key)
			}
		}
		for _, suffix := range []string{"", "/notes", "/work/.claude", "/work/CLAUDE.md"} {
			wantError(plan(`"machine":"host-a","cwd":"/home/me/.persona/tracks/example-space`+suffix+`"`), "space_workdir_required")
		}
		bad := PlanTask{Cwd: "/home/me/.persona/tracks/example-space/work", Workspace: &TaskWorkspace{Mode: workspaceScratch}}
		if err := s.normalizeDispatchWorkspace(ctx, host, chat, &bad); err == nil || bad.Machine != "" || bad.MachinePolicy != "" {
			t.Fatalf("scratch with cwd: %v, placement=%+v", err, bad)
		}
		const target = `"machine":"remote-b","readonly":true,"user_requested":true`
		wantError(plan(target+`,"workspace":{"none":true}`), "none_requires_cwd")
		s.trustSrc = spacePendingTrust{pending: []string{remote}}
		wantError(plan(target), "space_host_required")
		wantError(plan(target+`,"machine_policy":"flexible","workspace":"none","cwd":"/home/me/.persona/tracks/example-space/work"`), "space_host_required")
		if err := plan(`"machine":"unknown","readonly":true,"user_requested":true`); err == nil || !strings.Contains(err.Error(), "unknown machine") {
			t.Fatalf("unknown machine: %v", err)
		}
		if err := plan(target + `,"machine_policy":"invalid"`); err == nil || !strings.Contains(err.Error(), "unknown machine_policy") {
			t.Fatalf("invalid policy: %v", err)
		}
		_, err := s.runTool(ctx, host, chat, "agent_start", json.RawMessage(`{"machine":"remote-b","prompt":"Read docs"}`))
		wantError(err, "space_host_required")
		if len(*calls) != 0 || len(f.starts) != 0 {
			t.Fatal("rejected dispatch prepared or started a workspace")
		}
		if err := plan(`"readonly":false,"permission":"bypassPermissions","user_requested":false,"done_when":["Summary produced"]`); err != nil {
			t.Fatal(err)
		}
		p := readonlyFeedPlan(t, s, chat)
		if task := p.Tasks[0]; task.Machine != host || !task.spaceWorkspace() {
			t.Fatalf("default placement = %+v", task)
		}
		_, err = s.startPlan(ctx, p.ID, []PlanTask{{Machine: remote}}, false)
		wantError(err, "space_host_required")
		s.trustSrc = nil
		ordinary := PlanTask{Machine: remote}
		if err := s.normalizeDispatchWorkspace(ctx, host, chat, &ordinary); err != nil || !ordinary.spaceWorkspace() || !ordinary.prepareSpaceFirst {
			t.Fatalf("ordinary online remote Space was rejected: %v %+v", err, ordinary)
		}
		if err := plan(target + `,"workspace":"scratch","capability":"readonly"`); err != nil {
			t.Fatal(err)
		}
		synctest.Wait()
		if agents := onlyTodo(s).Agents; len(agents) != 1 || agents[0].MachineID != remote || !strings.Contains(agents[0].Cwd, "/scratch/") {
			t.Fatalf("expected remote scratch, got %+v", agents)
		}
	})
}
