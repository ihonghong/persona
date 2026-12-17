package larkxdm

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

func TestStartFullSessionOpensNormalSessionAndExposesReplyTool(t *testing.T) {
	s, h, _ := newTestService("all_confirm")
	delete(s.book.records, "u_guest/oc_dm")
	h.startReturnID = func(testStartCall) string { return "sess_runtime_full" }

	turn := basePhase1Turn()
	turn.Mode = "all_confirm"
	turn.Review = "model_and_rules"
	turn.FullSession = true
	turn.OwnerNote = "GLOBAL NOTE"
	turn.VisitorRules = "ONLY ANSWER PROJECT ALPHA"

	if err := s.Start(context.Background(), turn); err != nil {
		t.Fatal(err)
	}
	if len(h.startReqs) != 1 {
		t.Fatalf("startReqs = %d, want 1", len(h.startReqs))
	}
	req := h.startReqs[0]
	if !req.fullSession {
		t.Fatal("expected FullSession=true on StartGuest call")
	}
	if len(req.tools) != 0 || req.purpose != "" {
		t.Fatalf("full session should not pass guest tools or guest purpose: %+v", req)
	}
	if !strings.Contains(req.prompt, "ONLY ANSWER PROJECT ALPHA") || !strings.Contains(req.prompt, "larkx_guest_reply") {
		t.Fatalf("full-session prompt missing rules or reply instruction:\n%s", req.prompt)
	}
	if strings.Contains(req.prompt, "GLOBAL NOTE") {
		t.Fatalf("visitor rule should override global owner note:\n%s", req.prompt)
	}
	if !s.HasFullSession(context.Background(), "sess_runtime_full") {
		t.Fatal("HasFullSession must be true for the runtime session id")
	}
	if s.HasFullSession(context.Background(), "sess_unrelated") {
		t.Fatal("HasFullSession must be false for unrelated ordinary sessions")
	}
}

func TestStartFullSessionReusesWithinIdleAndResetsOnToggle(t *testing.T) {
	s, h, _ := newTestService("auto")
	delete(s.book.records, "u_guest/oc_dm")
	seq := 0
	h.nextSessionID = func() string {
		seq++
		return fmt.Sprintf("sess_%d", seq)
	}

	turn1 := basePhase1Turn()
	turn1.RequestID = "om_f1"
	turn1.FullSession = true
	if err := s.Start(context.Background(), turn1); err != nil {
		t.Fatal(err)
	}
	if len(h.startReqs) != 1 || h.startReqs[0].sessionID != "sess_1" {
		t.Fatalf("turn1 start = %+v", h.startReqs)
	}
	// Mark turn1 sent so turn2 is accepted without hitting guest_busy.
	args, _ := json.Marshal(map[string]string{"request_id": "om_f1", "text": "Project Alpha is on track."})
	if res := s.ReplyCallBySession(context.Background(), "sess_1", ReplyTool, args); res.IsError {
		t.Fatalf("turn1 reply failed: %+v", res)
	}

	// Turn 2 with FullSession still on reuses sess_1 via SendOnce.
	turn2 := turn1
	turn2.RequestID = "om_f2"
	if err := s.Start(context.Background(), turn2); err != nil {
		t.Fatal(err)
	}
	if len(h.startReqs) != 1 || len(h.starts) != 2 {
		t.Fatalf("turn2 should reuse full session via SendOnce: startReqs=%d starts=%d", len(h.startReqs), len(h.starts))
	}
	if !s.HasFullSession(context.Background(), "sess_1") {
		t.Fatal("sess_1 should remain active full session")
	}

	// Complete turn2, then flip FullSession off: must start a fresh isolated session and drop HasFullSession for sess_1.
	args2, _ := json.Marshal(map[string]string{"request_id": "om_f2", "text": "Still on track."})
	if res := s.ReplyCallBySession(context.Background(), "sess_1", ReplyTool, args2); res.IsError {
		t.Fatalf("turn2 reply failed: %+v", res)
	}
	turn3 := turn1
	turn3.RequestID = "om_iso"
	turn3.FullSession = false
	if err := s.Start(context.Background(), turn3); err != nil {
		t.Fatal(err)
	}
	if len(h.startReqs) != 2 || h.startReqs[1].fullSession || h.startReqs[1].sessionID != "sess_2" {
		t.Fatalf("toggle off should open a fresh isolated session: %+v", h.startReqs)
	}
	if s.HasFullSession(context.Background(), "sess_1") || s.HasFullSession(context.Background(), "sess_2") {
		t.Fatal("neither old full session nor new isolated session should report HasFullSession")
	}
}

