package taskworkspace

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/modapi"
)

func TestTaskWorkspaceETag(t *testing.T) {
	h := &testHost{mux: http.NewServeMux()}
	if err := (Module{}).Register(h); err != nil {
		t.Fatal(err)
	}
	board := &modapi.WorkspaceBoard{}
	h.todos.board = func(modapi.WorkspaceBoardQuery) (*modapi.WorkspaceBoard, error) {
		return board, nil
	}
	page := modapi.WorkspaceHistoryPage{
		Items:      []modapi.WorkspaceHistoryItem{{ID: "todo_delivery", UpdatedAt: time.Unix(123, 0).UTC()}},
		TotalCount: 1,
	}
	more := false
	h.todos.history = func(modapi.WorkspaceHistoryQuery) (modapi.WorkspaceHistoryPage, bool, error) {
		return page, more, nil
	}
	for _, tc := range []struct {
		path   string
		value  any
		change func()
	}{
		{"/board", board, func() { board.Counts.Done++ }},
		// Only the generated next_cursor changes, not the items or counts.
		{"/history", page, func() { more = true }},
	} {
		t.Run(tc.path[1:], func(t *testing.T) {
			get := func(tags ...string) *httptest.ResponseRecorder {
				r := httptest.NewRequest(http.MethodGet, modapi.TaskWorkspacePath+tc.path, nil)
				r.Header.Set("X-Persona-Role", "full")
				for _, tag := range tags {
					r.Header.Add("If-None-Match", tag)
				}
				w := httptest.NewRecorder()
				h.mux.ServeHTTP(w, r)
				return w
			}
			var want bytes.Buffer
			if err := json.NewEncoder(&want).Encode(tc.value); err != nil {
				t.Fatal(err)
			}
			first := get()
			tag := first.Header().Get("ETag")
			if first.Code != http.StatusOK || tag == "" || first.Header().Get("Content-Type") != "application/json" ||
				!bytes.Equal(first.Body.Bytes(), want.Bytes()) {
				t.Fatalf("initial response = %d %v %s, want JSON %s", first.Code, first.Header(), first.Body, &want)
			}
			for _, tags := range [][]string{{tag}, {"*"}, {`"old"`, `"a,b", ` + strings.TrimPrefix(tag, "W/")}} {
				hit := get(tags...)
				if hit.Code != http.StatusNotModified || hit.Header().Get("ETag") != tag || hit.Body.Len() != 0 {
					t.Fatalf("If-None-Match %v = %d %v %s", tags, hit.Code, hit.Header(), hit.Body)
				}
			}
			tc.change()
			changed := get(tag)
			if next := changed.Header().Get("ETag"); changed.Code != http.StatusOK || next == "" || next == tag ||
				!json.Valid(changed.Body.Bytes()) || bytes.Equal(changed.Body.Bytes(), first.Body.Bytes()) {
				t.Fatalf("changed response = %d %v %s, previous tag %s", changed.Code, changed.Header(), changed.Body, tag)
			}
		})
	}
}
