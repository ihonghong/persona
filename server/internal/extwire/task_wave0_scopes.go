package extwire

// Wave 0 / PR S1 (#34278): mirror the to-do routes' extension scopes onto their equivalent /api/v1/tasks twins. The
// remaining eleven twins stay unregistered here, which means full credentials only, exactly as their /todos originals
// are (the route_scopes.txt golden records "-" for them). The frozen RouteScopes literal in scopes.go takes no new
// key; this init adds the decisions from its own domain file.

func init() {
	addRouteScopes(map[string]string{
		"POST /api/v1/tasks/from-source":                    ScopeTodosWrite,
		"PUT /api/v1/tasks/{id}/spaces/{mid}/{space...}":    ScopeTodosWrite,
		"DELETE /api/v1/tasks/{id}/spaces/{mid}/{space...}": ScopeTodosWrite,
	})
}
