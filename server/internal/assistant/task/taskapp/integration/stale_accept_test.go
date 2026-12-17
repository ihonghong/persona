package integration_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/ai"
	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/devices"
	"github.com/nwverse/persona/server/internal/proto"
)

type staleAcceptStore struct {
	*resumeFakeStore
	plansMu sync.Mutex
	plans   map[string]db.TaskPlanRow
}

func newStaleAcceptStore() *staleAcceptStore {
	return &staleAcceptStore{
		resumeFakeStore: newResumeFakeStore(),
		plans:           map[string]db.TaskPlanRow{},
	}
}

func (s *staleAcceptStore) CreateTaskPlan(_ context.Context, p db.TaskPlanRow) error {
	s.plansMu.Lock()
	s.plans[p.ID] = p
	s.plansMu.Unlock()
	return nil
}

func (s *staleAcceptStore) TaskPlan(_ context.Context, id string) (*db.TaskPlanRow, error) {
	s.plansMu.Lock()
	p, ok := s.plans[id]
	s.plansMu.Unlock()
	if !ok {
		return nil, db.ErrTaskPlanNotFound
	}
	return &p, nil
}

func (s *staleAcceptStore) TaskPlansByID(_ context.Context, ids []string) ([]db.TaskPlanRow, error) {
	s.plansMu.Lock()
	defer s.plansMu.Unlock()
	var out []db.TaskPlanRow
	for _, id := range ids {
		if p, ok := s.plans[id]; ok {
			out = append(out, p)
		}
	}
	return out, nil
}

func (s *staleAcceptStore) TaskPlans(_ context.Context, conv string) ([]db.TaskPlanRow, error) {
	s.plansMu.Lock()
	defer s.plansMu.Unlock()
	var out []db.TaskPlanRow
	for _, p := range s.plans {
		if conv == "" || p.Conversation == conv {
			out = append(out, p)
		}
	}
	return out, nil
}

func (s *staleAcceptStore) UpdateTaskPlan(_ context.Context, id, expectState, nextState string, tasks json.RawMessage, at time.Time) (bool, error) {
	s.plansMu.Lock()
	defer s.plansMu.Unlock()
	p, ok := s.plans[id]
	if !ok || expectState != "" && p.State != expectState {
		return false, nil
	}
	p.State, p.Tasks, p.UpdatedAt = nextState, tasks, at
	s.plans[id] = p
	return true, nil
}

type staleAcceptHub struct {
	*resumeFakeHub
	judgeMu    sync.Mutex
	judgeReply string
	judgeFail  bool
	nextSess   int
}

func newStaleAcceptHub(t *testing.T, initialJudge string) *staleAcceptHub {
	t.Helper()
	h := &staleAcceptHub{
		resumeFakeHub: newResumeFakeHub(),
		judgeReply:    initialJudge,
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h.judgeMu.Lock()
		reply, fail := h.judgeReply, h.judgeFail
		h.judgeMu.Unlock()
		if fail || reply == "" {
			http.Error(w, `{"error":{"message":"no model"}}`, http.StatusBadRequest)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"content":     []any{map[string]any{"type": "text", "text": reply}},
			"stop_reason": "end_turn",
		})
	}))
	t.Cleanup(srv.Close)
	keyPath := filepath.Join(t.TempDir(), "judge.key")
	if err := os.WriteFile(keyPath, []byte("test-key-"+t.Name()), 0o600); err != nil {
		t.Fatal(err)
	}
	h.hello.Models.AI = ai.Config{BaseURL: srv.URL, APIKeyFile: keyPath, Model: "fake"}
	return h
}

func (h *staleAcceptHub) setJudge(reply string, fail bool) {
	h.judgeMu.Lock()
	h.judgeReply, h.judgeFail = reply, fail
	h.judgeMu.Unlock()
}

func (h *staleAcceptHub) setNoJudgeModel() {
	h.mu.Lock()
	h.hello.Models.AI = ai.Config{}
	h.mu.Unlock()
}

