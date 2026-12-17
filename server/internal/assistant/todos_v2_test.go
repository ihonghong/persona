//go:build !assistant_shard || assistant_todo

package assistant

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/repository"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/wireids"
)

func TestTodosV2SettingsLifecycle(t *testing.T) {
	s, _, _ := briefService(t, "Prepare the release checklist")
	if out, bad := tool(t, s, "todo_create", map[string]any{"title": "Release checklist"}); bad {
		t.Fatal(out)
	}
	item, ok := todoByTitle(s, "Release checklist")
	if !ok {
		t.Fatal("missing checklist")
	}

	put := func(manager, role, body string, status int) string {
		t.Helper()
		w, _ := permissionSettingsRequest(t, s, "PUT", "/api/v1/assistant", manager, role, body)
		if w.Code != status {
			t.Fatalf("PUT %s (manager=%q role=%q): got %d, want %d: %s", body, manager, role, w.Code, status, w.Body.String())
		}
		return w.Body.String()
	}

	w, state := permissionSettingsRequest(t, s, "GET", "/api/v1/assistant", s.managerIdentity(), "full", "")
	if w.Code != http.StatusOK || state.SettingsRevision == "" {
		t.Fatalf("GET default: code=%d settings_revision=%q", w.Code, state.SettingsRevision)
	}
	assertProfileWireAbsent(t, w, "todos_v2")

	// Read-only role is rejected with 403. The retired boolean is an ignored
	// no-op, so a cross-manager request carrying only it behaves like an empty
	// patch (200); real settings keys still enforce the manager target gate.
	put(s.managerIdentity(), "read", `{"todos_v2":false}`, http.StatusForbidden)
	put("another", "full", `{"todos_v2":false}`, http.StatusOK)

	// The retired shell is ignored: an untargeted write no longer triggers the
	// explicit-manager gate, and the stale expected_* conflict is gone.
	put("", "full", `{"todos_v2":false}`, http.StatusOK)
	put(s.managerIdentity(), "full", `{"todos_v2":true,"expected_todos_v2":false}`, http.StatusOK)
	if settings, ok := s.savedSettings(t.Context()); !ok || settings.TodosV2 != nil {
		t.Fatal("retired write changed the unset preference")
	}
	w, state = permissionSettingsRequest(t, s, "GET", "/api/v1/assistant", s.managerIdentity(), "full", "")
	if w.Code != http.StatusOK {
		t.Fatalf("GET after retired write: %d %s", w.Code, w.Body.String())
	}
	assertProfileWireAbsent(t, w, "todos_v2")

	// A rejected patch leaves existing to-dos intact.
	after, ok := todoByTitle(s, "Release checklist")
	if !ok || !reflect.DeepEqual(after, item) {
		t.Fatalf("setting change mutated saved to-do: got %+v, want %+v", after, item)
	}
}

