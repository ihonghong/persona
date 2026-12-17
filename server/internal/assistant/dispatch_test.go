//go:build !assistant_shard || assistant_task

package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestDispatchIsOffByDefault(t *testing.T) {
	s, f, _ := newDispatchService(t, false)
	if tools := s.mcpTools(context.Background(), false); toolListed(tools, "dispatch_start") || toolListed(tools, "dispatch_read") {
		t.Fatal("the dispatch tools are listed with the switch off")
	}
	if r := dispatchCall(s, "mac", "caller-0001", "dispatch_start", `{"machine":"box","cwd":"/code/app","prompt":"run the tests"}`); !r.IsError || !strings.Contains(resultText(r), "agents.dispatch.enabled") || len(f.starts) != 0 {
		t.Fatalf("result %q, starts %v", resultText(r), f.starts)
	}
	if n := len(s.todosOf(context.Background(), "*")); n != 0 {
		t.Fatalf("a refused dispatch made %d todos", n)
	}
}

func TestDispatchToolsAreTheAgentsWhenOn(t *testing.T) {
	s, _, _ := newDispatchService(t, true)
	if tools := s.mcpTools(context.Background(), false); !toolListed(tools, "dispatch_start") || !toolListed(tools, "dispatch_read") {
		t.Fatal("the dispatch tools are not listed for an agent")
	}
	if toolListed(s.mcpTools(context.Background(), true), "dispatch_start") {
		t.Fatal("dispatch_start is listed for an assistant conversation")
	}
}

func TestDispatchStartsOnAnotherComputerAndReadsTheResult(t *testing.T) {
	s, f, store := newDispatchService(t, true)
	r := dispatchCall(s, "mac", "caller-0001", "dispatch_start", `{"machine":"box","cwd":"/code/app","prompt":"run the Linux tests and report failures"}`)
	if out := resultText(r); r.IsError || !strings.Contains(out, "session s1") {
		t.Fatalf("start: %q", out)
	}
	if len(f.starts) != 1 || f.starts[0]["cwd"] != "/code/app" {
		t.Fatalf("starts %v", f.starts)
	}
	if prompt, _ := f.starts[0]["prompt"].(string); !strings.Contains(prompt, "handed to you by another coding agent") || !strings.Contains(prompt, "fix the build") || !strings.HasSuffix(prompt, "run the Linux tests and report failures") {
		t.Fatalf("the new agent's first message:\n%s", prompt)
	}
	var started string
	for _, c := range f.calls {
		if c.Method == DeviceSessionStart {
			started = c.Device
		}
	}
	if started != "box" {
		t.Fatalf("the agent started on %q, want box", started)
	}
	if out := resultText(dispatchCall(s, "mac", "caller-0001", "dispatch_read", `{"session_id":"s1"}`)); !strings.Contains(out, ": working.") || !strings.Contains(out, "not its result yet") {
		t.Fatalf("read while working: %q", out)
	}
	records, err := store.SettingsPrefix(context.Background(), "placement.")
	if err != nil || len(records) != 1 {
		t.Fatalf("dispatch placement count = %d, %v", len(records), err)
	}
	for _, raw := range records {
		var p placement
		if err := json.Unmarshal(raw, &p); err != nil || p.SessionID != "s1" {
			t.Fatalf("dispatch placement %s, %v", raw, err)
		}
		checkPlacementGolden(t, &p, "v1 report box -> box (requested_machine) | box")
	}
	setStatus(f, "box", "s1", proto.StatusDone)
	f.setItems(proto.Item{ID: "i1", Role: "assistant", Kind: proto.KindText, Text: "2 tests fail on Linux: TestA, TestB"})
	if out := resultText(dispatchCall(s, "mac", "caller-0001", "dispatch_read", `{"session_id":"s1"}`)); !strings.Contains(out, ": stopped.") || !strings.Contains(out, "2 tests fail on Linux: TestA, TestB") {
		t.Fatalf("read after it stopped: %q", out)
	}
	if out := resultText(dispatchCall(s, "mac", "caller-0001", "dispatch_read", `{}`)); !strings.Contains(out, "box (id box): online") || strings.Contains(out, "mac (id mac)") || !strings.Contains(out, "- s1 on box (/code/app): stopped") {
		t.Fatalf("overview: %q", out)
	}
}