type staleAcceptDevices struct {
	*devices.Devices
	hub *staleAcceptHub
}

func (d *staleAcceptDevices) Has(id string) bool         { return id == "box" || id == "server" }
func (d *staleAcceptDevices) Canonical(id string) string { return id }
func (d *staleAcceptDevices) Summary(id string) (devices.Summary, bool) {
	if !d.Has(id) {
		return devices.Summary{}, false
	}
	return devices.Summary{ID: id, Name: id, Online: true, Reachable: true}, true
}
func (d *staleAcceptDevices) List() []devices.Summary {
	return []devices.Summary{
		{ID: "server", Name: "Server", Online: true, Reachable: true},
		{ID: "box", Name: "Box", Online: true, Reachable: true},
	}
}
func (d *staleAcceptDevices) ConnectedNodeIDs() []string { return []string{"server", "box"} }
func (d *staleAcceptDevices) Shown(id string) (devices.Shown, bool) {
	return devices.Shown{Listed: d.Has(id)}, d.Has(id)
}
func (d *staleAcceptDevices) Sessions(id string) ([]proto.Session, bool) {
	if !d.Has(id) {
		return nil, false
	}
	d.hub.mu.Lock()
	defer d.hub.mu.Unlock()
	return append([]proto.Session(nil), d.hub.sessions[id]...), true
}
func (d *staleAcceptDevices) Call(ctx context.Context, id, method string, params any) (json.RawMessage, error) {
	raw, _ := json.Marshal(params)
	return d.hub.DeviceCall(ctx, assistant.DeviceCall{Device: id, Method: method, Params: raw})
}

func (h *staleAcceptHub) DeviceCall(ctx context.Context, p assistant.DeviceCall) (json.RawMessage, error) {
	if p.Method == assistantwire.DeviceSessionStart {
		h.mu.Lock()
		h.nextSess++
		sid := fmt.Sprintf("wrk%05d", h.nextSess)
		var args map[string]any
		b, _ := json.Marshal(p.Params)
		_ = json.Unmarshal(b, &args)
		h.starts = append(h.starts, args)
		cwd, _ := args["cwd"].(string)
		if cwd == "" {
			cwd = "/code/app"
		}
		sess := proto.Session{
			SessionID: sid, MachineID: p.Device, Agent: "claude",
			Status: proto.StatusIdle, State: proto.StateIdle, Cwd: cwd, UpdatedAt: time.Now(),
		}
		h.sessions[p.Device] = append(h.sessions[p.Device], sess)
		h.mu.Unlock()
		return json.Marshal(map[string]any{"session": sess, "session_id": sid})
	}
	if p.Method == assistantwire.DeviceSessionItems {
		now := time.Now().UTC()
		return json.Marshal(map[string]any{
			"items": []proto.Item{
				{Role: "user", Kind: proto.KindText, Text: "Please finish the task", TS: now.Add(-2 * time.Second)},
				{Role: "assistant", Kind: proto.KindText, Text: "Completed and verified all tests.", TS: now.Add(-time.Second)},
				{Kind: "turn_duration", TS: now},
			},
		})
	}
	if p.Method == proto.MethodWatchCheck {
		// A valid unchanged baseline for admission preflight; the trigger is
		// evaluated by the poller, not the preflight.
		return json.Marshal(proto.RoutineCheckResult{ExitCode: 0, OutputHash: strings.Repeat("a", 64), Summary: "1797336729"})
	}
	return h.resumeFakeHub.DeviceCall(ctx, p)
}

type staleTodoDetail struct {
	ID          string     `json:"id"`
	Title       string     `json:"title"`
	DoneAt      *time.Time `json:"done_at"`
	Supervision *struct {
		Supervisor string     `json:"supervisor"`
		State      string     `json:"state"`
		Round      int        `json:"round"`
		ResumedAt  *time.Time `json:"resumed_at"`
		Reviews    []struct {
			At      string `json:"at"`
			Verdict string `json:"verdict"`
		} `json:"reviews"`
	} `json:"supervision"`
	Agents []struct {
		MachineID  string     `json:"machine_id"`
		SessionID  string     `json:"session_id"`
		ReleasedAt *time.Time `json:"released_at"`
	} `json:"agents"`
}

