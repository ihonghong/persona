package assistantwire

// Wave 0 PR S2 (#34278) adds the /api/v1/tasks twins of the execution, supervision, workspace and artifact routes
// that previously existed only under /api/v1/todos. Each twin is served by the same handler as its legacy route; the
// old /todos paths keep their exact registration and behaviour.
//
// The patterns are listed here once and appended to the relayed Routes table from this file's init (the frozen
// bus.go Routes literal is not edited). Wave0S2TaskTwin maps each legacy pattern to its twin for the registration
// points that build patterns in a loop or pass a narrow handle callback (managedworkspace, reconcile).

const (
	// backend-workspace (6): the activity-isolated workspace lifecycle stays Core even when the task-workspace
	// module is switched off.
	RouteTaskBackendWorkspace          = "GET /api/v1/tasks/{id}/backend-workspace"
	RouteTaskBackendWorkspaceOperation = "GET /api/v1/tasks/{id}/backend-workspace/operations/{operation_id}"
	RouteTaskBackendWorkspacePrepare   = "POST /api/v1/tasks/{id}/backend-workspace/prepare"
	RouteTaskBackendWorkspaceStart     = "POST /api/v1/tasks/{id}/backend-workspace/start"
	RouteTaskBackendWorkspaceCancel    = "POST /api/v1/tasks/{id}/backend-workspace/cancel"
	RouteTaskBackendWorkspaceCleanup   = "POST /api/v1/tasks/{id}/backend-workspace/cleanup"

	// condition (3): the stored prerequisite condition and its evaluation.
	RouteTaskConditionRead     = "GET /api/v1/tasks/{id}/condition"
	RouteTaskConditionWrite    = "PUT /api/v1/tasks/{id}/condition"
	RouteTaskConditionEvaluate = "POST /api/v1/tasks/{id}/condition/evaluate"

	// role pipeline (6): the multi-role stage pipeline and its actions.
	RouteTaskRolePipeline         = "GET /api/v1/tasks/{id}/pipeline"
	RouteTaskRolePipelineStart    = "POST /api/v1/tasks/{id}/pipeline"
	RouteTaskRolePipelineCancel   = "POST /api/v1/tasks/{id}/pipeline/cancel"
	RouteTaskRolePipelineDispatch = "POST /api/v1/tasks/{id}/pipeline/dispatch"
	RouteTaskRolePipelineHotSwap  = "POST /api/v1/tasks/{id}/pipeline/hot-swap"
	RouteTaskRolePipelineReceipt  = "POST /api/v1/tasks/{id}/pipeline/receipt"

	// task plans (2): extension-proposable plans; mirrored under the tasks.plan extension scope.
	RouteTaskPlans = "POST /api/v1/tasks/{id}/plans"
	RouteTaskPlan  = "GET /api/v1/tasks/{id}/plans/{plan_id}"

	// reports (1): the card report artifact.
	RouteTaskReport = "GET /api/v1/tasks/{id}/reports/{report}"
)

// Wave0S2TaskRoutes are the eighteen twin patterns this batch registers and relays.
var Wave0S2TaskRoutes = []string{
	RouteTaskBackendWorkspace,
	RouteTaskBackendWorkspaceOperation,
	RouteTaskBackendWorkspacePrepare,
	RouteTaskBackendWorkspaceStart,
	RouteTaskBackendWorkspaceCancel,
	RouteTaskBackendWorkspaceCleanup,
	RouteTaskConditionRead,
	RouteTaskConditionWrite,
	RouteTaskConditionEvaluate,
	RouteTaskRolePipeline,
	RouteTaskRolePipelineStart,
	RouteTaskRolePipelineCancel,
	RouteTaskRolePipelineDispatch,
	RouteTaskRolePipelineHotSwap,
	RouteTaskRolePipelineReceipt,
	RouteTaskPlans,
	RouteTaskPlan,
	RouteTaskReport,
}

// Wave0S2TaskWriteRoutes are the commands and their companion record reads of the batch, coordinated by one
// Manager, so the hub relays them through taskWriteRelay and applies the tasks_write_routes_v1 capability gate, as
// it does for the rest of the Task item family.
var Wave0S2TaskWriteRoutes = []string{
	RouteTaskBackendWorkspace,
	RouteTaskBackendWorkspaceOperation,
	RouteTaskBackendWorkspacePrepare,
	RouteTaskBackendWorkspaceStart,
	RouteTaskBackendWorkspaceCancel,
	RouteTaskBackendWorkspaceCleanup,
	RouteTaskConditionRead,
	RouteTaskConditionWrite,
	RouteTaskConditionEvaluate,
	RouteTaskRolePipeline,
	RouteTaskRolePipelineStart,
	RouteTaskRolePipelineCancel,
	RouteTaskRolePipelineDispatch,
	RouteTaskRolePipelineHotSwap,
	RouteTaskRolePipelineReceipt,
	RouteTaskPlans,
	RouteTaskPlan,
	// RouteTaskReport stays a plain relayed artifact read, like the Task image/timeline reads.
}

// Wave0S2TaskTwin maps each legacy pattern that the Wave 0 S2 dual registrar handles (the managedworkspace component's
// start and its RegisterRoutes callback, and reconcile.RegisterRoutes) to its /tasks twin. The loop-built
// cancel/cleanup patterns arrive concatenated, so one map covers them.
var Wave0S2TaskTwin = map[string]string{
	"GET /api/v1/todos/{id}/backend-workspace":                           RouteTaskBackendWorkspace,
	"GET /api/v1/todos/{id}/backend-workspace/operations/{operation_id}": RouteTaskBackendWorkspaceOperation,
	RouteBackendWorkspacePrepare:                                         RouteTaskBackendWorkspacePrepare,
	"POST /api/v1/todos/{id}/backend-workspace/start":                    RouteTaskBackendWorkspaceStart,
	"POST /api/v1/todos/{id}/backend-workspace/cancel":                   RouteTaskBackendWorkspaceCancel,
	"POST /api/v1/todos/{id}/backend-workspace/cleanup":                  RouteTaskBackendWorkspaceCleanup,

	RouteTodoConditionRead:     RouteTaskConditionRead,
	RouteTodoConditionWrite:    RouteTaskConditionWrite,
	RouteTodoConditionEvaluate: RouteTaskConditionEvaluate,
}

func init() {
	// The roster init in task_writes.go also appends TaskWriteRoutes to Routes; the deduping append keeps every
	// pattern registered exactly once regardless of init order.
	Routes = appendRoutesUnique(Routes, Wave0S2TaskRoutes...)
	TaskWriteRoutes = appendRoutesUnique(TaskWriteRoutes, Wave0S2TaskWriteRoutes...)
}
