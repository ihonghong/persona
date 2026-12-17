package routes

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistant/repository"
	"github.com/nwverse/persona/server/internal/assistant/task/taskapp"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
)

// fakeHost is the write routes' Host in their tests: the platform's fake, which records the routes served, one task
// (task-1) the to-do book keeps unless missing says otherwise, whether the kernel is on, whether an extension may see
// the task, the errors the book answers with, and what the routes asked for, in order.
type fakeHost struct {
	*platformtest.FakeBase
	kernelOff   bool
	hidden      bool
	missing     bool
	loadErr     error
	editErr     error
	findErr     error
	scoped      []string // the to-dos ScopeTodo decided on, with whether the book keeps them
	asked       []string
	unavailable error
}

var errUnavailable = errors.New("todos service unavailable")

func newHost(t *testing.T) *fakeHost {
	return &fakeHost{FakeBase: platformtest.NewBase(t), unavailable: errUnavailable}
}

func (h *fakeHost) TasksKernelEnabled(context.Context) bool { return !h.kernelOff }

// ScopeTodo decides as the root's does for an extension's token: on the to-do the route names, with whether the book
// keeps it.
func (h *fakeHost) ScopeTodo(fn http.HandlerFunc, allowed func(http.ResponseWriter, *http.Request, string, bool) bool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get(assistantwire.RoleHeader) == "extension" {
			id := r.PathValue("id")
			kept := id == "task-1" && !h.missing
			h.scoped = append(h.scoped, fmt.Sprintf("%s kept=%t", id, kept))
			if !allowed(w, r, id, kept) {
				return
			}
		}
		fn(w, r)
	}
}

func (h *fakeHost) ExtensionSeesTask(_ context.Context, w http.ResponseWriter, id string) bool {
	h.asked = append(h.asked, "sees "+id)
	if h.hidden {
		w.WriteHeader(http.StatusTeapot) // the root writes its refusal; the routes only stop
		return false
	}
	return true
}

func (h *fakeHost) EnsureTodosLoaded(context.Context) error { return h.loadErr }

func (h *fakeHost) EditTask(_ context.Context, id string, e db.TodoEdit) (assistantwire.TaskWritten, error) {
	h.asked = append(h.asked, fmt.Sprintf("edit %s quiet=%t", id, e.Quiet != nil && *e.Quiet))
	if h.editErr != nil {
		return assistantwire.TaskWritten{}, h.editErr
	}
	return assistantwire.TaskWritten{ID: assistantwire.TaskID(id), Title: "Fix the login crash", Quiet: *e.Quiet}, nil
}

func (h *fakeHost) TaskFound(_ context.Context, id string) (bool, error) {
	if h.findErr != nil {
		return false, h.findErr
	}
	return id == "task-1" && !h.missing, nil
}

func (h *fakeHost) TodosUnavailable() error { return h.unavailable }

func (h *fakeHost) WriteRepositoriesError(w http.ResponseWriter, err error) {
	h.asked = append(h.asked, "repositories "+err.Error())
	w.WriteHeader(http.StatusFailedDependency)
}

// serve runs the route served at pattern on a request to path, with the role header when role is not empty.
func serve(t *testing.T, h *fakeHost, pattern, path, role, body string) *httptest.ResponseRecorder {
	t.Helper()
	fn := h.Route(pattern)
	if fn == nil {
		t.Fatalf("no route %q among %v", pattern, h.Patterns())
	}
	mux := http.NewServeMux()
	mux.HandleFunc(pattern, fn)
	method, _, _ := strings.Cut(pattern, " ")
	r := httptest.NewRequest(method, path, strings.NewReader(body))
	if role != "" {
		r.Header.Set(assistantwire.RoleHeader, role)
	}
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, r)
	return w
}

// codeOf is the machine-readable code of an error reply.
func codeOf(t *testing.T, w *httptest.ResponseRecorder) string {
	t.Helper()
	var body map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
		t.Fatalf("reply %d is no JSON: %q", w.Code, w.Body)
	}
	code, _ := body["code"].(string)
	return code
}

