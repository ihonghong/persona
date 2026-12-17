package assistantwire

// Wave 0 compatibility aliases for issue #34278 (PR S3). Nine task-workspace routes that historically lived only
// under /api/v1/todos/... are also served at their module-prefix paths under TaskWorkspacePath. The assistant root
// keeps owning the handlers (they depend on Service state) and registers each handler at both the legacy and the
// module pattern; these constants are the single source of the module patterns for that registration and for the
// hub's relayed route table (Routes).
//
// They are full-credentials only: no extwire.RouteScopes entry is added, exactly like the rest of the task-workspace
// module prefix, so an extension token receives 403 (see hub/task_workspace_routes_test.go). Wildcard segment names
// stay identical to the legacy routes ({id}, {repo_id}, {operation_id}) so the shared handlers keep reading
// r.PathValue unchanged.
//
// In Wave 0 the module aliases share the legacy routes' lifecycle (the assistant Service serves them directly), but
// they are gated like the module's own routes: the Wave 0 alias gate reads the request's captured module kernel via
// modruntime.KernelFromContext and answers 404 when task-workspace is switched off or trimmed from the build. A later
// wave moves the handlers into the task-workspace module and clients negotiate the module capability before switching.

const (
	TaskWorkspaceWave0Places = "GET " + TaskWorkspacePath + "/places"

	TaskWorkspaceWave0TaskRepositoriesGet    = "GET " + TaskWorkspacePath + "/tasks/{id}/repositories"
	TaskWorkspaceWave0TaskRepositoriesPut    = "PUT " + TaskWorkspacePath + "/tasks/{id}/repositories"
	TaskWorkspaceWave0TaskRepositoryLinksPut = "PUT " + TaskWorkspacePath + "/tasks/{id}/repositories/{repo_id}/links"

	TaskWorkspaceWave0WorkspaceRulesGet = "GET " + TaskWorkspacePath + "/tasks/{id}/workspace-rules"
	TaskWorkspaceWave0WorkspaceRulesPut = "PUT " + TaskWorkspacePath + "/tasks/{id}/workspace-rules"

	TaskWorkspaceWave0NamingPlanGet     = "GET " + TaskWorkspacePath + "/tasks/{id}/workspace-naming/plans/{operation_id}"
	TaskWorkspaceWave0NamingPlansPost   = "POST " + TaskWorkspacePath + "/tasks/{id}/workspace-naming/plans"
	TaskWorkspaceWave0NamingPreviewPost = "POST " + TaskWorkspacePath + "/tasks/{id}/workspace-naming/preview"
)

// TaskWorkspaceWave0Routes is the nine module-prefix alias patterns above, in the order they are appended to
// Routes. It lets guards and tests tell the Wave 0 core-served aliases apart from the routes the task-workspace
// module itself registers (which are gated by the module switch). Remove this group's special cases once the
// handlers move into the module in a later wave (#34278).
var TaskWorkspaceWave0Routes = []string{
	TaskWorkspaceWave0Places,
	TaskWorkspaceWave0TaskRepositoriesGet,
	TaskWorkspaceWave0TaskRepositoriesPut,
	TaskWorkspaceWave0TaskRepositoryLinksPut,
	TaskWorkspaceWave0WorkspaceRulesGet,
	TaskWorkspaceWave0WorkspaceRulesPut,
	TaskWorkspaceWave0NamingPlanGet,
	TaskWorkspaceWave0NamingPlansPost,
	TaskWorkspaceWave0NamingPreviewPost,
}

func init() {
	Routes = append(Routes, TaskWorkspaceWave0Routes...)
}

// Wave0WorkspaceTwin maps each legacy /api/v1/todos pattern S3 dual-registers to its canonical task-workspace module
// path. The root registration sites look this up through the task/routes callback, so they stay equal-line
// replacements and add no assistant-root source lines (#34278).
var Wave0WorkspaceTwin = map[string]string{
	"GET /api/v1/todos/places":                                     TaskWorkspaceWave0Places,
	"GET /api/v1/todos/{id}/repositories":                          TaskWorkspaceWave0TaskRepositoriesGet,
	"PUT /api/v1/todos/{id}/repositories":                          TaskWorkspaceWave0TaskRepositoriesPut,
	"PUT /api/v1/todos/{id}/repositories/{repo_id}/links":          TaskWorkspaceWave0TaskRepositoryLinksPut,
	"GET /api/v1/todos/{id}/workspace-rules":                       TaskWorkspaceWave0WorkspaceRulesGet,
	"PUT /api/v1/todos/{id}/workspace-rules":                       TaskWorkspaceWave0WorkspaceRulesPut,
	"GET /api/v1/todos/{id}/workspace-naming/plans/{operation_id}": TaskWorkspaceWave0NamingPlanGet,
	"POST /api/v1/todos/{id}/workspace-naming/plans":               TaskWorkspaceWave0NamingPlansPost,
	"POST /api/v1/todos/{id}/workspace-naming/preview":             TaskWorkspaceWave0NamingPreviewPost,
}
