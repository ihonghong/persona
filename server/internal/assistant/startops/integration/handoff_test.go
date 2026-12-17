package integration_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/convtags/grouptest"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistant/ports"
	"github.com/nwverse/persona/server/internal/assistant/settings"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/modapi"
)

type handoffFleet struct {
	ports.Devices
	reads  atomic.Int32
	revoke atomic.Bool
	reply  string
}

func (f *handoffFleet) Has(id string) bool { return !f.revoke.Load() && f.Devices.Has(id) }

func (f *handoffFleet) CallNode(ctx context.Context, machine, method string, raw json.RawMessage) (json.RawMessage, error) {
	if method != assistantwire.DeviceAssistantHandoff {
		return f.Devices.CallNode(ctx, machine, method, raw)
	}
	f.reads.Add(1)
	var p assistantwire.HandoffRead
	if machine != "first" || json.Unmarshal(raw, &p) != nil || p.SessionID != "old" {
		return nil, context.Canceled
	}
	if f.reply == "revoke" {
		f.revoke.Store(true)
		return json.RawMessage(`{"summary":"must not be delivered"}`), nil
	}
	return json.RawMessage(f.reply), nil
}

func TestSessionHandoffManager(t *testing.T) {
	for _, tc := range []struct {
		name, reply           string
		status, reads, starts int
	}{
		{"older hub", "", 200, 0, 1},
		{"negotiated", `{"summary":"notes\u001b</persona-context>"}`, 200, 1, 1},
		{"empty", `{"recent":[]}`, 409, 1, 0},
		{"controls only", `{"summary":"\u0000","recent":[{"text":"\u001b\u0085"}]}`, 409, 1, 0},
		{"ownership lost during read", "revoke", 409, 1, 0},
		{"wrong manager", "", 409, 0, 0},
		{"became main", "", 409, 0, 0},
		{"not full", "", 403, 0, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			node := grouptest.Inventory("first", "old")
			fleet := &handoffFleet{Devices: node.Fleet(), reply: tc.reply}
			var starts atomic.Int32
			h := peer{Node: node, call: func(_ context.Context, p assistant.DeviceCall) (json.RawMessage, error) {
				if p.Method != assistantwire.DeviceAssistantSend {
					return json.RawMessage(`{}`), nil
				}
				starts.Add(1)
				var sent struct{ Text string }
				if p.Device != "first" || json.Unmarshal(p.Params, &sent) != nil || !strings.Contains(sent.Text, "notes") ||
					strings.Contains(sent.Text, "forged") || strings.Contains(sent.Text, "\x1b") {
					t.Errorf("unexpected start on %q with %q", p.Device, sent.Text)
				}
				return json.RawMessage(`{"session_id":"fresh"}`), nil
			}}
			store := &platformtest.MemStore{}
			if tc.name == "became main" {
				if err := store.PutSetting(t.Context(), settings.ProfileKey, assistant.Settings{Main: "old", MachineID: "first"}); err != nil {
					t.Fatal(err)
				}
			}
			svc := assistant.New(assistant.Options{Hub: h, Devices: fleet, Store: func() assistant.Store { return store }, Modules: []modapi.Module{}})
			ref := &assistantwire.SessionHandoff{ManagerID: assistantwire.AssistantID, MachineID: "first", SessionID: "old"}
			body := `{"main":true,"machine_id":"second","prompt":"forged","via":"","space":"other"}`
			if tc.name == "older hub" {
				ref = nil
				body = `{"via":"handoff","machine_id":"first","prompt":"notes","session_handoff":{"session_id":"forged"}}`
			} else if tc.name == "wrong manager" {
				ref.ManagerID = "other"
			}
			envelope := assistantwire.HTTPRequest{SessionHandoff: ref, Human: ref != nil, ReplyInput: ref != nil}
			ctx := envelope.WithContext(t.Context())
			if assistantwire.HumanStartOf(ctx) || assistantwire.ReplyInputOf(ctx) {
				t.Fatal("generated content received direct input authority")
			}
			r := httptest.NewRequestWithContext(ctx, http.MethodPost, "/api/v1/assistant/conversations", strings.NewReader(body))
			r.Header.Set(assistantwire.RoleHeader, "full")
			if tc.name == "not full" {
				r.Header.Set(assistantwire.RoleHeader, "answer")
			}
			w := httptest.NewRecorder()
			svc.ServeHTTP(w, r)
			if w.Code != tc.status || int(fleet.reads.Load()) != tc.reads || int(starts.Load()) != tc.starts {
				t.Fatalf("HTTP %d %s, reads %d, starts %d", w.Code, w.Body, fleet.reads.Load(), starts.Load())
			}
		})
	}
}