func TestDispatchStartsWithMatchingLocalTabAndSessionNames(t *testing.T) {
	s, f, st := newDispatchService(t, true)
	f.startReply = func(_ map[string]any, sess *proto.Session) *proto.StartInstead {
		sess.SlotID, sess.SpaceKind, sess.SlotName = "w1:t1", "herdr", "run-the-linux-tests-2"
		return nil
	}
	result := dispatchCall(s, "mac", "caller-0001", "dispatch_start", `{"machine":"box","cwd":"/code/app","prompt":"run the Linux tests"}`)
	if result.IsError || len(f.starts) != 1 || f.starts[0]["tab_name"] != "run-the-linux-tests" || f.starts[0]["title"] != f.starts[0]["tab_name"] {
		t.Fatalf("dispatch: %s, starts %v", resultText(result), f.starts)
	}
	waitAgentTabNaming(t, s)
	// A duplicate label gets a suffix from herdr. Inventory uses that actual label even after the manager restarts.
	other := newServiceOn(t, f, st)
	session := proto.Session{SessionID: "s1", Title: "Native prompt", TitleSource: proto.TitleSourcePrompt}
	other.nameAgentRow("box", &session)
	if session.Title != "run-the-linux-tests-2" {
		t.Fatalf("persisted session title = %q", session.Title)
	}
}

func TestDispatchReadWaitsForTheTaskToStop(t *testing.T) {
	old := dispatchPoll
	dispatchPoll = 5 * time.Millisecond
	t.Cleanup(func() { dispatchPoll = old })
	s, f, _ := newDispatchService(t, true)
	if r := dispatchCall(s, "mac", "caller-0001", "dispatch_start", `{"machine":"box","cwd":"/code/app","prompt":"build it"}`); r.IsError {
		t.Fatal(resultText(r))
	}
	f.setItems(proto.Item{ID: "i1", Role: "assistant", Kind: proto.KindText, Text: "built"})
	polled := make(chan struct{})
	f.answerNode(DeviceSessionGet, func(machine string, _ json.RawMessage) (any, error) {
		if machine != "box" {
			return nil, fmt.Errorf("unexpected machine %q", machine)
		}
		select {
		case <-polled:
			return map[string]any{"session": map[string]any{"session_id": "s1", "status": proto.StatusDone}, "ok": true}, nil
		default:
			close(polled)
			return map[string]any{"session": map[string]any{"session_id": "s1", "status": proto.StatusWorking}, "ok": true}, nil
		}
	})
	if out := resultText(dispatchCall(s, "mac", "caller-0001", "dispatch_read", `{"session_id":"s1","wait_seconds":5}`)); !strings.Contains(out, ": stopped.") || !strings.Contains(out, "built") {
		t.Fatalf("read: %q", out)
	}
}

func TestDispatchReadIsOnlyForTheAgentThatDispatched(t *testing.T) {
	s, f, _ := newDispatchService(t, true)
	f.sessions["mac"] = append(f.sessions["mac"], proto.Session{SessionID: "other-0002", Status: proto.StatusWorking})
	if r := dispatchCall(s, "mac", "caller-0001", "dispatch_start", `{"machine":"box","cwd":"/code/app","prompt":"build it"}`); r.IsError {
		t.Fatal(resultText(r))
	}
	if r := dispatchCall(s, "mac", "other-0002", "dispatch_read", `{"session_id":"s1"}`); !r.IsError || !strings.Contains(resultText(r), "no task s1 among those you dispatched") {
		t.Fatalf("another agent read it: %q", resultText(r))
	}
	if out := resultText(dispatchCall(s, "mac", "other-0002", "dispatch_read", `{}`)); strings.Contains(out, "s1") {
		t.Fatalf("another agent's overview lists it: %q", out)
	}
}

