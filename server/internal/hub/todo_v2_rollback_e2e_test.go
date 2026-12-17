package hub

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/repositorystore"
	todoruntime "github.com/nwverse/persona/server/internal/assistant/todo/runtime"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/db/dbtest"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/repositorywire"
)

func TestTasksGAUpgradeOverHTTP(t *testing.T) {
	base := os.Getenv(dbtest.Env)
	if base == "" {
		t.Skip(dbtest.Env + " is required for the PostgreSQL upgrade test")
	}
	ctx := t.Context()
	dsn, drop, err := dbtest.Own(ctx, base)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(drop)

	const owner = "rollback-owner"
	const planner = "rollback-planner"
	t.Cleanup(assistant.SetSuperviseTimings(time.Hour, time.Hour, time.Hour))
	type stack struct {
		hub     *Hub
		server  *httptest.Server
		store   *db.DB
		node    *taskNode
		manager *testAssistant
		stop    func()
	}
	boot := func(schedule bool, workers ...proto.Session) stack {
		t.Helper()
		h := newTestHub(t)
		hubStore, err := db.Open(ctx, dsn, db.HubSet)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(hubStore.Close)
		h.store = hubStore
		managerStore, err := db.Open(ctx, dsn, db.ManagerSet)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(managerStore.Close)
		if !schedule {
			if err := managerStore.PutSetting(ctx, "assistant", map[string]bool{"todos_v2": false, "tasks_kernel": false}); err != nil {
				t.Fatal(err)
			}
		}
		srv := httptest.NewServer(h.routes())
		t.Cleanup(srv.Close)
		node := connectTaskNode(t, h, "box")
		h.byID["box"].setSessions(append([]proto.Session{
			{SessionID: owner, Title: "Owner", Cwd: "/work/app"},
			{SessionID: planner, Title: "Release planning", Cwd: "/work/app"},
		}, workers...))
		manager := dialAssistantWithStore(t, h, srv.URL, schedule, repositorystore.New(managerStore))
		stop := sync.OnceFunc(func() {
			manager.stop()
			<-manager.done
			for _, c := range h.stopBus() {
				_ = c.ws.CloseNow()
			}
			srv.Close()
			managerStore.Close()
			hubStore.Close()
		})
		t.Cleanup(stop)
		return stack{h, srv, managerStore, node, manager, stop}
	}

	current := boot(false)
	do := func(method, path, body string, status int, out any) {
		t.Helper()
		req, err := http.NewRequestWithContext(ctx, method, current.server.URL+"/api/v1"+path, strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		req.Header = http.Header{"Authorization": {"Bearer " + current.hub.cfg.Token}, "X-Persona-Client-Protocol": {"2"}, "X-Persona-Min-Hub-Protocol": {"1"}, "Content-Type": {"application/json"}}
		req.Header.Set(ManagerHeader, assistantwire.AssistantID)
		res, err := current.server.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		data, err := io.ReadAll(res.Body)
		if err != nil || res.StatusCode != status {
			t.Fatalf("%s %s: status=%d, want %d: %s (%v)", method, path, res.StatusCode, status, data, err)
		}
		if out != nil {
			if err := json.Unmarshal(data, out); err != nil {
				t.Fatalf("%s %s: %v", method, path, err)
			}
		}
	}
	type todoReply struct {
		Todo assistant.Todo `json:"todo"`
		assistantwire.TodoWriteDelta
	}
	type listReply struct {
		assistantwire.TodoReadMetadata
		assistantwire.TodoBoardRead
		Todos []struct {
			assistant.Todo
			ActiveBlockers []assistantwire.TodoActiveBlocker `json:"active_blockers"`
		} `json:"todos"`
	}
	list := func() listReply {
		t.Helper()
		var reply listReply
		do("GET", "/todos", "", http.StatusOK, &reply)
		return reply
	}
	create := func(body string) assistant.Todo {
		t.Helper()
		var reply todoReply
		do("POST", "/todos", body, http.StatusOK, &reply)
		if reply.Todo.ID == "" {
			t.Fatal("POST /todos returned no id")
		}
		return reply.Todo
	}
	edit := func(id, body string) todoReply {
		t.Helper()
		var reply todoReply
		do("PATCH", "/todos/"+id, body, http.StatusOK, &reply)
		return reply
	}
	type planReply struct {
		Plan assistant.TaskPlan `json:"plan"`
	}
	start := func(id string) assistant.PlanTask {
		t.Helper()
		var reply planReply
		do("POST", "/task-plans/"+id+"/start", "", http.StatusOK, &reply)
		if len(reply.Plan.Tasks) != 1 || reply.Plan.Tasks[0].TodoID == "" {
			t.Fatalf("start returned %+v", reply.Plan)
		}
		return reply.Plan.Tasks[0]
	}
	plan := func(title, fields string) string {
		t.Helper()
		args := `{"tasks":[{"title":"` + title + `","prompt":"Verify the release","role":"worker","machine":"box",` +
			`"cwd":"/work/app","readonly":false,"user_requested":false,"why":"Release verification","done_when":["The verification report is ready"]` + fields + `}]}`
		if _, err := taskPlan(current.hub, planner, json.RawMessage(args)); err != nil {
			t.Fatal(err)
		}
		var reply struct {
			Plans []assistant.TaskPlan `json:"plans"`
		}
		do("GET", "/task-plans?conversation="+planner, "", http.StatusOK, &reply)
		if len(reply.Plans) != 1 {
			t.Fatalf("expected one pending plan for %q, got %v", title, reply.Plans)
		}
		return reply.Plans[0].ID
	}
	state := func(id string) db.TodoStateRecord {
		t.Helper()
		row, err := current.store.ReadTodoState(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		return row.State
	}
	blockers := func(id string) []db.TodoBlockerRow {
		t.Helper()
		rows, err := current.store.ListTodoBlockersByTodo(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		return rows
	}

	type profileReply struct {
		TasksKernel bool `json:"tasks_kernel"`
		assistantwire.TodoReadMetadata
	}
	var fresh profileReply
	do("PUT", "/assistant", `{"machine_id":"box","main":"rollback-owner"}`, http.StatusOK, &fresh)
	// The todos_v2 shell is no longer projected on the wire; the GA board/contract
	// below is its observable signal. tasks_kernel remains a live Labs toggle.
	if !fresh.TasksKernel || fresh.SettingsRevision == "" {
		t.Fatalf("upgraded manager did not report the GA kernel flag on: %+v", fresh)
	}
	goal := create(`{"title":"Release goal"}`)
	prerequisite := create(`{"title":"Approve the release"}`)
	edit(prerequisite.ID, `{"part_of":"`+goal.ID+`"}`)
	runningPlan := plan("Review the rollout", `,"part_of":"`+goal.ID+`"`)
	running := start(runningPlan)
	eventually(t, 5*time.Second, "one committed agent start", func() bool {
		row, err := current.store.GetTodo(ctx, running.TodoID)
		return err == nil && row != nil && state(running.TodoID).ExecutionState == "running"
	})
	queuedPlan := plan("Verify the rollout", `,"part_of":"`+goal.ID+`","after":["`+prerequisite.ID+`"],"audience":"human"`)
	queued := start(queuedPlan)
	if queued.Queue == nil {
		t.Fatalf("the prerequisite did not queue the task: %+v", queued)
	}
	queuePath := "/todos/" + queued.TodoID
	// Seed a verified catalog entry. Binding it and writing the reference link still go through HTTP.
	if err := current.store.PutSetting(ctx, "assistant.repositories", json.RawMessage(`{
		"revision":1,"repositories":[{"id":"repo_release","name":"Release","provider":"github","instance_url":"https://github.com",
		"path":"example/release","canonical_url":"https://github.com/example/release","verified_at":"2026-10-05T10:00:00Z"}]
	}`)); err != nil {
		t.Fatal(err)
	}
	var repos repositorywire.TaskSet
	do("GET", queuePath+"/repositories", "", http.StatusOK, &repos)
	bindings := `{"expected_revision":` + strconv.FormatInt(repos.Revision, 10) +
		`,"expected_catalog_revision":1,"repositories":[{"repo_id":"repo_release","requested_ref":{"kind":"default"},
		"links":[{"kind":"issue","number":"17","role":"reference"}]}]}`
	do("PUT", queuePath+"/repositories", bindings, http.StatusOK, &repos)
	if len(repos.Repositories) != 1 || len(repos.Repositories[0].Links) != 1 || repos.Repositories[0].Links[0].Role != "reference" {
		t.Fatalf("repository association missing: %+v", repos)
	}

	var created struct {
		Blocker assistantwire.TodoActiveBlocker `json:"blocker"`
	}
	runningPath := "/todos/" + running.TodoID
	do("POST", runningPath+"/blockers", `{"kind":"manual_wait","target_ref":"Release approval"}`, http.StatusOK, &created)
	if created.Blocker.ID == "" || created.Blocker.State != assistantwire.TodoBlockerStateActive {
		t.Fatalf("manual blocker was not active: %+v", created)
	}
	do("POST", runningPath+"/blockers/"+string(created.Blocker.ID)+"/satisfy", "", http.StatusOK, nil)
	settled, active := blockers(running.TodoID), blockers(queued.TodoID)
	if len(settled) != 1 || settled[0].State != db.TodoBlockerStateSatisfied || settled[0].ResolvedAt == nil ||
		len(active) != 1 || active[0].State != db.TodoBlockerStateActive || active[0].TargetRef != prerequisite.ID {
		t.Fatalf("expected persisted satisfied and active edges, got %+v / %+v", settled, active)
	}
	outbox := todoruntime.NewOutbox(current.store)
	pending, err := outbox.Pending(ctx)
	if err != nil {
		t.Fatal(err)
	}
	i := slices.IndexFunc(pending, func(e todoruntime.Envelope) bool {
		return e.Key().TodoID() == running.TodoID && e.Key().Purpose() == todoruntime.BlockerWake()
	})
	if i < 0 {
		t.Fatalf("manual blocker satisfaction did not persist its wake: %+v", pending)
	}
	wake := pending[i]
	var wakePayload json.RawMessage
	if err := wake.Decode(&wakePayload); err != nil {
		t.Fatal(err)
	}
	assertWake := func() {
		t.Helper()
		got, ok, err := todoruntime.NewOutbox(current.store).Lookup(ctx, wake.Key())
		var payload json.RawMessage
		if err != nil || !ok || got.State() != wake.State() || got.Attempt() != wake.Attempt() ||
			got.Decode(&payload) != nil || !reflect.DeepEqual(payload, wakePayload) {
			t.Fatalf("durable wake changed: present=%t err=%v, payload=%s", ok, err, payload)
		}
	}

	before := list()
	if before.Board == nil || before.TodoContract == nil || before.SettingsRevision == "" || before.CountRevision == "" ||
		len(before.Todos) != 4 {
		t.Fatalf("unexpected enabled list: %+v", before)
	}
	// Exercise the lifecycle through a legacy write while keeping the deferred execution and its edge live.
	closed := edit(goal.ID, `{"done":true}`)
	if closed.Todo.DoneAt == nil || closed.Summary == nil || closed.Counts == nil {
		t.Fatalf("closing the goal did not return the v2 write delta: %+v", closed)
	}
	goalState, runningState, queuedState := state(goal.ID), state(running.TodoID), state(queued.TodoID)
	if goalState.Lifecycle != "closed" || runningState.ExecutionState != "running" || runningState.RunEpoch == 0 || queuedState.ExecutionState != "queued" {
		t.Fatalf("unexpected persisted states: %+v / %+v / %+v", goalState, runningState, queuedState)
	}
	assertPreserved := func() {
		t.Helper()
		for id, want := range map[string]db.TodoStateRecord{goal.ID: goalState, running.TodoID: runningState, queued.TodoID: queuedState} {
			if got := state(id); !reflect.DeepEqual(got, want) {
				t.Errorf("persisted state %s changed: got %+v, want %+v", id, got, want)
			}
		}
		if !reflect.DeepEqual(blockers(running.TodoID), settled) || !reflect.DeepEqual(blockers(queued.TodoID), active) {
			t.Fatal("the persisted blocker rows changed")
		}
		var got repositorywire.TaskSet
		do("GET", queuePath+"/repositories", "", http.StatusOK, &got)
		if !reflect.DeepEqual(got, repos) {
			t.Fatalf("repository associations changed: got %+v want %+v", got, repos)
		}
		assertWake()
	}
	// The retired todos_v2 opt-out and its expected_todos_v2 CAS shell are inert
	// compat input now: the write is accepted, neither rejects nor mutates the
	// rollback preference (the raw storage assertion below still pins it).
	do("PUT", "/assistant", `{"todos_v2":false,"expected_todos_v2":true}`, http.StatusOK, nil)
	var saved profileReply
	do("PUT", "/assistant", `{"recent_task_chats":true}`, http.StatusOK, &saved)
	if !saved.TasksKernel || saved.SettingsRevision == "" {
		t.Fatalf("sparse update did not preserve the GA kernel flag: %+v", saved)
	}
	if got := edit(goal.ID, `{"title":"Release goal reviewed"}`); got.Todo.Title != "Release goal reviewed" ||
		got.Todo.DoneAt == nil || got.Summary == nil || got.Counts == nil {
		t.Fatalf("legacy edit lost completion or the write delta: %+v", got)
	}
	start(runningPlan) // A repeated owner start after cutover must reuse the persisted attempt.
	assertPreserved()
	var runningDetail todoReply
	do("GET", runningPath, "", http.StatusOK, &runningDetail)
	if len(runningDetail.Todo.Agents) != 1 {
		t.Fatalf("running task lost its linked agent: %+v", runningDetail.Todo)
	}
	worker := runningDetail.Todo.Agents[0]
	original := current
	current.stop()
	current = boot(true, proto.Session{
		SessionID: worker.SessionID, MachineID: worker.MachineID, Cwd: worker.Cwd, Agent: worker.Agent,
		Status: proto.StatusWorking, State: proto.StateWorking, UpdatedAt: time.Now(),
	})
	if current.hub == original.hub || current.manager.svc == original.manager.svc || list().Board == nil {
		t.Fatal("the restarted hub and manager must serve the GA board")
	}
	assertPreserved()
	var detail todoReply
	do("GET", "/todos/"+goal.ID, "", http.StatusOK, &detail)
	if detail.Todo.Title != "Release goal reviewed" || detail.Todo.DoneAt == nil {
		t.Fatalf("legacy write was not durable: %+v", detail)
	}

	var reloaded profileReply
	do("GET", "/assistant", "", http.StatusOK, &reloaded)
	if !reloaded.TasksKernel || reloaded.SettingsRevision != saved.SettingsRevision {
		t.Fatalf("restarted manager lost the GA settings: %+v", reloaded)
	}
	var stored map[string]json.RawMessage
	if found, err := current.store.Setting(ctx, "assistant", &stored); err != nil || !found ||
		string(stored["todos_v2"]) != "false" || string(stored["tasks_kernel"]) != "false" {
		t.Fatalf("rollback preferences were lost after restart (found %t, error %v)", found, err)
	}
	after := list()
	if after.Board == nil || after.TodoContract == nil || len(after.Todos) != len(before.Todos) {
		t.Fatalf("upgraded list lost rows or projections: %+v", after)
	}
	assertPreserved()
	var restoredIDs []string
	for _, row := range after.Todos {
		restoredIDs = append(restoredIDs, row.ID)
		if row.ID == queued.TodoID && (row.PartOf != goal.ID || row.Audience != "human" ||
			!slices.Equal(row.After, []string{prerequisite.ID}) || len(row.ActiveBlockers) != 1) {
			t.Fatalf("upgraded row lost topology: %+v", row)
		}
	}
	wantIDs := []string{goal.ID, prerequisite.ID, running.TodoID, queued.TodoID}
	slices.Sort(restoredIDs)
	slices.Sort(wantIDs)
	if !slices.Equal(restoredIDs, wantIDs) {
		t.Fatalf("upgraded list changed identities: %v, want %v", restoredIDs, wantIDs)
	}
	start(runningPlan)
	start(queuedPlan)
	if first, _ := original.node.calls(); len(first) != 1 {
		t.Fatalf("original runtime started %d agents, want one", len(first))
	}
	if restarted, _ := current.node.calls(); len(restarted) != 0 {
		t.Fatalf("restart duplicated an agent or ignored the prerequisite: %+v", restarted)
	}
	// Clear the prerequisite while a second edge holds the queue. Satisfying the last edge exercises the
	// manager's real wake and admission sweep after restart, with one new launch as the positive control.
	do("POST", queuePath+"/blockers", `{"kind":"manual_wait","target_ref":"Verification window"}`, http.StatusOK, &created)
	edit(prerequisite.ID, `{"done":true}`)
	current.node.mu.Lock()
	current.node.nextID = "verify-after-restart"
	current.node.mu.Unlock()
	do("POST", queuePath+"/blockers/"+string(created.Blocker.ID)+"/satisfy", "", http.StatusOK, nil)
	eventually(t, 5*time.Second, "the deferred task's first agent", func() bool {
		return state(queued.TodoID).ExecutionState == "running"
	})
	start(queuedPlan)
	if restarted, _ := current.node.calls(); len(restarted) != 1 {
		t.Fatalf("deferred start yielded %d launches, want one", len(restarted))
	}
	agents, err := current.store.ListAllTodoAgents(ctx)
	if err != nil || len(agents) != 2 || !slices.ContainsFunc(agents, func(row db.TodoAgentRow) bool {
		return row.TodoID == running.TodoID && row.SessionID == worker.SessionID
	}) || !slices.ContainsFunc(agents, func(row db.TodoAgentRow) bool {
		return row.TodoID == queued.TodoID && row.SessionID == "verify-after-restart"
	}) {
		t.Fatalf("agent ledger changed across rollback: %+v, err=%v", agents, err)
	}
}
