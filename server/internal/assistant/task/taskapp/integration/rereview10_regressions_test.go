package integration_test

import (
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/transcript"
)

func rr10StoppedBetweenToolAndAnswer(at time.Time) []proto.Item {
	return []proto.Item{
		{ID: "c0", Role: "user", Kind: proto.KindText, Text: "Run the integration suite", TS: at.Add(-9 * time.Second)},
		{ID: "c1", Role: "assistant", Kind: proto.KindText, Text: "Running it", TS: at.Add(-8 * time.Second)},
		{ID: "c2", Role: "assistant", Kind: proto.KindToolUse, Text: "Bash", TS: at.Add(-8 * time.Second)},
		{ID: "c3", Role: "system", Kind: proto.KindNotice, Text: transcript.InterruptedNotice, TS: at.Add(-7 * time.Second)},
	}
}

// Single-agent Codex task stopped between a tool call and its answer on round 2:
// owner Re-check (POST done-check {"apply":true}) on real Postgres must keep main's
// behavior (0 judge model calls, no transition to pending_review, resumed_at kept).
func TestRR10SingleAgentRecheckPostgres(t *testing.T) {
	restore := assistant.SetSuperviseTimings(10*time.Millisecond, 50*time.Millisecond, 50*time.Millisecond)
	t.Cleanup(restore)

	s, hub, database, todoID, parentID := setupRRTaskWithDB(t, true)
	runDoneCheck(t, s, todoID)
	waitSettleUntil(t, "round 1 pending_review", 3*time.Second, func() bool {
		return readStaleTodo(t, s, todoID).Supervision.State == "pending_review"
	})

	conn1 := time.Now().UTC().Add(-2 * time.Minute)
	pW := rr5Codex(parentID, "box", "Codex parent", proto.StatusWorking, proto.StateWorking, conn1, 70)
	hub.setSessions("box", pW)
	rr5NodeSessions(s, "box", pW)
	waitSettleUntil(t, "round 2 resumed", 3*time.Second, func() bool {
		return readStaleTodo(t, s, todoID).Supervision.ResumedAt != nil
	})
	s.Close()
	rr5BackdateLedger(t, database)

	pAt := time.Now().UTC().Add(10 * time.Second)
	hub.setItems(parentID, rr10StoppedBetweenToolAndAnswer(pAt)...)
	pD := rr5Codex(parentID, "box", "Codex parent", proto.StatusDone, proto.StateUnread, pAt, 71)
	hub.setSessions("box", pD)
	hub.setConnectedAt("box", time.Now().UTC())
	s2 := rr5Restart(t, hub, database, true)
	rr5NodeSessions(s2, "box", pD)
	defer s2.Close()

	before := hub.judgeCalls.Load()
	code, body := resumeHTTPJSON(t, s2, http.MethodPost, "/api/v1/todos/"+todoID+"/done-check", map[string]any{"apply": true})
	cur := readStaleTodo(t, s2, todoID)
	calls := hub.judgeCalls.Load() - before
	var resp struct {
		Verdict string `json:"verdict"`
		Replies int    `json:"replies"`
	}
	if err := json.Unmarshal(body, &resp); err != nil {
		t.Fatalf("decode done-check response: %v body=%s", err, string(body))
	}
	if code != http.StatusOK || calls != 0 || resp.Verdict != "unsure" || resp.Replies != 0 {
		t.Fatalf("single-agent interrupted Re-check: http=%d judge_calls=%d resp=%+v body=%s", code, calls, resp, string(body))
	}
	if cur.Supervision.State == "pending_review" || cur.DoneAt != nil {
		t.Fatalf("single-agent interrupted Re-check moved task to pending_review/done: state=%q done=%v", cur.Supervision.State, cur.DoneAt != nil)
	}
}

// Same session linked twice through an alias must count as one distinct active agent
// and keep main's single-agent hold during sweeps when stopped between tool and answer.
func TestRR10AliasLinkedSingleSessionHoldSweep(t *testing.T) {
	restore := assistant.SetSuperviseTimings(10*time.Millisecond, 50*time.Millisecond, 50*time.Millisecond)
	t.Cleanup(restore)

	s, hub, database, todoID, parentID := setupRRTaskWithDB(t, true)
	runDoneCheck(t, s, todoID)
	waitSettleUntil(t, "round 1 pending_review", 3*time.Second, func() bool {
		return readStaleTodo(t, s, todoID).Supervision.State == "pending_review"
	})

	aliasID := "01a2a010-rr10-alias"
	rr5LinkPeer(t, s, todoID, "box", aliasID, "Parent alias", "box/"+parentID, "codex", "")
	conn1 := time.Now().UTC().Add(-2 * time.Minute)
	pW := rr5Codex(parentID, "box", "Codex parent", proto.StatusWorking, proto.StateWorking, conn1, 70)
	pW.SetAliases([]string{aliasID})
	hub.setSessions("box", pW)
	rr5NodeSessions(s, "box", pW)
	waitSettleUntil(t, "round 2 resumed", 3*time.Second, func() bool {
		return readStaleTodo(t, s, todoID).Supervision.ResumedAt != nil
	})
	s.Close()
	rr5BackdateLedger(t, database)
	d0, i0 := rr4CountReceipts(t, database, todoID)

	pAt := time.Now().UTC().Add(10 * time.Second)
	hub.setItems(parentID, rr10StoppedBetweenToolAndAnswer(pAt)...)
	pD := rr5Codex(parentID, "box", "Codex parent", proto.StatusDone, proto.StateUnread, pAt, 71)
	pD.SetAliases([]string{aliasID})
	hub.setSessions("box", pD)
	hub.setConnectedAt("box", time.Now().UTC())
	s2 := rr5Restart(t, hub, database, true)
	rr5NodeSessions(s2, "box", pD)
	defer s2.Close()

	beforeJudge := hub.judgeCalls.Load()
	runSupervisionSweeps(t, s2, hub.settleIntegrationHub, 5)
	d1, i1 := rr4CountReceipts(t, database, todoID)
	cur := readStaleTodo(t, s2, todoID)
	if d1 != d0 || i1 != i0 || hub.judgeCalls.Load() != beforeJudge || cur.Supervision.ResumedAt == nil {
		t.Fatalf("alias-duplicated single session settled unexpectedly: done=%d interrupted=%d judge=%d resumed=%v",
			d1-d0, i1-i0, hub.judgeCalls.Load()-beforeJudge, cur.Supervision.ResumedAt != nil)
	}
}