func readStaleTodo(t *testing.T, s *assistant.Service, id string) staleTodoDetail {
	t.Helper()
	code, body := resumeHTTPJSON(t, s, http.MethodGet, "/api/v1/todos", nil)
	if code != http.StatusOK {
		t.Fatalf("GET /api/v1/todos = %d: %s", code, body)
	}
	var resp struct {
		Todos []staleTodoDetail `json:"todos"`
	}
	if err := json.Unmarshal(body, &resp); err != nil {
		t.Fatalf("decode todos: %v (%s)", err, body)
	}
	for _, td := range resp.Todos {
		if td.ID == id {
			return td
		}
	}
	t.Fatalf("todo %s not found in %s", id, body)
	return staleTodoDetail{}
}

func runDoneCheck(t *testing.T, s *assistant.Service, todoID string) {
	t.Helper()
	code, body := resumeHTTPJSON(t, s, http.MethodPost, "/api/v1/todos/"+todoID+"/done-check", map[string]any{"apply": true})
	if code != http.StatusOK {
		t.Fatalf("POST done-check = %d: %s", code, body)
	}
}

func runToolOn(t *testing.T, s *assistant.Service, machine, session, name string, args any) (string, error) {
	t.Helper()
	raw, err := json.Marshal(args)
	if err != nil {
		t.Fatal(err)
	}
	res := s.Tool(t.Context(), assistant.ToolCall{Name: name, MachineID: machine, SessionID: session, Arguments: raw})
	text := ""
	if len(res.Content) > 0 {
		text = res.Content[0].Text
	}
	if res.IsError {
		return text, fmt.Errorf("%s", text)
	}
	return text, nil
}

func runAgentToolOn(t *testing.T, s *assistant.Service, machine, session, name string, args any) (string, error) {
	t.Helper()
	rawArgs, err := json.Marshal(args)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(map[string]any{
		"session_id": session,
		"name":       name,
		"args":       json.RawMessage(rawArgs),
		"assistant":  false,
	})
	if err != nil {
		t.Fatal(err)
	}
	out, handled, err := s.NodeRequest(t.Context(), machine, "mcp.call", raw)
	if err != nil || !handled {
		t.Fatalf("NodeRequest mcp.call(%s): handled=%t err=%v", name, handled, err)
	}
	res, ok := out.(proto.ToolResult)
	if !ok {
		t.Fatalf("NodeRequest mcp.call(%s) returned %T, want proto.ToolResult", name, out)
	}
	text := ""
	if len(res.Content) > 0 {
		text = res.Content[0].Text
	}
	if res.IsError {
		return text, fmt.Errorf("%s", text)
	}
	return text, nil
}

func setupSupervisedStaleEnv(t *testing.T, initialJudge string) (*assistant.Service, *staleAcceptHub, string, string) {
	t.Helper()
	hub := newStaleAcceptHub(t, initialJudge)
	st := newStaleAcceptStore()
	_ = st.PutSetting(t.Context(), "assistant", map[string]any{
		"machine_id":    "server",
		"main":          "main0001",
		"done_delay_ms": 1,
	})
	hub.setSessions("server", proto.Session{
		SessionID: "main0001", MachineID: "server", Assistant: true,
		Status: proto.StatusIdle, State: proto.StateIdle, Cwd: "/home/u/.persona/assistant",
	})
	hub.setSessions("box", proto.Session{
		SessionID: "wrk00001", MachineID: "box", Agent: "claude",
		Status: proto.StatusIdle, State: proto.StateIdle, Cwd: "/code/app", UpdatedAt: time.Now(),
	})
	s := assistant.New(assistant.Options{Hub: hub, Store: func() assistant.Store { return st }, Logf: t.Logf})
	if _, err := runToolOn(t, s, "server", "main0001", "agent_send", map[string]any{
		"machine": "box", "session_id": "wrk00001", "text": "Fix the bug",
		"task": map[string]any{"title": "Fix bug", "done_when": []string{"tests pass"}},
	}); err != nil {
		t.Fatalf("agent_send adopt: %v", err)
	}
	code, body := resumeHTTPJSON(t, s, http.MethodGet, "/api/v1/todos", nil)
	if code != http.StatusOK {
		t.Fatalf("GET /api/v1/todos = %d: %s", code, body)
	}
	var list struct {
		Todos []staleTodoDetail `json:"todos"`
	}
	if err := json.Unmarshal(body, &list); err != nil || len(list.Todos) != 1 {
		t.Fatalf("expected 1 todo, got %d (%s)", len(list.Todos), body)
	}
	return s, hub, list.Todos[0].ID, "wrk00001"
}