func TestDispatchedTaskDoesNotDispatch(t *testing.T) {
	s, f, _ := newDispatchService(t, true)
	if r := dispatchCall(s, "mac", "caller-0001", "dispatch_start", `{"machine":"box","cwd":"/code/app","prompt":"build it"}`); r.IsError {
		t.Fatal(resultText(r))
	}
	if r := dispatchCall(s, "box", "s1", "dispatch_start", `{"machine":"mac","cwd":"/code/app","prompt":"and back"}`); !r.IsError || !strings.Contains(resultText(r), "a dispatched task does not dispatch") || len(f.starts) != 1 {
		t.Fatalf("result %q, starts %d", resultText(r), len(f.starts))
	}
}

func TestDispatchLimitsWorkingTasks(t *testing.T) {
	s, f, _ := newDispatchService(t, true)
	f.hello.Agents.Dispatch.MaxActive = 2
	start := func() proto.ToolResult {
		return dispatchCall(s, "mac", "caller-0001", "dispatch_start", `{"machine":"box","cwd":"/code/app","prompt":"build it"}`)
	}
	for range 2 {
		if r := start(); r.IsError {
			t.Fatal(resultText(r))
		}
	}
	if r := start(); !r.IsError || !strings.Contains(resultText(r), "the limit is 2") || len(f.starts) != 2 {
		t.Fatalf("third start: %q, starts %d", resultText(r), len(f.starts))
	}
	setStatus(f, "box", "s1", proto.StatusDone)
	if r := start(); r.IsError {
		t.Fatalf("a start after one stopped: %q", resultText(r))
	}
}

func TestDispatchRefusals(t *testing.T) {
	cases := []struct {
		name, machine, session, args, want string
		setup                              func(f *fakeHub)
	}{
		{name: "own computer", machine: "mac", session: "caller-0001", args: `{"machine":"mac","cwd":"/c","prompt":"p"}`, want: "the computer you run on"},
		{name: "unknown computer", machine: "mac", session: "caller-0001", args: `{"machine":"nas","cwd":"/c","prompt":"p"}`, want: `unknown computer "nas"`},
		{name: "missing prompt", machine: "mac", session: "caller-0001", args: `{"machine":"box","cwd":"/c"}`, want: "are required"},
		{name: "no caller", machine: "mac", session: "", args: `{"machine":"box","cwd":"/c","prompt":"p"}`, want: "cannot tell which agent is calling"},
		{name: "offline", machine: "mac", session: "caller-0001", args: `{"machine":"box","cwd":"/c","prompt":"p"}`, want: "box is offline", setup: func(f *fakeHub) { f.offline = map[string]bool{"box": true} }},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			s, f, _ := newDispatchService(t, true)
			if c.setup != nil {
				c.setup(f)
			}
			if r := dispatchCall(s, c.machine, c.session, "dispatch_start", c.args); !r.IsError || !strings.Contains(resultText(r), c.want) {
				t.Fatalf("result (error=%v) %q, want an error with %q", r.IsError, resultText(r), c.want)
			}
			if len(f.agentSent) != 0 || f.agents != 0 {
				t.Fatalf("an agent was started: %v", f.starts)
			}
		})
	}
}

func TestDispatchAllowsLegacyWorkMachine(t *testing.T) {
	for _, legacy := range []string{"box", "mac"} {
		t.Run("legacy_work_"+legacy, func(t *testing.T) {
			s, f, _ := newDispatchService(t, true)
			f.hello.Assistant.WorkMachines = []string{legacy}
			if r := dispatchCall(s, "mac", "caller-0001", "dispatch_start", `{"machine":"box","cwd":"/code/app","prompt":"build it"}`); r.IsError || len(f.starts) != 1 {
				t.Fatalf("legacy work=%s: %q starts=%d", legacy, resultText(r), len(f.starts))
			}
		})
	}
}