func TestHandleTodoAndTaskServesBothEntriesAndScopesOnlyTheTaskItem(t *testing.T) {
	h := newHost(t)
	c := New(h, assistantwire.AssistantID)
	ran := 0
	fn := func(w http.ResponseWriter, r *http.Request) { ran++ }
	const (
		todo = "PUT /api/v1/todos/{id}/quiet"
		task = assistantwire.RouteTaskQuiet
		list = "GET /api/v1/tasks/sample"
	)
	c.HandleTodoAndTask(todo, task, fn)
	c.HandleTask(list, fn)
	if got := h.Patterns(); !slices.Equal(got, []string{todo, task, list}) {
		t.Fatalf("served %v", got)
	}

	// The to-do's entry is served as given: an extension reaches it without the task's scope.
	if w := serve(t, h, todo, "/api/v1/todos/task-9/quiet", "extension", ""); w.Code != http.StatusOK || ran != 1 {
		t.Fatalf("to-do entry: %d, ran %d", w.Code, ran)
	}
	// A task's own route: a task the book does not keep answers 404 task_not_found before the route runs.
	if w := serve(t, h, task, "/api/v1/tasks/task-9/quiet", "extension", ""); w.Code != http.StatusNotFound ||
		codeOf(t, w) != assistantwire.CodeTaskNotFound || ran != 1 {
		t.Fatalf("missing task: %d %s, ran %d", w.Code, w.Body, ran)
	}
	// One the extension may not see stops with the root's refusal.
	h.hidden = true
	if w := serve(t, h, task, "/api/v1/tasks/task-1/quiet", "extension", ""); w.Code != http.StatusTeapot || ran != 1 {
		t.Fatalf("hidden task: %d, ran %d", w.Code, ran)
	}
	h.hidden = false
	if w := serve(t, h, task, "/api/v1/tasks/task-1/quiet", "extension", ""); w.Code != http.StatusOK || ran != 2 {
		t.Fatalf("shown task: %d, ran %d", w.Code, ran)
	}
	if want := []string{"task-9 kept=false", "task-1 kept=true", "task-1 kept=true"}; !slices.Equal(h.scoped, want) {
		t.Fatalf("scoped %v, want %v", h.scoped, want)
	}
	if want := []string{"sees task-1", "sees task-1"}; !slices.Equal(h.asked, want) {
		t.Fatalf("asked %v, want %v", h.asked, want)
	}

	// A task route that names no task is not scoped.
	if w := serve(t, h, list, "/api/v1/tasks/sample", "extension", ""); w.Code != http.StatusOK || ran != 3 || len(h.scoped) != 3 {
		t.Fatalf("list route: %d, ran %d, scoped %v", w.Code, ran, h.scoped)
	}

	// With the kernel off, every task route answers 409 and the to-do's entry still runs.
	h.kernelOff = true
	for pattern, path := range map[string]string{task: "/api/v1/tasks/task-1/quiet", list: "/api/v1/tasks/sample"} {
		if w := serve(t, h, pattern, path, "", ""); w.Code != http.StatusConflict ||
			codeOf(t, w) != assistantwire.CodeTaskContractsUnavailable {
			t.Fatalf("%s with the kernel off: %d %s", pattern, w.Code, w.Body)
		}
	}
	if w := serve(t, h, todo, "/api/v1/todos/task-1/quiet", "", ""); w.Code != http.StatusOK || ran != 4 {
		t.Fatalf("to-do entry with the kernel off: %d, ran %d", w.Code, ran)
	}
}