func acceptChecks() []map[string]any {
	return []map[string]any{{"criterion": "tests pass", "met": true, "evidence": "verified"}}
}

// #10839: once a task has been judged done and its agent starts a new round, a stale task_review accepted
// (normal close or user_check) is refused until the new round is judged.
func TestStaleAcceptRefusedWhileAgentWorksAgain(t *testing.T) {
	s, hub, todoID, sid := setupSupervisedStaleEnv(t, `{"verdict":"done","reason":"tests pass"}`)
	ctx := t.Context()

	// Round 1 finishes and enters pending_review.
	s.TurnStarted(ctx, assistant.SessionRef{MachineID: "box", SessionID: sid})
	runDoneCheck(t, s, todoID)
	got := readStaleTodo(t, s, todoID)
	if got.Supervision == nil || got.Supervision.State != "pending_review" || got.Supervision.ResumedAt != nil {
		t.Fatalf("after round 1 done: %+v", got.Supervision)
	}

	// Agent starts round 2 -> ledger leaves pending_review and sets resumed_at.
	s.TurnStarted(ctx, assistant.SessionRef{MachineID: "box", SessionID: sid})
	got = readStaleTodo(t, s, todoID)
	if got.Supervision == nil || got.Supervision.State != "" || got.Supervision.ResumedAt == nil {
		t.Fatalf("after round 2 start: %+v", got.Supervision)
	}

	// Stale acceptance (both closing and user_check) must be refused while round 2 is unjudged.
	for _, userCheck := range []bool{false, true} {
		if res, err := runToolOn(t, s, "server", "main0001", "task_review", map[string]any{
			"todo_id": todoID, "verdict": "accepted", "note": "LGTM", "user_check": userCheck, "checks": acceptChecks(),
		}); err == nil || !strings.Contains(err.Error(), "new round of work") {
			t.Fatalf("user_check=%v: expected stale accept refusal, got res=%q err=%v", userCheck, res, err)
		}
	}
	if cur := readStaleTodo(t, s, todoID); cur.DoneAt != nil || cur.Supervision.ResumedAt == nil {
		t.Fatalf("refused stale acceptance mutated todo: done_at=%v sup=%+v", cur.DoneAt, cur.Supervision)
	}

	// Round 2 finishes and is judged done -> resumed_at clears and acceptance succeeds.
	hub.setJudge(`{"verdict":"done","reason":"round 2 done"}`, false)
	runDoneCheck(t, s, todoID)
	got = readStaleTodo(t, s, todoID)
	if got.Supervision.State != "pending_review" || got.Supervision.ResumedAt != nil {
		t.Fatalf("after round 2 done: %+v", got.Supervision)
	}
	if res, err := runToolOn(t, s, "server", "main0001", "task_review", map[string]any{
		"todo_id": todoID, "verdict": "accepted", "note": "Round 2 verified", "checks": acceptChecks(),
	}); err != nil {
		t.Fatalf("round 2 accepted failed: %v (%s)", err, res)
	}
	if cur := readStaleTodo(t, s, todoID); cur.DoneAt == nil || cur.Supervision.State != "accepted" {
		t.Fatalf("round 2 accepted did not close todo: done_at=%v sup=%+v", cur.DoneAt, cur.Supervision)
	}
}