func TestDispatchStartWithoutAnAnswerIsNotRetried(t *testing.T) {
	s, f, _ := newDispatchService(t, true)
	f.failStart = fmt.Errorf("box: %w", context.DeadlineExceeded)
	if r := dispatchCall(s, "mac", "caller-0001", "dispatch_start", `{"machine":"box","cwd":"/code/app","prompt":"build it"}`); !r.IsError || !strings.Contains(resultText(r), "may or may not have started") {
		t.Fatalf("result %q", resultText(r))
	}
	f.failStart = fmt.Errorf("box: %w", apierr.ErrOffline)
	if r := dispatchCall(s, "mac", "caller-0001", "dispatch_start", `{"machine":"box","cwd":"/code/app","prompt":"build it"}`); !strings.Contains(resultText(r), "box is offline") {
		t.Fatalf("result %q", resultText(r))
	}
}

func TestDispatchStartInANewWorktree(t *testing.T) {
	s, f, _ := newDispatchService(t, true)
	r := dispatchCall(s, "mac", "caller-0001", "dispatch_start", `{"machine":"box","cwd":"/code/app","prompt":"build it","worktree":{"branch":"fix/linux"}}`)
	if r.IsError || !strings.Contains(resultText(r), "new worktree on branch fix/linux") {
		t.Fatalf("result %q", resultText(r))
	}
	if len(f.starts) != 1 || f.starts[0]["cwd"] != "/wt/app/fix-linux" || f.starts[0]["workspace_id"] != "ws-new" {
		t.Fatalf("starts %v", f.starts)
	}
}

func TestDispatchedTasksSurviveARestart(t *testing.T) {
	s, f, st := newDispatchService(t, true)
	if r := dispatchCall(s, "mac", "caller-0001", "dispatch_start", `{"machine":"box","cwd":"/code/app","prompt":"build it"}`); r.IsError {
		t.Fatal(resultText(r))
	}
	setStatus(f, "box", "s1", proto.StatusDone)
	f.setItems(proto.Item{ID: "i1", Role: "assistant", Kind: proto.KindText, Text: "built"})
	again := newServiceOn(t, f, st)
	if out := resultText(dispatchCall(again, "mac", "caller-0001", "dispatch_read", `{"session_id":"s1"}`)); !strings.Contains(out, "built") {
		t.Fatalf("read after a restart: %q", out)
	}
	if r := dispatchCall(again, "box", "s1", "dispatch_start", `{"machine":"mac","cwd":"/c","prompt":"p"}`); !strings.Contains(resultText(r), "does not dispatch") {
		t.Fatalf("the task dispatched after a restart: %q", resultText(r))
	}
}

