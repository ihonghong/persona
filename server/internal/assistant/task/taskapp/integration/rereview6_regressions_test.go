package integration_test

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/proto"
)

func rr6Agy(sid, machine, title, status, state string, at time.Time, rev int64) proto.Session {
	return proto.Session{
		SessionID: sid, MachineID: machine, Agent: "agy", Title: title, Status: status, State: state,
		Cwd: "/code/app", Capabilities: &proto.SessionCapabilities{Read: true, Send: true}, UpdatedAt: at, Rev: rev,
	}
}

// N6-1 (R6-A): Antigravity (agy) writes native turn_duration ends (agy_turn_end). When the hub restarts
// while the parent (Codex) closed its turn and a linked agy peer's row says done while its transcript still
// has an open turn (with or without intermediate assistant text, no agy_turn_end), sweep recovery must NOT
// settle or clear resumed_at until agy closes its turn, and once closed must judge exactly once.
func TestRR6AgyPeerOpenTurnSweep(t *testing.T) {
	restore := assistant.SetSuperviseTimings(10*time.Millisecond, 50*time.Millisecond, 50*time.Millisecond)
	t.Cleanup(restore)

	for _, tc := range []struct {
		name      string
		open      bool
		withReply bool
		agent     string
		priorEnd  bool
	}{
		{"agy peer open", true, false, "agy", false},
		{"agy peer open with intermediate text", true, true, "agy", false},
		{"control agy peer closed", false, true, "agy", false},
		{"non-listed runtime with prior turn_duration open round 2", true, true, "custom_native", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, hub, database, todoID, parentID := setupRRTaskWithDB(t, true)
			ctx := t.Context()
			runDoneCheck(t, s, todoID)
			waitSettleUntil(t, "round 1 pending_review", 3*time.Second, func() bool {
				return readStaleTodo(t, s, todoID).Supervision.State == "pending_review"
			})
			peer := "01a27901-rr6-peer"
			conn1 := time.Now().UTC().Add(-2 * time.Minute)
			rr5LinkPeer(t, s, todoID, "box", peer, "Peer helper", "box/"+parentID, tc.agent, "")
			pW := rr5Codex(parentID, "box", "Codex parent", proto.StatusWorking, proto.StateWorking, conn1, 70)
			qW := rr6Agy(peer, "box", "Peer helper", proto.StatusWorking, proto.StateWorking, conn1, 5)
			qW.Agent = tc.agent
			hub.setSessions("box", pW, qW)
			rr5NodeSessions(s, "box", pW, qW)
			waitSettleUntil(t, "round 2 resumed", 3*time.Second, func() bool {
				return readStaleTodo(t, s, todoID).Supervision.ResumedAt != nil
			})
			before := hub.judgeCalls.Load()
			s.Close()
			rr5BackdateLedger(t, database)

			now := time.Now().UTC()
			pAt := now.Add(2 * time.Second)
			hub.setItems(parentID, closedCodexItems(pAt, "rr6a-end", "Parent finished all criteria.")...)
			pD := rr5Codex(parentID, "box", "Codex parent", proto.StatusDone, proto.StateUnread, pAt, 71)
			qAt := now.Add(-20 * time.Second)
			var peerItems []proto.Item
			if tc.priorEnd {
				peerItems = append(peerItems,
					proto.Item{ID: "u-prev", Role: "user", Kind: proto.KindText, Text: "Round 1", TS: qAt.Add(-30 * time.Second)},
					proto.Item{ID: "a-prev", Role: "assistant", Kind: proto.KindText, Text: "Round 1 done.", TS: qAt.Add(-25 * time.Second)},
					proto.Item{ID: "e-prev#turn_duration", Role: "system", Kind: "turn_duration", TS: qAt.Add(-20 * time.Second),
						TurnDuration: &proto.TurnDuration{TurnID: "prev"}},
				)
			}
			peerItems = append(peerItems,
				proto.Item{ID: "u-agy", Role: "user", Kind: proto.KindText, Text: "Run the integration suite", TS: qAt.Add(-5 * time.Second)},
				proto.Item{ID: "t-agy", Role: "assistant", Kind: proto.KindToolUse, Text: "run_command", TS: qAt.Add(-4 * time.Second)},
			)
			if tc.withReply {
				peerItems = append(peerItems,
					proto.Item{ID: "a-agy", Role: "assistant", Kind: proto.KindText, Text: "Suite passed.", TS: qAt.Add(-2 * time.Second)},
				)
			}
			if !tc.open {
				peerItems = append(peerItems,
					proto.Item{ID: "e-agy#turn_duration", Role: "system", Kind: "turn_duration", TS: qAt.Add(-time.Second),
						TurnDuration: &proto.TurnDuration{Source: "agy_turn_end", ParentUUID: "a-agy", UserItemID: "u-agy"}},
				)
			}
			hub.setItems(peer, peerItems...)
			qD := rr6Agy(peer, "box", "Peer helper", proto.StatusDone, proto.StateIdle, qAt, 6)
			qD.Agent = tc.agent
			hub.setSessions("box", pD, qD)
			hub.setConnectedAt("box", time.Now().UTC())
			s2 := rr5Restart(t, hub, database, true)
			rr5NodeSessions(s2, "box", pD, qD)

			if tc.open {
				receiptsBefore := len(readTodoReceipts(t, database, todoID))
				hub.mu.Lock()
				hub.readSIDs = nil
				hub.mu.Unlock()
				runCtx, cancel := context.WithCancel(ctx)
				done := make(chan struct{})
				go func() {
					defer close(done)
					s2.Run(runCtx)
				}()
				// Wait until watchTurn's unheardPeersSettled actually reads the open peer's transcript (fixed),
				// or prematurely settles/writes a receipt/clears resumed_at without checking the peer (buggy 7cd4dc74f0).
				waitSettleUntil(t, "sweep inspected open peer or settled prematurely", 5*time.Second, func() bool {
					if hub.judgeCalls.Load() > before || readStaleTodo(t, s2, todoID).Supervision.ResumedAt == nil ||
						len(readTodoReceipts(t, database, todoID)) > receiptsBefore {
						return true
					}
					hub.mu.Lock()
					defer hub.mu.Unlock()
					return slices.Contains(hub.readSIDs, peer)
				})
				cancel()
				<-done
				s2.Close()
				mid := readStaleTodo(t, s2, todoID)
				if dOpen, rOpen := hub.judgeCalls.Load()-before, len(readTodoReceipts(t, database, todoID))-receiptsBefore; dOpen != 0 || rOpen != 0 || mid.Supervision.ResumedAt == nil {
					t.Fatalf("%s: settled while peer native turn was still open: judge_delta=%d new_receipts=%d resumed_cleared=%v state=%q",
						tc.name, dOpen, rOpen, mid.Supervision.ResumedAt == nil, mid.Supervision.State)
				}

				// Peer closes its turn now and reports TurnEnded on a fresh restarted Service so no prior
				// recoverTurn goroutine is in flight.
				s3 := rr5Restart(t, hub, database, true)
				t3 := time.Now().UTC().Add(3 * time.Second)
				closedPeer := append([]proto.Item(nil), peerItems...)
				if !tc.withReply {
					closedPeer = append(closedPeer,
						proto.Item{ID: "a-agy", Role: "assistant", Kind: proto.KindText, Text: "Suite passed.", TS: t3.Add(-time.Second)})
				}
				closedPeer = append(closedPeer,
					proto.Item{ID: "e-agy#turn_duration", Role: "system", Kind: "turn_duration", TS: t3,
						TurnDuration: &proto.TurnDuration{Source: "agy_turn_end", ParentUUID: "a-agy", UserItemID: "u-agy"}})
				hub.setItems(peer, closedPeer...)
				qD.UpdatedAt, qD.Rev = t3, 7
				hub.setSessions("box", pD, qD)
				s3.TurnEnded(ctx, assistant.SessionRef{MachineID: "box", SessionID: peer})
				waitSettleUntil(t, "judged once after peer closed", 6*time.Second, func() bool {
					cur := readStaleTodo(t, s3, todoID)
					return hub.judgeCalls.Load()-before >= 1 && cur.Supervision.ResumedAt == nil && cur.Supervision.State == "pending_review"
				})
				runSupervisionSweeps(t, s3, hub.settleIntegrationHub, 2)
				if delta := hub.judgeCalls.Load() - before; delta != 1 {
					t.Fatalf("%s: judged %d times after peer closed, want exactly 1", tc.name, delta)
				}
			} else {
				runCtx, cancel := context.WithCancel(ctx)
				done := make(chan struct{})
				go func() {
					defer close(done)
					s2.Run(runCtx)
				}()
				waitSettleUntil(t, "control judged once with closed agy peer", 6*time.Second, func() bool {
					cur := readStaleTodo(t, s2, todoID)
					return hub.judgeCalls.Load()-before >= 1 && cur.Supervision.ResumedAt == nil && cur.Supervision.State == "pending_review"
				})
				cancel()
				<-done
				runSupervisionSweeps(t, s2, hub.settleIntegrationHub, 2)
				if delta := hub.judgeCalls.Load() - before; delta != 1 {
					t.Fatalf("%s: judged %d times, want exactly 1", tc.name, delta)
				}
			}
		})
	}
}
