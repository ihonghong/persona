package hub

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/repositorystore"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/db/dbtest"
	"github.com/nwverse/persona/server/internal/extwire"
)

func taskHTTP(t *testing.T, mux http.Handler, method, path, token, manager, op, body string, status int) string {
	t.Helper()
	r := httptest.NewRequestWithContext(t.Context(), method, path, strings.NewReader(body))
	r.RemoteAddr = "127.0.0.1:12345"
	r.Header = http.Header{"Authorization": {"Bearer " + token}, "X-Persona-Client-Protocol": {"2"}, "X-Persona-Min-Hub-Protocol": {"1"}, "Content-Type": {"application/json"}}
	if manager != "" {
		r.Header.Set(ManagerHeader, manager)
	}
	if op != "" {
		r.Header.Set("X-Persona-Op-Id", op)
	}
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, r)
	if w.Code != status {
		t.Fatalf("%s %s: status %d, want %d: %s", method, path, w.Code, status, w.Body)
	}
	return w.Body.String()
}

func TestCoreTaskWritesRouteByManager(t *testing.T) {
	h := newTestHub(t)
	h.bus.idents = newMemManagerStore()
	store := &receiptStore{memStore: newMemStore(), ops: &clientOpsStore{ops: map[string]db.ClientOp{}}}
	h.store = store
	mux := h.routes()
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	t.Cleanup(func() {
		for _, c := range h.stopBus() {
			_ = c.ws.CloseNow()
		}
	})
	const personal, team = assistantwire.AssistantID, "m-1a2b3c"
	const extensionToken = extTokenPrefix + "task-extension"
	personalToken := busToken(t, h, personal, "Personal")
	teamToken := busToken(t, h, team, "Team")
	var personalCalls, teamCalls atomic.Int32
	connect := func(id, token, epoch string, writes bool, calls *atomic.Int32, capabilities ...string) *rawBus {
		t.Helper()
		r := dialRawBusWith(t, srv, token, func(_ context.Context, method string, params json.RawMessage) (any, error) {
			switch method {
			case extwire.MethodAuthorize:
				if id != team {
					return extwire.Authorized{}, nil
				}
				var in extwire.Authorize
				if err := json.Unmarshal(params, &in); err != nil {
					return nil, err
				}
				scope := extwire.RouteScopes[in.Pattern]
				return extwire.Authorized{OK: scope == extwire.ScopeTodosWrite,
					Extension: "test-extension", Scope: scope, Scopes: []string{extwire.ScopeTodosWrite}}, nil
			case assistantwire.MethodHTTP:
				calls.Add(1)
				var req assistantwire.HTTPRequest
				if err := json.Unmarshal(params, &req); err != nil {
					return nil, err
				}
				body, err := json.Marshal(struct {
					Manager string `json:"manager"`
					Method  string `json:"method"`
					Path    string `json:"path"`
					Query   string `json:"query"`
					Role    string `json:"role"`
				}{id, req.Method, req.Path, req.Query, http.Header(req.Header).Get(assistantwire.RoleHeader)})
				return assistantwire.HTTPResponse{Status: http.StatusOK, Body: body}, err
			default:
				return nil, nil
			}
		})
		caps := []string{assistantwire.CapabilityConfigOwn, assistantwire.CapabilityTaskContracts, assistantwire.CapabilityTaskReadRoutes}
		if writes {
			caps = append(caps, assistantwire.CapabilityTaskWriteRoutes)
		}
		caps = append(caps, capabilities...)
		if err := r.call(assistantwire.MethodHello, map[string]any{"id": id, "capabilities": caps}, nil); err != nil {
			t.Fatal(err)
		}
		if err := r.call(assistantwire.MethodSnapshot, assistantwire.Snapshot{Epoch: epoch, Seq: 1, TasksKernel: true}, nil); err != nil {
			t.Fatal(err)
		}
		return r
	}
	connect(personal, personalToken, "personal", true, &personalCalls)
	connect(team, teamToken, "read-only", false, &teamCalls)
	const core = "/api/v1/tasks"
	const createOp = "d0000000-0000-4000-8000-000000000011"
	const title = `{"title":"Create on the selected Manager"}`
	if out := taskHTTP(t, mux, http.MethodPost, core, h.cfg.Token, team, createOp, title, http.StatusConflict); !strings.Contains(out, assistantwire.CodeTaskContractsUnavailable) {
		t.Fatal(out)
	}
	if teamCalls.Load() != 0 || slices.Contains(h.taskContractsFeatures(), assistantwire.CapabilityTaskWriteRoutes) {
		t.Fatal("a read-only peer received a write or was advertised as writable")
	}
	taskHTTP(t, mux, http.MethodPost, core, h.cfg.Token, "", "", title, http.StatusOK)
	connect(team, teamToken, "writer", true, &teamCalls)
	if !slices.Contains(h.taskContractsFeatures(), assistantwire.CapabilityTaskWriteRoutes) {
		t.Fatal("write capability requires all connected Managers")
	}
	created := taskHTTP(t, mux, http.MethodPost, core, h.cfg.Token, team, createOp, title, http.StatusOK)
	if got := taskHTTP(t, mux, http.MethodPost, core+"?manager="+team, h.cfg.Token, "", createOp, title, http.StatusOK); created != got || teamCalls.Load() != 1 {
		t.Fatalf("receipt did not replay across Manager selectors: %s vs %s, calls %d", created, got, teamCalls.Load())
	}
	if got := taskHTTP(t, mux, http.MethodPost, core, h.cfg.Token, personal, createOp, title, http.StatusConflict); !strings.Contains(got, "op_id_reused") {
		t.Fatalf("a different Manager reused the receipt: %s", got)
	}
	h.noteTodoOwner("shared", personal)
	const path = "/api/v1/tasks/shared"
	got := taskHTTP(t, mux, http.MethodPatch, path+"?manager="+team, extensionToken, "", "", `{"title":"Updated"}`, http.StatusOK)
	if !strings.Contains(got, `"manager":"`+team+`"`) || !strings.Contains(got, `"role":"extension"`) || personalCalls.Load() != 1 {
		t.Fatalf("extension wrote outside its Manager: %s", got)
	}
	taskHTTP(t, mux, http.MethodPatch, path+"?manager="+personal, extensionToken, "", "", `{"title":"Wrong Manager"}`, http.StatusForbidden)
	taskHTTP(t, mux, http.MethodPut, path+"/agents/box/session", extensionToken, "", "", "", http.StatusForbidden)
	taskHTTP(t, mux, http.MethodPost, path+"/handoffs", extensionToken, "", "", "{}", http.StatusForbidden)
	linkEdit := `{"id":"repo_link:pull_request:4:repo_example","label":"Release review"}`
	got = taskHTTP(t, mux, http.MethodPatch, path+"/links", h.cfg.Token, team, "", linkEdit, http.StatusOK)
	if !strings.Contains(got, `"manager":"`+team+`"`) || !strings.Contains(got, `"method":"PATCH"`) {
		t.Fatalf("link edit did not reach the selected Manager: %s", got)
	}
	taskHTTP(t, mux, http.MethodPatch, path+"/links", extensionToken, team, "", linkEdit, http.StatusForbidden)
	if out := taskHTTP(t, mux, http.MethodPatch, path, extensionToken, "", "", `{"title":"Bad control \u001b"}`, http.StatusForbidden); !strings.Contains(out, codeTerminalControls) {
		t.Fatalf("stored text bypassed extension input validation: %s", out)
	}
	const linkInbox = `{"items":[{"id":"example-update"}]}`
	inboxPath := path + "/inbox-items"
	taskHTTP(t, mux, http.MethodPost, inboxPath, h.cfg.Token, team, "", linkInbox, http.StatusConflict)
	laterPath := path + "/decision-later"
	for _, method := range []string{http.MethodPut, http.MethodDelete} {
		taskHTTP(t, mux, method, laterPath, h.cfg.Token, team, "", "{}", http.StatusConflict)
	}
	current := connect(team, teamToken, "inbox-writer", true, &teamCalls, assistantwire.CapabilityTaskInbox, assistantwire.CapabilityTaskDecisionLater)
	list, err := h.managerList(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	var capable []string
	for _, m := range list {
		if m.TasksDecisionLaterV1 {
			capable = append(capable, m.ID)
		}
	}
	if !slices.Equal(capable, []string{team}) {
		t.Fatalf("Managers advertising decision deferral: %v, want %s", capable, team)
	}
	for _, method := range []string{http.MethodPut, http.MethodDelete} {
		got := taskHTTP(t, mux, method, laterPath, h.cfg.Token, team, "", "{}", http.StatusOK)
		if !strings.Contains(got, `"manager":"`+team+`"`) || !strings.Contains(got, `"method":"`+method+`"`) {
			t.Fatalf("%s Later did not reach the selected Manager: %s", method, got)
		}
	}
	if got := taskHTTP(t, mux, http.MethodPost, inboxPath, h.cfg.Token, team, "", linkInbox, http.StatusOK); !strings.Contains(got, `"manager":"`+team+`"`) {
		t.Fatalf("Inbox link did not reach the selected Manager: %s", got)
	}
	taskHTTP(t, mux, http.MethodPost, inboxPath, extensionToken, team, "", linkInbox, http.StatusForbidden)
	if err := current.call(assistantwire.MethodSnapshot, assistantwire.Snapshot{Epoch: "inbox-writer", Seq: 2}, nil); err != nil {
		t.Fatal(err)
	}
	taskHTTP(t, mux, http.MethodPatch, path, h.cfg.Token, team, "", "{}", http.StatusConflict)
	taskHTTP(t, mux, http.MethodPost, inboxPath, h.cfg.Token, team, "", linkInbox, http.StatusConflict)
	// A completed operation remains readable even after the Manager opts out.
	if got := taskHTTP(t, mux, http.MethodPost, core, h.cfg.Token, team, createOp, title, http.StatusOK); got != created {
		t.Fatalf("opt-out changed the accepted receipt: %s", got)
	}
}

func TestCoreTaskWriteReceiptsAndLegacyClientsOverPostgres(t *testing.T) {
	base := os.Getenv(dbtest.Env)
	if base == "" {
		t.Skip(dbtest.Env + " is required for the PostgreSQL write test")
	}
	ctx := t.Context()
	dsn, drop, err := dbtest.Own(ctx, base)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(drop)
	hubStore, err := db.Open(ctx, dsn, db.HubSet)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(hubStore.Close)
	managerStore, err := db.Open(ctx, dsn, db.ManagerSet)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(managerStore.Close)
	store := repositorystore.New(managerStore)
	if err := managerStore.PutSetting(ctx, "assistant", json.RawMessage(`{"tasks_kernel":true}`)); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Truncate(time.Microsecond)
	const askTask = "todo_decision"
	if err := managerStore.CreateTodo(ctx, db.TodoRow{ID: askTask, Title: "Choose release destination", CreatedAt: now.Add(-time.Hour), UpdatedAt: now}); err != nil {
		t.Fatal(err)
	}
	ask := "todo:decision@" + now.Format(time.RFC3339Nano)
	reviews := fmt.Sprintf(`[{"at":%q,"verdict":"needs_user"}]`, now.Format(time.RFC3339Nano))
	if err := store.PutTodoSupervision(ctx, db.TodoSupervisionRow{
		TodoID: askTask, State: "needs_user", Reviews: json.RawMessage(reviews), UpdatedAt: now,
	}); err != nil {
		t.Fatal(err)
	}
	askBook := fmt.Sprintf(`{%q:{"asked_at":%q,"no_card":true,"conclusion":true,"outcome":"decide","recommend":"Staging"}}`,
		askTask, now.Format(time.RFC3339Nano))
	if err := managerStore.PutSetting(ctx, "assistant.acceptance", json.RawMessage(askBook)); err != nil {
		t.Fatal(err)
	}
	h := newTestHub(t)
	h.store = hubStore
	mux := h.routes()
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	dialAssistantWithModulesOff(t, h, srv.URL, false, store, []string{"personal-todos", "task-workspace"})
	waitFor(t, "Manager to advertise Core writes", func() bool {
		return slices.Contains(h.taskContractsFeatures(), assistantwire.CapabilityTaskWriteRoutes)
	})
	do := func(method, path, op, body string, status int) string {
		t.Helper()
		return taskHTTP(t, mux, method, "/api/v1"+path, h.cfg.Token, "", op, body, status)
	}
	assertReceipt := func(op, raw string) {
		t.Helper()
		saved, err := hubStore.ClientOp(ctx, op)
		if err != nil || saved == nil || saved.State != "done" {
			t.Fatalf("durable receipt %s: %+v (%v)", op, saved, err)
		}
		var result clientOpResult
		if err := json.Unmarshal(saved.Result, &result); err != nil || result.Status != http.StatusOK || string(result.Body) != raw {
			t.Fatalf("durable receipt differs from the first response: %+v (%v)", result, err)
		}
	}
	const coreOp = "d0000000-0000-4000-8000-000000000021"
	const coreBody = `{"title":"A Core task"}`
	first := do(http.MethodPost, "/tasks", coreOp, coreBody, http.StatusOK)
	var core assistantwire.TaskWriteReply
	if err := json.Unmarshal([]byte(first), &core); err != nil || core.Task.ID == "" {
		t.Fatalf("Core create: %s (%v)", first, err)
	}
	for _, pattern := range assistantwire.Routes {
		method, path, _ := strings.Cut(pattern, " ")
		if !strings.HasPrefix(path, assistantwire.TaskWorkspacePath+"/") {
			continue
		}
		path = strings.NewReplacer("{id}", core.Task.ID.String(), "{task_id}", core.Task.ID.String()).Replace(path)
		taskHTTP(t, mux, method, path, h.cfg.Token, assistantwire.AssistantID, "", "{}", http.StatusNotFound)
	}
	legacyPath := "/todos/" + core.Task.ID.String()
	do(http.MethodPatch, legacyPath, "", `{"notes":"An edit from the offline queue"}`, http.StatusOK)
	if again := do(http.MethodPost, "/tasks", coreOp, coreBody, http.StatusOK); again != first {
		t.Fatalf("legacy edit changed the create receipt: %s", again)
	}
	assertReceipt(coreOp, first)

	// HarmonyOS's text-only create with an op ID still returns the legacy todo
	// envelope. iOS image creates keep their original durable replay.
	const textOp = "d0000000-0000-4000-8000-000000000022"
	harmony := do(http.MethodPost, "/todos", textOp, `{"title":"From a share action","notes":"Shared content"}`, http.StatusOK)
	var legacy struct {
		Todo struct {
			ID    string `json:"id"`
			Notes string `json:"notes"`
		} `json:"todo"`
	}
	if err := json.Unmarshal([]byte(harmony), &legacy); err != nil || !strings.HasPrefix(legacy.Todo.ID, "todo_") || legacy.Todo.Notes != "Shared content" {
		t.Fatalf("legacy text create: %s", harmony)
	}
	if receipt, err := hubStore.ClientOp(ctx, textOp); err != nil || receipt != nil {
		t.Fatalf("legacy text create claimed an operation receipt: %+v (%v)", receipt, err)
	}
	const imageOp = "d0000000-0000-4000-8000-000000000023"
	imageBody := fmt.Sprintf(`{"title":"Create from offline queue","images":[{"id":"d0000000-0000-4000-8000-000000000123","mime":"image/png","data":%q}]}`, hubTodoPNG(t))
	image := do(http.MethodPost, "/todos", imageOp, imageBody, http.StatusOK)
	if again := do(http.MethodPost, "/todos", imageOp, imageBody, http.StatusOK); again != image {
		t.Fatalf("legacy image replay changed the receipt: %s", again)
	}
	assertReceipt(imageOp, image)

	// Either client can restore a decision deferred by the other using the same receipt.
	round := fmt.Sprintf(`{"round_at":%q}`, now.Format(time.RFC3339Nano))
	laterPath := "/" + askTask + "/decision-later"
	var previous assistantwire.DecisionLaterReceipt
	for _, endpoints := range [][2]string{{"/tasks", "/todos"}, {"/todos", "/tasks"}} {
		deferPath, restorePath := endpoints[0]+laterPath, endpoints[1]+laterPath
		raw := do(http.MethodPut, deferPath, "", round, http.StatusOK)
		var later assistantwire.TodoDecisionLater
		if err := json.Unmarshal([]byte(raw), &later); err != nil || !later.RoundAt.Equal(now) || later.Receipt == "" || later.Receipt == previous {
			t.Fatalf("Later receipt from %s: %s (%v)", deferPath, raw, err)
		}
		if replay := do(http.MethodPut, restorePath, "", round, http.StatusOK); replay != raw {
			t.Fatalf("Later receipt differs across routes: %s vs %s", raw, replay)
		}
		restore, _ := json.Marshal(assistantwire.TodoDecisionLaterRequest{RoundAt: later.RoundAt, Receipt: later.Receipt})
		do(http.MethodDelete, restorePath, "", string(restore), http.StatusNoContent)
		previous = later.Receipt
	}

	const askOp = "d0000000-0000-4000-8000-000000000024"
	const answer = `{"outcome":"decline"}`
	answerPath := "/" + askTask + "/asks/" + url.PathEscape(ask) + "/answer"
	answered := do(http.MethodPost, "/tasks"+answerPath, askOp, answer, http.StatusOK)
	var outcome assistantwire.TodoAskAnswered
	if err := json.Unmarshal([]byte(answered), &outcome); err != nil || outcome.Receipt == "" || outcome.Outcome != assistantwire.TodoAskOutcomeDeclined {
		t.Fatalf("Core ask outcome: %s (%v)", answered, err)
	}
	undo := fmt.Sprintf(`{"review_at":%q,"dismissal_id":%q}`, now.Format(time.RFC3339Nano), outcome.Receipt)
	do(http.MethodPost, "/todos/"+askTask+"/decision-undo-dismiss", "", undo, http.StatusOK)
	if again := do(http.MethodPost, "/tasks"+answerPath, askOp, answer, http.StatusOK); again != answered {
		t.Fatalf("legacy undo changed the Core ask receipt: %s", again)
	}
	assertReceipt(askOp, answered)
	if got := do(http.MethodPost, "/todos"+answerPath, askOp, answer, http.StatusConflict); !strings.Contains(got, "op_id_reused") {
		t.Fatalf("different URL reused a receipt: %s", got)
	}

	// Walk a legacy keyset page after deleting its cursor row through Core.
	page := func(path string) (cursor, id string) {
		t.Helper()
		var out struct {
			NextCursor string                `json:"next_cursor"`
			Todos      []struct{ ID string } `json:"todos"`
		}
		raw := do(http.MethodGet, path, "", "", http.StatusOK)
		if err := json.Unmarshal([]byte(raw), &out); err != nil || len(out.Todos) != 1 {
			t.Fatalf("legacy page: %s (%v)", raw, err)
		}
		return out.NextCursor, out.Todos[0].ID
	}
	cursor, newest := page("/todos?limit=1")
	if cursor == "" {
		t.Fatal("legacy pagination omitted its cursor")
	}
	do(http.MethodDelete, "/tasks/"+newest, "", "", http.StatusOK)
	if _, next := page("/todos?limit=1&cursor=" + url.QueryEscape(cursor)); next == newest {
		t.Fatal("legacy cursor depended on the deleted row")
	}
	if row, err := managerStore.GetTodo(ctx, core.Task.ID.String()); err != nil || row.Notes != "An edit from the offline queue" {
		t.Fatalf("alternating writes lost the persisted edit: %+v (%v)", row, err)
	}
}