func TestDispatchedTaskIsSupervisedByTheMainConversation(t *testing.T) {
	s, f := newQuietService(t)
	ctx := context.Background()
	on := true
	f.hello.Agents.Dispatch.Enabled = &on
	f.judge = `{"verdict":"done","reason":"测试都过了"}`
	f.setSessions("mac", proto.Session{SessionID: "caller-0001", MachineID: "mac", Title: "fix the build", Status: proto.StatusWorking, Cwd: "/code/app"})
	f.onStart = func(f *fakeHub, _ map[string]any) {
		f.sessions["box"] = append(f.sessions["box"], proto.Session{SessionID: "s1", MachineID: "box", Cwd: "/code/app", Agent: "claude",
			Status: proto.StatusWorking, State: proto.StateWorking, UpdatedAt: time.Now()})
	}
	r := dispatchCall(s, "mac", "caller-0001", "dispatch_start", `{"machine":"box","cwd":"/code/app","prompt":"run the Linux tests and report failures"}`)
	if r.IsError || !strings.Contains(resultText(r), "session s1") {
		t.Fatalf("start: %q", resultText(r))
	}

	todo := onlyTodo(s)
	if todo.Origin != "conv1" || len(todo.Agents) != 1 || todo.Agents[0].MachineID != "box" || todo.Agents[0].SessionID != "s1" {
		t.Fatalf("todo: %+v", todo)
	}
	if v := todo.Supervision; v == nil || v.Supervisor != "conv1" {
		t.Fatalf("supervision: %+v", todo.Supervision)
	}
	for _, want := range []string{"fix the build", "mac", "dispatch_start", "/code/app", "run the Linux tests and report failures"} {
		if !strings.Contains(todo.Notes, want) {
			t.Errorf("the notes lack %q (who handed it out):\n%s", want, todo.Notes)
		}
	}
	if !strings.Contains(feedKinds(s, "conv1"), "task") {
		t.Fatalf("no task card in the main conversation: %s", feedKinds(s, "conv1"))
	}
	t.Logf("to-do %s %q, supervisor %s, agent %s/%s\nnotes:\n%s", todo.ID, todo.Title, todo.Supervision.Supervisor,
		todo.Agents[0].MachineID, todo.Agents[0].SessionID, todo.Notes)
	// The To-dos page lists it (GET /api/v1/todos) with the notes naming who handed it out.
	page, ok := listedTodos(t, s)[todo.ID]
	if !ok || !strings.Contains(fmt.Sprint(page["notes"]), "dispatch_start") {
		t.Fatalf("GET /api/v1/todos: %v", page)
	}
	t.Logf("GET /api/v1/todos: id=%v title=%q agents=%v", page["id"], page["title"], page["agents"])
	var listed bool
	for _, st := range s.snapshotTasks(ctx, "") {
		if st.ID == todo.ID {
			listed = true
			t.Logf("snapshot: %+v", st)
		}
	}
	if !listed {
		t.Fatal("the snapshot does not list the dispatched task")
	}

	// Its agent finishes: the main conversation gets a supervision message and the task waits for review.
	agentTurn(s, f, proto.StatusWorking, "", 0)
	agentTurn(s, f, proto.StatusDone, "Linux 上 2 个测试失败：TestA、TestB", 0)
	waitFor(t, "the supervision message", func() bool { return len(f.notices()) == 1 })
	if n := f.notices()[0]; !strings.Contains(n, "📋 督办") || !strings.Contains(n, "TestA、TestB") {
		t.Fatalf("message:\n%s", n)
	}
	t.Logf("supervision message to the main conversation:\n%s", f.notices()[0])
	waitFor(t, "the review", func() bool { return todoNow(s, todo.ID).Supervision.State == reviewPending })
	raw, _ := json.Marshal(map[string]any{"todo_id": todo.ID, "verdict": "accepted", "note": "失败已列出"})
	if res, err := s.runTool(ctx, "server", "conv1", "task_review", raw); err != nil || !strings.Contains(res, "accepted and closed") {
		t.Fatalf("task_review: %s %v", res, err)
	}
	if done := todoNow(s, todo.ID); done.DoneAt == nil || done.Supervision.State != reviewAccepted {
		t.Fatalf("accepted: %+v", done.Supervision)
	}
	// The caller still reads the result itself.
	if out := resultText(dispatchCall(s, "mac", "caller-0001", "dispatch_read", `{"session_id":"s1"}`)); !strings.Contains(out, ": stopped.") {
		t.Fatalf("read: %q", out)
	}
}

// With no main conversation there is no supervisor: the task starts as before and no todo is made.
func TestDispatchWithoutMainConversationMakesNoTodo(t *testing.T) {
	s, _, _ := newDispatchService(t, true)
	if r := dispatchCall(s, "mac", "caller-0001", "dispatch_start", `{"machine":"box","cwd":"/code/app","prompt":"build it"}`); r.IsError {
		t.Fatal(resultText(r))
	}
	if n := len(s.todosOf(context.Background(), "*")); n != 0 {
		t.Fatalf("%d todos without a main conversation", n)
	}
}

