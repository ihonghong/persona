package assistantwire

// Wave 0 / PR S1 (#34278): the Core execution, supervision and product-surface routes that used to exist only under
// /api/v1/todos now also have an equivalent /api/v1/tasks twin. Each twin is registered by the same handler as its
// to-do counterpart (see the assistant root's handleTodoAndTask call sites); the old /todos patterns keep serving
// unchanged. These constants live in their own file so the frozen Routes literal in bus.go takes no new name; init
// adds the twins to the central relay table, exactly as task_reads.go and todo_journey.go do for their routes.

const (
	RouteTaskAcceptVerifications = "POST /api/v1/tasks/accept-verifications"
	RouteTaskFromSource          = "POST /api/v1/tasks/from-source"
	RouteTaskDeliverables        = "GET /api/v1/tasks/{id}/deliverables"
	RouteTaskEvidenceRefresh     = "POST /api/v1/tasks/{id}/evidence/refresh"
	RouteTaskSendResult          = "POST /api/v1/tasks/{id}/send-result"
	RouteTaskWatchCheck          = "POST /api/v1/tasks/{id}/watch/check"
	RouteTaskWatchStop           = "POST /api/v1/tasks/{id}/watch/stop"
	RouteTaskPutSpace            = "PUT /api/v1/tasks/{id}/spaces/{mid}/{space...}"
	RouteTaskDeleteSpace         = "DELETE /api/v1/tasks/{id}/spaces/{mid}/{space...}"
	RouteTaskVisual              = "PUT /api/v1/tasks/{id}/visual"
	RouteTaskTerminalCleanup     = "DELETE /api/v1/tasks/{id}/terminal-cleanup"
	RouteTaskJourney             = "GET /api/v1/tasks/{id}/journey"
	RouteTaskReconcileConfirm    = "POST /api/v1/tasks/{id}/reconcile/confirm"
	RouteTaskReconcileDismiss    = "POST /api/v1/tasks/{id}/reconcile/dismiss"
)

// TaskWave0Routes are the fourteen Wave 0 S1 twins, in the order the issue lists them.
var TaskWave0Routes = []string{
	RouteTaskAcceptVerifications,
	RouteTaskFromSource,
	RouteTaskDeliverables,
	RouteTaskEvidenceRefresh,
	RouteTaskSendResult,
	RouteTaskWatchCheck,
	RouteTaskWatchStop,
	RouteTaskPutSpace,
	RouteTaskDeleteSpace,
	RouteTaskVisual,
	RouteTaskTerminalCleanup,
	RouteTaskJourney,
	RouteTaskReconcileConfirm,
	RouteTaskReconcileDismiss,
}

func init() {
	Routes = append(Routes, TaskWave0Routes...)
	// The twins are Core Task commands and their companion record reads, so the hub relays them through the same
	// task-selector path as the rest of TaskWriteRoutes. task_writes.go's init flushes that roster into Routes; its
	// append skips entries this init already added, so each twin stays in the relay table exactly once.
	TaskWriteRoutes = append(TaskWriteRoutes, TaskWave0Routes...)
}

// Wave0S1TaskTwin maps each legacy /api/v1/todos pattern this batch dual-registers to its /api/v1/tasks twin.
// Registration points that build patterns in a loop or take a narrow handle callback look this up by the exact
// runtime pattern, so the root package can register both entries with an equal-line replacement and no new import.
var Wave0S1TaskTwin = map[string]string{
	"POST /api/v1/todos/accept-verifications":           RouteTaskAcceptVerifications,
	"POST /api/v1/todos/from-source":                    RouteTaskFromSource,
	"GET /api/v1/todos/{id}/deliverables":               RouteTaskDeliverables,
	"POST /api/v1/todos/{id}/evidence/refresh":          RouteTaskEvidenceRefresh,
	"POST /api/v1/todos/{id}/send-result":               RouteTaskSendResult,
	"POST /api/v1/todos/{id}/watch/check":               RouteTaskWatchCheck,
	"POST /api/v1/todos/{id}/watch/stop":                RouteTaskWatchStop,
	"PUT /api/v1/todos/{id}/spaces/{mid}/{space...}":    RouteTaskPutSpace,
	"DELETE /api/v1/todos/{id}/spaces/{mid}/{space...}": RouteTaskDeleteSpace,
	"PUT /api/v1/todos/{id}/visual":                     RouteTaskVisual,
	"DELETE /api/v1/todos/{id}/terminal-cleanup":        RouteTaskTerminalCleanup,
	"GET /api/v1/todos/{id}/journey":                    RouteTaskJourney,
	"POST /api/v1/todos/{id}/reconcile/confirm":         RouteTaskReconcileConfirm,
	"POST /api/v1/todos/{id}/reconcile/dismiss":         RouteTaskReconcileDismiss,
}
