package models

import (
	"encoding/json"
	"slices"
	"testing"
	"testing/synctest"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestAgentStartResultModel(t *testing.T) {
	for _, tc := range []struct {
		name, pick, plan, actual, rejected, resume, want string
	}{
		{"explicit", "chosen", "chosen", "", "", "", "chosen"},
		{"gateway rewrite", "chosen", "chosen", "route/chosen", "", "", "chosen"},
		{"different plan", "chosen", "configured", "route/configured", "", "", ""},
		{"replacement", "chosen", "chosen", "actual", "chosen", "", "actual"},
		{"no replacement evidence", "chosen", "chosen", "", "chosen", "", ""},
		{"rejected echo", "chosen", "chosen", "chosen", "chosen", "", ""},
		{"implicit default", "", "default", "default", "", "", ""},
		{"resume", "chosen", "chosen", "actual", "", "existing", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, _, store := modelService(t)
			synctest.Test(t, func(t *testing.T) {
				ctx := t.Context()
				r := assistantwire.StartEnded{MachineID: "server", SessionID: tc.resume, Launcher: "requested", OK: true,
					Result: &assistantwire.AgentStartResult{ID: "one", SessionID: "new", Launcher: "work", PickedModel: tc.pick,
						PlannedModel: tc.plan, Model: tc.actual, Instead: &proto.StartInstead{Launcher: "requested", Model: tc.rejected}}}
				before := store.Puts()
				for range 5 {
					go s.StartEnded(ctx, r)
				}
				synctest.Wait()
				var want []string
				if tc.want != "" {
					want = []string{tc.want}
				}
				if got := s.CustomModels(ctx, "server", "work"); !slices.Equal(got, want) || store.Puts()-before != len(want) ||
					len(s.CustomModels(ctx, "server", "requested")) != 0 {
					t.Fatalf("actual launcher got %v (%d writes), want %v", got, store.Puts()-before, want)
				}
			})
		})
	}
}

func TestAgentStartResultAsyncModel(t *testing.T) {
	rejected := &proto.StartInstead{Model: "pick"}
	for _, tc := range []struct {
		name     string
		rowFirst bool
		instead  *proto.StartInstead
		want     string
	}{
		{"accepted ack first", false, nil, "pick"},
		{"accepted row first", true, nil, "pick"},
		{"replacement ack first", false, rejected, "route/pick"},
		{"replacement row first", true, rejected, "route/pick"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, f, store := modelService(t)
			synctest.Test(t, func(t *testing.T) {
				ctx := t.Context()
				r := assistantwire.StartEnded{MachineID: "server", Launcher: "requested", OK: true,
					Result: &assistantwire.AgentStartResult{ID: "async", Starting: true, SessionID: "s", PickedModel: "pick", PlannedModel: "pick", Instead: tc.instead}}
				row := proto.Session{SessionID: "s", Launcher: "work", Model: "route/pick"}
				d := assistantwire.DeviceSessions{MachineID: "server", Sessions: []proto.Session{row}}
				if tc.rowFirst {
					f.setSessions("server", row)
					s.FollowStarts(ctx, d)
				}
				before := store.Puts()
				s.StartEnded(ctx, r)
				if !tc.rowFirst {
					s.FollowStarts(ctx, assistantwire.DeviceSessions{MachineID: "server", Sessions: []proto.Session{{SessionID: "s", Starting: true}}})
					s.FollowStarts(ctx, assistantwire.DeviceSessions{MachineID: "other", Sessions: d.Sessions})
					synctest.Wait()
					if store.Puts() != before {
						t.Fatal("acknowledgement or unrelated machine credited a start")
					}
				}
				for range 5 {
					go s.FollowStarts(ctx, d)
					go s.StartEnded(ctx, r)
				}
				synctest.Wait()
				if got := s.CustomModels(ctx, "server", "work"); !slices.Equal(got, []string{tc.want}) || store.Puts()-before != 1 {
					t.Fatalf("models %v, writes %d", got, store.Puts()-before)
				}
			})
		})
	}
}

func TestAgentStartResultHealth(t *testing.T) {
	s, f := launcherHealthHubOnL2(t, newStorelessService)
	synctest.Test(t, func(t *testing.T) {
		ctx := t.Context()
		r := assistantwire.StartEnded{MachineID: "l4", Launcher: "work", Code: proto.CodeLauncherMissing,
			Data: json.RawMessage(`{"where":"terminal"}`), Result: &assistantwire.AgentStartResult{ID: "refused"}}
		for _, code := range []string{"work_model_unavailable", proto.CodeResumeUnknown} {
			ignored := r
			ignored.Code = code
			s.StartEnded(ctx, ignored)
		}
		for range 5 {
			go s.StartEnded(ctx, r)
		}
		synctest.Wait()
		if got := healthState(s, "l4", "work"); got.Kind != ErrKindNotInTerminal || got.Fails != 1 {
			t.Fatalf("one definitive refusal: %+v", got)
		}
		ack := assistantwire.StartEnded{MachineID: "l4", Launcher: "work", OK: true,
			Result: &assistantwire.AgentStartResult{ID: "queued", SessionID: "s", Starting: true}}
		s.StartEnded(ctx, ack)
		if got := healthState(s, "l4", "work"); got.State != HealthBlocked {
			t.Fatalf("ack cleared health: %+v", got)
		}
		d := assistantwire.DeviceSessions{MachineID: "l4", Sessions: []proto.Session{{
			SessionID: "s", StartErrorCode: proto.CodeLauncherMissing, StartErrorArgs: map[string]string{"where": "terminal"},
		}}}
		for range 5 {
			go s.FollowStarts(ctx, d)
		}
		synctest.Wait()
		if got := healthState(s, "l4", "work"); got.Kind != ErrKindNotInTerminal || got.Fails != 2 || len(f.checked) != 0 {
			t.Fatalf("one more failed start: %+v, probes %v", got, f.checked)
		}
		s.StartEnded(ctx, assistantwire.StartEnded{OK: true, MachineID: "l4", Launcher: "old",
			Result: &assistantwire.AgentStartResult{ID: "success", SessionID: "new", Launcher: "work"}})
		s.StartEnded(ctx, ack)
		s.StartEnded(ctx, r)
		s.FollowStarts(ctx, d)
		if got := healthState(s, "l4", "work"); got.State != HealthOK {
			t.Fatalf("late copies undid recovery: %+v", got)
		}
	})
}