// #10839: while a rework runs, a stale acceptance answering the earlier message is refused; once the rework
// turn ends with not_done, unsure, or a judge error, resumed_at clears so the supervisor can still override and accept.
func TestStaleAcceptRefusedDuringReworkAndAllowedAfterNotDoneOrJudgeError(t *testing.T) {
	for _, tc := range []struct {
		name  string
		reply string
		fail  bool
	}{
		{"not_done", `{"verdict":"not_done","reason":"one note left"}`, false},
		{"unsure", `{"verdict":"unsure","reason":"needs supervisor check"}`, false},
		{"judge_error", "", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, hub, todoID, sid := setupSupervisedStaleEnv(t, `{"verdict":"done","reason":"initial done"}`)
			ctx := t.Context()

			s.TurnStarted(ctx, assistant.SessionRef{MachineID: "box", SessionID: sid})
			runDoneCheck(t, s, todoID)
			if res, err := runToolOn(t, s, "server", "main0001", "task_review", map[string]any{
				"todo_id": todoID, "verdict": "rework", "note": "Please add edge-case coverage",
			}); err != nil {
				t.Fatalf("rework: %v (%s)", err, res)
			}

			// Worker starts the rework turn -> resumed_at is set and stale acceptance is refused.
			s.TurnStarted(ctx, assistant.SessionRef{MachineID: "box", SessionID: sid})
			if cur := readStaleTodo(t, s, todoID); cur.Supervision.State != "rework" || cur.Supervision.ResumedAt == nil {
				t.Fatalf("after rework start: %+v", cur.Supervision)
			}
			if res, err := runToolOn(t, s, "server", "main0001", "task_review", map[string]any{
				"todo_id": todoID, "verdict": "accepted", "note": "Stale accept", "checks": acceptChecks(),
			}); err == nil || !strings.Contains(err.Error(), "new round of work") {
				t.Fatalf("expected refusal during rework, got res=%q err=%v", res, err)
			}

			// Rework turn ends and judge returns not_done/unsure or is unconfigured -> resumed_at clears so override accept works.
			if tc.fail {
				hub.setNoJudgeModel()
				hub.setSessions("box", proto.Session{
					SessionID: sid, MachineID: "box", Agent: "claude",
					Status: proto.StatusDone, State: proto.StateUnread, Cwd: "/code/app",
					LastText: "Added edge-case coverage.", UpdatedAt: time.Now(),
				})
				s.TurnEnded(ctx, assistant.SessionRef{MachineID: "box", SessionID: sid})
				waitUntil(t, "resumed_at cleared after judge_error", func() bool {
					return readStaleTodo(t, s, todoID).Supervision.ResumedAt == nil
				})
			} else {
				hub.setJudge(tc.reply, false)
				runDoneCheck(t, s, todoID)
			}
			if cur := readStaleTodo(t, s, todoID); cur.Supervision.ResumedAt != nil {
				t.Fatalf("after %s judgment, resumed_at was not cleared: %+v", tc.name, cur.Supervision)
			}
			if res, err := runToolOn(t, s, "server", "main0001", "task_review", map[string]any{
				"todo_id": todoID, "verdict": "accepted", "note": "Reviewed reply directly", "checks": acceptChecks(),
			}); err != nil {
				t.Fatalf("override accept after %s failed: %v (%s)", tc.name, err, res)
			}
			if cur := readStaleTodo(t, s, todoID); cur.DoneAt == nil {
				t.Fatalf("override accept did not close todo: %+v", cur)
			}
		})
	}
}

