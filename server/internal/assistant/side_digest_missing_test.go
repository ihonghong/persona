//go:build !assistant_shard || assistant_task

package assistant

import (
	"context"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

// A side conversation that is only missing from the machine's session list has its tasks handed over by the next
// watch, but its digests keep their routing until then. Holding them took the queue away from the 30-minute escalation
// of a missing supervisor (#14937) and, with no main conversation set, waited for a handover that cannot run (#18782).
func TestSupervisionDigestDoesNotWaitForMissingSideConversation(t *testing.T) {
	for _, tc := range []struct {
		name   string
		source string
		want   string // "" accepts any recipient: an unmarked legacy ledger keeps its compatibility route
	}{
		{name: "assigned", source: "plan", want: "side1"},
		{name: "legacy"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			st := &sideFeedStore{}
			s, f := newQuietServiceTimed(t, st, superviseTimings{gather: time.Hour, every: time.Hour, urgent: time.Hour})
			ctx := context.Background()
			f.setSessions("server", proto.Session{SessionID: "conv1", MachineID: "server", Assistant: true, Status: proto.StatusIdle})
			putTodo(s, Todo{ID: "todo_side", Origin: "side1", Supervision: &Supervision{Supervisor: "side1", SupervisorSource: tc.source}})
			cfg := s.settings(ctx)
			if got := s.sideConversationStatus(ctx, cfg, "side1"); got != "gone" {
				t.Fatalf("precondition: a conversation missing from a complete list reads %q, want gone", got)
			}
			if s.sideDigestWaits(ctx, cfg, "side1") {
				t.Fatal("a digest waits on a conversation that is only missing from the session list")
			}
			for _, kind := range []string{sigAllStopped, sigOverdue, sigOrphaned} {
				g := superviseSignal{Todo: "todo_side", Kind: kind, Key: "missing-" + kind}
				for name, got := range map[string]string{
					"digestTarget":        s.digestTarget(ctx, cfg, g),
					"recheckDigestTarget": s.recheckDigestTarget(ctx, cfg, g),
					"routeTo":             s.routeTo(ctx, cfg, g, func(string) bool { return true }),
				} {
					if got == "" || tc.want != "" && got != tc.want {
						t.Errorf("%s(%s) = %q, want %q (never held)", name, kind, got, tc.want)
					}
				}
			}
			s.superviseWatch(ctx, time.Now())
			s.superviseWatch(ctx, time.Now().Add(superviseTick)) // two passes (#33509)
			if v := todoNow(s, "todo_side").Supervision; v == nil || v.Supervisor != "conv1" || v.SupervisorSource != "explicit" {
				t.Fatalf("the missing conversation's task was not handed over to main: %+v", v)
			}
		})
	}
}
