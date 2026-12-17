package routes

import (
	"context"
	"net/http"

	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
)

// Host is what the write routes take from the rest of the assistant: the platform's base and its routes, and what
// they ask of the to-do book, each the root Service's member it names, narrowed to the values the routes read
// (docs/server/architecture.md "The assistant root package"). The root's taskroutes_wire.go implements it.
type Host interface {
	platform.Base
	platform.Routes

	// TasksKernelEnabled is the manager's Task Kernel setting (Service.tasksKernelEnabled).
	TasksKernelEnabled(ctx context.Context) bool
	// ScopeTodo is fn as an extension's token reaches one to-do: allowed decides on the to-do the route names, with
	// whether the book keeps it, once the book is loaded (Service.todoScopedWith).
	ScopeTodo(fn http.HandlerFunc, allowed func(http.ResponseWriter, *http.Request, string, bool) bool) http.HandlerFunc
	// ExtensionSeesTask says whether an extension may see task id, and writes its refusal when it may not: 404 as for
	// a task that does not exist, 503 when the store cannot tell, and 503 todo_not_told_yet while it cannot be told.
	ExtensionSeesTask(ctx context.Context, w http.ResponseWriter, id string) bool
	// EnsureTodosLoaded loads the to-do book if it is not yet (Service.ensureTodosLoaded).
	EnsureTodosLoaded(ctx context.Context) error
	// EditTask applies e to task id (Service.editTodo) and answers the task as written.
	EditTask(ctx context.Context, id string, e db.TodoEdit) (assistantwire.TaskWritten, error)
	// TaskFound says whether task id is in the to-do book, once the book is loaded (Service.todo).
	TaskFound(ctx context.Context, id string) (bool, error)
	// TodosUnavailable is the root's error for a to-do book that could not be loaded (errTodosUnavailable): the routes
	// answer 503 with it, and an error that wraps it is that.
	TodosUnavailable() error
	// WriteRepositoriesError answers a task's repositories error (taskRepositoriesError).
	WriteRepositoriesError(w http.ResponseWriter, err error)
}

// Component is the Core Task's write routes on a Host. It holds no state of its own: the tasks are the to-do book's,
// read and written through the Host at each call. managerID is this Service's own manager identity (the default
// assistant id for the default manager), used by the Wave 0 module-alias target gate.
type Component struct {
	host      Host
	managerID string
}

// New is the write routes on h for the Service whose manager id is managerID. An empty id is the built-in default
// manager, matching Service.managerIdentity's fallback to the assistant id.
func New(h Host, managerID string) *Component {
	if managerID == "" {
		managerID = assistantwire.AssistantID
	}
	return &Component{host: h, managerID: managerID}
}