func TestStartFullSessionWorkspaceGrantStaysIsolated(t *testing.T) {
	s, h, _ := newTestService("auto")
	delete(s.book.records, "u_guest/oc_dm")

	turn := basePhase1Turn()
	turn.FullSession = true
	turn.WorkspaceRevision = "rev_1"
	turn.WorkspaceTools = []string{"workspace_code_read"}
	if err := s.Start(context.Background(), turn); err != nil {
		t.Fatal(err)
	}
	if len(h.startReqs) != 1 || h.startReqs[0].fullSession {
		t.Fatalf("workspace grant must stay on isolated research path: %+v", h.startReqs)
	}
	if s.HasFullSession(context.Background(), h.startReqs[0].sessionID) {
		t.Fatal("workspace research guest must not report HasFullSession")
	}
}

func TestReplyCallBySessionReviewsAndSendsOrHolds(t *testing.T) {
	ctx := context.Background()
	s, h, _ := newTestService("all_confirm")
	delete(s.book.records, "u_guest/oc_dm")

	turn := assistantwire.LarkxDMGuestTurn{
		RequestID: "om_confirm", ChatID: "oc_dm", SenderID: "u_guest",
		Question: "What is the status?", Mode: "all_confirm", Review: "model_and_rules",
		FullSession: true, MaxAnswer: 1000, ExpiresAt: time.Now().Add(time.Hour),
	}
	if err := s.Start(ctx, turn); err != nil {
		t.Fatal(err)
	}
	args, _ := json.Marshal(map[string]string{"request_id": "om_confirm", "text": "Status is green as of today."})
	res := s.ReplyCallBySession(ctx, "sess_new", ReplyTool, args)
	if res.IsError {
		t.Fatalf("all_confirm reply returned error: %+v", res)
	}
	if h.decisions != 1 || len(h.answerSends()) != 0 {
		t.Fatalf("expected 1 owner confirmation card and 0 draft sends, got decisions=%d sends=%+v", h.decisions, h.sends)
	}
	if len(h.noticeSends()) != 1 {
		t.Fatalf("held turn must send one visitor placeholder: %+v", h.sends)
	}
	// Approving the decision card delivers the stored draft.
	s.DecisionDecided(ctx, "larkx_dm:om_confirm", "send")
	answers := h.answerSends()
	if len(answers) != 1 || answers[0]["text"] != "Status is green as of today." {
		t.Fatalf("approved draft not sent: %+v", answers)
	}
}

func TestReplyCallBySessionRejectsUnknownAndIsolatedSessions(t *testing.T) {
	ctx := context.Background()
	s, _, rec := newTestService("auto")
	args, _ := json.Marshal(map[string]string{"request_id": rec.RequestID, "text": "hello"})

	if res := s.ReplyCallBySession(ctx, rec.SessionID, ReplyTool, args); !res.IsError {
		t.Fatalf("isolated guest session must not be accepted via ReplyCallBySession: %+v", res)
	}
	if res := s.ReplyCallBySession(ctx, "sess_other", ReplyTool, args); !res.IsError {
		t.Fatalf("unrelated ordinary session must be refused: %+v", res)
	}
	if res := s.ReplyCallBySession(ctx, "sess_other", "other_tool", args); !res.IsError {
		t.Fatalf("non-reply tool must be refused: %+v", res)
	}
}