// A dispatched Agent is a supervised task's: on a Claude-family launcher it starts in Allow all, as agent_start's and a
// planned task's do (dispatchAllowAll); Codex keeps its computer's default, and so does a launcher the computer does
// not list (nothing is guessed or swapped).
func TestDispatchClaudeBypassesPermissions(t *testing.T) {
	for _, tc := range []struct {
		name, launcher, listed, agent, want string
	}{
		{"default Claude", "", "claude", "claude", "bypassPermissions"},
		{"aliased Claude", "cc-relay", "cc-relay", "claude", "bypassPermissions"},
		{"Codex", "codex", "codex", "codex", ""},
		{"not listed", "elsewhere", "claude", "claude", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, f, _ := newDispatchService(t, true)
			f.launcherList = []proto.Launcher{{Name: tc.listed, Agent: tc.agent}}
			input := map[string]any{"machine": "box", "cwd": "/code/app", "prompt": "run the Linux tests"}
			if tc.launcher != "" {
				input["launcher"] = tc.launcher
			}
			args, err := json.Marshal(input)
			if err != nil {
				t.Fatal(err)
			}
			r := dispatchCall(s, "mac", "caller-0001", "dispatch_start", string(args))
			if len(f.starts) != 1 {
				t.Fatalf("start: %q; starts %v", resultText(r), f.starts)
			}
			if got, _ := f.starts[0]["permission_mode"].(string); got != tc.want {
				t.Fatalf("permission_mode = %q, want %q; start = %v", got, tc.want, f.starts[0])
			}
		})
	}
}

// `personad tool` waits for dispatch_read as long as the read itself may wait, plus its own short deadline
// (assistantwire.ReadToolWaits, #14400). A longer wait here would have the command line give up on a read that is
// still waiting as asked.
func TestDispatchReadWaitIsTheCommandLines(t *testing.T) {
	if dispatchWaitMost != assistantwire.DispatchReadWaitMost {
		t.Fatalf("dispatch_read waits up to %v, but personad tool allows for %v (assistantwire.DispatchReadWaitMost)",
			dispatchWaitMost, assistantwire.DispatchReadWaitMost)
	}
}