// #10839: leaderReview enforces the same stale-acceptance refusal for leader-supervised workers.
func TestStaleAcceptRefusedForTaskLeaderWorker(t *testing.T) {
	hub := newStaleAcceptHub(t, `{"verdict":"done","reason":"worker done"}`)
	st := newStaleAcceptStore()
	_ = st.PutSetting(t.Context(), "assistant", map[string]any{
		"machine_id":    "server",
		"main":          "main0001",
		"done_delay_ms": 1,
	})
	hub.setSessions("server", proto.Session{
		SessionID: "main0001", MachineID: "server", Assistant: true,
		Status: proto.StatusIdle, State: proto.StateIdle, Cwd: "/home/u/.persona/assistant",
	})
	const leadSID = "lead0001"
	hub.setSessions("box", proto.Session{
		SessionID: leadSID, MachineID: "box", Agent: "claude", Title: "Lead feature",
		Status: proto.StatusIdle, State: proto.StateIdle, Cwd: "/code/app", PaneID: "%1", UpdatedAt: time.Now(),
	})
	devs := &staleAcceptDevices{Devices: devices.New(devices.Options{}), hub: hub}
	s := assistant.New(assistant.Options{Hub: hub, Devices: devs, Store: func() assistant.Store { return st }, Logf: t.Logf})
	ctx := t.Context()

	// Adopt lead0001 as a task leader.
	if res, err := runToolOn(t, s, "server", "main0001", "agent_supervise", map[string]any{
		"machine": "box", "session_id": leadSID, "role": "leader", "done_when": []string{"feature complete"},
	}); err != nil {
		t.Fatalf("agent_supervise leader: %v (%s)", err, res)
	}
	waitTodoWithAgent := func(title string) staleTodoDetail {
		t.Helper()
		var found staleTodoDetail
		waitUntil(t, "todo "+title+" with 1 agent", func() bool {
			code, body := resumeHTTPJSON(t, s, http.MethodGet, "/api/v1/todos", nil)
			if code != http.StatusOK {
				return false
			}
			var list struct {
				Todos []staleTodoDetail `json:"todos"`
			}
			if json.Unmarshal(body, &list) != nil {
				return false
			}
			for _, td := range list.Todos {
				if td.Title == title && len(td.Agents) == 1 {
					found = td
					return true
				}
			}
			return false
		})
		return found
	}

	// Leader dispatches a worker via agent MCP task_plan (leaderTaskPlan).
	if res, err := runAgentToolOn(t, s, "box", leadSID, "task_plan", map[string]any{
		"tasks": []map[string]any{{
			"title": "Worker step", "role": "worker", "readonly": true,
			"goal": "Verify the helper works", "prompt": "Implement helper", "done_when": []string{"tests pass"},
		}},
	}); err != nil {
		t.Fatalf("worker task_plan: %v (%s)", err, res)
	}
	workerTodo := waitTodoWithAgent("Worker step")
	workerSID := workerTodo.Agents[0].SessionID

	// Worker finishes round 1 -> pending_review -> starts round 2 -> leader's stale accept is refused.
	s.TurnStarted(ctx, assistant.SessionRef{MachineID: "box", SessionID: workerSID})
	runDoneCheck(t, s, workerTodo.ID)
	if cur := readStaleTodo(t, s, workerTodo.ID); cur.Supervision.State != "pending_review" {
		t.Fatalf("worker round 1 not pending_review: %+v", cur.Supervision)
	}
	s.TurnStarted(ctx, assistant.SessionRef{MachineID: "box", SessionID: workerSID})
	if res, err := runAgentToolOn(t, s, "box", leadSID, "task_review", map[string]any{
		"todo_id": workerTodo.ID, "verdict": "accepted", "note": "Stale leader accept", "checks": acceptChecks(),
	}); err == nil || !strings.Contains(err.Error(), "new round of work") {
		t.Fatalf("leader stale accept should be refused, got res=%q err=%v", res, err)
	}
	if cur := readStaleTodo(t, s, workerTodo.ID); cur.DoneAt != nil {
		t.Fatalf("refused leader accept closed worker todo: %+v", cur)
	}

	// Worker's round 2 finishes -> reports clean findings -> judged done -> leader accept succeeds.
	if res, err := runAgentToolOn(t, s, "box", workerSID, "report_to_supervisor", map[string]any{
		"kind": "done", "text": "Verified helper and tests pass.", "findings": []any{},
	}); err != nil {
		t.Fatalf("worker clean report failed: %v (%s)", err, res)
	}
	runDoneCheck(t, s, workerTodo.ID)
	if res, err := runAgentToolOn(t, s, "box", leadSID, "task_review", map[string]any{
		"todo_id": workerTodo.ID, "verdict": "accepted", "note": "Round 2 good", "checks": acceptChecks(),
	}); err != nil {
		t.Fatalf("leader round 2 accept failed: %v (%s)", err, res)
	}
	if cur := readStaleTodo(t, s, workerTodo.ID); cur.DoneAt == nil {
		t.Fatalf("leader round 2 accept did not close worker todo: %+v", cur)
	}
}

