//go:build !assistant_shard || assistant_todo

package assistant

import (
	"context"
	"encoding/json"
	"net/http"
	"reflect"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

func dispatchToolFrom(t testing.TB, s *Service, sessionID, name string, args any) (string, bool) {
	t.Helper()
	raw, err := json.Marshal(args)
	if err != nil {
		t.Fatal(err)
	}
	r := s.Tool(context.Background(), ToolCall{Name: name, Arguments: raw, MachineID: "server", SessionID: sessionID})
	if len(r.Content) == 0 {
		t.Fatalf("%s from %s: no answer", name, sessionID)
	}
	return r.Content[0].Text, r.IsError
}

func dispatchNewTodo(t testing.TB, s *Service, sessionID string, args any) Todo {
	t.Helper()
	before := map[string]bool{}
	s.todos.mu.RLock()
	for id := range s.todos.todos {
		before[id] = true
	}
	s.todos.mu.RUnlock()
	if out, bad := dispatchToolFrom(t, s, sessionID, "task_plan", args); bad {
		t.Fatalf("task_plan from %s failed: %s", sessionID, out)
	}
	waitFor(t, "the dispatch to finish", func() bool { return s.taskStarting.Load() == 0 })
	s.todos.mu.RLock()
	defer s.todos.mu.RUnlock()
	for id, td := range s.todos.todos {
		if !before[id] {
			return copyTodoLocked(td)
		}
	}
	t.Fatalf("task_plan from %s created no new todo", sessionID)
	return Todo{}
}

func dispatchTaskArgs(title string, over map[string]any) map[string]any {
	task := map[string]any{
		"title": title, "prompt": "inspect " + title + " and report results", "role": "worker",
		"machine": "box", "cwd": "/code/app", "readonly": true, "goal": "verify " + title, "done_when": []string{"tests pass"},
	}
	for k, v := range over {
		if v == nil {
			delete(task, k)
		} else {
			task[k] = v
		}
	}
	return map[string]any{"tasks": []map[string]any{task}}
}

func TestTodosV2DispatchDefaultsOnLeaderAndSupervised(t *testing.T) {
	ctx := context.Background()
	s, _ := transferEnv(t)
	leadTodo := dispatchNewTodo(t, s, "lead0001", dispatchTaskArgs("On leader task", map[string]any{"user_requested": true}))
	if leadTodo.DirectionID != "lead0001" || leadTodo.Audience != db.AudienceAutonomous || leadTodo.Origin != "lead0001" ||
		leadTodo.Supervision == nil || leadTodo.Supervision.Supervisor != "lead0001" {
		t.Fatalf("leader defaults mismatch: %+v", leadTodo)
	}
	delegatedArgs := dispatchTaskArgs("On delegated task", nil)
	delegatedArgs["supervisor"] = "lead0002"
	delegated := dispatchNewTodo(t, s, "conv1", delegatedArgs)
	if delegated.DirectionID != "lead0002" || delegated.Audience != db.AudienceAutonomous || delegated.Origin != "conv1" ||
		delegated.Supervision == nil || delegated.Supervision.Supervisor != "lead0002" {
		t.Fatalf("delegated defaults mismatch: %+v", delegated)
	}
	if autoMain := dispatchNewTodo(t, s, "conv1", dispatchTaskArgs("On autonomous main task", map[string]any{"user_requested": false})); autoMain.DirectionID != "" || autoMain.Audience != db.AudienceAutonomous {
		t.Fatalf("main non-user-requested defaults mismatch: dir=%q aud=%q", autoMain.DirectionID, autoMain.Audience)
	}
	goal, err := s.createTodo(ctx, "Parent initiative", "", "conv1", "")
	if err != nil {
		t.Fatal(err)
	}
	if subtask := dispatchNewTodo(t, s, "conv1", dispatchTaskArgs("On decomposed subtask", map[string]any{"user_requested": true, "part_of": goal.ID})); subtask.DirectionID != "" || subtask.Audience != db.AudienceAutonomous || subtask.PartOf != goal.ID {
		t.Fatalf("subtask defaults mismatch: dir=%q aud=%q part_of=%q", subtask.DirectionID, subtask.Audience, subtask.PartOf)
	}
	if singleUser := dispatchNewTodo(t, s, "conv1", dispatchTaskArgs("On single user task", map[string]any{"user_requested": true})); singleUser.DirectionID != "" || singleUser.Audience != "" {
		t.Fatalf("single user-requested main task must not default to autonomous: dir=%q aud=%q", singleUser.DirectionID, singleUser.Audience)
	}
}

func TestTodosV2DispatchDefaultsRespectExplicitAndReusedValues(t *testing.T) {
	ctx := context.Background()
	s, _ := transferEnv(t)
	reusedPreserved, err := s.createTodo(ctx, "Existing human todo", "", "lead0001", "")
	if err != nil {
		t.Fatal(err)
	}
	args := dispatchTaskArgs("Explicit owner report", map[string]any{"audience": db.AudienceHuman, "direction_id": "lead0002", "part_of": reusedPreserved.ID})
	explicitTodo := dispatchNewTodo(t, s, "lead0001", args)
	if explicitTodo.Audience != db.AudienceHuman || explicitTodo.DirectionID != "lead0002" || explicitTodo.PartOf != reusedPreserved.ID {
		t.Fatalf("explicit values overwritten: audience=%q direction_id=%q part_of=%q", explicitTodo.Audience, explicitTodo.DirectionID, explicitTodo.PartOf)
	}
	humanAud, existingDir := db.AudienceHuman, "dir_existing"
	if _, err := s.editTodo(ctx, reusedPreserved.ID, db.TodoEdit{Audience: &humanAud, DirectionID: &existingDir}); err != nil {
		t.Fatal(err)
	}
	if out, bad := dispatchToolFrom(t, s, "lead0001", "task_plan", dispatchTaskArgs("Reuse preserved task", map[string]any{"todo_id": reusedPreserved.ID})); bad {
		t.Fatalf("reuse preserved task_plan failed: %s", out)
	}
	waitFor(t, "the reuse dispatch to finish", func() bool { return s.taskStarting.Load() == 0 })
	if gotPreserved, _ := s.todoNow(reusedPreserved.ID); gotPreserved.Audience != db.AudienceHuman || gotPreserved.DirectionID != "dir_existing" {
		t.Fatalf("reused todo values overwritten: audience=%q direction_id=%q", gotPreserved.Audience, gotPreserved.DirectionID)
	}
	reusedBlank, err := s.createTodo(ctx, "Existing blank todo", "", "lead0001", "")
	if err != nil {
		t.Fatal(err)
	}
	if out, bad := dispatchToolFrom(t, s, "lead0001", "task_plan", dispatchTaskArgs("Reuse blank task", map[string]any{"todo_id": reusedBlank.ID})); bad {
		t.Fatalf("reuse blank task_plan failed: %s", out)
	}
	waitFor(t, "the blank reuse dispatch to finish", func() bool { return s.taskStarting.Load() == 0 })
	if gotBlank, _ := s.todoNow(reusedBlank.ID); gotBlank.Audience != db.AudienceAutonomous || gotBlank.DirectionID != "lead0001" {
		t.Fatalf("reused blank todo did not receive defaults: audience=%q direction_id=%q", gotBlank.Audience, gotBlank.DirectionID)
	}
}

func TestTodosV2DispatchDefaultsAutoSeenEndToEnd(t *testing.T) {
	ctx := context.Background()
	s, f := transferEnv(t)
	now := time.Now().UTC().Truncate(time.Second)
	f.mu.Lock()
	f.sessions["box"] = append(f.sessions["box"], proto.Session{SessionID: "auto_e2e_w1", MachineID: "box", Cwd: "/code/app", Agent: "claude", Status: proto.StatusDone, State: proto.StateUnread, UpdatedAt: now})
	f.mu.Unlock()
	td := dispatchNewTodo(t, s, "lead0001", dispatchTaskArgs("Leader auto-seen task", map[string]any{"done_when": []string{"tests pass"}}))
	if td.DirectionID != "lead0001" || td.Audience != db.AudienceAutonomous {
		t.Fatalf("dispatched defaults mismatch: direction_id=%q audience=%q", td.DirectionID, td.Audience)
	}
	if err := s.linkTodoAgent(ctx, td.ID, "box", "auto_e2e_w1", "E2E Worker", "/code/app", "claude"); err != nil {
		t.Fatal(err)
	}
	beforeAccept, _ := s.todoNow(td.ID)
	reportCleanFindings(t, s, beforeAccept)
	origAgents := append([]TodoAgent(nil), beforeAccept.Agents...)
	reviewPayload, _ := json.Marshal(map[string]any{"todo_id": td.ID, "verdict": reviewAccepted, "note": "Verified", "checks": []map[string]any{{"criterion": "tests pass", "met": true, "evidence": "ok"}}})
	if out, err := s.toolTaskReview(ctx, "lead0001", reviewPayload); err != nil {
		t.Fatalf("toolTaskReview: err=%v out=%s", err, out)
	}
	if afterAccept, _ := s.todoNow(td.ID); afterAccept.DoneAt == nil || afterAccept.SeenAt == nil || afterAccept.AutoSeenUndone || s.seenAt("box", "auto_e2e_w1").IsZero() {
		t.Fatalf("expected auto-seen after leader review accept: %+v", afterAccept)
	}
	if wUndo := doTodoHTTP(s, http.MethodDelete, "/api/v1/todos/"+td.ID+"/seen", ""); wUndo.Code != http.StatusOK {
		t.Fatalf("DELETE /seen: code=%d body=%s", wUndo.Code, wUndo.Body.String())
	}
	if afterUndo, _ := s.todoNow(td.ID); afterUndo.SeenAt != nil || !afterUndo.AutoSeenUndone {
		t.Fatalf("after DELETE /seen: seen=%v undone=%t", afterUndo.SeenAt, afterUndo.AutoSeenUndone)
	}
	if out, err := s.toolTaskReview(ctx, "lead0001", reviewPayload); err != nil {
		t.Fatalf("re-accept toolTaskReview: err=%v out=%s", err, out)
	}
	if afterReaccept, _ := s.todoNow(td.ID); afterReaccept.SeenAt != nil || !afterReaccept.AutoSeenUndone {
		t.Fatalf("re-accept overwrote AutoSeenUndone: seen=%v undone=%t", afterReaccept.SeenAt, afterReaccept.AutoSeenUndone)
	}
	afterUndo, _ := s.todoNow(td.ID)
	agentsAfterUndo := append([]TodoAgent(nil), afterUndo.Agents...)
	if existing, ok := s.todoNow(td.ID); !ok || existing.Origin != "lead0001" || existing.Supervision == nil || existing.Supervision.Supervisor != "lead0001" ||
		!reflect.DeepEqual(existing.Agents, agentsAfterUndo) || agentRecords(t, existing.Agents) != agentRecords(t, origAgents) ||
		existing.DirectionID != "lead0001" || existing.Audience != db.AudienceAutonomous || !existing.AutoSeenUndone {
		t.Fatalf("existing todo changed after review: ok=%v %+v", ok, existing)
	}
}

func agentRecords(t *testing.T, agents []TodoAgent) string {
	t.Helper()
	b, err := json.Marshal(agents)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}
