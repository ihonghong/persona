package extwire

// ScopeTasksPlan grants an extension permission to submit idempotent, fail-closed task-plan proposals on existing
// eligible to-dos (always opening an unstarted plan for owner approval) and read back plans it proposed. Granted by
// name only.
const ScopeTasksPlan = "tasks.plan"

func init() {
	addRouteScopes(map[string]string{
		"POST /api/v1/todos/{id}/plans":          ScopeTasksPlan,
		"GET /api/v1/todos/{id}/plans/{plan_id}": ScopeTasksPlan,
		// Wave 0 S2 /tasks twins share the same tasks.plan grant.
		"POST /api/v1/tasks/{id}/plans":          ScopeTasksPlan,
		"GET /api/v1/tasks/{id}/plans/{plan_id}": ScopeTasksPlan,
	})
}