func TestTodosV2AudienceThroughCompatibilityRoutes(t *testing.T) {
	s, _, _ := briefService(t, "Prepare the architecture memo and run CI cleanup")

	req := func(s *Service, method, path, body string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, path, strings.NewReader(body))
		r.Header.Set(RoleHeader, "full")
		if body != "" {
			r.Header.Set("Content-Type", "application/json")
		}
		w := httptest.NewRecorder()
		s.ServeHTTP(w, r)
		return w
	}

	getTodos := func() (map[string]map[string]any, map[string]any) {
		t.Helper()
		w := req(s, "GET", "/api/v1/todos", "")
		if w.Code != http.StatusOK {
			t.Fatalf("GET /api/v1/todos: code=%d body=%s", w.Code, w.Body.String())
		}
		var payload struct {
			Todos  []map[string]any `json:"todos"`
			Counts map[string]any   `json:"counts"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &payload); err != nil {
			t.Fatalf("decode GET /api/v1/todos: %v", err)
		}
		byID := make(map[string]map[string]any, len(payload.Todos))
		for _, item := range payload.Todos {
			id, _ := item["id"].(string)
			byID[id] = item
		}
		return byID, payload.Counts
	}
	getTodoItem := func(id string) map[string]any {
		t.Helper()
		w := req(s, "GET", "/api/v1/todos/"+id, "")
		if w.Code != http.StatusOK {
			t.Fatalf("GET /api/v1/todos/%s: code=%d body=%s", id, w.Code, w.Body.String())
		}
		var payload struct {
			Todo map[string]any `json:"todo"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &payload); err != nil {
			t.Fatalf("decode GET /api/v1/todos/%s: %v", id, err)
		}
		return payload.Todo
	}

	// Exercise a to-do with no explicit audience.
	setTodosV2Enabled(t, s, false)
	w := req(s, "POST", "/api/v1/todos", `{"title":"Legacy baseline item","notes":"created before todos_v2"}`)
	if w.Code != http.StatusOK {
		t.Fatalf("POST legacy todo: code=%d body=%s", w.Code, w.Body.String())
	}
	var legacyResp struct {
		Todo Todo `json:"todo"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &legacyResp); err != nil {
		t.Fatal(err)
	}
	legacyID := legacyResp.Todo.ID
	beforeRows, _ := getTodos()
	if _, hasKey := beforeRows[legacyID]["audience"]; hasKey {
		t.Fatalf("legacy todo should omit empty audience key on wire, got: %v", beforeRows[legacyID])
	}

	// 3a. HTTP POST with audience="human" and invalid audience rejection.
	w = req(s, "POST", "/api/v1/todos", `{"title":"Bad audience","audience":"robot"}`)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("POST invalid audience: got %d, want 400: %s", w.Code, w.Body.String())
	}
	w = req(s, "POST", "/api/v1/todos", `{"title":"HTTP human deliverable","audience":"human"}`)
	if w.Code != http.StatusOK {
		t.Fatalf("POST human todo: code=%d body=%s", w.Code, w.Body.String())
	}
	var httpHumanResp struct {
		Todo Todo `json:"todo"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &httpHumanResp); err != nil {
		t.Fatal(err)
	}
	httpHumanID := httpHumanResp.Todo.ID
	if httpHumanResp.Todo.Audience != db.AudienceHuman {
		t.Fatalf("POST human audience = %q, want %q", httpHumanResp.Todo.Audience, db.AudienceHuman)
	}

	// 3b. HTTP PATCH updates audience and rejects invalid value.
	w = req(s, "PATCH", "/api/v1/todos/"+httpHumanID, `{"audience":"invalid"}`)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("PATCH invalid audience: got %d, want 400: %s", w.Code, w.Body.String())
	}
	w = req(s, "PATCH", "/api/v1/todos/"+httpHumanID, `{"audience":"autonomous"}`)
	if w.Code != http.StatusOK {
		t.Fatalf("PATCH autonomous: code=%d body=%s", w.Code, w.Body.String())
	}
	w = req(s, "PATCH", "/api/v1/todos/"+httpHumanID, `{"audience":"human"}`)
	if w.Code != http.StatusOK {
		t.Fatalf("PATCH back to human: code=%d body=%s", w.Code, w.Body.String())
	}

	// 3c. MCP todo_create & todo_update (including clearing with "" and rejecting invalid values).
	if out, bad := tool(t, s, "todo_create", map[string]any{"title": "Invalid MCP audience", "audience": "unknown"}); !bad {
		t.Fatalf("todo_create invalid audience should fail, got: %s", out)
	}
	if out, bad := tool(t, s, "todo_create", map[string]any{"title": "MCP autonomous task", "audience": "autonomous"}); bad {
		t.Fatalf("todo_create autonomous: %s", out)
	}
	mcpAuto, ok := todoByTitle(s, "MCP autonomous task")
	if !ok || mcpAuto.Audience != db.AudienceAutonomous {
		t.Fatalf("todo_create autonomous saved = %+v (ok=%t)", mcpAuto, ok)
	}
	if out, bad := tool(t, s, "todo_create", map[string]any{"title": "MCP cleared later", "audience": "human"}); bad {
		t.Fatalf("todo_create clear target: %s", out)
	}
	mcpCleared, ok := todoByTitle(s, "MCP cleared later")
	if !ok || mcpCleared.Audience != db.AudienceHuman {
		t.Fatalf("todo_create clear target saved = %+v (ok=%t)", mcpCleared, ok)
	}
	if out, bad := tool(t, s, "todo_update", map[string]any{"id": mcpCleared.ID, "audience": "invalid"}); !bad {
		t.Fatalf("todo_update invalid audience should fail, got: %s", out)
	}
	if out, bad := tool(t, s, "todo_update", map[string]any{"id": mcpCleared.ID, "audience": ""}); bad {
		t.Fatalf("todo_update clear audience: %s", out)
	}
	mcpClearedAfter, _ := s.todoNow(mcpCleared.ID)
	if mcpClearedAfter.Audience != "" {
		t.Fatalf("todo_update clear audience left %q, want empty", mcpClearedAfter.Audience)
	}

	// 3d. MCP task_plan with audience (valid & invalid).
	if out, bad := tool(t, s, "task_plan", map[string]any{
		"tasks": []map[string]any{{
			"title": "Bad plan audience", "prompt": "inspect", "machine": "box", "cwd": "/tmp",
			"readonly": true, "role": "worker", "goal": "check", "audience": "bogus",
		}},
	}); !bad || !strings.Contains(out, "audience") {
		t.Fatalf("task_plan invalid audience should fail, bad=%t out=%s", bad, out)
	}
	if out, bad := tool(t, s, "task_plan", map[string]any{
		"tasks": []map[string]any{{
			"title": "Audit release pipeline status", "prompt": "inspect release pipeline status and report findings", "machine": "box", "cwd": "/tmp",
			"readonly": true, "role": "worker", "goal": "verify release pipeline state", "audience": "autonomous",
		}},
	}); bad {
		t.Fatalf("task_plan autonomous failed: %s", out)
	}
	var plannedTodo Todo
	var foundPlanned bool
	s.todos.mu.RLock()
	for _, td := range s.todos.todos {
		if td.PlanID != "" {
			plannedTodo = copyTodoLocked(td)
			foundPlanned = true
			break
		}
	}
	s.todos.mu.RUnlock()
	if !foundPlanned || plannedTodo.Audience != db.AudienceAutonomous {
		t.Fatalf("task_plan autonomous todo = %+v (found=%t)", plannedTodo, foundPlanned)
	}

	// Snapshot list, views, and counts while todos_v2=true.
	rows, _ := getTodos()
	if len(rows) != 5 {
		t.Fatalf("expected 5 todos while todos_v2=true, got %d", len(rows))
	}

	for id, row := range rows {
		for _, legacyKey := range []string{"id", "title", "notes", "created_at", "updated_at", "spaces", "agents", "quiet", "view"} {
			if _, ok := row[legacyKey]; !ok {
				t.Errorf("todo %s missing legacy wire key %q", id, legacyKey)
			}
		}
	}
	if _, hasKey := rows[legacyID]["audience"]; hasKey {
		t.Fatalf("legacy todo unexpectedly gained audience key: %v", rows[legacyID])
	}
	if _, hasKey := rows[mcpCleared.ID]["audience"]; hasKey {
		t.Fatalf("cleared todo unexpectedly kept audience key: %v", rows[mcpCleared.ID])
	}
	singleHuman := getTodoItem(httpHumanID)
	if singleHuman["audience"] != db.AudienceHuman {
		t.Fatalf("GET /api/v1/todos/%s audience = %v, want %q", httpHumanID, singleHuman["audience"], db.AudienceHuman)
	}

	wantAudience := map[string]string{
		legacyID:       "",
		mcpCleared.ID:  "",
		httpHumanID:    db.AudienceHuman,
		mcpAuto.ID:     db.AudienceAutonomous,
		plannedTodo.ID: db.AudienceAutonomous,
	}
	for id, want := range wantAudience {
		td, ok := s.todoNow(id)
		if !ok {
			t.Fatalf("todo %s missing", id)
		}
		if td.Audience != want {
			t.Fatalf("todo %s audience = %q, want %q", id, td.Audience, want)
		}
		gotWire, _ := rows[id]["audience"].(string)
		if gotWire != want {
			t.Fatalf("todo %s wire audience = %q, want %q", id, gotWire, want)
		}
	}
}

