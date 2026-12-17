// Package routeowner reads, from a request alone, the thing a hub route is about, so the hub can hand the request to
// the manager that owns that thing: the values in its path, and the computer an execution check names in its query
// or body.
//
//persona:layer library
package routeowner

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"strings"
)

// The execution checks that name a computer: the catalog in its query (?machine=), the verdict in its JSON body.
const (
	executionCatalog  = "GET /api/v1/execution/catalog"
	executionValidate = "POST /api/v1/execution/validate"
)

// executionBodyPeek is how much of a verdict's body is read for its machine. A body that is longer names none here;
// it is still forwarded whole.
const executionBodyPeek = 64 << 10

// NamesExecutionMachine reports whether the route pattern is an execution check that may name a computer.
func NamesExecutionMachine(pattern string) bool {
	return pattern == executionCatalog || pattern == executionValidate
}

// Wave 0 /tasks twins of the chat-thread routes act on the same {id} todo as their /todos originals, so the hub must
// resolve them to the manager that owns that id (byTodo) even though the pattern no longer contains "/todos/{id}"
// (#34278). The literals mirror assistantwire.RouteTaskThreadPut/Delete without importing the wire package.
const (
	todoThreadTaskPut    = "PUT /api/v1/tasks/{id}/thread"
	todoThreadTaskDelete = "DELETE /api/v1/tasks/{id}/thread"
)

// TodoOwnerRoute reports whether the route acts on one to-do by its {id} and the hub should forward it to the manager
// that owns that to-do. Every /todos/{id} route does; the Wave 0 /tasks thread twins do too.
func TodoOwnerRoute(pattern string) bool {
	return strings.Contains(pattern, "/todos/{id}") ||
		pattern == todoThreadTaskPut || pattern == todoThreadTaskDelete
}

// ExecutionMachine is the computer execution check r names: GET's ?machine=, otherwise the "machine" field of its JSON
// body; "" for none. The body bytes it reads are put back in front of the rest, so the body forwarded is the one sent.
func ExecutionMachine(r *http.Request) string {
	if r.Method == http.MethodGet {
		return r.URL.Query().Get("machine")
	}
	if r.Body == nil || r.Body == http.NoBody {
		return ""
	}
	head, err := io.ReadAll(io.LimitReader(r.Body, executionBodyPeek+1))
	r.Body = struct {
		io.Reader
		io.Closer
	}{io.MultiReader(bytes.NewReader(head), r.Body), r.Body}
	var in struct {
		Machine string `json:"machine"`
	}
	if err != nil || len(head) > executionBodyPeek || json.Unmarshal(head, &in) != nil {
		return ""
	}
	return in.Machine
}

// PathValues are the path of a ServeMux pattern (its method left out) and the path values the mux sets for r on
// it, read before the mux serves r. Literal segments are taken as they are, {name} is one segment unescaped,
// {name...} the rest.
func PathValues(pattern string, r *http.Request) (string, map[string]string) {
	if i := strings.IndexByte(pattern, ' '); i >= 0 {
		pattern = pattern[i+1:]
	}
	values := map[string]string{}
	if !strings.HasPrefix(pattern, "/") {
		return pattern, values
	}
	pats := strings.Split(strings.TrimPrefix(pattern, "/"), "/")
	segs := strings.Split(strings.TrimPrefix(r.URL.EscapedPath(), "/"), "/")
	for i, p := range pats {
		name, ok := strings.CutPrefix(p, "{")
		if !ok || !strings.HasSuffix(name, "}") || i >= len(segs) {
			continue
		}
		name = strings.TrimSuffix(name, "}")
		if rest, wild := strings.CutSuffix(name, "..."); wild {
			if v, err := url.PathUnescape(strings.Join(segs[i:], "/")); err == nil {
				values[rest] = v
			}
			break
		}
		if v, err := url.PathUnescape(segs[i]); err == nil && name != "$" {
			values[name] = v
		}
	}
	return pattern, values
}