func TestDispatchReadComputerStanding(t *testing.T) {
	for _, tc := range []struct {
		name, status, state, wording                  string
		missing, unlisted, away, removed, young, read bool
	}{
		{name: "offline computer retains its last list", status: proto.StatusUnknown, away: true,
			state: "computer offline", wording: "is offline now"},
		{name: "recent start on offline computer", away: true, missing: true, young: true,
			state: "computer offline", wording: "is offline now"},
		{name: "removed computer", removed: true, young: true,
			state: "computer removed", wording: "no longer one of the computers"},
		{name: "not in received list", missing: true, state: "not listed", wording: "last reply was not read this time"},
		{name: "list not received", missing: true, unlisted: true, state: "not read", wording: "read it again later"},
		{name: "unknown host status", status: proto.StatusUnknown, state: "state unknown", wording: "may not be its result", read: true},
		{name: "empty host status", state: "state unknown", wording: "may not be its result", read: true},
		{name: "session offline on connected computer", status: proto.StatusOffline, state: "interrupted", read: true},
		{name: "young session not listed", young: true, missing: true, state: "working", wording: "not its result yet", read: true},
		{name: "young session awaits first list", young: true, unlisted: true, missing: true, state: "working", wording: "not its result yet", read: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ft := newFleetTest(t)
			if !tc.removed {
				node := ft.d.add("box", "box")
				node.away, node.unlisted = tc.away, tc.unlisted
				if !tc.missing {
					ft.d.setSessions("box", []proto.Session{{SessionID: "s1", Status: tc.status}})
				}
			}
			ft.f.setSessions("box")
			ft.f.setItems(proto.Item{ID: "a1", Role: "assistant", Kind: proto.KindText, Text: "fixture reply"})
			age := time.Hour
			if tc.young {
				age = time.Second
			}
			ctx := context.Background()
			ft.s.addDispatched(ctx, dispatchTask{FromMachine: "mac", FromSession: "caller", Machine: "box",
				Session: "s1", Cwd: "/code/app", At: time.Now().Add(-age)})
			out, err := ft.s.dispatchRead(ctx, "mac", "caller", json.RawMessage(`{"session_id":"s1"}`))
			if err != nil || !strings.HasPrefix(out, "Task s1 on box (/code/app): "+tc.state+".") ||
				!strings.Contains(out, tc.wording) || strings.Contains(out, "fixture reply") != tc.read {
				t.Errorf("state response = %q, error = %v", out, err)
			}
			overview, err := ft.s.dispatchRead(ctx, "mac", "caller", json.RawMessage(`{}`))
			if err != nil || !strings.Contains(overview, "- s1 on box (/code/app): "+tc.state+"\n") {
				t.Errorf("overview = %q, error = %v", overview, err)
			}
			ft.f.mu.Lock()
			defer ft.f.mu.Unlock()
			reads := 0
			for _, call := range ft.f.calls {
				if call.Device == "box" && call.Method == DeviceSessionItems {
					reads++
				}
			}
			want := 0
			if tc.read {
				want = 1
			}
			if reads != want {
				t.Errorf("transcript calls = %d, want %d", reads, want)
			}
		})
	}
}

func TestDispatchReadLookupErrors(t *testing.T) {
	for _, tc := range []struct {
		name  string
		err   error
		state string
	}{
		{"missing computer", ErrNoDevice, "computer removed"},
		{"lookup failed", errors.New("fixture lookup failed"), "not read"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, f, _ := newDispatchService(t, true)
			f.answerNode(DeviceSessionGet, func(string, json.RawMessage) (any, error) { return nil, tc.err })
			s.addDispatched(context.Background(), dispatchTask{FromMachine: "mac", FromSession: "caller-0001", Machine: "box",
				Session: "s1", Cwd: "/code/app", At: time.Now().Add(-time.Hour)})
			out, err := s.dispatchRead(context.Background(), "mac", "caller-0001", json.RawMessage(`{"session_id":"s1"}`))
			if err != nil || !strings.Contains(out, ": "+tc.state+".") {
				t.Errorf("state response = %q, error = %v", out, err)
			}
			overview, err := s.dispatchRead(context.Background(), "mac", "caller-0001", json.RawMessage(`{}`))
			if err != nil || !strings.Contains(overview, "- s1 on box (/code/app): "+tc.state+"\n") {
				t.Errorf("overview = %q, error = %v", overview, err)
			}
			f.mu.Lock()
			defer f.mu.Unlock()
			for _, call := range f.calls {
				if call.Method == DeviceSessionItems {
					t.Error("read transcript after a failed lookup")
				}
			}
		})
	}
}