func TestTodosV2CriticalPathRanking(t *testing.T) {
	s, _, _ := briefService(t, "Critical path ranking regression")
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Second)

	older, err := s.createPieceTodo(ctx, "conv1", "Isolated older ask", "", db.TodoEdit{})
	if err != nil {
		t.Fatal(err)
	}
	parent, err := s.createPieceTodo(ctx, "conv1", "Release rollout", "", db.TodoEdit{})
	if err != nil {
		t.Fatal(err)
	}
	partOf := parent.ID
	blocker, err := s.createPieceTodo(ctx, "conv1", "Critical path blocker", "", db.TodoEdit{PartOf: &partOf})
	if err != nil {
		t.Fatal(err)
	}
	afterBlocker := []string{blocker.ID}
	mid, err := s.createPieceTodo(ctx, "conv1", "Downstream step 1", "", db.TodoEdit{PartOf: &partOf, After: &afterBlocker})
	if err != nil {
		t.Fatal(err)
	}
	afterMid := []string{mid.ID}
	if _, err := s.createPieceTodo(ctx, "conv1", "Downstream step 2", "", db.TodoEdit{PartOf: &partOf, After: &afterMid}); err != nil {
		t.Fatal(err)
	}

	// Mark both older (-3h) and blocker (-1h) as needing the owner via needs_user review.
	s.todos.mu.Lock()
	olderAt := now.Add(-3 * time.Hour)
	s.todos.todos[older.ID].Supervision = &Supervision{
		State: reviewNeedsUser, UpdatedAt: olderAt,
		Reviews: []TaskReview{{At: olderAt, Verdict: reviewNeedsUser, Reason: "Approve isolated task?"}},
	}
	blockerAt := now.Add(-1 * time.Hour)
	s.todos.todos[blocker.ID].Supervision = &Supervision{
		State: reviewNeedsUser, UpdatedAt: blockerAt,
		Reviews: []TaskReview{{At: blockerAt, Verdict: reviewNeedsUser, Reason: "Unblock downstream chain?"}},
	}
	s.todos.mu.Unlock()

	getViews := func() map[string]assistantwire.TodoSummary {
		t.Helper()
		r := httptest.NewRequest("GET", "/api/v1/todos", nil)
		r.Header.Set(RoleHeader, "full")
		w := httptest.NewRecorder()
		s.ServeHTTP(w, r)
		if w.Code != http.StatusOK {
			t.Fatalf("GET /api/v1/todos: code=%d body=%s", w.Code, w.Body.String())
		}
		var resp struct {
			Todos []struct {
				ID   string                     `json:"id"`
				View *assistantwire.TodoSummary `json:"view"`
			} `json:"todos"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
			t.Fatal(err)
		}
		out := make(map[string]assistantwire.TodoSummary, len(resp.Todos))
		for _, td := range resp.Todos {
			if td.View != nil {
				out[td.ID] = *td.View
			}
		}
		return out
	}

	v2Views := getViews()
	if !(v2Views[blocker.ID].Rank < v2Views[older.ID].Rank) {
		t.Fatalf("todos_v2 critical-path order mismatch: blocker.rank=%d older.rank=%d",
			v2Views[blocker.ID].Rank, v2Views[older.ID].Rank)
	}
}

func TestTodosV2SharedBlockers(t *testing.T) {
	s, _, _ := briefService(t, "Shared blockers aggregation and rollback")
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Second)

	prA, err := s.createPieceTodo(ctx, "conv1", "Waiting on PR 88 A", "", db.TodoEdit{})
	if err != nil {
		t.Fatal(err)
	}
	prB, err := s.createPieceTodo(ctx, "conv1", "Waiting on PR 88 B", "", db.TodoEdit{})
	if err != nil {
		t.Fatal(err)
	}
	prClosed, err := s.createPieceTodo(ctx, "conv1", "Closed PR 88 task", "", db.TodoEdit{})
	if err != nil {
		t.Fatal(err)
	}
	targetA, err := s.createPieceTodo(ctx, "conv1", "Waiting on vendor A", "", db.TodoEdit{})
	if err != nil {
		t.Fatal(err)
	}
	targetB, err := s.createPieceTodo(ctx, "conv1", "Waiting on vendor B", "", db.TodoEdit{})
	if err != nil {
		t.Fatal(err)
	}
	singleton, err := s.createPieceTodo(ctx, "conv1", "Singleton blocker task", "", db.TodoEdit{})
	if err != nil {
		t.Fatal(err)
	}

	s.todos.mu.Lock()
	doneAt := now.Add(-time.Hour)
	parkedAt := now.Add(-2 * time.Hour)
	until := now.Add(4 * time.Hour)
	makeParked := func(reason, waitingOn string, ev *ParkEvidence) *Supervision {
		return &Supervision{
			State: reviewParked, UpdatedAt: parkedAt,
			Reviews: []TaskReview{{
				At: parkedAt, Verdict: reviewParked, Reason: reason, Until: until, WaitingOn: waitingOn, Evidence: ev,
			}},
		}
	}
	s.todos.todos[prA.ID].Supervision = makeParked("Waiting on upstream PR", parkExternalEvent, &ParkEvidence{
		Kind: parkExternalEvent, Target: "PR 88",
		URL: "https://GitHub.com/Acme/Core/pull/88/?w=1#discussion",
	})
	s.todos.todos[prB.ID].PRURL = "https://github.com/acme/core/pull/88/"
	s.todos.todos[prB.ID].PRStatus = &TodoPRStatus{
		URL:   "https://github.com/acme/core/pull/88/",
		State: "open", CheckedAt: now,
	}
	s.todos.todos[prClosed.ID].PRURL = "https://github.com/acme/core/pull/88"
	s.todos.todos[prClosed.ID].DoneAt = &doneAt

	s.todos.todos[targetA.ID].Supervision = makeParked("Waiting on vendor response", parkSomeoneElse, &ParkEvidence{
		Kind: "person_reply", Target: "  Vendor   Ops  ",
	})
	s.todos.todos[targetB.ID].Supervision = makeParked("Waiting on vendor response", parkSomeoneElse, &ParkEvidence{
		Kind: "person_reply", Target: "vendor ops",
	})
	s.todos.todos[singleton.ID].Supervision = makeParked("Waiting on solo issue", parkExternalEvent, &ParkEvidence{
		Kind: parkExternalEvent,
		URL:  "https://github.com/acme/core/issues/501",
	})
	s.todos.mu.Unlock()

	getRawList := func() map[string]json.RawMessage {
		t.Helper()
		r := httptest.NewRequest("GET", "/api/v1/todos", nil)
		r.Header.Set(RoleHeader, "full")
		w := httptest.NewRecorder()
		s.ServeHTTP(w, r)
		if w.Code != http.StatusOK {
			t.Fatalf("GET /api/v1/todos: code=%d body=%s", w.Code, w.Body.String())
		}
		var raw map[string]json.RawMessage
		if err := json.Unmarshal(w.Body.Bytes(), &raw); err != nil {
			t.Fatal(err)
		}
		return raw
	}

	v2Raw := getRawList()
	rawBlockers, has := v2Raw["shared_blockers"]
	if !has {
		t.Fatalf("todos_v2=true expected shared_blockers key in response")
	}
	var got []assistantwire.TodoSharedBlocker
	if err := json.Unmarshal(rawBlockers, &got); err != nil {
		t.Fatalf("decode shared_blockers: %v", err)
	}
	prIDs := []wireids.TodoID{wireids.TodoID(prA.ID), wireids.TodoID(prB.ID)}
	if prIDs[0] > prIDs[1] {
		prIDs[0], prIDs[1] = prIDs[1], prIDs[0]
	}
	tgtIDs := []wireids.TodoID{wireids.TodoID(targetA.ID), wireids.TodoID(targetB.ID)}
	if tgtIDs[0] > tgtIDs[1] {
		tgtIDs[0], tgtIDs[1] = tgtIDs[1], tgtIDs[0]
	}
	want := []assistantwire.TodoSharedBlocker{
		{
			Key:  "pull_request:https://github.com/acme/core/pull/88",
			Kind: assistantwire.TodoSharedBlockerKindPullRequest, Label: "acme/core#88",
			URL:     "https://github.com/acme/core/pull/88",
			TodoIds: prIDs, Count: 2,
		},
		{
			Key: "target:vendor ops", Kind: assistantwire.TodoSharedBlockerKindExternalTarget, Label: "Vendor Ops", TodoIds: tgtIDs,
			Count: 2,
		},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("shared_blockers mismatch:\ngot:  %+v\nwant: %+v", got, want)
	}
}

func TestTodosV2DirectionIDThroughCompatibilityRoutes(t *testing.T) {
	s, _, _ := briefService(t, "Organize directions without interrupting running tasks")
	req := func(method, path, body string) *httptest.ResponseRecorder { return doTodoHTTP(s, method, path, body) }

	getTodos := func() (map[string]map[string]any, map[string]any) {
		t.Helper()
		w := req("GET", "/api/v1/todos", "")
		if w.Code != http.StatusOK {
			t.Fatalf("GET /api/v1/todos: code=%d body=%s", w.Code, w.Body.String())
		}
		var payload struct {
			Todos  []map[string]any `json:"todos"`
			Counts map[string]any   `json:"counts"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &payload); err != nil {
			t.Fatalf("decode GET /api/v1/todos: %v", err)
		}
		byID := make(map[string]map[string]any, len(payload.Todos))
		for _, item := range payload.Todos {
			id, _ := item["id"].(string)
			byID[id] = item
		}
		return byID, payload.Counts
	}
	getTodoItem := func(id string) map[string]any {
		t.Helper()
		w := req("GET", "/api/v1/todos/"+id, "")
		if w.Code != http.StatusOK {
			t.Fatalf("GET /api/v1/todos/%s: code=%d body=%s", id, w.Code, w.Body.String())
		}
		var payload struct {
			Todo map[string]any `json:"todo"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &payload); err != nil {
			t.Fatalf("decode GET /api/v1/todos/%s: %v", id, err)
		}
		return payload.Todo
	}

	// Exercise a to-do with no explicit direction_id.
	setTodosV2Enabled(t, s, false)
	w := req("POST", "/api/v1/todos", `{"title":"Legacy baseline reminder","notes":"before todos_v2"}`)
	if w.Code != http.StatusOK {
		t.Fatalf("POST legacy todo: code=%d body=%s", w.Code, w.Body.String())
	}
	var legacyResp struct {
		Todo Todo `json:"todo"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &legacyResp); err != nil {
		t.Fatal(err)
	}
	legacyID := legacyResp.Todo.ID
	beforeRows, _ := getTodos()
	if _, hasKey := beforeRows[legacyID]["direction_id"]; hasKey {
		t.Fatalf("legacy todo should omit empty direction_id key on wire, got: %v", beforeRows[legacyID])
	}

	// todo_create, todo_update and task_plan take only a direction_id that names a current direction (#25905).
	setSettings(t, s, func(v *Settings) {
		v.Leaders = append(v.Leaders, "dir_mcp", "dir_running", "dir_running_final", "dir_done_final")
	})

	// 3a. Personal reminder via HTTP POST/PATCH: set (trimmed), change, clear (""), and reassign.
	w = req("POST", "/api/v1/todos", `{"title":"Personal reminder","direction_id":"  dir_personal  "}`)
	if w.Code != http.StatusOK {
		t.Fatalf("POST personal todo: code=%d body=%s", w.Code, w.Body.String())
	}
	var personalResp struct {
		Todo Todo `json:"todo"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &personalResp); err != nil {
		t.Fatal(err)
	}
	personalID := personalResp.Todo.ID
	if personalResp.Todo.DirectionID != "dir_personal" {
		t.Fatalf("POST personal direction_id = %q, want %q", personalResp.Todo.DirectionID, "dir_personal")
	}
	if w := req("PATCH", "/api/v1/todos/"+personalID, `{"direction_id":"dir_personal_v2"}`); w.Code != http.StatusOK {
		t.Fatalf("PATCH personal direction_id: code=%d body=%s", w.Code, w.Body.String())
	}
	if w := req("PATCH", "/api/v1/todos/"+personalID, `{"direction_id":""}`); w.Code != http.StatusOK {
		t.Fatalf("PATCH clear personal direction_id: code=%d body=%s", w.Code, w.Body.String())
	}
	if got, _ := s.todoNow(personalID); got.DirectionID != "" {
		t.Fatalf("expected cleared personal direction_id, got %q", got.DirectionID)
	}
	if w := req("PATCH", "/api/v1/todos/"+personalID, `{"direction_id":"dir_personal_final"}`); w.Code != http.StatusOK {
		t.Fatalf("PATCH reassign personal direction_id: code=%d body=%s", w.Code, w.Body.String())
	}

	// 3b. MCP todo_create & todo_update (including clearing with "").
	if out, bad := tool(t, s, "todo_create", map[string]any{"title": "MCP direction cleared", "direction_id": "  dir_mcp  "}); bad {
		t.Fatalf("todo_create direction_id: %s", out)
	}
	mcpCleared, ok := todoByTitle(s, "MCP direction cleared")
	if !ok || mcpCleared.DirectionID != "dir_mcp" {
		t.Fatalf("todo_create direction_id saved = %+v (ok=%t)", mcpCleared, ok)
	}
	if out, bad := tool(t, s, "todo_update", map[string]any{"id": mcpCleared.ID, "direction_id": ""}); bad {
		t.Fatalf("todo_update clear direction_id: %s", out)
	}
	if after, _ := s.todoNow(mcpCleared.ID); after.DirectionID != "" {
		t.Fatalf("todo_update clear direction_id left %q, want empty", after.DirectionID)
	}

	// 3c. Working supervised task via MCP task_plan with active Agent + supervision.supervisor.
	if out, bad := tool(t, s, "task_plan", map[string]any{
		"tasks": []map[string]any{{
			"title": "Run live architecture audit", "prompt": "inspect architecture modules and report findings",
			"machine": "box", "cwd": "/tmp", "readonly": true, "role": "worker",
			"goal": "verify architecture modules", "direction_id": "  dir_running  ",
		}},
	}); bad {
		t.Fatalf("task_plan direction_id failed: %s", out)
	}
	// Wait for background automatic titling to finish so UpdatedAt / view.next_change_at stays stable across snapshots.
	s.todos.titling.Wait()
	var workingTodo Todo
	var foundWorking bool
	s.todos.mu.RLock()
	for _, td := range s.todos.todos {
		if td.PlanID != "" {
			workingTodo = copyTodoLocked(td)
			foundWorking = true
			break
		}
	}
	s.todos.mu.RUnlock()
	if !foundWorking || workingTodo.DirectionID != "dir_running" {
		t.Fatalf("task_plan direction_id todo = %+v (found=%t)", workingTodo, foundWorking)
	}

	// Ensure the working task has an explicit supervisor and an active un-released agent so we can assert
	// changing/clearing direction_id never interrupts the running agent or mutates supervision.supervisor / origin.
	const wantSupervisor = "conv_runtime_supervisor"
	s.todos.mu.Lock()
	wt := s.todos.todos[workingTodo.ID]
	if wt.Supervision == nil {
		wt.Supervision = &Supervision{}
	}
	wt.Supervision.Supervisor = wantSupervisor
	if len(wt.Agents) == 0 {
		wt.Agents = []TodoAgent{{
			MachineID: "box", SessionID: "sess_live_worker", LinkedAt: time.Now().UTC(), Title: "Live Worker", Cwd: "/tmp", Agent: "claude",
			Source: "plan",
		}}
		s.todos.activeBySession[[2]string{"box", "sess_live_worker"}] = wt.ID
	}
	wantOrigin := wt.Origin
	wantAgentSession := wt.Agents[0].SessionID
	s.todos.mu.Unlock()

	assertWorkingUntouched := func(step, wantDir string) {
		t.Helper()
		cur, ok := s.todoNow(workingTodo.ID)
		if !ok {
			t.Fatalf("%s: working todo missing", step)
		}
		if cur.DirectionID != wantDir {
			t.Fatalf("%s: direction_id=%q, want %q", step, cur.DirectionID, wantDir)
		}
		if cur.Origin != wantOrigin {
			t.Fatalf("%s: origin mutated: got %q, want %q", step, cur.Origin, wantOrigin)
		}
		if cur.Supervision == nil || cur.Supervision.Supervisor != wantSupervisor {
			t.Fatalf("%s: supervision.supervisor mutated: got %+v, want %q", step, cur.Supervision, wantSupervisor)
		}
		if len(cur.Agents) == 0 || cur.Agents[0].SessionID != wantAgentSession || cur.Agents[0].ReleasedAt != nil {
			t.Fatalf("%s: active agent interrupted or released: %+v", step, cur.Agents)
		}
	}

	if w := req("PATCH", "/api/v1/todos/"+workingTodo.ID, `{"direction_id":"dir_reorg"}`); w.Code != http.StatusOK {
		t.Fatalf("PATCH working direction_id: code=%d body=%s", w.Code, w.Body.String())
	}
	assertWorkingUntouched("PATCH reorg", "dir_reorg")

	if out, bad := tool(t, s, "todo_update", map[string]any{"id": workingTodo.ID, "direction_id": ""}); bad {
		t.Fatalf("todo_update clear working direction_id: %s", out)
	}
	assertWorkingUntouched("MCP clear", "")

	if out, bad := tool(t, s, "todo_update", map[string]any{"id": workingTodo.ID, "direction_id": "dir_running_final"}); bad {
		t.Fatalf("todo_update reassign working direction_id: %s", out)
	}
	assertWorkingUntouched("MCP reassign", "dir_running_final")

	// 3d. Completed to-do: assign, change, clear, and reassign direction_id without reopening.
	w = req("POST", "/api/v1/todos", `{"title":"Completed milestone"}`)
	if w.Code != http.StatusOK {
		t.Fatalf("POST completed todo: code=%d body=%s", w.Code, w.Body.String())
	}
	var completedResp struct {
		Todo Todo `json:"todo"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &completedResp); err != nil {
		t.Fatal(err)
	}
	completedID := completedResp.Todo.ID
	if w := req("PATCH", "/api/v1/todos/"+completedID, `{"done":true}`); w.Code != http.StatusOK {
		t.Fatalf("PATCH mark completed: code=%d body=%s", w.Code, w.Body.String())
	}
	if w := req("PATCH", "/api/v1/todos/"+completedID, `{"direction_id":"dir_done"}`); w.Code != http.StatusOK {
		t.Fatalf("PATCH completed direction_id: code=%d body=%s", w.Code, w.Body.String())
	}
	if out, bad := tool(t, s, "todo_update", map[string]any{"id": completedID, "direction_id": ""}); bad {
		t.Fatalf("todo_update clear completed direction_id: %s", out)
	}
	if out, bad := tool(t, s, "todo_update", map[string]any{"id": completedID, "direction_id": "dir_done_final"}); bad {
		t.Fatalf("todo_update reassign completed direction_id: %s", out)
	}
	if doneTodo, _ := s.todoNow(completedID); doneTodo.DoneAt == nil || doneTodo.DirectionID != "dir_done_final" {
		t.Fatalf("completed todo state unexpected: done_at=%v direction_id=%q", doneTodo.DoneAt, doneTodo.DirectionID)
	}

	// Snapshot list, views, and counts while todos_v2=true.
	rows, _ := getTodos()
	if len(rows) != 5 {
		t.Fatalf("expected 5 todos while todos_v2=true, got %d", len(rows))
	}

	for id, row := range rows {
		for _, legacyKey := range []string{"id", "title", "notes", "created_at", "updated_at", "spaces", "agents", "quiet", "view"} {
			if _, ok := row[legacyKey]; !ok {
				t.Errorf("todo %s missing legacy wire key %q", id, legacyKey)
			}
		}
	}
	if _, hasKey := rows[legacyID]["direction_id"]; hasKey {
		t.Fatalf("legacy todo unexpectedly gained direction_id key: %v", rows[legacyID])
	}
	if _, hasKey := rows[mcpCleared.ID]["direction_id"]; hasKey {
		t.Fatalf("cleared todo unexpectedly kept direction_id key: %v", rows[mcpCleared.ID])
	}
	singleWorking := getTodoItem(workingTodo.ID)
	if singleWorking["direction_id"] != "dir_running_final" {
		t.Fatalf("GET /api/v1/todos/%s direction_id = %v, want %q", workingTodo.ID, singleWorking["direction_id"], "dir_running_final")
	}
	assertWorkingUntouched("after reads", "dir_running_final")

	wantDirection := map[string]string{
		legacyID:       "",
		mcpCleared.ID:  "",
		personalID:     "dir_personal_final",
		workingTodo.ID: "dir_running_final",
		completedID:    "dir_done_final",
	}
	for id, want := range wantDirection {
		td, ok := s.todoNow(id)
		if !ok {
			t.Fatalf("todo %s missing", id)
		}
		if td.DirectionID != want {
			t.Fatalf("todo %s direction_id = %q, want %q", id, td.DirectionID, want)
		}
		gotWire, _ := rows[id]["direction_id"].(string)
		if gotWire != want {
			t.Fatalf("todo %s wire direction_id = %q, want %q", id, gotWire, want)
		}
	}
}

