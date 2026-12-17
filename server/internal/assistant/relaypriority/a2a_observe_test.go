package relaypriority

import (
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/cardreceipt"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

type observationResult struct {
	state, text, stale string
	clearAt            time.Time
	persist            bool
}

func runObservation(taskState string, items []proto.Item, sess proto.Session, stale string, clearAt time.Time) observationResult {
	return runObservationAuth(taskState, items, sess, stale, clearAt, false, nil)
}

func runObservationAuth(taskState string, items []proto.Item, sess proto.Session, stale string, clearAt time.Time,
	trackedPending bool, ids []string,
) observationResult {
	state, text, nextStale, nextClear, persist := ObserveTask(
		taskState, "task-1", "input-1", items, sess, time.Now(), false, stale, clearAt, trackedPending, ids, 10*time.Minute)
	return observationResult{state: state, text: text, stale: nextStale, clearAt: nextClear, persist: persist}
}

func observationTurn(reply, end string) []proto.Item {
	items := []proto.Item{{Role: "user", ClientMsgID: "input-1"},
		{Role: "assistant", Kind: proto.KindText, Text: reply}}
	if end != "" {
		items = append(items, proto.Item{Role: "system", Kind: "turn_duration", TurnDuration: &proto.TurnDuration{TurnID: end}})
	}
	return items
}

func TestObserveTaskAuthLifecycleTracksCloseAndFreshReply(t *testing.T) {
	items := observationTurn("Waiting for approval.", "t1")
	waiting := proto.Session{Status: proto.StatusDone, State: proto.StateNeedsYou, PendingInteractions: 1}
	first := runObservation("working", items, waiting, "", time.Time{})
	if first.state != "auth_required" || first.stale == "" || !first.clearAt.IsZero() {
		t.Fatalf("closed idle/done card did not enter auth first observation: %+v", first)
	}
	again := runObservation("auth_required", items, waiting, first.stale, first.clearAt)
	if again.state != "" || again.persist || again.stale != first.stale {
		t.Fatalf("unchanged pending card emitted another transition: %+v", again)
	}

	working := proto.Session{Status: proto.StatusWorking}
	resumed := runObservation("auth_required", items, working, first.stale, first.clearAt)
	if resumed.state != "working" || resumed.stale != first.stale || !resumed.clearAt.IsZero() {
		t.Fatalf("working after approval did not resume correctly: %+v", resumed)
	}
	idle := proto.Session{Status: proto.StatusIdle}
	cleared := runObservation("working", items, idle, resumed.stale, resumed.clearAt)
	if cleared.state != "" || !cleared.persist || cleared.clearAt.IsZero() {
		t.Fatalf("first idle stale observation did not start clear-card grace: %+v", cleared)
	}
	held := runObservation("working", items, idle, cleared.stale, cleared.clearAt)
	if held.state != "" || held.persist {
		t.Fatalf("fresh clear-card grace did not hold the stale reply: %+v", held)
	}
	aged := runObservation("working", items, idle, cleared.stale, time.Now().Add(-11*time.Minute))
	if aged.state != "failed" || aged.stale != "" || !aged.clearAt.IsZero() {
		t.Fatalf("dismissed card without a new turn did not fail explicitly: %+v", aged)
	}

	fresh := observationTurn("Sent successfully.", "t2")
	completed := runObservation("working", fresh, idle, first.stale, cleared.clearAt)
	if completed.state != "completed" || !strings.Contains(completed.text, "Sent successfully.") || completed.stale != "" {
		t.Fatalf("fresh post-approval reply did not complete: %+v", completed)
	}
}

func TestObserveTaskTracksTurnClosingAfterCardAppears(t *testing.T) {
	open := observationTurn("Waiting for approval.", "")
	blocked := proto.Session{Status: proto.StatusBlocked}
	first := runObservation("working", open, blocked, "", time.Time{})
	if first.state != "auth_required" || first.stale == "" {
		t.Fatalf("open waiting turn did not enter auth: %+v", first)
	}
	closed := observationTurn("Waiting for approval.", "t1")
	second := runObservation("auth_required", closed, blocked, first.stale, first.clearAt)
	if second.state != "" || !second.persist || second.stale == first.stale || second.stale == "" {
		t.Fatalf("turn close after auth was not persisted without an event: %+v", second)
	}
}

func TestObserveTaskLaterUserTurnDoesNotStealOrHang(t *testing.T) {
	original := observationTurn("Done.", "t1")
	later := append(original, proto.Item{Role: "user", Text: "unrelated later turn"})
	blocked := proto.Session{Status: proto.StatusBlocked}
	if got := runObservation("working", later, blocked, "", time.Time{}); got.state != "completed" || !strings.Contains(got.text, "Done.") {
		t.Fatalf("unrelated later card stole the closed reply: %+v", got)
	}

	waiting := observationTurn("Waiting for approval.", "t1")
	stale := AuthStaleKey("t1", "Waiting for approval.")
	superseded := append(waiting, proto.Item{Role: "user", Text: "approval answer"},
		proto.Item{Role: "assistant", Kind: proto.KindText, Text: "Later result."},
		proto.Item{Role: "system", Kind: "turn_duration", TurnDuration: &proto.TurnDuration{TurnID: "t2"}})
	idle := proto.Session{Status: proto.StatusIdle}
	recent := runObservation("working", superseded, idle, stale, time.Now())
	if recent.state != "" {
		t.Fatalf("newer turn was finalized or failed inside resume grace: %+v", recent)
	}
	old := time.Now().Add(-11 * time.Minute)
	failed := runObservation("working", superseded, idle, stale, old)
	if failed.state != "failed" || failed.stale != "" {
		t.Fatalf("superseded stale original remained stuck: %+v", failed)
	}
	working := proto.Session{Status: proto.StatusWorking}
	if got := runObservation("working", superseded, working, stale, old); got.state != "" {
		t.Fatalf("active newer turn was failed prematurely: %+v", got)
	}
}

func TestObserveTaskExplicitInputMarkerWinsOverStaleFingerprint(t *testing.T) {
	marked := "A2A task-1 input_required\nWhich target?"
	items := observationTurn(marked, "t1")
	stale := AuthStaleKey("t1", marked)
	got := runObservation("working", items, proto.Session{Status: proto.StatusIdle}, stale, time.Time{})
	if got.state != "input_required" || got.text != "Which target?" || got.stale != "" {
		t.Fatalf("explicit input_required marker was suppressed: %+v", got)
	}
}

func TestObserveTaskRecordedCardStaysAuthAcrossUnrelatedTurn(t *testing.T) {
	waiting := observationTurn("Waiting for approval.", "t1")
	unrelated := append(waiting, proto.Item{Role: "user", Text: "what is the weather"},
		proto.Item{Role: "assistant", Kind: proto.KindText, Text: "Sunny."},
		proto.Item{Role: "system", Kind: "turn_duration", TurnDuration: &proto.TurnDuration{TurnID: "t3"}})
	stale := AuthStaleKey("t1", "Waiting for approval.")
	sess := proto.Session{Status: proto.StatusIdle, PendingInteractions: 1}
	got := runObservationAuth("auth_required", unrelated, sess, stale, time.Now().Add(-11*time.Minute), true, []string{"ix1"})
	if got.state != "" || !got.clearAt.IsZero() {
		t.Fatalf("still-pending recorded card was failed or left on clear grace: %+v", got)
	}
	if !got.persist {
		t.Fatal("cancelling the stale clear grace was not persisted")
	}
}

func TestObserveTaskDetachedApprovalRetryCompletesAndDenialFails(t *testing.T) {
	waiting := observationTurn("Not sent, waiting for approval.", "t1")
	stale := AuthStaleKey("t1", "Not sent, waiting for approval.")
	idle := proto.Session{Status: proto.StatusIdle}
	approved := prompts.ApprovalResultMarker("ix1", "applied", "approval", "Terminal") +
		"\nThe owner approved one retry. Retry the same tool now."
	retry := append(waiting, proto.Item{Role: "user", ID: "approval-u1", Text: approved},
		proto.Item{Role: "assistant", Kind: proto.KindText, Text: "Working."},
		proto.Item{Role: "user", Text: "mid-turn owner note"},
		proto.Item{Role: "assistant", Kind: proto.KindText, Text: "Sent successfully."},
		proto.Item{Role: "system", Kind: "turn_duration", TurnDuration: &proto.TurnDuration{TurnID: "t2", UserItemID: "approval-u1"}})
	got := runObservationAuth("working", retry, idle, stale, time.Time{}, false, []string{"ix1"})
	if got.state != "completed" || !strings.Contains(got.text, "Sent successfully.") || got.stale != "" {
		t.Fatalf("detached approval retry was not attributed to the task: %+v", got)
	}

	denied := prompts.ApprovalResultMarker("ix1", "denied", "approval", "") + "\nNothing ran."
	deniedItems := append(waiting, proto.Item{Role: "user", Text: denied})
	failed := runObservationAuth("auth_required", deniedItems, idle, stale, time.Time{}, true, []string{"ix1"})
	if failed.state != "failed" || !strings.Contains(failed.text, "denied") || failed.stale != "" {
		t.Fatalf("denied approval did not fail explicitly: %+v", failed)
	}
}

func TestObserveTaskApprovalResultSurvivesInputLeavingPage(t *testing.T) {
	approved := prompts.ApprovalResultMarker("ix1", "applied", "approval", "Terminal") + "\nRetry the exact send now."
	items := []proto.Item{{Role: "user", Text: "an unrelated later exchange"},
		{Role: "assistant", Kind: proto.KindText, Text: "Other work."},
		{Role: "user", ID: "approval-u1", Text: approved},
		{Role: "assistant", Kind: proto.KindText, Text: "Sent successfully."},
		{Role: "system", Kind: "turn_duration", TurnDuration: &proto.TurnDuration{TurnID: "t2", UserItemID: "approval-u1"}}}
	got := runObservationAuth("working", items, proto.Session{Status: proto.StatusIdle}, "", time.Time{}, false, []string{"ix1"})
	if got.state != "completed" || !strings.Contains(got.text, "Sent successfully.") {
		t.Fatalf("approval result after input left the page was lost: %+v", got)
	}
}

func TestObserveTaskRecordedCardDoesNotDisableBrokenTurnFailure(t *testing.T) {
	items := []proto.Item{{Role: "user", ClientMsgID: "input-1"},
		{Role: "assistant", Kind: proto.KindText, IsError: true, Text: "API Error"},
		{Role: "user", Text: "later owner message"},
		{Role: "assistant", Kind: proto.KindText, Text: "Later answer."},
		{Role: "system", Kind: "turn_duration", TurnDuration: &proto.TurnDuration{TurnID: "t3"}}}
	state, text, _, _, _ := ObserveTask("working", "task-1", "input-1", items, proto.Session{Status: proto.StatusIdle},
		time.Now().Add(-4*time.Hour), false, "", time.Now().Add(-11*time.Minute), false, []string{"ix1"}, 10*time.Minute)
	if state != "failed" || !strings.Contains(text, "finished task turn") {
		t.Fatalf("broken original turn with recorded IDs did not fail bounded: state=%q text=%q", state, text)
	}
}

func TestApprovalContinuationDoesNotReadUnrelatedTurnEnd(t *testing.T) {
	approved := prompts.ApprovalResultMarker("ix1", "applied", "approval", "Terminal") + "\nRetry the exact send now."
	items := []proto.Item{{Role: "user", ID: "approval-u1", Text: approved},
		{Role: "user", ID: "weather-u1", Text: "what is the weather"},
		{Role: "assistant", Kind: proto.KindText, Text: "Sunny."},
		{Role: "system", Kind: "turn_duration", TurnDuration: &proto.TurnDuration{TurnID: "t3", UserItemID: "weather-u1"}}}
	got := runObservationAuth("working", items, proto.Session{Status: proto.StatusIdle}, "", time.Now(), false, []string{"ix1"})
	if got.state == "completed" || strings.Contains(got.text, "Sunny") {
		t.Fatalf("unrelated weather turn completed the approval task: %+v", got)
	}
	// A later approval-bound close with no text must parse only the segment after the skipped weather turn.
	items = append(items, proto.Item{Role: "system", Kind: "turn_duration",
		TurnDuration: &proto.TurnDuration{TurnID: "t4", UserItemID: "approval-u1"}})
	got = runObservationAuth("working", items, proto.Session{Status: proto.StatusIdle}, "", time.Now(), false, []string{"ix1"})
	if got.state != "failed" || strings.Contains(got.text, "Sunny") {
		t.Fatalf("empty approval retry reused the skipped weather reply: %+v", got)
	}
}

func TestAuthCardIDsMatchesOnlyTaskTurnToolCalls(t *testing.T) {
	items := []proto.Item{{Role: "user", ClientMsgID: "input-1"}, {ToolUseID: "tool-1"},
		{Role: "assistant", Text: "done"}, {Role: "user", Text: "later turn"}, {ToolUseID: "tool-2"}}
	cards := []proto.Interaction{{ID: "ix-match", ToolUseID: "tool-1"}, {ID: "ix-later", ToolUseID: "tool-2"},
		{ID: "ix-unscoped"}}
	if got := AuthCardIDs(items, "input-1", cards); len(got) != 1 || got[0] != "ix-match" {
		t.Fatalf("auth card ids = %v, want only ix-match", got)
	}
	if got := AuthCardIDs(items, "input-1", cards[2:]); len(got) != 0 {
		t.Fatalf("unmatched card must stay unscoped: %v", got)
	}
	if got := AuthCardIDs(items, "input-1", nil); len(got) != 0 {
		t.Fatalf("missing card record should stay unscoped: %v", got)
	}
}

func TestShouldCaptureAuthCardsOnlyOnEntryOrLegacyBackfill(t *testing.T) {
	for _, tc := range []struct {
		previous, next string
		captured, want bool
	}{
		{previous: "working", next: "auth_required", want: true},
		{previous: "auth_required", next: "", captured: true},
		{previous: "auth_required", next: "", want: true},
		{previous: "auth_required", next: "auth_required", captured: true},
		{previous: "working", next: "working"},
	} {
		if got := ShouldCaptureAuthCards(tc.previous, tc.next, tc.captured); got != tc.want {
			t.Fatalf("ShouldCaptureAuthCards(%q,%q,%v)=%v want %v", tc.previous, tc.next, tc.captured, got, tc.want)
		}
	}
}

func TestReceiptPreservesOnlyItsOpenEpisode(t *testing.T) {
	receipt := proto.Item{Role: "user", Kind: proto.KindText, Text: cardreceipt.AttributionText("ix", "Decision")}
	items := append(observationTurn("", ""), receipt, proto.Item{Kind: proto.KindToolUse, ToolUseID: "next"})
	if got := AuthCardIDs(items, "input-1", []proto.Interaction{{ID: "ix2", ToolUseID: "next"}}); len(got) != 1 {
		t.Fatal(got)
	}
	if !a2aEpisodeCurrent(items, "input-1") {
		t.Fatal("receipt split episode")
	}
	for _, other := range []proto.Item{
		{Role: "user", Kind: proto.KindText, Text: "Decision"},
		{Role: "user", Kind: proto.KindText, Text: prompts.MessageSourceText("Decision", cardreceipt.AttributionSource())},
		{Role: "user", Kind: proto.KindText, ClientMsgID: "owner", Text: receipt.Text},
	} {
		next := append(items, other, proto.Item{Role: "assistant", Kind: proto.KindText, Text: "unrelated"})
		if a2aEpisodeCurrent(next, "input-1") || a2aTurn(next, "input-1").reply != "" {
			t.Fatal("absorbed another turn")
		}
	}
	late := append(observationTurn("answer", "end"), receipt, proto.Item{Role: "assistant", Kind: proto.KindText, Text: "ack"})
	if got := a2aTurn(late, "input-1"); got.current || !got.closed || got.reply != "answer" {
		t.Fatal(got)
	}
}

func TestA2AObserveToolResultImageAndMultipartInputs(t *testing.T) {
	idleSess := proto.Session{Status: proto.StatusDone}
	attempted := time.Now().Add(-time.Minute)

	t.Run("tool_result_image_does_not_truncate_turn_answer_or_observe", func(t *testing.T) {
		items := []proto.Item{
			{ID: "u1#0", Seq: 1, Role: "user", Kind: proto.KindText, ClientMsgID: "input-1", Text: "check the page"},
			{ID: "t1", Seq: 2, Role: "assistant", Kind: proto.KindToolUse, ToolUseID: "tool-1", ToolName: "Read"},
			{ID: "r1", Seq: 3, Role: "user", Kind: proto.KindToolResult, ToolUseID: "tool-1", Text: "image loaded"},
			{ID: "img1", Seq: 3, Role: "user", Kind: proto.KindImage, ToolUseID: "tool-1"},
			{ID: "a1", Seq: 4, Role: "assistant", Kind: proto.KindText, Text: "Screenshot inspected."},
			{ID: "end1", Seq: 5, Role: "system", Kind: "turn_duration", TurnDuration: &proto.TurnDuration{TurnID: "turn-1", UserItemID: "u1#0"}},
		}
		reply, ok := TurnAnswer(items, "input-1")
		if !ok || reply != "Screenshot inspected." {
			t.Fatalf("TurnAnswer = (%q, %v), want (%q, true)", reply, ok, "Screenshot inspected.")
		}
		state, text, _, _, _ := ObserveTask("working", "task-1", "input-1", items, idleSess, attempted, false, "", time.Time{}, false, nil, 10*time.Second)
		if state != "completed" || text != "Screenshot inspected." {
			t.Fatalf("ObserveTask = (%q, %q), want (completed, Screenshot inspected.)", state, text)
		}
	})

	t.Run("tool_result_image_preserves_episode_and_auth_card_ids", func(t *testing.T) {
		items := []proto.Item{
			{ID: "u1#0", Seq: 1, Role: "user", Kind: proto.KindText, ClientMsgID: "input-1", Text: "check"},
			{ID: "t1", Seq: 2, Role: "assistant", Kind: proto.KindToolUse, ToolUseID: "tool-1"},
			{ID: "img1", Seq: 3, Role: "user", Kind: proto.KindImage, ToolUseID: "tool-1"},
			{ID: "t2", Seq: 4, Role: "assistant", Kind: proto.KindToolUse, ToolUseID: "tool-2"},
		}
		if !a2aEpisodeCurrent(items, "input-1") {
			t.Fatal("tool-result image split current episode")
		}
		got := AuthCardIDs(items, "input-1", []proto.Interaction{{ID: "ix-2", ToolUseID: "tool-2"}})
		if len(got) != 1 || got[0] != "ix-2" {
			t.Fatalf("AuthCardIDs = %v, want [ix-2]", got)
		}
	})

	t.Run("tool_result_image_in_legacy_approval_continuation", func(t *testing.T) {
		approvalText := prompts.ApprovalResultMarker("ix-1", "applied", "approval", "Read") + "\nRetry the tool now."
		items := []proto.Item{
			{ID: "u1#0", Seq: 1, Role: "user", Kind: proto.KindText, ClientMsgID: "input-1", Text: "run check"},
			{ID: "ap1#0", Seq: 2, Role: "user", Kind: proto.KindText, Text: approvalText},
			{ID: "t1", Seq: 3, Role: "assistant", Kind: proto.KindToolUse, ToolUseID: "tool-1"},
			{ID: "img1", Seq: 4, Role: "user", Kind: proto.KindImage, ToolUseID: "tool-1"},
			{ID: "a1", Seq: 5, Role: "assistant", Kind: proto.KindText, Text: "Approved work done."},
			{ID: "end1", Seq: 6, Role: "system", Kind: "turn_duration", TurnDuration: &proto.TurnDuration{TurnID: "turn-2"}},
		}
		turn, _, ok := approvalContinuation(items, "input-1", []string{"ix-1"})
		if !ok || !turn.closed || turn.reply != "Approved work done." {
			t.Fatalf("approvalContinuation = (%+v, %v), want closed Approved work done.", turn, ok)
		}
	})

	t.Run("multipart_a2a_input_with_trailing_attached_image", func(t *testing.T) {
		convSrc := &proto.MessageSource{Kind: proto.SourceConversation, ConversationID: "peer"}
		relayItems := []proto.Item{
			{ID: "u1#0", Seq: 10, Role: "user", Kind: proto.KindText, Text: prompts.RelayMessageText("inspect screenshot", convSrc, "relay-1"), Source: convSrc},
			{ID: "u1#1", Seq: 10, Role: "user", Kind: proto.KindImage},
			{ID: "a1", Seq: 11, Role: "assistant", Kind: proto.KindText, Text: "Looks good."},
			{ID: "end1", Seq: 12, Role: "system", Kind: "turn_duration", TurnDuration: &proto.TurnDuration{TurnID: "t1", UserItemID: "u1#0"}},
		}
		if reply, ok := TurnAnswer(relayItems, "relay-1"); !ok || reply != "Looks good." {
			t.Fatalf("relay multipart TurnAnswer = (%q, %v), want (Looks good., true)", reply, ok)
		}
		taggedItems := []proto.Item{
			{ID: "u2#0", Seq: 10, Role: "user", Kind: proto.KindText, ClientMsgID: "input-1", Text: "inspect"},
			{ID: "u2#1", Seq: 10, Role: "user", Kind: proto.KindImage},
			{ID: "a2", Seq: 11, Role: "assistant", Kind: proto.KindText, Text: "Tagged multipart ok."},
		}
		if reply, ok := TurnAnswer(taggedItems, "input-1"); !ok || reply != "Tagged multipart ok." {
			t.Fatalf("tagged multipart TurnAnswer = (%q, %v), want (Tagged multipart ok., true)", reply, ok)
		}
		propagatedSrc := &proto.MessageSource{Kind: proto.SourceConversation, ConversationID: "peer"}
		propagatedRelay := []proto.Item{
			{ID: "u3#0", Seq: 10, Role: "user", Kind: proto.KindText, Text: prompts.RelayMessageText("inspect screenshot", convSrc, "relay-2")},
			{ID: "u3#1", Seq: 10, Role: "user", Kind: proto.KindImage, Source: propagatedSrc},
			{ID: "a3", Seq: 11, Role: "assistant", Kind: proto.KindText, Text: "Propagated source ok."},
			{ID: "end3", Seq: 12, Role: "system", Kind: "turn_duration", TurnDuration: &proto.TurnDuration{TurnID: "t3", UserItemID: "u3#0"}},
		}
		if reply, ok := TurnAnswer(propagatedRelay, "relay-2"); !ok || reply != "Propagated source ok." {
			t.Fatalf("propagated source TurnAnswer = (%q, %v), want (Propagated source ok., true)", reply, ok)
		}
		if !a2aEpisodeCurrent(propagatedRelay, "relay-2") {
			t.Fatal("same-record image with matching propagated Source must stay in episode")
		}
	})

	t.Run("distinct_user_image_still_splits_boundary", func(t *testing.T) {
		coalesced := []proto.Item{
			{ID: "u1#0", Seq: 10, Role: "user", Kind: proto.KindText, ClientMsgID: "input-1", Text: "first"},
			{ID: "u1#1", Seq: 10, Role: "user", Kind: proto.KindImage, ClientMsgID: "other-send"},
			{ID: "a1", Seq: 11, Role: "assistant", Kind: proto.KindText, Text: "Unrelated reply."},
		}
		if a2aEpisodeCurrent(coalesced, "input-1") {
			t.Fatal("distinct ClientMsgID image on coalesced line must end episode")
		}
		if _, ok := TurnAnswer(coalesced, "input-1"); ok {
			t.Fatal("distinct ClientMsgID image on coalesced line must split turn")
		}
		laterTurn := []proto.Item{
			{ID: "u1#0", Seq: 10, Role: "user", Kind: proto.KindText, ClientMsgID: "input-1", Text: "first"},
			{ID: "u2#0", Seq: 11, Role: "user", Kind: proto.KindImage},
			{ID: "a1", Seq: 12, Role: "assistant", Kind: proto.KindText, Text: "Later reply."},
		}
		if a2aEpisodeCurrent(laterTurn, "input-1") {
			t.Fatal("later human image without ToolUseID must end episode")
		}
		mismatchedSrc := []proto.Item{
			{ID: "u1#0", Seq: 10, Role: "user", Kind: proto.KindText, Text: prompts.RelayMessageText("first", &proto.MessageSource{Kind: proto.SourceConversation, ConversationID: "peer-a"}, "relay-a")},
			{ID: "u1#1", Seq: 10, Role: "user", Kind: proto.KindImage, Source: &proto.MessageSource{Kind: proto.SourceConversation, ConversationID: "peer-b"}},
			{ID: "a1", Seq: 11, Role: "assistant", Kind: proto.KindText, Text: "Other peer reply."},
		}
		if a2aEpisodeCurrent(mismatchedSrc, "relay-a") {
			t.Fatal("coalesced image with different Source must end episode")
		}
		if _, ok := TurnAnswer(mismatchedSrc, "relay-a"); ok {
			t.Fatal("coalesced image with different Source must split turn")
		}
		openingNoSrc := []proto.Item{
			{ID: "u1#0", Seq: 10, Role: "user", Kind: proto.KindText, ClientMsgID: "input-1", Text: "first"},
			{ID: "u1#1", Seq: 10, Role: "user", Kind: proto.KindImage, Source: &proto.MessageSource{Kind: proto.SourceConversation, ConversationID: "peer-b"}},
			{ID: "a1", Seq: 11, Role: "assistant", Kind: proto.KindText, Text: "Other peer reply."},
		}
		if a2aEpisodeCurrent(openingNoSrc, "input-1") {
			t.Fatal("coalesced image with Source when opening has none must end episode")
		}
	})
}
