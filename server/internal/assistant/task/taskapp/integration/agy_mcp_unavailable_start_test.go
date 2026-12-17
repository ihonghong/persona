package integration_test

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"sync"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant"
	w "github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

type startRefusalHub struct {
	*cleanupTestHub
	mu       sync.Mutex
	startErr error
}

func (h *startRefusalHub) DeviceCall(ctx context.Context, p assistant.DeviceCall) (json.RawMessage, error) {
	if p.Method == w.DeviceSessionStart || p.Method == devicewire.MethodStartBackendSession {
		h.mu.Lock()
		err := h.startErr
		h.mu.Unlock()
		if err != nil {
			return nil, err
		}
	}
	return h.cleanupTestHub.DeviceCall(ctx, p)
}

func newStartRefusalService(t *testing.T, startErr error) (*assistant.Service, *startRefusalHub) {
	t.Helper()
	h := &startRefusalHub{
		cleanupTestHub: &cleanupTestHub{workspaceStartHub: newWorkspaceStartHub("/example/home", "/code/app")},
		startErr:       startErr,
	}
	h.setSessions("server",
		proto.Session{SessionID: "conv1", MachineID: "server", Assistant: true, Status: proto.StatusIdle, Cwd: "/home/server/.persona/assistant"},
	)
	s := assistant.New(assistant.Options{Hub: h, Logf: func(string, ...any) {}})
	requireCleanupHTTP(t, s, http.MethodPut, "/api/v1/assistant", map[string]string{"machine_id": "server", "main": "conv1"})
	return s, h
}

func TestAgyMCPUnavailableFailsFastInsteadOfNoRoomQueue(t *testing.T) {
	cases := []struct {
		name      string
		reason    string
		wantKey   string
		wantWords string
	}{
		{
			name:      "receipt_unavailable fails fast with workspace/computer guidance",
			reason:    "receipt_unavailable",
			wantKey:   "rpc-errors.agy_mcp_unavailable",
			wantWords: "another workspace",
		},
		{
			name:      "google_unreachable fails fast with Google network wording",
			reason:    "google_unreachable",
			wantKey:   "rpc-errors.agy_google_unreachable",
			wantWords: "Google",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			data, _ := json.Marshal(map[string]any{
				"delivered": "none",
				"retryable": true,
				"reason":    tc.reason,
			})
			s, _ := newStartRefusalService(t, &rpc.Error{
				Code:    proto.CodeAgyMCPUnavailable,
				Message: "Antigravity could not load Persona tools. Try again.",
				Data:    data,
			})

			out, err := runToolJSON(t, s, "conv1", "task_plan", map[string]any{"tasks": []map[string]any{{
				"title":      "Check MCP refusal handling",
				"goal":       "Verify start failure handling",
				"role":       "worker",
				"machine":    "box",
				"cwd":        "/code/app",
				"workspace":  "none",
				"why":        "box has the repo",
				"prompt":     "Inspect the repository.",
				"done_when":  []string{"Report findings"},
				"readonly":   true,
				"capability": "readonly",
			}}})
			planID := cleanupPlanID.FindString(out)
			if err != nil || planID == "" {
				t.Fatalf("task_plan failed: err=%v out=%s", err, out)
			}

			var plan assistant.TaskPlan
			var todoStartErr string
			waitWorkspaceCond(t, "start refusal to settle on plan/todo", func() bool {
				code, body := resumeHTTPJSON(t, s, http.MethodGet, taskPlansPath+planID, nil)
				if code != http.StatusOK {
					return false
				}
				var pResp struct {
					Plan assistant.TaskPlan `json:"plan"`
				}
				if json.Unmarshal(body, &pResp) != nil || len(pResp.Plan.Tasks) != 1 {
					return false
				}
				plan = pResp.Plan
				if plan.Tasks[0].Queue != nil {
					return true // wrongly parked in queue — stop waiting so assertion fails immediately
				}
				if plan.Tasks[0].TodoID == "" || plan.Tasks[0].ErrorCode == "" {
					return false
				}
				tCode, tBody := resumeHTTPJSON(t, s, http.MethodGet, "/api/v1/todos", nil)
				if tCode != http.StatusOK {
					return false
				}
				var tResp struct {
					Todos []struct {
						ID         string `json:"id"`
						StartError string `json:"start_error"`
					} `json:"todos"`
				}
				if json.Unmarshal(tBody, &tResp) != nil {
					return false
				}
				for _, td := range tResp.Todos {
					if td.ID == plan.Tasks[0].TodoID && td.StartError != "" {
						todoStartErr = td.StartError
						return true
					}
				}
				return false
			})

			if plan.Tasks[0].Queue != nil {
				t.Fatalf("agy_mcp_unavailable was wrongly parked in runtime-busy queue: %+v", plan.Tasks[0].Queue)
			}
			if plan.Tasks[0].ErrorCode != proto.CodeAgyMCPUnavailable {
				t.Fatalf("ErrorCode = %q, want %s", plan.Tasks[0].ErrorCode, proto.CodeAgyMCPUnavailable)
			}
			want := i18n.T(i18n.En, tc.wantKey)
			if todoStartErr != want || !strings.Contains(todoStartErr, tc.wantWords) {
				t.Fatalf("todo.StartError = %q, want %q (containing %q)", todoStartErr, want, tc.wantWords)
			}
		})
	}
}

func TestAgyPoolFullStillQueuesAsRuntimeBusy(t *testing.T) {
	s, _ := newStartRefusalService(t, &rpc.Error{
		Code:    proto.CodeAgyPoolFull,
		Message: "pool full",
		Data:    json.RawMessage(`{"delivered":"none","retryable":true}`),
	})
	out, err := runToolJSON(t, s, "conv1", "task_plan", map[string]any{"tasks": []map[string]any{{
		"title":      "Check pool full queueing",
		"goal":       "Verify pool full still queues",
		"role":       "worker",
		"machine":    "box",
		"cwd":        "/code/app",
		"workspace":  "none",
		"why":        "box has the repo",
		"prompt":     "Inspect the repository.",
		"done_when":  []string{"Report findings"},
		"readonly":   true,
		"capability": "readonly",
	}}})
	planID := cleanupPlanID.FindString(out)
	if err != nil || planID == "" {
		t.Fatalf("task_plan failed: err=%v out=%s", err, out)
	}
	var plan assistant.TaskPlan
	waitWorkspaceCond(t, "agy_pool_full task to enter runtime-busy queue", func() bool {
		code, body := resumeHTTPJSON(t, s, http.MethodGet, taskPlansPath+planID, nil)
		if code != http.StatusOK {
			return false
		}
		var pResp struct {
			Plan assistant.TaskPlan `json:"plan"`
		}
		if json.Unmarshal(body, &pResp) != nil || len(pResp.Plan.Tasks) != 1 {
			return false
		}
		plan = pResp.Plan
		return plan.Tasks[0].Queue != nil
	})
	if plan.Tasks[0].Queue.Key != "assistant-tasks.runtime_busy_queued" {
		t.Fatalf("pool full queue key = %q, want assistant-tasks.runtime_busy_queued", plan.Tasks[0].Queue.Key)
	}
}