func TestTodosV2RepoGateHTTP(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)

	st := &fakeTodoRepoStore{
		planMemStore: &planMemStore{memStore: &memStore{}}, repos: map[string][]repository.TaskRepository{},
	}
	f := newFakeHub().withMachine()
	s := newServiceOn(t, f, st)

	makeRepo := func(repoID, path string, links []repository.TaskLink) repository.TaskRepository {
		return repository.TaskRepository{
			RepoID: repoID,
			SourceSnapshot: repository.SourceSnapshot{
				Identity: repository.Identity{
					Provider:     "github",
					InstanceURL:  "https://github.com",
					Path:         path,
					CanonicalURL: "https://github.com/" + path,
				},
			},
			Links: links,
		}
	}

	// 1. Multi-repo to-do: 2 target repos (1 merged, 1 CI failed) + 1 failing reference repo.
	blockedID := "todo_gate_blocked"
	// 2. Multi-repo to-do: 2 ready target repos + 1 failing reference repo (must still be ready).
	readyID := "todo_gate_ready"
	// 3. Reference-only to-do: only reference repo bound (must be reference_only).
	refOnlyID := "todo_gate_ref_only"
	// 4. Unbound to-do: no repositories bound (must omit repo_gate even under todos_v2=true).
	unboundID := "todo_gate_unbound"

	s.todos.mu.Lock()
	s.todos.loaded = true
	s.todos.todos = map[string]*Todo{
		blockedID: {
			ID: blockedID, Title: "Cross-repo feature with CI failure", CreatedAt: now.Add(-4 * time.Minute),
			UpdatedAt: now.Add(-4 * time.Minute),
			PRURL:     "https://github.com/org/backend/pull/101",
			PRStatus: &TodoPRStatus{
				URL:   "https://github.com/org/backend/pull/101",
				State: "open", Review: "approved", Checks: "failure", CheckedAt: now.Add(-time.Minute),
			},
			OtherPRs: []TodoPRStatus{
				{
					URL:   "https://github.com/org/frontend/pull/202",
					State: "merged", CheckedAt: now,
				},
				{
					URL:   "https://github.com/org/docs-ref/pull/999",
					State: "open", Checks: "failure", Conflicts: true, CheckedAt: now,
				},
			},
		},
		readyID: {
			ID: readyID, Title: "Cross-repo feature all targets ready", CreatedAt: now.Add(-3 * time.Minute),
			UpdatedAt: now.Add(-3 * time.Minute),
			PRURL:     "https://github.com/org/api/pull/11",
			PRStatus: &TodoPRStatus{
				URL:   "https://github.com/org/api/pull/11",
				State: "merged", CheckedAt: now,
			},
			OtherPRs: []TodoPRStatus{
				{
					URL:   "https://github.com/org/web/pull/22",
					State: "open", Review: "approved", Checks: "success", CheckedAt: now,
				},
				{
					URL:   "https://github.com/org/upstream-ref/pull/88",
					State: "open", Checks: "failure", Conflicts: true, CheckedAt: now,
				},
			},
		},
		refOnlyID: {
			ID: refOnlyID, Title: "Research task with reference repo only", CreatedAt: now.Add(-2 * time.Minute),
			UpdatedAt: now.Add(-2 * time.Minute),
			PRURL:     "https://github.com/org/upstream-ref/pull/77",
			PRStatus: &TodoPRStatus{
				URL:   "https://github.com/org/upstream-ref/pull/77",
				State: "open", Checks: "failure", CheckedAt: now,
			},
		},
		unboundID: {
			ID: unboundID, Title: "Plain to-do without bound repos", CreatedAt: now.Add(-1 * time.Minute),
			UpdatedAt: now.Add(-1 * time.Minute),
		},
	}
	s.todos.mu.Unlock()

	st.repos[blockedID] = []repository.TaskRepository{
		makeRepo("repo_backend", "org/backend", []repository.TaskLink{
			{Kind: "pull_request", Number: "101", CanonicalURL: "https://github.com/org/backend/pull/101", Role: repository.LinkRoleDelivery},
		}),
		makeRepo("repo_frontend", "org/frontend", []repository.TaskLink{
			// Empty role defaults to delivery (Target Repo).
			{Kind: "pull_request", Number: "202", CanonicalURL: "https://github.com/org/frontend/pull/202", Role: ""},
		}),
		makeRepo("repo_docs_ref", "org/docs-ref", []repository.TaskLink{
			{Kind: "pull_request", Number: "999", CanonicalURL: "https://github.com/org/docs-ref/pull/999", Role: repository.LinkRoleReference},
		}),
	}
	st.repos[readyID] = []repository.TaskRepository{
		makeRepo("repo_api", "org/api", []repository.TaskLink{
			{Kind: "pull_request", Number: "11", CanonicalURL: "https://github.com/org/api/pull/11", Role: repository.LinkRoleDelivery},
		}),
		makeRepo("repo_web", "org/web", []repository.TaskLink{
			{Kind: "pull_request", Number: "22", CanonicalURL: "https://github.com/org/web/pull/22", Role: repository.LinkRoleDelivery},
		}),
		makeRepo("repo_upstream_ref", "org/upstream-ref", []repository.TaskLink{
			{Kind: "pull_request", Number: "88", CanonicalURL: "https://github.com/org/upstream-ref/pull/88", Role: repository.LinkRoleReference},
		}),
	}
	st.repos[refOnlyID] = []repository.TaskRepository{
		makeRepo("repo_upstream_ref", "org/upstream-ref", []repository.TaskLink{
			{Kind: "pull_request", Number: "77", CanonicalURL: "https://github.com/org/upstream-ref/pull/77", Role: repository.LinkRoleReference},
		}),
	}

	getTodosRaw := func() map[string]map[string]any {
		t.Helper()
		r := httptest.NewRequest("GET", "/api/v1/todos", nil)
		r.Header.Set(RoleHeader, "full")
		w := httptest.NewRecorder()
		s.ServeHTTP(w, r)
		if w.Code != http.StatusOK {
			t.Fatalf("GET /api/v1/todos: code=%d body=%s", w.Code, w.Body.String())
		}
		var payload struct {
			Todos []map[string]any `json:"todos"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &payload); err != nil {
			t.Fatalf("decode GET /api/v1/todos: %v", err)
		}
		byID := make(map[string]map[string]any, len(payload.Todos))
		for _, row := range payload.Todos {
			id, _ := row["id"].(string)
			byID[id] = row
		}
		return byID
	}

	getTodoItemRaw := func(id string) map[string]any {
		t.Helper()
		r := httptest.NewRequest("GET", "/api/v1/todos/"+id, nil)
		r.Header.Set(RoleHeader, "full")
		w := httptest.NewRecorder()
		s.ServeHTTP(w, r)
		if w.Code != http.StatusOK {
			t.Fatalf("GET /api/v1/todos/%s: code=%d body=%s", id, w.Code, w.Body.String())
		}
		var payload struct {
			Todo map[string]any `json:"todo"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &payload); err != nil {
			t.Fatalf("decode GET /api/v1/todos/%s: %v", id, err)
		}
		return payload.Todo
	}

	decodeGate := func(row map[string]any) *assistantwire.RepoGate {
		t.Helper()
		raw, ok := row["repo_gate"]
		if !ok {
			return nil
		}
		b, err := json.Marshal(raw)
		if err != nil {
			t.Fatal(err)
		}
		var g assistantwire.RepoGate
		if err := json.Unmarshal(b, &g); err != nil {
			t.Fatal(err)
		}
		return &g
	}

	enabled := getTodosRaw()

	wantBlocked := &assistantwire.RepoGate{
		State: repoGateBlockedCI, TargetCount: 2, ReadyCount: 1, ReferenceCount: 1, BlockingRepo: "org/backend",
		BlockingPr: "https://github.com/org/backend/pull/101",
		Reason:     "ci_failed",
	}
	if got := decodeGate(enabled[blockedID]); !reflect.DeepEqual(got, wantBlocked) {
		t.Fatalf("blocked todo repo_gate = %+v, want %+v", got, wantBlocked)
	}
	if got := decodeGate(getTodoItemRaw(blockedID)); !reflect.DeepEqual(got, wantBlocked) {
		t.Fatalf("blocked todo item repo_gate = %+v, want %+v", got, wantBlocked)
	}

	wantReady := &assistantwire.RepoGate{
		State: repoGateReady, TargetCount: 2, ReadyCount: 2, ReferenceCount: 1, Reason: "all_targets_ready",
	}
	if got := decodeGate(enabled[readyID]); !reflect.DeepEqual(got, wantReady) {
		t.Fatalf("ready todo repo_gate = %+v, want %+v", got, wantReady)
	}

	wantRefOnly := &assistantwire.RepoGate{
		State: repoGateReferenceOnly, TargetCount: 0, ReadyCount: 0, ReferenceCount: 1, Reason: "reference_only",
	}
	if got := decodeGate(enabled[refOnlyID]); !reflect.DeepEqual(got, wantRefOnly) {
		t.Fatalf("reference-only todo repo_gate = %+v, want %+v", got, wantRefOnly)
	}

	if _, has := enabled[unboundID]["repo_gate"]; has {
		t.Fatalf("unbound todo should omit repo_gate even when todos_v2=true, got: %v", enabled[unboundID]["repo_gate"])
	}

	// After the ordinary PR freshness window, the bound gate still holds both a list read and a view recheck.
	later := now.Add(2 * time.Hour)
	list, err := s.listedTodos(t.Context(), false)
	if err != nil {
		t.Fatal(err)
	}
	full := s.todoProjectionOf(t.Context(), list, later)
	recheck, err := s.todoViewsOf(t.Context(), map[string]bool{blockedID: true}, later)
	if err != nil {
		t.Fatal(err)
	}
	for i, row := range list {
		if row.ID != blockedID {
			continue
		}
		wait := full.waits[i]
		if wait == nil || wait.URL != wantBlocked.BlockingPr ||
			!reflect.DeepEqual(wait.PrBlockers, []assistantwire.TodoWaitPRBlocker{assistantwire.TodoWaitPRBlockerChecksFailing}) {
			t.Fatalf("bound gate did not keep its structured waiting evidence: %+v", wait)
		}
		if len(recheck.waits) != 1 || !reflect.DeepEqual(recheck.waits[0], wait) ||
			todoClassOf(recheck.views[0]) != todoClassOf(full.views[i]) {
			t.Fatalf("recheck diverged from the bound gate in the list: %+v", recheck)
		}
	}

	assertPRHistory := func(row map[string]any) {
		t.Helper()
		for _, key := range []string{"pr_url", "pr_status", "other_prs"} {
			if want := enabled[blockedID][key]; want == nil || !reflect.DeepEqual(row[key], want) {
				t.Errorf("%s = %v, want original PR history %v", key, row[key], want)
			}
		}
	}

	// Accept the task while the last CI observation still says the delivery PR failed.
	s.todos.mu.Lock()
	s.todos.todos[blockedID].DoneAt = &now
	s.todos.todos[blockedID].DoneBy = db.DoneByReview
	s.todos.mu.Unlock()
	for _, result := range []struct {
		route string
		row   map[string]any
	}{
		{"list", getTodosRaw()[blockedID]},
		{"detail", getTodoItemRaw(blockedID)},
	} {
		if got := decodeGate(result.row); got != nil {
			t.Errorf("%s closed todo repo_gate = %+v, want omitted", result.route, got)
		}
		view, _ := result.row["view"].(map[string]any)
		if result.row["done_at"] == nil || view["phase"] != string(assistantwire.TodoPhaseDone) || result.row["wait"] != nil {
			t.Errorf("%s closed todo has done_at=%v, phase=%v, wait=%v, want done without a wait",
				result.route, result.row["done_at"], view["phase"], result.row["wait"])
		}
		assertPRHistory(result.row)
	}
}