func TestPutTaskQuiet(t *testing.T) {
	for _, tc := range []struct {
		name      string
		role      string
		body      string
		loadErr   error
		editErr   error
		wantCode  int
		wantError string // the reply's code, or its text when it has none
		wantEdit  bool
	}{
		{name: "an answer-only device may not", role: "watch", body: `{"quiet":true}`, wantCode: http.StatusForbidden},
		{name: "a body that is no JSON", body: `{`, wantCode: http.StatusBadRequest},
		{name: "no quiet", body: `{}`, wantCode: http.StatusBadRequest, wantError: "quiet is required"},
		{name: "the book cannot load", body: `{"quiet":true}`, loadErr: errors.New("db down"),
			wantCode: http.StatusServiceUnavailable, wantError: errUnavailable.Error()},
		{name: "no such task", body: `{"quiet":true}`, editErr: fmt.Errorf("edit: %w", db.ErrTodoNotFound),
			wantCode: http.StatusNotFound, wantError: assistantwire.CodeTaskNotFound, wantEdit: true},
		{name: "a completed task", body: `{"quiet":true}`, editErr: db.ErrTodoCompleted,
			wantCode: http.StatusConflict, wantEdit: true},
		{name: "another failure", body: `{"quiet":true}`, editErr: errors.New("boom"),
			wantCode: http.StatusInternalServerError, wantError: "boom", wantEdit: true},
		{name: "set", body: `{"quiet":true}`, wantCode: http.StatusOK, wantEdit: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHost(t)
			h.loadErr, h.editErr = tc.loadErr, tc.editErr
			New(h, assistantwire.AssistantID).HandleTask(assistantwire.RouteTaskQuiet, New(h, assistantwire.AssistantID).PutTaskQuiet)
			w := serve(t, h, assistantwire.RouteTaskQuiet, "/api/v1/tasks/task-1/quiet", tc.role, tc.body)
			if w.Code != tc.wantCode {
				t.Fatalf("status %d %s, want %d", w.Code, w.Body, tc.wantCode)
			}
			if edited := slices.Contains(h.asked, "edit task-1 quiet=true"); edited != tc.wantEdit {
				t.Fatalf("asked %v; edit wanted: %t", h.asked, tc.wantEdit)
			}
			if tc.wantCode == http.StatusOK {
				var reply assistantwire.TaskWriteReply
				if err := json.Unmarshal(w.Body.Bytes(), &reply); err != nil || reply.Task.ID != "task-1" || !reply.Task.Quiet {
					t.Fatalf("reply %s (%v)", w.Body, err)
				}
				return
			}
			if tc.wantError != "" && codeOf(t, w) != tc.wantError && !strings.Contains(w.Body.String(), tc.wantError) {
				t.Fatalf("reply %s, want %q", w.Body, tc.wantError)
			}
		})
	}
}

func TestOwnerTaskID(t *testing.T) {
	for _, tc := range []struct {
		name     string
		role     string
		id       string
		findErr  error
		wantCode int // 0: the owner may go on
	}{
		{name: "an answer-only device may not", role: "watch", id: "task-1", wantCode: http.StatusForbidden},
		{name: "the book cannot load", id: "task-1", findErr: errors.New("db down"), wantCode: http.StatusServiceUnavailable},
		{name: "no such task", id: "task-9", wantCode: http.StatusNotFound},
		{name: "the owner's task", id: "task-1"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHost(t)
			h.findErr = tc.findErr
			c := New(h, assistantwire.AssistantID)
			var got string
			var ok bool
			h.Handle("GET /api/v1/tasks/{id}/links", func(w http.ResponseWriter, r *http.Request) { got, ok = c.OwnerTaskID(w, r) })
			w := serve(t, h, "GET /api/v1/tasks/{id}/links", "/api/v1/tasks/"+tc.id+"/links", tc.role, "")
			if tc.wantCode == 0 {
				if !ok || got != tc.id || w.Body.Len() != 0 {
					t.Fatalf("owner check: %q %t, reply %d %s", got, ok, w.Code, w.Body)
				}
				return
			}
			if ok || got != "" || w.Code != tc.wantCode {
				t.Fatalf("owner check: %q %t, reply %d %s, want %d", got, ok, w.Code, w.Body, tc.wantCode)
			}
			if tc.wantCode == http.StatusNotFound && codeOf(t, w) != assistantwire.CodeTaskNotFound {
				t.Fatalf("missing task: %s", w.Body)
			}
			if tc.wantCode == http.StatusServiceUnavailable && !strings.Contains(w.Body.String(), errUnavailable.Error()) {
				t.Fatalf("unavailable book: %s", w.Body)
			}
		})
	}
}