// #10839: when ownerCannotAnswer clears a round-0 needs_user state back to "", the prior review still marks
// the task as reviewed so the agent's next turn sets resumed_at and refuses a stale acceptance.
func TestStaleAcceptRefusedAfterOwnerCannotAnswerClearsNeedsUser(t *testing.T) {
	s, _, todoID, sid := setupSupervisedStaleEnv(t, `{"verdict":"done","reason":"done"}`)
	ctx := t.Context()

	// Raise a round-0 needs_user review (State="needs_user", Round=0, len(Reviews)=1).
	if res, err := runToolOn(t, s, "server", "main0001", "task_review", map[string]any{
		"todo_id": todoID, "verdict": "needs_user", "note": "Need direction",
		"prior_decision": "none", "new_context": "two valid implementation options exist",
		"why_owner": "priority", "headline": "Pick approach", "reason": "Two valid options",
		"cost_of_waiting": "Delays merging the bug fix.",
		"recommend":       "Option A", "options": []map[string]any{
			{"label": "Option A", "leads_to": "Keep existing API"},
			{"label": "Option B", "leads_to": "Add new endpoint"},
		},
	}); err != nil {
		t.Fatalf("needs_user: %v (%s)", err, res)
	}
	needsUserCur := readStaleTodo(t, s, todoID)
	if needsUserCur.Supervision.State != "needs_user" || len(needsUserCur.Supervision.Reviews) == 0 {
		t.Fatalf("expected needs_user with review, got %+v", needsUserCur.Supervision)
	}

	// Owner answers "decide_yourself" -> clears State back to "" on round 0 while keeping Reviews non-empty.
	code, body := resumeHTTPJSON(t, s, http.MethodPost, "/api/v1/tasks/"+todoID+"/accept", map[string]any{
		"asked_at": needsUserCur.Supervision.Reviews[0].At,
		"response": "decide_yourself",
	})
	if code != http.StatusOK {
		t.Fatalf("decide_yourself = %d: %s", code, body)
	}
	if cur := readStaleTodo(t, s, todoID); cur.Supervision.State != "" {
		t.Fatalf("expected state cleared to empty after decide_yourself, got %+v", cur.Supervision)
	}

	// Agent starts working again -> resumed_at must still be set despite State == "".
	s.TurnStarted(ctx, assistant.SessionRef{MachineID: "box", SessionID: sid})
	if cur := readStaleTodo(t, s, todoID); cur.Supervision.ResumedAt == nil {
		t.Fatalf("expected resumed_at set after turn start on previously reviewed task: %+v", cur.Supervision)
	}
	if res, err := runToolOn(t, s, "server", "main0001", "task_review", map[string]any{
		"todo_id": todoID, "verdict": "accepted", "note": "Stale accept", "checks": acceptChecks(),
	}); err == nil || !strings.Contains(err.Error(), "new round of work") {
		t.Fatalf("expected stale accept refusal, got res=%q err=%v", res, err)
	}
}
