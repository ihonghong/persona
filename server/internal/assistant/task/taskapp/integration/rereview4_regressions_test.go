package integration_test

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/transcript"
)

func rr4CountReceipts(t *testing.T, database *db.DB, todoID string) (done, interrupted int) {
	t.Helper()
	for _, rb := range readTodoReceipts(t, database, todoID) {
		switch rb.State {
		case "done":
			done++
		case "interrupted":
			interrupted++
		}
	}
	return done, interrupted
}

func rr4RunSupervision(t *testing.T, s *assistant.Service, hub *rrHub, minSweeps int64) {
	t.Helper()
	runSupervisionSweeps(t, s, hub.settleIntegrationHub, minSweeps)
}

// N4-1: a late native abort notice arriving after a round was already judged (pending_review, resumed_at nil)
// must never reopen the task via taskStartMissed, re-judge, or emit a spurious interrupted receipt.
// Also covers closed/accepted tasks, post-restart TurnEnded (unheard==""), and stale delayed receipt rechecks.
func TestRR4A1AbortAfterJudged(t *testing.T) {
	restore := assistant.SetSuperviseTimings(10*time.Millisecond, 50*time.Millisecond, 50*time.Millisecond)
	t.Cleanup(restore)

	t.Run("pending_review sweep", func(t *testing.T) {
		s, hub, database, todoID, parentID := setupRRTaskWithDB(t, false)
		ctx := t.Context()
		runDoneCheck(t, s, todoID)
		waitSettleUntil(t, "round 1 pending_review", 3*time.Second, func() bool {
			return readStaleTodo(t, s, todoID).Supervision.State == "pending_review"
		})
		s.TurnStarted(ctx, assistant.SessionRef{MachineID: "box", SessionID: parentID})
		waitSettleUntil(t, "round 2 resumed_at set", 3*time.Second, func() bool {
			return readStaleTodo(t, s, todoID).Supervision.ResumedAt != nil
		})
		callsBefore := hub.judgeCalls.Load()
		t2 := time.Now().UTC()
		closed := closedCodexItems(t2, "r2", "Round 2 all criteria done.")
		hub.setItems(parentID, closed...)
		row := proto.Session{
			SessionID: parentID, MachineID: "box", Agent: "codex", SourceKind: "codex_app_server",
			Title: "Codex parent", Status: proto.StatusDone, State: proto.StateUnread, Cwd: "/code/app",
			Capabilities: &proto.SessionCapabilities{Read: true, Send: true}, LastText: "Round 2 all criteria done.", UpdatedAt: t2, Rev: 31,
		}
		hub.setSessions("box", row)
		s.TurnEnded(ctx, assistant.SessionRef{MachineID: "box", SessionID: parentID})
		waitSettleUntil(t, "round 2 judged", 5*time.Second, func() bool {
			cur := readStaleTodo(t, s, todoID)
			return cur.Supervision.ResumedAt == nil && cur.Supervision.State == "pending_review" && hub.judgeCalls.Load()-callsBefore >= 1
		})
		_, i0 := rr4CountReceipts(t, database, todoID)

		// Late native abort notice for the same session after round 2 closed, with no new user prompt.
		t3 := t2.Add(2 * time.Second)
		late := append(append([]proto.Item(nil), closed...),
			proto.Item{ID: "n-late", Role: "system", Kind: proto.KindNotice, Text: transcript.InterruptedNotice, TS: t3})
		hub.setItems(parentID, late...)
		row.UpdatedAt, row.Rev = t3, 32
		hub.setSessions("box", row)
		s.TurnEnded(ctx, assistant.SessionRef{MachineID: "box", SessionID: parentID})
		rr4RunSupervision(t, s, hub, 8)

		cur := readStaleTodo(t, s, todoID)
		_, i1 := rr4CountReceipts(t, database, todoID)
		if delta := hub.judgeCalls.Load() - callsBefore; delta != 1 {
			t.Fatalf("judged %d times, want exactly 1", delta)
		}
		if cur.Supervision.State != "pending_review" {
			t.Fatalf("state %q after late abort, want pending_review", cur.Supervision.State)
		}
		if cur.Supervision.ResumedAt != nil {
			t.Fatalf("resumed_at unexpectedly reopened to %v", *cur.Supervision.ResumedAt)
		}
		if i1 != i0 {
			t.Fatalf("unexpected new interrupted receipts after judged round: %d -> %d", i0, i1)
		}
	})

	t.Run("accepted closed stays closed", func(t *testing.T) {
		s, hub, database, todoID, parentID := setupRRTaskWithDB(t, false)
		ctx := t.Context()
		runDoneCheck(t, s, todoID)
		waitSettleUntil(t, "round 1 pending_review", 3*time.Second, func() bool {
			return readStaleTodo(t, s, todoID).Supervision.State == "pending_review"
		})
		if _, err := runToolOn(t, s, "server", "main0001", "task_review", map[string]any{
			"todo_id": todoID, "verdict": "accepted", "note": "verified", "checks": acceptChecks(),
		}); err != nil {
			t.Fatalf("accept task: %v", err)
		}
		waitSettleUntil(t, "task closed after accept", 3*time.Second, func() bool {
			return readStaleTodo(t, s, todoID).DoneAt != nil
		})
		callsBefore := hub.judgeCalls.Load()
		_, i0 := rr4CountReceipts(t, database, todoID)

		t3 := time.Now().UTC().Add(2 * time.Second)
		late := append(closedCodexItems(t3.Add(-time.Second), "r1", "Round 1 done."),
			proto.Item{ID: "n-late-acc", Role: "system", Kind: proto.KindNotice, Text: transcript.InterruptedNotice, TS: t3})
		hub.setItems(parentID, late...)
		hub.setSessions("box", proto.Session{
			SessionID: parentID, MachineID: "box", Agent: "codex", SourceKind: "codex_app_server",
			Title: "Codex parent", Status: proto.StatusDone, State: proto.StateUnread, Cwd: "/code/app", UpdatedAt: t3, Rev: 40,
		})
		s.TurnEnded(ctx, assistant.SessionRef{MachineID: "box", SessionID: parentID})
		rr4RunSupervision(t, s, hub, 6)

		cur := readStaleTodo(t, s, todoID)
		_, i1 := rr4CountReceipts(t, database, todoID)
		if cur.DoneAt == nil {
			t.Fatal("accepted task was reopened by late native abort")
		}
		if delta := hub.judgeCalls.Load() - callsBefore; delta != 0 {
			t.Fatalf("accepted task re-judged %d times, want 0", delta)
		}
		if i1 != i0 {
			t.Fatalf("accepted task got new interrupted receipts: %d -> %d", i0, i1)
		}
	})

	t.Run("post restart TurnEnded late abort refused", func(t *testing.T) {
		s, hub, database, todoID, parentID := setupRRTaskWithDB(t, false)
		ctx := t.Context()
		runDoneCheck(t, s, todoID)
		waitSettleUntil(t, "round 1 pending_review", 3*time.Second, func() bool {
			return readStaleTodo(t, s, todoID).Supervision.State == "pending_review"
		})
		s.Close()
		callsBefore := hub.judgeCalls.Load()
		_, i0 := rr4CountReceipts(t, database, todoID)

		s2 := assistant.New(assistant.Options{
			Hub:   hub,
			Store: func() assistant.Store { return database },
			Logf:  safeTestLogf(t),
		})
		t.Cleanup(s2.Close)
		t3 := time.Now().UTC().Add(2 * time.Second)
		late := append(closedCodexItems(t3.Add(-time.Second), "r1", "Round 1 done."),
			proto.Item{ID: "n-late-restart", Role: "system", Kind: proto.KindNotice, Text: transcript.InterruptedNotice, TS: t3})
		hub.setItems(parentID, late...)
		hub.setSessions("box", proto.Session{
			SessionID: parentID, MachineID: "box", Agent: "codex", SourceKind: "codex_app_server",
			Title: "Codex parent", Status: proto.StatusDone, State: proto.StateUnread, Cwd: "/code/app", UpdatedAt: t3, Rev: 41,
		})
		s2.TurnEnded(ctx, assistant.SessionRef{MachineID: "box", SessionID: parentID})
		rr4RunSupervision(t, s2, hub, 6)

		cur := readStaleTodo(t, s2, todoID)
		_, i1 := rr4CountReceipts(t, database, todoID)
		if delta := hub.judgeCalls.Load() - callsBefore; delta != 0 {
			t.Fatalf("post-restart late abort judged %d times, want 0", delta)
		}
		if cur.Supervision.State != "pending_review" || cur.Supervision.ResumedAt != nil {
			t.Fatalf("post-restart late abort mutated supervision: state=%q resumed_at=%v", cur.Supervision.State, cur.Supervision.ResumedAt)
		}
		if i1 != i0 {
			t.Fatalf("post-restart late abort emitted interrupted receipt: %d -> %d", i0, i1)
		}
	})

	t.Run("stale delayed receipt recheck after judged is dropped", func(t *testing.T) {
		s, hub, database, todoID, parentID := setupRRTaskWithDB(t, false)
		ctx := t.Context()
		runDoneCheck(t, s, todoID)
		waitSettleUntil(t, "round 1 pending_review", 3*time.Second, func() bool {
			return readStaleTodo(t, s, todoID).Supervision.State == "pending_review"
		})
		code, rawTodos := resumeHTTPJSON(t, s, "GET", "/api/v1/todos", nil)
		if code != 200 {
			t.Fatalf("GET /api/v1/todos: status %d", code)
		}
		var list struct {
			Todos []struct {
				ID     string `json:"id"`
				Agents []struct {
					LinkedAt time.Time `json:"linked_at"`
				} `json:"agents"`
			} `json:"todos"`
		}
		if err := json.Unmarshal(rawTodos, &list); err != nil {
			t.Fatal(err)
		}
		var linkedAt time.Time
		for _, td := range list.Todos {
			if td.ID == todoID && len(td.Agents) > 0 {
				linkedAt = td.Agents[0].LinkedAt.Truncate(time.Microsecond)
				break
			}
		}
		if linkedAt.IsZero() {
			t.Fatalf("todo %s missing linked_at", todoID)
		}
		s.Close()
		callsBefore := hub.judgeCalls.Load()
		_, i0 := rr4CountReceipts(t, database, todoID)

		// Seed a stale normal receipt recheck (not reconnect_confirm) due immediately while task is pending_review.
		if err := database.PutSetting(ctx, "assistant.delayed_waits", map[string]any{
			"revision": 1,
			"waits": []map[string]any{{
				"id":   "stale-recheck-after-judged",
				"kind": "task_receipt_recheck",
				"at":   time.Now().UTC().Add(-time.Minute).Format(time.RFC3339Nano),
				"receipt": map[string]any{
					"machine_id": "box",
					"session_id": parentID,
					"todo_id":    todoID,
					"linked_at":  linkedAt.Format(time.RFC3339Nano),
				},
			}},
		}); err != nil {
			t.Fatalf("seed stale receipt recheck: %v", err)
		}
		t3 := time.Now().UTC().Add(2 * time.Second)
		late := append(closedCodexItems(t3.Add(-time.Second), "r1", "Round 1 done."),
			proto.Item{ID: "n-late-recheck", Role: "system", Kind: proto.KindNotice, Text: transcript.InterruptedNotice, TS: t3})
		hub.setItems(parentID, late...)
		hub.setSessions("box", proto.Session{
			SessionID: parentID, MachineID: "box", Agent: "codex", SourceKind: "codex_app_server",
			Title: "Codex parent", Status: proto.StatusDone, State: proto.StateUnread, Cwd: "/code/app", UpdatedAt: t3, Rev: 42,
		})

		s2 := assistant.New(assistant.Options{
			Hub:   hub,
			Store: func() assistant.Store { return database },
			Logf:  safeTestLogf(t),
		})
		t.Cleanup(s2.Close)
		runCtx, cancel := context.WithCancel(ctx)
		done := make(chan struct{})
		go func() {
			defer close(done)
			s2.Run(runCtx)
		}()
		waitSettleUntil(t, "stale receipt recheck consumed", 5*time.Second, func() bool {
			var raw json.RawMessage
			if ok, err := database.Setting(ctx, "assistant.delayed_waits", &raw); err != nil || !ok {
				return false
			}
			var doc struct {
				Waits []map[string]any `json:"waits"`
			}
			return json.Unmarshal(raw, &doc) == nil && len(doc.Waits) == 0
		})
		cancel()
		<-done

		after := readStaleTodo(t, s2, todoID)
		_, i1 := rr4CountReceipts(t, database, todoID)
		if delta := hub.judgeCalls.Load() - callsBefore; delta != 0 {
			t.Fatalf("stale receipt recheck re-judged %d times, want 0", delta)
		}
		if after.Supervision.State != "pending_review" || after.Supervision.ResumedAt != nil {
			t.Fatalf("stale receipt recheck mutated supervision: state=%q resumed_at=%v", after.Supervision.State, after.Supervision.ResumedAt)
		}
		if i1 != i0 {
			t.Fatalf("stale receipt recheck emitted interrupted receipt: %d -> %d", i0, i1)
		}
	})
}