func TestWriteTaskItemNotFoundSpeaksTheRoutesWords(t *testing.T) {
	h := newHost(t)
	for _, tc := range []struct {
		pattern, path, wantCode string
	}{
		{assistantwire.RouteTaskQuiet, "/api/v1/tasks/task-9/quiet", assistantwire.CodeTaskNotFound},
		{"PUT /api/v1/todos/{id}/quiet", "/api/v1/todos/task-9/quiet", "not_found"},
	} {
		h.Handle(tc.pattern, WriteTaskItemNotFound)
		w := serve(t, h, tc.pattern, tc.path, "", "")
		if w.Code != http.StatusNotFound || codeOf(t, w) != tc.wantCode {
			t.Fatalf("%s: %d %s", tc.pattern, w.Code, w.Body)
		}
		if tc.wantCode == "not_found" && !strings.Contains(w.Body.String(), "todo not found") {
			t.Fatalf("%s: %s", tc.pattern, w.Body)
		}
	}
}

func TestWriteLinkError(t *testing.T) {
	for _, tc := range []struct {
		name     string
		err      error
		wantCode int
		wantText string // the reply's code, or a word of its text
	}{
		{"a bad input", taskapp.InvalidLink(errors.New("url is required")), http.StatusBadRequest, "url is required"},
		{"a managed link", fmt.Errorf("save: %w", taskapp.ErrLinkManaged), http.StatusConflict, "task_link_managed"},
		{"the book unavailable", fmt.Errorf("list: %w", errUnavailable), http.StatusServiceUnavailable, errUnavailable.Error()},
		{"the inbox unavailable", taskapp.ErrInboxUnavailable, http.StatusServiceUnavailable, errUnavailable.Error()},
		{"no such task", db.ErrTodoNotFound, http.StatusNotFound, assistantwire.CodeTaskNotFound},
		{"no such link", pgx.ErrNoRows, http.StatusNotFound, "task_link_not_found"},
		{"a repository's problem", repository.Problem("unknown_repository"), http.StatusFailedDependency, ""},
		{"a link the task has", &pgconn.PgError{Code: "23505"}, http.StatusConflict, "task_link_exists"},
		{"a task gone meanwhile", &pgconn.PgError{Code: "23503"}, http.StatusNotFound, assistantwire.CodeTaskNotFound},
		{"anything else", errors.New("boom"), http.StatusInternalServerError, "boom"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHost(t)
			w := httptest.NewRecorder()
			New(h, assistantwire.AssistantID).WriteLinkError(w, tc.err)
			if w.Code != tc.wantCode {
				t.Fatalf("status %d %s, want %d", w.Code, w.Body, tc.wantCode)
			}
			if tc.wantCode == http.StatusFailedDependency {
				if want := []string{"repositories " + tc.err.Error()}; !slices.Equal(h.asked, want) {
					t.Fatalf("asked %v, want %v", h.asked, want)
				}
				return
			}
			if len(h.asked) != 0 {
				t.Fatalf("asked %v", h.asked)
			}
			if codeOf(t, w) != tc.wantText && !strings.Contains(w.Body.String(), tc.wantText) {
				t.Fatalf("reply %s, want %q", w.Body, tc.wantText)
			}
		})
	}
}

func TestCapabilitiesAreTheCoreTaskContracts(t *testing.T) {
	want := []string{assistantwire.CapabilityTaskContracts, assistantwire.CapabilityTaskReadRoutes,
		assistantwire.CapabilityTaskWriteRoutes, assistantwire.CapabilityTaskInbox, assistantwire.CapabilityTaskSearch}
	if got := Capabilities(); !slices.Equal(got, want) {
		t.Fatalf("capabilities %v, want %v", got, want)
	}
}

func TestTaskItemRequest(t *testing.T) {
	for pattern, want := range map[string]bool{
		assistantwire.RouteTaskQuiet:   true,
		assistantwire.RouteTaskList:    false,
		"PUT /api/v1/todos/{id}/quiet": false,
	} {
		if got := TaskItemRequest(&http.Request{Pattern: pattern}); got != want {
			t.Fatalf("%s: %t, want %t", pattern, got, want)
		}
	}
}
