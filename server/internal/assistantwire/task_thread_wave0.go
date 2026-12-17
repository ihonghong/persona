package assistantwire

// Wave 0 PR C (#34278) adds the /api/v1/tasks/{id}/thread twins of the two chat-thread routes that previously
// existed only under /api/v1/todos/{id}/thread. Both twins are served by the same handler as their legacy routes; the
// old /todos paths keep their exact registration and behaviour.
//
// The task patterns join the plain relayed Routes roster from this file's init (the frozen bus.go Routes literal is
// not edited), matching the class of the legacy thread rows: they are owner-routed to the manager that owns the todo
// (the hub's byTodo) and are not TaskWriteRoutes, so they carry no tasks_write_routes_v1 capability gate.

const (
	// RouteTaskThreadPut binds a task to a chat thread.
	RouteTaskThreadPut = "PUT /api/v1/tasks/{id}/thread"
	// RouteTaskThreadDelete unbinds a task's chat thread.
	RouteTaskThreadDelete = "DELETE /api/v1/tasks/{id}/thread"

	// RouteTodoThreadPut and RouteTodoThreadDelete are the legacy /todos patterns the twins replace at the edge.
	RouteTodoThreadPut    = "PUT /api/v1/todos/{id}/thread"
	RouteTodoThreadDelete = "DELETE /api/v1/todos/{id}/thread"
)

// Wave0ThreadTaskTwin maps each legacy thread pattern to its /tasks twin for the root registration site that keeps
// its s.handle call line-neutral.
var Wave0ThreadTaskTwin = map[string]string{
	RouteTodoThreadPut:    RouteTaskThreadPut,
	RouteTodoThreadDelete: RouteTaskThreadDelete,
}

func init() {
	Routes = appendRoutesUnique(Routes, RouteTaskThreadPut, RouteTaskThreadDelete)
}
