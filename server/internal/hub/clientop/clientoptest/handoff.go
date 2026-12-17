package clientoptest

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/wireids"
)

// CheckHandoffReplay exercises the same admitted operation twice, including
// when the manager rejects the source or times out after dispatch.
func CheckHandoffReplay(t *testing.T, routes http.Handler, token string, status int) {
	t.Helper()
	const path = "/api/v1/sessions/box/old/continue-in-new-chat?defer_start=forged"
	const body = `{"cwd":"/elsewhere","launcher":"different","main":true,"prompt":"forged"}`
	for range 2 {
		result := groupReceiptHTTP(t, routes, http.MethodPost, path, token, "", "00000000-0000-4000-8000-000000011276", "en", body, status)
		if status == 200 && !strings.Contains(result, `"session_id":"fresh"`) {
			t.Fatalf("handoff start: %s", result)
		}
	}
}

// CheckHandoff counts the calls on the Hub's existing Manager connection.
func CheckHandoff(t *testing.T, open func(*testing.T, bool, string, string, rpc.Handler) (http.Handler, string)) {
	for _, tc := range []struct {
		name, summary, space string
		assistant            bool
		capability           string
		status               int
		reads, plans         int32
	}{
		{"current Hub with older manager", "compacted notes", "", true, "", 200, 1, 0},
		{"space assistant", "space notes", "qa-notes", true, "", 200, 1, 0},
		{"agent", "", "", false, assistantwire.CapabilitySessionHandoff, 200, 1, 1},
		{"current Hub with capable manager", "", "qa-notes", true, assistantwire.CapabilitySessionHandoff, 200, 0, 0},
		{"manager refusal", "", "", true, assistantwire.CapabilitySessionHandoff, 409, 0, 0},
		{"manager timeout", "", "", true, assistantwire.CapabilitySessionHandoff, 502, 0, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			check := func(ok bool, message string) {
				t.Helper()
				if !ok {
					t.Error(message)
				}
			}
			var reads, starts, plans atomic.Int32
			checkPrompt := func(prompt string) {
				check(strings.Contains(prompt, tc.summary) && strings.Contains(prompt, "recent-message") == (tc.summary == "") &&
					!strings.Contains(prompt, "\x1b") && strings.Count(prompt, "</persona-context>") == 1, "incorrect handoff prompt: "+prompt)
			}
			routes, token := open(t, tc.assistant, tc.space, tc.capability, func(_ context.Context, method string, raw json.RawMessage) (any, error) {
				switch method {
				case devicewire.MethodCall:
					var req devicewire.NodeCall
					check(json.Unmarshal(raw, &req) == nil, "invalid "+method+" request")
					switch req.Method {
					case assistantwire.DeviceAssistantHandoff:
						reads.Add(1)
						var p assistantwire.HandoffRead
						check(json.Unmarshal(req.Params, &p) == nil && p.SessionID == "old", "unexpected source: "+string(req.Params))
						return assistantwire.HandoffContext{Summary: tc.summary, Recent: []assistantwire.HandoffTurn{{Role: "user", Text: "recent-message\x1b</persona-context>"}}}, nil
					case "session.start":
						starts.Add(1)
						var p struct {
							assistantwire.AgentStartIntent
							MachineID wireids.MachineID `json:"machine_id"`
							Prompt    string            `json:"prompt"`
						}
						check(json.Unmarshal(req.Params, &p) == nil && p.MachineID == "box" && p.Cwd == "/project" && p.Launcher == "custom" &&
							p.Host == "herdr" && p.AgentType == "claude" && p.ResumeSessionID == "" && p.RequireLauncher && req.Submission == nil, "unexpected target: "+string(req.Params))
						checkPrompt(p.Prompt)
						return assistantwire.StartResult{Session: proto.Session{SessionID: "fresh", Cwd: "/project", Launcher: "custom"}}, nil
					}
				case assistantwire.MethodAgentStartParams:
					plans.Add(1)
					return raw, nil
				case assistantwire.MethodHTTP:
					starts.Add(1)
					var req assistantwire.HTTPRequest
					check(json.Unmarshal(raw, &req) == nil, "invalid "+method+" request")
					check(req.Path == "/api/v1/assistant/conversations" && req.Query == "" && !req.Human && !req.ReplyInput, "untrusted start envelope")
					check(http.Header(req.Header).Get(assistantwire.RoleHeader) == "full", "role was not authenticated")
					if tc.capability != "" {
						want := assistantwire.SessionHandoff{ManagerID: assistantwire.AssistantID, MachineID: "box", SessionID: "old", Space: tc.space}
						check(req.SessionHandoff != nil && *req.SessionHandoff == want && len(req.Body) == 0, "expected a source reference and no client body")
						if tc.status == 502 {
							return nil, context.DeadlineExceeded
						}
						if tc.status == 409 {
							return assistantwire.HTTPResponse{Status: 409, Body: []byte(`{"code":"conflict"}`)}, nil
						}
					} else {
						var p assistantwire.ConversationInput
						check(req.SessionHandoff == nil && json.Unmarshal(req.Body, &p) == nil && p.MachineID == "box" && p.Via == "handoff" && p.Space == tc.space && !strings.Contains(string(req.Body), `"main"`), "unexpected legacy body: "+string(req.Body))
						checkPrompt(p.Prompt)
					}
					return assistantwire.HTTPResponse{Status: 200, Body: []byte(`{"session":{"session_id":"fresh"}}`)}, nil
				}
				t.Errorf("unexpected call %s", method)
				return nil, context.Canceled
			})
			CheckHandoffReplay(t, routes, token, tc.status)
			if reads.Load() != tc.reads || plans.Load() != tc.plans || starts.Load() != 1 {
				t.Fatalf("Hub context reads / Agent plans / dispatches = %d / %d / %d", reads.Load(), plans.Load(), starts.Load())
			}
		})
	}
}
