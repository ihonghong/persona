package integration_test

import (
	"context"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/transcript"
)

// N9-2: when an interrupted row (agy cancelled tool or Claude stopped between tool and answer)
// ends AFTER the leader and is therefore the newest/representative row of a multi-agent task,
// the sweep must still emit its interrupted receipt exactly once (matching the told path) rather
// than holding forever on taskTurnAwaitingAnswer.
func TestRR9CancelledToolNewestRowSweep(t *testing.T) {
	restore := assistant.SetSuperviseTimings(10*time.Millisecond, 50*time.Millisecond, 50*time.Millisecond)
	t.Cleanup(restore)

	for _, tc := range []struct {
		name  string
		agent string
		tool  string
	}{
		{name: "agy cancelled tool is newest row", agent: "agy", tool: "run_command"},
		{name: "claude stopped between tool and answer is newest row", agent: "claude", tool: "Bash"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, hub, database, todoID, parentID := setupRRTaskWithDB(t, true)
			ctx := t.Context()
			runDoneCheck(t, s, todoID)
			waitSettleUntil(t, "round 1 pending_review", 3*time.Second, func() bool {
				return readStaleTodo(t, s, todoID).Supervision.State == "pending_review"
			})
			peer := "01a29905-rr9-newest"
			conn1 := time.Now().UTC().Add(-2 * time.Minute)
			rr5LinkPeer(t, s, todoID, "box", peer, "Helper "+tc.agent, "box/"+parentID, tc.agent, "")
			pW := rr5Codex(parentID, "box", "Codex parent", proto.StatusWorking, proto.StateWorking, conn1, 70)
			qW := rr6Agy(peer, "box", "Helper "+tc.agent, proto.StatusWorking, proto.StateWorking, conn1, 5)
			qW.Agent = tc.agent
			hub.setSessions("box", pW, qW)
			rr5NodeSessions(s, "box", pW, qW)
			waitSettleUntil(t, "round 2 resumed", 3*time.Second, func() bool {
				return readStaleTodo(t, s, todoID).Supervision.ResumedAt != nil
			})
			s.Close()
			rr5BackdateLedger(t, database)
			_, i0 := rr4CountReceipts(t, database, todoID)

			now := time.Now().UTC()
			pAt := now.Add(2 * time.Second)
			hub.setItems(parentID, closedCodexItems(pAt, "rr9c-parent-end", "Parent finished.")...)
			pD := rr5Codex(parentID, "box", "Codex parent", proto.StatusDone, proto.StateUnread, pAt, 71)
			qAt := now.Add(10 * time.Second) // newer than parent so helper is the representative row
			hub.setItems(peer,
				proto.Item{ID: "s0#0", Role: "user", Kind: proto.KindText, Text: "Run suite", TS: qAt.Add(-9 * time.Second)},
				proto.Item{ID: "s1#0", Role: "assistant", Kind: proto.KindText, Text: "Running it", TS: qAt.Add(-8 * time.Second)},
				proto.Item{ID: "s1#1", Role: "assistant", Kind: proto.KindToolUse, Text: tc.tool, TS: qAt.Add(-8 * time.Second)},
				proto.Item{ID: "s2#1", Role: "system", Kind: proto.KindNotice, Text: transcript.InterruptedNotice, TS: qAt.Add(-7 * time.Second)},
			)
			qD := rr6Agy(peer, "box", "Helper "+tc.agent, proto.StatusDone, proto.StateIdle, qAt, 6)
			qD.Agent = tc.agent
			hub.setSessions("box", pD, qD)
			hub.setConnectedAt("box", time.Now().UTC())
			s2 := rr5Restart(t, hub, database, true)
			rr5NodeSessions(s2, "box", pD, qD)

			runCtx, cancel := context.WithCancel(ctx)
			done := make(chan struct{})
			go func() {
				defer close(done)
				s2.Run(runCtx)
			}()
			waitSettleUntil(t, "newest interrupted row settled once", 6*time.Second, func() bool {
				_, iNow := rr4CountReceipts(t, database, todoID)
				return iNow > i0
			})
			cancel()
			<-done
			runSupervisionSweeps(t, s2, hub.settleIntegrationHub, 3)
			s2.Close()
			s3 := rr5Restart(t, hub, database, true)
			rr5NodeSessions(s3, "box", pD, qD)
			runSupervisionSweeps(t, s3, hub.settleIntegrationHub, 3)
			s3.Close()
			if _, iFinal := rr4CountReceipts(t, database, todoID); iFinal-i0 != 1 {
				t.Fatalf("%s: interrupted receipts = %d, want exactly 1", tc.name, iFinal-i0)
			}
		})
	}
}