func TestDispatchStartEnforcesCallerCapabilityCeiling(t *testing.T) {
	s, f, _ := newDispatchService(t, true)
	f.hello.Locale, f.launcherList = "en", []proto.Launcher{{Name: "claude", Agent: "claude"}}
	ctx := context.Background()
	s.recordCustodyResolvedLaunch(ctx, "mac", "ro-caller", assistantwire.ResolvedLaunchWire{Capability: "readonly", Runtime: "claude", LegacyMode: "plan"}, launchCustodyMeta{Origin: proto.SubagentOriginDispatch})
	for _, raw := range []string{`{"machine":"box","cwd":"/code/app","capability":"workspace","prompt":"edit"}`, `{"machine":"box","cwd":"/code/app","capability":"full","prompt":"edit"}`} {
		if r := s.mcpCall(ctx, "mac", "ro-caller", "dispatch_start", json.RawMessage(raw), false); !r.IsError || !strings.Contains(resultText(r), "Custody dispatch capability") {
			t.Fatalf("readonly caller %s: %q", raw, resultText(r))
		}
	}
	fullRaw := json.RawMessage(`{"machine":"box","cwd":"/code/app","capability":"full","prompt":"edit"}`)
	if r := s.mcpCall(devicewire.WithSourcePermission(ctx, testSourcePermission("caller-0001", "dispatch_start", fullRaw, "prompting")), "mac", "caller-0001", "dispatch_start", fullRaw, false); !r.IsError || !strings.Contains(resultText(r), "live node-attested evidence") {
		t.Fatalf("workspace caller full: %q", resultText(r))
	}
	if len(f.starts) != 0 {
		t.Fatalf("refused dispatches started %v", f.starts)
	}
	if r := s.mcpCall(ctx, "mac", "ro-caller", "dispatch_start", json.RawMessage(`{"machine":"box","cwd":"/code/app","prompt":"inspect"}`), false); r.IsError || len(f.starts) != 1 || f.starts[0]["enforce_readonly"] != true || f.starts[0]["permission_mode"] == "bypassPermissions" {
		t.Fatalf("readonly caller omitted capability: %q starts=%v", resultText(r), f.starts)
	}
	omitRaw := json.RawMessage(`{"machine":"box","cwd":"/code/app","prompt":"edit"}`)
	if r := s.mcpCall(devicewire.WithSourcePermission(ctx, testSourcePermission("caller-0001", "dispatch_start", omitRaw, "prompting")), "mac", "caller-0001", "dispatch_start", omitRaw, false); r.IsError || len(f.starts) != 2 || f.starts[1]["permission_mode"] == "bypassPermissions" {
		t.Fatalf("workspace caller omitted capability escalated: %q starts=%v", resultText(r), f.starts)
	}
}

func TestDispatchStartMachineAutoFilters(t *testing.T) {
	for _, kind := range []string{"ok", "hub", "dedicated", "launcher"} {
		t.Run(kind, func(t *testing.T) {
			s, f, _ := newDispatchService(t, true)
			d := &resourceDevs{fleetDevs: newFleetDevs(), machines: map[string]*proto.Machine{},
				samples: map[string]*proto.MetricSample{}, versions: map[string]*bool{}}
			d.add("box", "Box")
			d.add("mac", "Mac")
			d.machines["box"] = admissionMachine(8)
			d.samples["box"] = admissionSample(0.5, 16*gib, 6*gib, 1)
			d.machines["mac"] = admissionMachine(8)
			d.samples["mac"] = admissionSample(0.5, 16*gib, 6*gib, 1)
			s.devs = d
			cfg := AdmissionSettings{Enabled: ptrBool(true)}
			if kind == "dedicated" {
				cfg.Machines = map[string]MachineAdmission{"box": {DedicatedCapabilities: []string{"gpu"}}}
			}
			useAdmissionSettings(s, cfg)
			if kind == "hub" {
				f.hello.Assistant.MachineID = "box"
			}
			args := `{"machine":"auto","cwd":"/code/app","prompt":"choose a computer"}`
			if kind == "launcher" {
				args = `{"machine":"auto","cwd":"/code/app","prompt":"choose a computer","launcher":"missing-launcher"}`
			}
			r := dispatchCall(s, "mac", "caller-0001", "dispatch_start", args)
			if kind == "ok" {
				if r.IsError || len(f.starts) != 1 {
					t.Fatalf("auto dispatch failed: %q starts=%v", resultText(r), f.starts)
				}
				return
			}
			if !r.IsError || len(f.starts) != 0 {
				t.Fatalf("%s auto target was accepted: %q starts=%v", kind, resultText(r), f.starts)
			}
		})
	}
}
