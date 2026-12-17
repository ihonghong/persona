package clientoptest

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"sync/atomic"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// CheckStartResults exercises the previous plan protocol and the negotiated
// result event. A legacy sender uses the two original notifications.
func CheckStartResults(t *testing.T, open func(*testing.T, []string, rpc.Handler, rpc.EventHandler, func(context.Context, json.RawMessage) (any, error)) (http.Handler, string, *rpc.Peer)) {
	for _, tc := range []struct {
		name                               string
		oldHub, oldManager, async, timeout bool
	}{
		{name: "old Hub old Manager", oldHub: true, oldManager: true},
		{name: "old Hub new Manager", oldHub: true},
		{name: "new Hub old Manager", oldManager: true},
		{name: "new Hub new Manager"},
		{name: "async", async: true},
		{name: "timeout", timeout: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			caps := []string{assistantwire.CapabilityAgentStartPlan}
			if !tc.oldManager {
				caps = append(caps, assistantwire.CapabilityAgentStartResults)
			}
			var calls, starts atomic.Int32
			plan := func(_ context.Context, method string, raw json.RawMessage) (any, error) {
				calls.Add(1)
				var req assistantwire.AgentStartParams
				if method != assistantwire.MethodAgentStartParams || json.Unmarshal(raw, &req) != nil || req.Plan == nil {
					t.Errorf("unexpected call: %s %s", method, raw)
					return nil, errors.New("unexpected call")
				}
				return assistantwire.AgentStartPlan{MachineID: "machine", AgentStartSelection: req.Plan.AgentStartSelection}, nil
			}
			var reports []assistantwire.StartEnded
			var picks []assistantwire.ModelUsed
			drained := make(chan struct{})
			event := func(name string, raw json.RawMessage) {
				switch name {
				case assistantwire.EventStartEnded:
					var r assistantwire.StartEnded
					if err := json.Unmarshal(raw, &r); err != nil {
						t.Error(err)
					}
					reports = append(reports, r)
				case assistantwire.EventModelUsed:
					var p assistantwire.ModelUsed
					if err := json.Unmarshal(raw, &p); err != nil {
						t.Error(err)
					}
					picks = append(picks, p)
				case "test.drain":
					close(drained)
				}
			}
			routes, token, peer := open(t, caps, plan, event, func(_ context.Context, raw json.RawMessage) (any, error) {
				starts.Add(1)
				if tc.timeout {
					return nil, context.DeadlineExceeded
				}
				var reply struct {
					Session proto.Session       `json:"session"`
					Instead *proto.StartInstead `json:"instead,omitempty"`
				}
				reply.Session = proto.Session{SessionID: "ran", Starting: tc.async}
				if !tc.oldManager && !tc.async {
					reply.Session.Launcher, reply.Session.Model = "alternate", "actual"
					reply.Instead = &proto.StartInstead{Launcher: "claude", Model: "pick"}
				}
				return reply, nil
			})
			if tc.oldHub {
				requireNoError(t, peer.Notify(assistantwire.EventStartEnded, assistantwire.StartEnded{MachineID: "machine", Launcher: "claude", OK: true}))
				requireNoError(t, peer.Notify(assistantwire.EventModelUsed, assistantwire.ModelUsed{MachineID: "machine", Launcher: "claude", Model: "pick"}))
			} else {
				body := `{"machine_id":"machine","launcher":"claude","model":"pick","tab_name":"existing"`
				if tc.async {
					body += `,"async":true`
				}
				status := http.StatusOK
				if tc.timeout {
					status = http.StatusBadGateway
				}
				for range 2 {
					groupReceiptHTTP(t, routes, http.MethodPost, "/api/v1/sessions", token, "", "00000000-0000-4000-8000-000000011287", "en", body+"}", status)
				}
				if calls.Load() != 1 || starts.Load() != 1 {
					t.Fatalf("including replay: %d manager calls, %d node starts", calls.Load(), starts.Load())
				}
			}
			requireNoError(t, peer.Notify("test.drain", nil))
			<-drained
			if tc.timeout {
				if len(reports)+len(picks) != 0 {
					t.Fatal("a lost reply produced a definitive result")
				}
				return
			}
			if len(reports) != 1 || !reports[0].OK || reports[0].MachineID != "machine" {
				t.Fatalf("reports: %+v", reports)
			}
			r := reports[0].Result
			if tc.oldHub || tc.oldManager {
				if r != nil || len(picks) != 1 || picks[0].Model != "pick" {
					t.Fatalf("legacy result: %+v, picks: %v", r, picks)
				}
				return
			}
			if r == nil || r.ID == "" || r.SessionID != "ran" || r.Starting != tc.async || r.PickedModel != "pick" ||
				r.PlannedModel != "pick" || len(picks) != 0 || !tc.async && (r.Model != "actual" || r.Launcher != "alternate" || r.Instead == nil || r.Instead.Model != "pick") {
				t.Fatalf("result: %+v, picks: %v", r, picks)
			}
		})
	}
}