func runRR4S1LiveChildOpenParent(t *testing.T, failFirst bool) {
	restore := assistant.SetSuperviseTimings(10*time.Millisecond, 50*time.Millisecond, 50*time.Millisecond)
	t.Cleanup(restore)

	s, hub, database, todoID, parentID := setupRRTaskWithDB(t, true)
	ctx := t.Context()
	childID := "01a27901-s1-live-child"

	runDoneCheck(t, s, todoID)
	waitSettleUntil(t, "round 1 pending_review", 3*time.Second, func() bool {
		return readStaleTodo(t, s, todoID).Supervision.State == "pending_review"
	})
	linkSpawnedChild(t, s, todoID, "box", childID, "Live child", "box/"+parentID)

	conn1 := time.Now().UTC().Add(-2 * time.Minute)
	hub.setConnectedAt("box", conn1)
	cWork := proto.Session{
		SessionID: childID, MachineID: "box", Agent: "codex", SourceKind: "codex_app_server",
		Title: "Live child", Status: proto.StatusWorking, State: proto.StateWorking, Cwd: "/code/app", UpdatedAt: conn1, Rev: 20,
	}
	pWork := proto.Session{
		SessionID: parentID, MachineID: "box", Agent: "codex", SourceKind: "codex_app_server",
		Title: "Codex parent", Status: proto.StatusWorking, State: proto.StateWorking, Cwd: "/code/app", UpdatedAt: conn1, Rev: 70,
	}
	hub.setSessions("box", cWork, pWork)
	raw1, _ := json.Marshal(map[string]any{"sessions": []proto.Session{cWork, pWork}})
	s.NodeEvent("box", "sessions.changed", raw1)
	waitSettleUntil(t, "round 2 resumed_at set", 3*time.Second, func() bool {
		return readStaleTodo(t, s, todoID).Supervision.ResumedAt != nil
	})

	callsBefore := hub.judgeCalls.Load()
	conn2 := time.Now().UTC()
	hub.setConnectedAt("box", conn2)
	hub.setItems(childID, closedCodexItems(conn2, "s1-child-end", "Child finished.")...)
	hub.setItems(parentID, openCodexItems(conn2, "Parent still working")...)
	if failFirst {
		hub.failItemsCount.Store(1)
	}
	cDone := proto.Session{
		SessionID: childID, MachineID: "box", Agent: "codex", SourceKind: "codex_app_server",
		Title: "Live child", Status: proto.StatusDone, State: proto.StateIdle, Cwd: "/code/app",
		UpdatedAt: conn2.Add(time.Second), Rev: 21,
	}
	pDone := proto.Session{
		SessionID: parentID, MachineID: "box", Agent: "codex", SourceKind: "codex_app_server",
		Title: "Codex parent", Status: proto.StatusDone, State: proto.StateUnread, Cwd: "/code/app",
		UpdatedAt: conn2, Rev: 71,
	}
	readsBefore := hub.itemReads.Load()
	hub.setSessions("box", cDone, pDone)
	raw2, _ := json.Marshal(map[string]any{"sessions": []proto.Session{cDone, pDone}})
	s.NodeEvent("box", "sessions.changed", raw2)

	if failFirst {
		var doc struct {
			Revision int64            `json:"revision"`
			Waits    []map[string]any `json:"waits"`
		}
		waitSettleUntil(t, "reconnect_confirm persisted", 3*time.Second, func() bool {
			var raw json.RawMessage
			ok, err := database.Setting(ctx, "assistant.delayed_waits", &raw)
			return err == nil && ok && json.Unmarshal(raw, &doc) == nil && len(doc.Waits) > 0
		})
		for i := range doc.Waits {
			doc.Waits[i]["at"] = time.Now().UTC().Add(-time.Minute).Format(time.RFC3339Nano)
		}
		if err := database.PutSetting(ctx, "assistant.delayed_waits", doc); err != nil {
			t.Fatal(err)
		}
	}

	// Run the live supervision loop: watchTurn -> recoverTurn / recoverUnjudgedResumed -> settleTurn(unheard)
	// must verify the open parent peer and NOT judge while the parent's transcript has no native end.
	runCtx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		s.Run(runCtx)
	}()
	waitSettleUntil(t, "supervision sweep inspected open parent peer", 5*time.Second, func() bool {
		if failFirst {
			var raw json.RawMessage
			if ok, err := database.Setting(ctx, "assistant.delayed_waits", &raw); err == nil && ok {
				var curDoc struct {
					Waits []map[string]any `json:"waits"`
				}
				if json.Unmarshal(raw, &curDoc) == nil && len(curDoc.Waits) > 0 {
					return false
				}
			}
		}
		return hub.itemReads.Load()-readsBefore >= 2
	})
	cancel()
	<-done
	runSupervisionSweeps(t, s, hub.settleIntegrationHub, 2)

	if delta := hub.judgeCalls.Load() - callsBefore; delta != 0 {
		t.Fatalf("supervision sweep judged task while live parent transcript was still open: delta=%d want 0", delta)
	}
	if cur := readStaleTodo(t, s, todoID); cur.Supervision.ResumedAt == nil {
		t.Fatalf("resumed_at cleared while live parent transcript was still open: %+v", cur.Supervision)
	}

	// Positive control: once the parent closes its turn, the task settles and judges exactly once.
	t3 := time.Now().UTC().Add(2 * time.Second)
	hub.setItems(parentID, closedCodexItems(t3, "s1-parent-end", "Parent finished all criteria.")...)
	pDone.UpdatedAt, pDone.Rev = t3, 72
	hub.setSessions("box", cDone, pDone)
	s.TurnEnded(ctx, assistant.SessionRef{MachineID: "box", SessionID: parentID})
	waitSettleUntil(t, "settled once after parent closes", 5*time.Second, func() bool {
		cur := readStaleTodo(t, s, todoID)
		return cur.Supervision.ResumedAt == nil && cur.Supervision.State == "pending_review"
	})

	if delta := hub.judgeCalls.Load() - callsBefore; delta != 1 {
		t.Fatalf("expected exactly 1 judgment after parent closed, got delta=%d", delta)
	}
}

// S-1: reconnect batch with live newer closed child + open parent and initial read failure, with supervision loop running.
func TestRR4C1bLiveChildFirstReadFails(t *testing.T) { runRR4S1LiveChildOpenParent(t, true) }

// S-1: reconnect batch with live newer closed child + open parent and no read failure, with supervision loop running.
func TestRR4C1cLiveChildNoReadFailure(t *testing.T) { runRR4S1LiveChildOpenParent(t, false) }
