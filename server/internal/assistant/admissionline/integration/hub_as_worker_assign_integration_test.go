package integration_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistantwire"
)

// A scheduler's assignment of the hub's computer is checked against assistant.admission.hub_as_worker: refused with
// hub_excluded while a shared worker qualifies and the switch is off, accepted when it is on.
func TestHubAsWorkerSchedulerAssignOfTheHub(t *testing.T) {
	for _, c := range []struct {
		name     string
		adm      map[string]any
		wantCode int
	}{
		{"off", map[string]any{"enabled": true}, http.StatusUnprocessableEntity},
		{"on", map[string]any{"enabled": true, "hub_as_worker": true}, http.StatusOK},
	} {
		t.Run(c.name, func(t *testing.T) {
			svc, hub, _, _ := newDedicatedService(t, c.adm, nil)
			scheduler := func(method, path, body string) *httptest.ResponseRecorder {
				var req *http.Request
				if body == "" {
					req = httptest.NewRequest(method, path, nil)
				} else {
					req = httptest.NewRequest(method, path, strings.NewReader(body))
				}
				req.Header.Set(assistant.RoleHeader, "extension")
				req.Header.Set(assistant.ExtensionHeader, "sched-ext")
				rec := httptest.NewRecorder()
				svc.ServeHTTP(rec, req)
				return rec
			}
			if rec := scheduler(http.MethodGet, "/api/v1/assistant/placement/pending", ""); rec.Code != http.StatusOK {
				t.Fatalf("poll pending = %d %s", rec.Code, rec.Body)
			}
			res := svc.Tool(context.Background(), assistant.ToolCall{
				Name:      "task_plan",
				MachineID: "hub",
				SessionID: "main-sess",
				Arguments: json.RawMessage(`{"tasks":[{"title":"Scheduled task","prompt":"Run scheduled","role":"worker","goal":"Check","done_when":["Done"],"cwd":"/tmp/work"}]}`),
			})
			if res.IsError {
				t.Fatalf("task_plan failed: %+v", res)
			}
			var pending struct {
				Tasks []assistantwire.PlacementPendingTask `json:"tasks"`
			}
			rec := scheduler(http.MethodGet, "/api/v1/assistant/placement/pending", "")
			if err := json.Unmarshal(rec.Body.Bytes(), &pending); err != nil || len(pending.Tasks) != 1 {
				t.Fatalf("pending = %+v, %v", pending, err)
			}
			assign := "/api/v1/assistant/placement/" + string(pending.Tasks[0].TodoID) + "/assign"
			rec = scheduler(http.MethodPost, assign, `{"machine":"hub","version":1,"reason":"main workstation"}`)
			if rec.Code != c.wantCode {
				t.Fatalf("assign hub = %d %s, want %d", rec.Code, rec.Body, c.wantCode)
			}
			if c.wantCode != http.StatusOK {
				if !strings.Contains(rec.Body.String(), "hub_excluded") {
					t.Fatalf("refusal = %s, want hub_excluded", rec.Body)
				}
				return
			}
			if got := waitStartedMachine(t, hub.starts); got != "hub" {
				t.Fatalf("started on %q, want hub", got)
			}
		})
	}
}
