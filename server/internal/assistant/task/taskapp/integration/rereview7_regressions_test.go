package integration_test

import (
	"context"
	"encoding/json"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/devices"
	"github.com/nwverse/persona/server/internal/proto"
)

type rr7FailSIDHub struct {
	*rrHub
	fmu       sync.Mutex
	failSID   string
	failCount int
}

func (h *rr7FailSIDHub) DeviceCall(ctx context.Context, p assistant.DeviceCall) (json.RawMessage, error) {
	if p.Method == assistantwire.DeviceSessionItems {
		var args struct {
			SessionID string `json:"session_id"`
		}
		raw, _ := json.Marshal(p.Params)
		_ = json.Unmarshal(raw, &args)
		h.fmu.Lock()
		fail := h.failSID != "" && h.failSID == args.SessionID
		if fail {
			h.failCount++
		}
		h.fmu.Unlock()
		if fail {
			return nil, errors.New("session.items: transcript unreadable")
		}
	}
	return h.rrHub.DeviceCall(ctx, p)
}

// N7-1 (R7-A): when an Antigravity (agy) peer's turn ended in a non-retryable model error (legacy
// transcript without agy_turn_end) and the parent finished while the hub restarted, sweep recovery
// must take the round up and emit the interrupted receipt instead of stalling forever.
func TestRR7AgyPeerModelErrorSweep(t *testing.T) {
	restore := assistant.SetSuperviseTimings(10*time.Millisecond, 50*time.Millisecond, 50*time.Millisecond)
	t.Cleanup(restore)

	const apiErr = `API Error: 400 {"type":"error","error":{"type":"invalid_request_error","message":"prompt is too long"}}`
	for _, status := range []string{proto.StatusDone, proto.StatusIdle} {
		t.Run("agy model error row "+status, func(t *testing.T) {
			s, hub, database, todoID, parentID := setupRRTaskWithDB(t, true)
			ctx := t.Context()
			runDoneCheck(t, s, todoID)
			waitSettleUntil(t, "round 1 pending_review", 3*time.Second, func() bool {
				return readStaleTodo(t, s, todoID).Supervision.State == "pending_review"
			})
			peer := "01a27901-rr7-agyerr"
			conn1 := time.Now().UTC().Add(-2 * time.Minute)
			rr5LinkPeer(t, s, todoID, "box", peer, "Agy helper", "box/"+parentID, "agy", "")
			pW := rr5Codex(parentID, "box", "Codex parent", proto.StatusWorking, proto.StateWorking, conn1, 70)
			qW := rr6Agy(peer, "box", "Agy helper", proto.StatusWorking, proto.StateWorking, conn1, 5)
			hub.setSessions("box", pW, qW)
			rr5NodeSessions(s, "box", pW, qW)
			waitSettleUntil(t, "round 2 resumed", 3*time.Second, func() bool {
				return readStaleTodo(t, s, todoID).Supervision.ResumedAt != nil
			})
			before := hub.judgeCalls.Load()
			s.Close()
			rr5BackdateLedger(t, database)
			_, i0 := rr4CountReceipts(t, database, todoID)

			now := time.Now().UTC()
			pAt := now.Add(2 * time.Second)
			hub.setItems(parentID, closedCodexItems(pAt, "rr7a-parent-end", "Parent finished all criteria.")...)
			pD := rr5Codex(parentID, "box", "Codex parent", proto.StatusDone, proto.StateUnread, pAt, 71)
			qAt := now.Add(-20 * time.Second)
			// Legacy agy error transcript without agy_turn_end.
			hub.setItems(peer,
				proto.Item{ID: "s0#0", Role: "user", Kind: proto.KindText, Text: "Run the integration suite", TS: qAt.Add(-5 * time.Second)},
				proto.Item{ID: "s1#0", Role: "assistant", Kind: proto.KindText, Text: "Working", TS: qAt.Add(-4 * time.Second)},
				proto.Item{ID: "s1#1", Role: "assistant", Kind: proto.KindToolUse, Text: "run_command", TS: qAt.Add(-4 * time.Second)},
				proto.Item{ID: "s2#0", Role: "assistant", Kind: proto.KindText, Text: apiErr, TS: qAt.Add(-3 * time.Second)},
			)
			qD := rr6Agy(peer, "box", "Agy helper", status, proto.StateIdle, qAt, 6)
			qD.TurnError = apiErr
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
			waitSettleUntil(t, "sweep takes up round with error-ended agy peer", 6*time.Second, func() bool {
				_, iNow := rr4CountReceipts(t, database, todoID)
				return iNow > i0 || hub.judgeCalls.Load() > before
			})
			cancel()
			<-done

			_, i1 := rr4CountReceipts(t, database, todoID)
			if i1 <= i0 && hub.judgeCalls.Load() == before {
				t.Fatalf("row=%s: error-ended agy peer left round permanently stuck (interrupted %d->%d judge_delta=%d)",
					status, i0, i1, hub.judgeCalls.Load()-before)
			}
		})
	}
}