func TestTodosV2RepoGateUnlinkedTargetNeedsExplicitPR(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)

	st := &fakeTodoRepoStore{
		planMemStore: &planMemStore{memStore: &memStore{}}, repos: map[string][]repository.TaskRepository{},
	}
	f := newFakeHub().withMachine()
	s := newServiceOn(t, f, st)

	todoID := "todo_gate_unlinked_target"
	s.todos.mu.Lock()
	s.todos.loaded = true
	s.todos.todos = map[string]*Todo{
		todoID: {
			ID: todoID, Title: "Target repo bound without explicit links", CreatedAt: now, UpdatedAt: now,
			PRURL: "https://github.com/org/core/pull/5",
			PRStatus: &TodoPRStatus{
				URL:   "https://github.com/org/core/pull/5",
				State: "open", Checks: "failure", CheckedAt: now.Add(-time.Hour),
			},
		},
	}
	s.todos.mu.Unlock()

	st.repos[todoID] = []repository.TaskRepository{
		{
			RepoID: "repo_core",
			SourceSnapshot: repository.SourceSnapshot{
				Identity: repository.Identity{
					Provider:     "github",
					InstanceURL:  "https://github.com",
					Path:         "org/core",
					CanonicalURL: "https://github.com/org/core",
				},
			},
		},
		{
			RepoID: "repo_worker",
			SourceSnapshot: repository.SourceSnapshot{
				Identity: repository.Identity{
					Provider:     "github",
					InstanceURL:  "https://github.com",
					Path:         "org/worker",
					CanonicalURL: "https://github.com/org/worker",
				},
			},
		},
	}

	assertSnapshotState := func(want string) {
		t.Helper()
		if got := snapshotStatesForTest(s, context.Background())[todoID].State; got != want {
			t.Fatalf("task snapshot state = %q, want %q", got, want)
		}
	}
	setTodosV2Enabled(t, s, false)
	assertSnapshotState("还没开始") // i18n-ignore: task snapshot label

	r := httptest.NewRequest("GET", "/api/v1/todos", nil)
	r.Header.Set(RoleHeader, "full")
	rec := httptest.NewRecorder()
	s.ServeHTTP(rec, r)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/v1/todos: %d %s", rec.Code, rec.Body.String())
	}
	var payload struct {
		Todos []struct {
			ID       string                  `json:"id"`
			RepoGate *assistantwire.RepoGate `json:"repo_gate"`
		} `json:"todos"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
		t.Fatal(err)
	}
	if len(payload.Todos) != 1 {
		t.Fatalf("got %d todos, want 1", len(payload.Todos))
	}
	want := &assistantwire.RepoGate{
		State: repoGateMissingPR, TargetCount: 2, ReadyCount: 0, ReferenceCount: 0, Reason: "missing_pr",
	}
	if !reflect.DeepEqual(payload.Todos[0].RepoGate, want) {
		t.Fatalf("repo_gate = %+v, want %+v", payload.Todos[0].RepoGate, want)
	}
	get := doTodoHTTP(s, http.MethodGet, "/api/v1/todos/"+todoID, "")
	if get.Code != http.StatusOK {
		t.Fatalf("GET to-do detail: %d %s", get.Code, get.Body)
	}
	var detail struct {
		Todo struct {
			RepoGate map[string]any            `json:"repo_gate"`
			View     assistantwire.TodoSummary `json:"view"`
			Wait     *assistantwire.TodoWait   `json:"wait"`
		} `json:"todo"`
	}
	if err := json.Unmarshal(get.Body.Bytes(), &detail); err != nil {
		t.Fatal(err)
	}
	if detail.Todo.RepoGate["state"] != string(repoGateMissingPR) || detail.Todo.RepoGate["target_count"] != float64(2) ||
		detail.Todo.RepoGate["blocking_repo"] != nil || detail.Todo.RepoGate["blocking_pr"] != nil ||
		detail.Todo.View.Section != assistantwire.TodoListSectionTodo || detail.Todo.Wait != nil {
		t.Fatalf("bound to-do without delivery should stay in Todo with a pending gate: %+v", detail.Todo)
	}
}