// L7-1 / N8-1: an unknown named runtime (not in KnownNoNativeTurnEnd) must stay fail-closed on sweep
// recovery when its transcript cannot be read or when a prior turn wrote turn_duration and the current turn is open.
func TestRR7UnknownRuntimePeerFailClosed(t *testing.T) {
	restore := assistant.SetSuperviseTimings(10*time.Millisecond, 50*time.Millisecond, 50*time.Millisecond)
	t.Cleanup(restore)

	for _, unreadable := range []bool{false, true} {
		name := "open with prior turn_duration"
		if unreadable {
			name = "transcript unreadable"
		}
		t.Run(name, func(t *testing.T) {
			s, hub, database, todoID, parentID := setupRRTaskWithDB(t, true)
			runDoneCheck(t, s, todoID)
			waitSettleUntil(t, "round 1 pending_review", 3*time.Second, func() bool {
				return readStaleTodo(t, s, todoID).Supervision.State == "pending_review"
			})
			peer := "01a27901-rr7-unknown"
			conn1 := time.Now().UTC().Add(-2 * time.Minute)
			rr5LinkPeer(t, s, todoID, "box", peer, "Future helper", "box/"+parentID, "future_native", "")
			pW := rr5Codex(parentID, "box", "Codex parent", proto.StatusWorking, proto.StateWorking, conn1, 70)
			qW := rr6Agy(peer, "box", "Future helper", proto.StatusWorking, proto.StateWorking, conn1, 5)
			qW.Agent = "future_native"
			hub.setSessions("box", pW, qW)
			rr5NodeSessions(s, "box", pW, qW)
			waitSettleUntil(t, "round 2 resumed", 3*time.Second, func() bool {
				return readStaleTodo(t, s, todoID).Supervision.ResumedAt != nil
			})
			before := hub.judgeCalls.Load()
			s.Close()
			rr5BackdateLedger(t, database)
			receiptsBefore := len(readTodoReceipts(t, database, todoID))

			now := time.Now().UTC()
			pAt := now.Add(2 * time.Second)
			hub.setItems(parentID, closedCodexItems(pAt, "rr7f-parent-end", "Parent finished.")...)
			pD := rr5Codex(parentID, "box", "Codex parent", proto.StatusDone, proto.StateUnread, pAt, 71)
			qAt := now.Add(-20 * time.Second)
			hub.setItems(peer,
				proto.Item{ID: "u-prev", Role: "user", Kind: proto.KindText, Text: "Round 1", TS: qAt.Add(-30 * time.Second)},
				proto.Item{ID: "a-prev", Role: "assistant", Kind: proto.KindText, Text: "Round 1 done.", TS: qAt.Add(-25 * time.Second)},
				proto.Item{ID: "e-prev#turn_duration", Role: "system", Kind: "turn_duration", TS: qAt.Add(-20 * time.Second),
					TurnDuration: &proto.TurnDuration{TurnID: "prev"}},
				proto.Item{ID: "u-f", Role: "user", Kind: proto.KindText, Text: "Do work", TS: qAt.Add(-5 * time.Second)},
				proto.Item{ID: "t-f", Role: "assistant", Kind: proto.KindToolUse, Text: "run_command", TS: qAt.Add(-4 * time.Second)},
			)
			qD := rr6Agy(peer, "box", "Future helper", proto.StatusDone, proto.StateIdle, qAt, 6)
			qD.Agent = "future_native"
			hub.setSessions("box", pD, qD)
			hub.setConnectedAt("box", time.Now().UTC())

			failHub := &rr7FailSIDHub{rrHub: hub}
			if unreadable {
				failHub.failSID = peer
			}
			base := &settleIntegrationDevices{Devices: devices.New(devices.Options{}), hub: hub.settleIntegrationHub}
			s2 := assistant.New(assistant.Options{
				Hub:     failHub,
				Store:   func() assistant.Store { return database },
				Devices: &rrDevices{settleIntegrationDevices: base, rr: hub},
				Logf:    safeTestLogf(t),
			})
			t.Cleanup(s2.Close)
			rr5NodeSessions(s2, "box", pD, qD)

			hub.mu.Lock()
			hub.readSIDs = nil
			hub.mu.Unlock()
			var inspectedAt int64 = -1
			runCtx, cancel := context.WithCancel(t.Context())
			done := make(chan struct{})
			go func() {
				defer close(done)
				s2.Run(runCtx)
			}()
			waitSettleUntil(t, "sweep inspected unknown runtime peer", 5*time.Second, func() bool {
				if hub.judgeCalls.Load() > before || len(readTodoReceipts(t, database, todoID)) > receiptsBefore ||
					readStaleTodo(t, s2, todoID).Supervision.ResumedAt == nil {
					return true
				}
				if inspectedAt < 0 {
					inspected := false
					if unreadable {
						failHub.fmu.Lock()
						inspected = failHub.failCount >= 1
						failHub.fmu.Unlock()
					} else {
						hub.mu.Lock()
						for _, sid := range hub.readSIDs {
							if sid == peer {
								inspected = true
								break
							}
						}
						hub.mu.Unlock()
					}
					if !inspected {
						return false
					}
					inspectedAt = hub.listCalls.Load()
					return false
				}
				return hub.listCalls.Load()-inspectedAt >= 8
			})
			cancel()
			<-done
			s2.Close()
			cur := readStaleTodo(t, s2, todoID)
			if d, r := hub.judgeCalls.Load()-before, len(readTodoReceipts(t, database, todoID))-receiptsBefore; d != 0 || r != 0 || cur.Supervision.ResumedAt == nil {
				t.Fatalf("%s: unknown runtime peer bypassed fail-closed guard: judge_delta=%d new_receipts=%d resumed_cleared=%v",
					name, d, r, cur.Supervision.ResumedAt == nil)
			}
		})
	}
}
