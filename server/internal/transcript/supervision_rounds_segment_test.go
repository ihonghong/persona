package transcript

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

// These fixtures exercise AssistantReplyDelivery against the item shape a
// rotated logical segment presents to the transcript layer: every item id and
// every reference to a projected item carries the "segment:<segment-id>:"
// prefix that logread.Project writes for an ordinal>1 segment.
// The runtime's agy_turn_end record links the round input by that same
// projected id once logread.Project rewrites turn_duration.user_item_id; if the
// link stayed physical, supervisionRoundClosed compares mismatched ids and
// scans past the round's own close. The projection rewrite itself (including
// the TurnDuration link and copy-on-write) is locked in
// internal/conversationlog/logread/segments_test.go.
func projectedSupervisionFixture(t *testing.T) (conv string, turn proto.TaskResultTurnID, items []proto.Item, wake1, reply1, dur1, wake2 proto.Item) {
	t.Helper()
	const segPrefix = "segment:seg-active:"
	conv = "conv-logical"
	turn = proto.TaskResultTurnID("feed_turn_result_0001")
	windowStart := time.Date(2026, 1, 2, 9, 0, 0, 0, time.UTC)
	wake1At := windowStart.Add(time.Hour)
	replyAt := wake1At.Add(5 * time.Minute)
	wake2At := replyAt.Add(5 * time.Minute)

	items = []proto.Item{
		{
			ID: segPrefix + "wake-1#0", Seq: 1100, TS: wake1At, Role: "user", Kind: proto.KindText,
			Text:   "supervision wake for the completed read-only task",
			Source: &proto.MessageSource{Kind: proto.SourceSupervision, ConversationID: conv, TaskResultTurnID: turn},
		},
		{
			ID: segPrefix + "reply-1#1", Seq: 1101, TS: replyAt, Role: "assistant", Kind: proto.KindText,
			Text: "The read-only investigation is complete: the result is a confirmed test fixture outcome with a closed evidence chain.",
		},
		{
			ID: segPrefix + "reply-1#turn_duration", Seq: 1102, TS: replyAt.Add(time.Nanosecond), Role: "system", Kind: "turn_duration",
			TurnDuration: &proto.TurnDuration{
				DurationMS: 0, Source: "agy_turn_end", ParentUUID: "reply-1",
				UserItemID: segPrefix + "wake-1#0",
			},
		},
		{
			// A later cardless supervision wake (source carries only the kind),
			// still open while the supervisor retries the review.
			ID: segPrefix + "wake-2#0", Seq: 1103, TS: wake2At, Role: "user", Kind: proto.KindText,
			Text:   "cardless supervision wait",
			Source: &proto.MessageSource{Kind: proto.SourceSupervision},
		},
		{
			ID: segPrefix + "call-2#0", Seq: 1104, TS: wake2At.Add(time.Second), Role: "assistant", Kind: proto.KindToolUse,
			ToolUseID: segPrefix + "call-2", ToolName: "mcp__persona__task_review",
		},
	}
	return conv, turn, items, items[0], items[1], items[2], items[3]
}

// The canonical closure path: a visible final reply in the original
// conversation to the task's exact result wake, in a rotated segment whose
// closing turn_duration links the projected wake id.
func TestAssistantReplyDeliveryMatchesClosedRoundAcrossLogicalSegment(t *testing.T) {
	conv, turn, all, wake1, reply1, dur1, _ := projectedSupervisionFixture(t)
	round := all[:3] // wake + visible reply + its closing duration
	after := time.Date(2026, 1, 2, 9, 0, 0, 0, time.UTC)

	rounds := supervisionRounds(round)
	if len(rounds) != 1 {
		t.Fatalf("expected one round, got %d", len(rounds))
	}
	if rounds[0][0].ID != wake1.ID {
		t.Fatalf("round start = %q, want projected wake %q", rounds[0][0].ID, wake1.ID)
	}
	if dur1.TurnDuration.UserItemID != rounds[0][0].ID {
		t.Fatalf("projected duration link %q does not match projected round start %q",
			dur1.TurnDuration.UserItemID, rounds[0][0].ID)
	}
	if !supervisionRoundClosed(rounds[0]) {
		t.Fatal("the round closed by its own turn_duration must classify as closed")
	}

	replyID, supervising := AssistantReplyDelivery(round, after, conv, turn)
	if replyID != reply1.ID {
		t.Fatalf("replyID = %q, want projected visible reply %q (supervising=%v)", replyID, reply1.ID, supervising)
	}
}

// A later open cardless wake must not hide the already-closed bound round's
// visible reply, and the open last round still proves live supervision for the
// reason/note closure path.
func TestAssistantReplyDeliveryWithOpenCardlessRoundAfterClosedSegmentRound(t *testing.T) {
	conv, turn, all, _, reply1, _, wake2 := projectedSupervisionFixture(t)
	after := time.Date(2026, 1, 2, 9, 0, 0, 0, time.UTC)

	replyID, supervising := AssistantReplyDelivery(all, after, conv, turn)
	if replyID != reply1.ID {
		t.Fatalf("replyID = %q, want %q", replyID, reply1.ID)
	}
	if !supervising {
		t.Fatal("the open cardless last round with an empty source turn must count as supervising")
	}

	// The cardless round alone (wake + in-flight review tool call) is the exact
	// shape of the final retry: no bound turn id on the wake, round still open.
	cardless := all[3:]
	if cardless[0].ID != wake2.ID {
		t.Fatalf("fixture order changed: %q", cardless[0].ID)
	}
	rid, sup := AssistantReplyDelivery(cardless, after, conv, turn)
	if rid != "" || !sup {
		t.Fatalf("open cardless round must yield no reply but supervising=true, got rid=%q sup=%v", rid, sup)
	}
}

// An open last supervision round that names the bound result turn establishes
// the live-round proof used by the reason/note closure path, independent of
// the segment projection fix.
func TestAssistantReplyDeliveryOpenBoundRoundProvesSupervision(t *testing.T) {
	conv, turn, all, _, _, _, _ := projectedSupervisionFixture(t)
	after := time.Date(2026, 1, 2, 9, 0, 0, 0, time.UTC)
	openBound := all[:2] // bound wake followed by the in-flight review tool call
	rid, supervising := AssistantReplyDelivery(openBound, after, conv, turn)
	if rid != "" || !supervising {
		t.Fatalf("open bound round: rid=%q supervising=%v, want empty reply and supervising=true", rid, supervising)
	}
}

func TestAssistantReplyDeliveryOpenSiblingSupervisionRound(t *testing.T) {
	conv := "conv-logical"
	targetTurn := proto.TaskResultTurnID("feed_turn_target")
	siblingTurn := proto.TaskResultTurnID("feed_turn_sibling")
	after := time.Date(2026, 1, 2, 9, 0, 0, 0, time.UTC)
	wakeAt := after.Add(time.Minute)

	t.Run("open sibling-task supervision round in same conversation proves supervising", func(t *testing.T) {
		items := []proto.Item{
			{
				ID: "wake-sibling#0", Seq: 10, TS: wakeAt, Role: "user", Kind: proto.KindText,
				Text:   "supervision wake for sibling task",
				Source: &proto.MessageSource{Kind: proto.SourceSupervision, ConversationID: conv, TaskResultTurnID: siblingTurn},
			},
			{
				ID: "call#0", Seq: 11, TS: wakeAt.Add(time.Second), Role: "assistant", Kind: proto.KindToolUse,
				ToolUseID: "call-1", ToolName: "mcp__persona__task_review",
			},
		}
		rid, supervising := AssistantReplyDelivery(items, after, conv, targetTurn)
		if rid != "" || !supervising {
			t.Fatalf("open sibling round: rid=%q supervising=%v, want empty reply and supervising=true", rid, supervising)
		}
	})

	t.Run("closed sibling-task supervision round never satisfies visible reply", func(t *testing.T) {
		items := []proto.Item{
			{
				ID: "wake-sibling#0", Seq: 10, TS: wakeAt, Role: "user", Kind: proto.KindText,
				Text:   "supervision wake for sibling task",
				Source: &proto.MessageSource{Kind: proto.SourceSupervision, ConversationID: conv, TaskResultTurnID: siblingTurn},
			},
			{
				ID: "reply-sibling#0", Seq: 11, TS: wakeAt.Add(time.Second), Role: "assistant", Kind: proto.KindText,
				Text: "Sibling task finished cleanly.",
			},
			{
				ID: "end-sibling#0", Seq: 12, TS: wakeAt.Add(2 * time.Second), Role: "system", Kind: "turn_duration",
			},
		}
		rid, supervising := AssistantReplyDelivery(items, after, conv, targetTurn)
		if rid != "" || supervising {
			t.Fatalf("closed sibling round: rid=%q supervising=%v, want empty reply and supervising=false", rid, supervising)
		}
	})

	t.Run("open supervision round stamped for another conversation refuses", func(t *testing.T) {
		items := []proto.Item{
			{
				ID: "wake-other#0", Seq: 10, TS: wakeAt, Role: "user", Kind: proto.KindText,
				Text:   "supervision wake for another conversation",
				Source: &proto.MessageSource{Kind: proto.SourceSupervision, ConversationID: "other-conv", TaskResultTurnID: siblingTurn},
			},
		}
		rid, supervising := AssistantReplyDelivery(items, after, conv, targetTurn)
		if rid != "" || supervising {
			t.Fatalf("other-conversation open round: rid=%q supervising=%v, want empty reply and supervising=false", rid, supervising)
		}
	})

	t.Run("open ordinary round in same conversation proves supervising", func(t *testing.T) {
		items := []proto.Item{
			{
				ID: "user-chat#0", Seq: 10, TS: wakeAt, Role: "user", Kind: proto.KindText,
				Text:   "regular conversation message",
				Source: &proto.MessageSource{Kind: proto.SourceConversation, ConversationID: conv},
			},
		}
		rid, supervising := AssistantReplyDelivery(items, after, conv, targetTurn)
		if rid != "" || !supervising {
			t.Fatalf("same-conversation open ordinary round: rid=%q supervising=%v, want empty reply and supervising=true", rid, supervising)
		}
	})

	t.Run("open sibling supervision round followed by open ordinary round proves supervising", func(t *testing.T) {
		items := []proto.Item{
			{
				ID: "wake-sibling#0", Seq: 10, TS: wakeAt, Role: "user", Kind: proto.KindText,
				Text:   "supervision wake for sibling task",
				Source: &proto.MessageSource{Kind: proto.SourceSupervision, ConversationID: conv, TaskResultTurnID: siblingTurn},
			},
			{
				ID: "user-later#0", Seq: 11, TS: wakeAt.Add(time.Minute), Role: "user", Kind: proto.KindText,
				Text: "later user question",
			},
		}
		rid, supervising := AssistantReplyDelivery(items, after, conv, targetTurn)
		if rid != "" || !supervising {
			t.Fatalf("trailing open ordinary round: rid=%q supervising=%v, want empty reply and supervising=true", rid, supervising)
		}
	})

	t.Run("open ordinary round stamped for another conversation refuses", func(t *testing.T) {
		items := []proto.Item{
			{
				ID: "user-other#0", Seq: 10, TS: wakeAt, Role: "user", Kind: proto.KindText,
				Text:   "relayed message from another conversation",
				Source: &proto.MessageSource{Kind: proto.SourceConversation, ConversationID: "other-conv"},
			},
		}
		rid, supervising := AssistantReplyDelivery(items, after, conv, targetTurn)
		if rid != "" || supervising {
			t.Fatalf("other-conversation ordinary open round: rid=%q supervising=%v, want empty reply and supervising=false", rid, supervising)
		}
	})

	t.Run("open sibling supervision round followed by other-conversation round refuses", func(t *testing.T) {
		items := []proto.Item{
			{
				ID: "wake-sibling#0", Seq: 10, TS: wakeAt, Role: "user", Kind: proto.KindText,
				Text:   "supervision wake for sibling task",
				Source: &proto.MessageSource{Kind: proto.SourceSupervision, ConversationID: conv, TaskResultTurnID: siblingTurn},
			},
			{
				ID: "user-other#0", Seq: 11, TS: wakeAt.Add(time.Minute), Role: "user", Kind: proto.KindText,
				Text:   "relayed message from another conversation",
				Source: &proto.MessageSource{Kind: proto.SourceConversation, ConversationID: "other-conv"},
			},
		}
		rid, supervising := AssistantReplyDelivery(items, after, conv, targetTurn)
		if rid != "" || supervising {
			t.Fatalf("non-last open supervision round followed by other-conversation round: rid=%q supervising=%v, want empty reply and supervising=false", rid, supervising)
		}
	})

	t.Run("open queued input refuses", func(t *testing.T) {
		items := []proto.Item{
			{
				ID: "user-queued#0", Seq: 10, TS: wakeAt, Role: "user", Kind: proto.KindText,
				Text: "queued user message", Queued: true,
			},
		}
		rid, supervising := AssistantReplyDelivery(items, after, conv, targetTurn)
		if rid != "" || supervising {
			t.Fatalf("open queued input: rid=%q supervising=%v, want empty reply and supervising=false", rid, supervising)
		}
	})

	t.Run("open sibling supervision round followed by queued input refuses", func(t *testing.T) {
		items := []proto.Item{
			{
				ID: "wake-sibling#0", Seq: 10, TS: wakeAt, Role: "user", Kind: proto.KindText,
				Text:   "supervision wake for sibling task",
				Source: &proto.MessageSource{Kind: proto.SourceSupervision, ConversationID: conv, TaskResultTurnID: siblingTurn},
			},
			{
				ID: "user-queued#0", Seq: 11, TS: wakeAt.Add(time.Minute), Role: "user", Kind: proto.KindText,
				Text: "queued user message", Queued: true,
			},
		}
		rid, supervising := AssistantReplyDelivery(items, after, conv, targetTurn)
		if rid != "" || supervising {
			t.Fatalf("non-last open supervision round followed by queued input: rid=%q supervising=%v, want empty reply and supervising=false", rid, supervising)
		}
	})

	t.Run("open wake input refuses", func(t *testing.T) {
		items := []proto.Item{
			{
				ID: "wake-generic#0", Seq: 10, TS: wakeAt, Role: "user", Kind: proto.KindText,
				Text: "generic wake prompt", Wake: true,
			},
		}
		rid, supervising := AssistantReplyDelivery(items, after, conv, targetTurn)
		if rid != "" || supervising {
			t.Fatalf("open wake input: rid=%q supervising=%v, want empty reply and supervising=false", rid, supervising)
		}
	})

	t.Run("open sibling supervision round followed by wake input refuses", func(t *testing.T) {
		items := []proto.Item{
			{
				ID: "wake-sibling#0", Seq: 10, TS: wakeAt, Role: "user", Kind: proto.KindText,
				Text:   "supervision wake for sibling task",
				Source: &proto.MessageSource{Kind: proto.SourceSupervision, ConversationID: conv, TaskResultTurnID: siblingTurn},
			},
			{
				ID: "wake-generic#0", Seq: 11, TS: wakeAt.Add(time.Minute), Role: "user", Kind: proto.KindText,
				Text: "generic wake prompt", Wake: true,
			},
		}
		rid, supervising := AssistantReplyDelivery(items, after, conv, targetTurn)
		if rid != "" || supervising {
			t.Fatalf("non-last open supervision round followed by wake input: rid=%q supervising=%v, want empty reply and supervising=false", rid, supervising)
		}
	})

	t.Run("closed ordinary round before or at after refuses", func(t *testing.T) {
		for _, tc := range []struct {
			name    string
			replyTS time.Time
		}{
			{name: "before after", replyTS: after.Add(-time.Second)},
			{name: "at after", replyTS: after},
		} {
			t.Run(tc.name, func(t *testing.T) {
				items := []proto.Item{
					{
						ID: "user-old#0", Seq: 10, TS: after.Add(-time.Minute), Role: "user", Kind: proto.KindText,
						Text: "earlier question",
					},
					{
						ID: "reply-old#0", Seq: 11, TS: tc.replyTS, Role: "assistant", Kind: proto.KindText,
						Text: "Earlier answer before task completed.",
					},
					{
						ID: "end-old#0", Seq: 12, TS: tc.replyTS.Add(time.Millisecond), Role: "system", Kind: "turn_duration",
					},
				}
				rid, supervising := AssistantReplyDelivery(items, after, conv, targetTurn)
				if rid != "" || supervising {
					t.Fatalf("stale closed ordinary round (%s): rid=%q supervising=%v, want empty reply and supervising=false", tc.name, rid, supervising)
				}
			})
		}
	})

	t.Run("closed ordinary round started before after with reply after delivers", func(t *testing.T) {
		items := []proto.Item{
			{
				ID: "user-pre#0", Seq: 10, TS: after.Add(-time.Second), Role: "user", Kind: proto.KindText,
				Text: "check the investigation result",
			},
			{
				ID: "reply-post#0", Seq: 11, TS: after.Add(time.Second), Role: "assistant", Kind: proto.KindText,
				Text: "The investigation completed and confirmed the result.",
			},
			{
				ID: "end-post#0", Seq: 12, TS: after.Add(2 * time.Second), Role: "system", Kind: "turn_duration",
			},
		}
		rid, supervising := AssistantReplyDelivery(items, after, conv, targetTurn)
		if rid != "reply-post#0" || supervising {
			t.Fatalf("closed ordinary round replying after cutoff: rid=%q supervising=%v, want reply-post#0 and supervising=false", rid, supervising)
		}
	})

	t.Run("open ordinary round started before after yields supervising without reply", func(t *testing.T) {
		items := []proto.Item{
			{
				ID: "user-pre-open#0", Seq: 10, TS: after.Add(-time.Second), Role: "user", Kind: proto.KindText,
				Text: "still-open owner turn",
			},
		}
		rid, supervising := AssistantReplyDelivery(items, after, conv, targetTurn)
		if rid != "" || !supervising {
			t.Fatalf("open ordinary round started before cutoff: rid=%q supervising=%v, want empty reply and supervising=true", rid, supervising)
		}
	})
}

func TestToolUseMayAffectSupervision(t *testing.T) {
	for _, tc := range []struct {
		name, input      string
		incomplete, want bool
	}{
		{name: "mcp__persona__task_review", want: true},
		{name: "mcp__persona__supervision_finish", want: true},
		{name: "mcp__persona__notify_user", want: true},
		{name: "mcp__persona__ask_user", want: true},
		{name: "task_review", want: true},
		{name: "supervision_finish", want: true},
		{name: "Bash", want: false},
		{name: "Read", want: false},
		{name: "mcp__other__task_review", want: false},
		{name: "persona_call", input: `{"name":"task_review","arguments":{"verdict":"needs_user"}}`, want: true},
		{name: "persona_tool_call", input: `{"name":"todo_create","arguments":{}}`, want: false},
		{name: "mcp__persona__persona_tool_call", input: `{"name":"task_review","arguments":[] }`, want: false},
		{name: "mcp__persona__persona_tool_call", incomplete: true, want: true},
		{name: "mcp__other__persona_tool_call", incomplete: true, want: false},
		{name: "", want: false},
	} {
		use := proto.Item{ToolName: tc.name, ToolInput: json.RawMessage(tc.input)}
		if tc.incomplete {
			use.Stored = &proto.StoredItem{Complete: false}
		}
		if got := ToolUseMayAffectSupervision(use); got != tc.want {
			t.Errorf("ToolUseMayAffectSupervision(%q, %q, incomplete=%t) = %v, want %v", tc.name, tc.input, tc.incomplete, got, tc.want)
		}
	}
}

func TestSupervisionRoundsMultiItemInputs(t *testing.T) {
	after := time.Date(2026, 1, 2, 9, 0, 0, 0, time.UTC)
	conv := "conv-main"
	targetTurn := proto.TaskResultTurnID("feed_turn_1")

	t.Run("image then text in one prompt stays one closed round and delivers reply", func(t *testing.T) {
		for _, userItemID := range []string{"u1#0", "u1#1"} {
			t.Run("turn_duration references "+userItemID, func(t *testing.T) {
				items := []proto.Item{
					{ID: "u1#0", Seq: 10, TS: after.Add(time.Minute), Role: "user", Kind: proto.KindImage},
					{ID: "u1#1", Seq: 10, TS: after.Add(time.Minute), Role: "user", Kind: proto.KindText, Text: "describe this screenshot"},
					{ID: "a1#0", Seq: 11, TS: after.Add(2 * time.Minute), Role: "assistant", Kind: proto.KindText, Text: "Here is the complete description of the screenshot."},
					{ID: "d1#0", Seq: 12, TS: after.Add(2*time.Minute + time.Millisecond), Role: "system", Kind: "turn_duration",
						TurnDuration: &proto.TurnDuration{Source: "agy_turn_end", UserItemID: userItemID}},
				}
				vis := SupervisionRoundVisibilities(items)
				if len(vis) != 1 || vis[0].StartSeq != 10 || !vis[0].Closed || vis[0].Silent {
					t.Fatalf("vis = %+v, want 1 closed non-silent round at seq 10", vis)
				}
				rid, supervising := AssistantReplyDelivery(items, after, conv, targetTurn)
				if rid != "a1#0" || supervising {
					t.Fatalf("AssistantReplyDelivery = (%q, %v), want (%q, false)", rid, supervising, "a1#0")
				}
			})
		}
	})

	t.Run("late turn_duration from prior turn does not close multi-item prompt", func(t *testing.T) {
		items := []proto.Item{
			{ID: "u1#0", Seq: 10, TS: after.Add(time.Minute), Role: "user", Kind: proto.KindImage},
			{ID: "u1#1", Seq: 10, TS: after.Add(time.Minute), Role: "user", Kind: proto.KindText, Text: "follow-up with image"},
			{ID: "d0#0", Seq: 11, TS: after.Add(time.Minute + time.Second), Role: "system", Kind: "turn_duration",
				TurnDuration: &proto.TurnDuration{Source: "agy_turn_end", UserItemID: "prev#0"}},
		}
		vis := SupervisionRoundVisibilities(items)
		if len(vis) != 1 || vis[0].Closed {
			t.Fatalf("vis = %+v, want 1 open round", vis)
		}
	})

	t.Run("text then image matches turn_duration referencing image item", func(t *testing.T) {
		items := []proto.Item{
			{ID: "1@abc#0", Seq: 10, TS: after.Add(time.Minute), Role: "user", Kind: proto.KindText, Text: "look at this"},
			{ID: "1@abc#media0", Seq: 10, TS: after.Add(time.Minute), Role: "user", Kind: proto.KindImage},
			{ID: "2@abc#0", Seq: 11, TS: after.Add(2 * time.Minute), Role: "assistant", Kind: proto.KindText, Text: "Looked closely and confirmed the result."},
			{ID: "2@abc#turn_duration", Seq: 12, TS: after.Add(2*time.Minute + time.Millisecond), Role: "system", Kind: "turn_duration",
				TurnDuration: &proto.TurnDuration{Source: "agy_turn_end", UserItemID: "1@abc#media0"}},
		}
		vis := SupervisionRoundVisibilities(items)
		if len(vis) != 1 || !vis[0].Closed {
			t.Fatalf("vis = %+v, want 1 closed round", vis)
		}
		rid, supervising := AssistantReplyDelivery(items, after, conv, targetTurn)
		if rid != "2@abc#0" || supervising {
			t.Fatalf("AssistantReplyDelivery = (%q, %v), want (%q, false)", rid, supervising, "2@abc#0")
		}
	})

	t.Run("multi-text silent supervision wake stays one silent closed round", func(t *testing.T) {
		items := []proto.Item{
			{ID: "w1#0", Seq: 10, TS: after.Add(time.Minute), Role: "user", Kind: proto.KindText, ClientMsgID: "wake-1", Text: "supervision wake part 1",
				Source: &proto.MessageSource{Kind: proto.SourceSupervision, ConversationID: conv, TaskResultTurnID: targetTurn}},
			{ID: "w1#1", Seq: 10, TS: after.Add(time.Minute), Role: "user", Kind: proto.KindText, ClientMsgID: "wake-1", Text: "supervision wake part 2"},
			{ID: "t1#0", Seq: 11, TS: after.Add(2 * time.Minute), Role: "assistant", Kind: proto.KindToolUse, ToolUseID: "fin1", ToolName: "mcp__persona__supervision_finish"},
			{ID: "t1#1", Seq: 12, TS: after.Add(2*time.Minute + time.Second), Role: "user", Kind: proto.KindToolResult, ToolUseID: "fin1", Text: `{"visibility":"silent"}`},
			{ID: "d1#0", Seq: 13, TS: after.Add(2*time.Minute + 2*time.Second), Role: "system", Kind: "turn_duration",
				TurnDuration: &proto.TurnDuration{Source: "agy_turn_end", UserItemID: "w1#0"}},
		}
		vis := SupervisionRoundVisibilities(items)
		if len(vis) != 1 || !vis[0].Silent || !vis[0].Closed {
			t.Fatalf("vis = %+v, want 1 silent closed round", vis)
		}
	})

	t.Run("opening image inherits text block source in delivery and silent classification", func(t *testing.T) {
		otherConvItems := []proto.Item{
			{ID: "u1#0", Seq: 10, TS: after.Add(time.Minute), Role: "user", Kind: proto.KindImage},
			{ID: "u1#1", Seq: 10, TS: after.Add(time.Minute), Role: "user", Kind: proto.KindText, Text: "side chat prompt",
				Source: &proto.MessageSource{Kind: proto.SourceConversation, ConversationID: "conv-other"}},
			{ID: "a1#0", Seq: 11, TS: after.Add(2 * time.Minute), Role: "assistant", Kind: proto.KindText, Text: "Answer for another conversation."},
			{ID: "d1#0", Seq: 12, TS: after.Add(2*time.Minute + time.Millisecond), Role: "system", Kind: "turn_duration",
				TurnDuration: &proto.TurnDuration{UserItemID: "u1#0"}},
		}
		rid, supervising := AssistantReplyDelivery(otherConvItems, after, conv, targetTurn)
		if rid != "" || supervising {
			t.Fatalf("other-conversation multi-item prompt: got (%q, %v), want (\"\", false)", rid, supervising)
		}

		silentWithImage := []proto.Item{
			{ID: "w1#0", Seq: 10, TS: after.Add(time.Minute), Role: "user", Kind: proto.KindImage},
			{ID: "w1#1", Seq: 10, TS: after.Add(time.Minute), Role: "user", Kind: proto.KindText, Text: "supervision wake",
				Source: &proto.MessageSource{Kind: proto.SourceSupervision, ConversationID: conv, TaskResultTurnID: targetTurn}},
			{ID: "t1#0", Seq: 11, TS: after.Add(2 * time.Minute), Role: "assistant", Kind: proto.KindToolUse, ToolUseID: "fin1", ToolName: "mcp__persona__supervision_finish"},
			{ID: "t1#1", Seq: 12, TS: after.Add(2*time.Minute + time.Second), Role: "user", Kind: proto.KindToolResult, ToolUseID: "fin1", Text: `{"visibility":"silent"}`},
			{ID: "d1#0", Seq: 13, TS: after.Add(2*time.Minute + 2*time.Second), Role: "system", Kind: "turn_duration",
				TurnDuration: &proto.TurnDuration{UserItemID: "w1#0"}},
		}
		if !CompletedSilentSupervisionRound(silentWithImage) {
			t.Fatal("CompletedSilentSupervisionRound = false for [image, supervision text] round, want true")
		}
	})

	t.Run("user image after same-seq tool_result starts a round", func(t *testing.T) {
		items := []proto.Item{
			{ID: "u1#0", Seq: 10, Role: "user", Kind: proto.KindToolResult, ToolUseID: "tool-1", Text: "ok"},
			{ID: "u1#1", Seq: 10, Role: "user", Kind: proto.KindImage},
		}
		if !IsSupervisionRoundInput(items, 1) {
			t.Fatal("IsSupervisionRoundInput(items, 1) = false for user image after same-seq tool_result, want true")
		}
	})

	t.Run("unsequenced image input starts new round while same-prefix multipart stays grouped", func(t *testing.T) {
		distinct := []proto.Item{
			{ID: "u1", Seq: 0, Role: "user", Kind: proto.KindText, Text: "first"},
			{ID: "a1", Seq: 0, Role: "assistant", Kind: proto.KindText, Text: "reply"},
			{ID: "u2", Seq: 0, Role: "user", Kind: proto.KindImage},
		}
		if !IsSupervisionRoundInput(distinct, 2) {
			t.Fatal("IsSupervisionRoundInput(distinct, 2) = false for distinct unsequenced image turn, want true")
		}

		multipart := []proto.Item{
			{ID: "u1#0", Seq: 0, Role: "user", Kind: proto.KindImage},
			{ID: "u1#1", Seq: 0, Role: "user", Kind: proto.KindText, Text: "caption"},
		}
		if !IsSupervisionRoundInput(multipart, 0) || IsSupervisionRoundInput(multipart, 1) {
			t.Fatalf("unsequenced multipart inputs = (%v, %v), want (true, false)",
				IsSupervisionRoundInput(multipart, 0), IsSupervisionRoundInput(multipart, 1))
		}
	})
}

func TestSupervisionRoundsCoalescedMultiSendLines(t *testing.T) {
	after := time.Date(2026, 1, 2, 9, 0, 0, 0, time.UTC)
	conv := "conv-main"
	turnA := proto.TaskResultTurnID("feed_turn_a")
	turnB := proto.TaskResultTurnID("feed_turn_b")

	t.Run("distinct ClientMsgIDs on one coalesced line stay separate rounds", func(t *testing.T) {
		items := []proto.Item{
			{ID: "line10#0", Seq: 10, TS: after.Add(time.Minute), Role: "user", Kind: proto.KindText, ClientMsgID: "wake-1", Text: "supervision wake",
				Source: &proto.MessageSource{Kind: proto.SourceSupervision, ConversationID: conv, TaskResultTurnID: turnA}},
			{ID: "line10#1", Seq: 10, TS: after.Add(time.Minute), Role: "user", Kind: proto.KindText, ClientMsgID: "owner-1", Text: "owner follow-up"},
			{ID: "a1#0", Seq: 11, TS: after.Add(2 * time.Minute), Role: "assistant", Kind: proto.KindText, Text: "Answered the owner with the full result."},
			{ID: "d1#0", Seq: 12, TS: after.Add(2*time.Minute + time.Millisecond), Role: "system", Kind: "turn_duration"},
		}
		vis := SupervisionRoundVisibilities(items)
		if len(vis) != 2 {
			t.Fatalf("vis = %+v, want 2 separate rounds", vis)
		}
		rid, supervising := AssistantReplyDelivery(items, after, conv, turnB)
		if rid != "a1#0" || supervising {
			t.Fatalf("AssistantReplyDelivery = (%q, %v), want (%q, false)", rid, supervising, "a1#0")
		}
	})

	t.Run("untagged owner text and source-tagged wake on same line without ClientMsgID stay separate", func(t *testing.T) {
		for _, tc := range []struct {
			name  string
			items []proto.Item
		}{
			{
				name: "wake then owner",
				items: []proto.Item{
					{ID: "line10#0", Seq: 10, TS: after.Add(time.Minute), Role: "user", Kind: proto.KindText, Text: "supervision wake",
						Source: &proto.MessageSource{Kind: proto.SourceSupervision, ConversationID: conv, TaskResultTurnID: turnA}},
					{ID: "line10#1", Seq: 10, TS: after.Add(time.Minute), Role: "user", Kind: proto.KindText, Text: "owner question"},
				},
			},
			{
				name: "owner then wake",
				items: []proto.Item{
					{ID: "line10#0", Seq: 10, TS: after.Add(time.Minute), Role: "user", Kind: proto.KindText, Text: "owner question"},
					{ID: "line10#1", Seq: 10, TS: after.Add(time.Minute), Role: "user", Kind: proto.KindText, Text: "supervision wake",
						Source: &proto.MessageSource{Kind: proto.SourceSupervision, ConversationID: conv, TaskResultTurnID: turnA}},
				},
			},
			{
				name: "two different task wakes",
				items: []proto.Item{
					{ID: "line10#0", Seq: 10, TS: after.Add(time.Minute), Role: "user", Kind: proto.KindText, Text: "wake A",
						Source: &proto.MessageSource{Kind: proto.SourceSupervision, ConversationID: conv, TaskResultTurnID: turnA}},
					{ID: "line10#1", Seq: 10, TS: after.Add(time.Minute), Role: "user", Kind: proto.KindText, Text: "wake B",
						Source: &proto.MessageSource{Kind: proto.SourceSupervision, ConversationID: conv, TaskResultTurnID: turnB}},
				},
			},
			{
				name: "distinct ID prefixes on same seq",
				items: []proto.Item{
					{ID: "send1#0", Seq: 10, TS: after.Add(time.Minute), Role: "user", Kind: proto.KindText, Text: "first"},
					{ID: "send2#0", Seq: 10, TS: after.Add(time.Minute), Role: "user", Kind: proto.KindText, Text: "second"},
				},
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				if !IsSupervisionRoundInput(tc.items, 0) || !IsSupervisionRoundInput(tc.items, 1) {
					t.Fatalf("IsSupervisionRoundInput = (%v, %v), want (true, true)",
						IsSupervisionRoundInput(tc.items, 0), IsSupervisionRoundInput(tc.items, 1))
				}
			})
		}
	})

	t.Run("image between two sends on same line does not bridge their provenance", func(t *testing.T) {
		items := []proto.Item{
			{ID: "line10#0", Seq: 10, TS: after.Add(time.Minute), Role: "user", Kind: proto.KindText, Text: "owner text"},
			{ID: "line10#1", Seq: 10, TS: after.Add(time.Minute), Role: "user", Kind: proto.KindImage},
			{ID: "line10#2", Seq: 10, TS: after.Add(time.Minute), Role: "user", Kind: proto.KindText, Text: "supervision wake",
				Source: &proto.MessageSource{Kind: proto.SourceSupervision, ConversationID: conv, TaskResultTurnID: turnA}},
		}
		if !IsSupervisionRoundInput(items, 0) || IsSupervisionRoundInput(items, 1) || !IsSupervisionRoundInput(items, 2) {
			t.Fatalf("boundaries = (%v, %v, %v), want (true, false, true)",
				IsSupervisionRoundInput(items, 0), IsSupervisionRoundInput(items, 1), IsSupervisionRoundInput(items, 2))
		}
	})

	t.Run("same-source supervision relays with different relay IDs on one line stay separate", func(t *testing.T) {
		sharedSrc := &proto.MessageSource{Kind: proto.SourceSupervision}
		items := []proto.Item{
			{ID: "line10#0", Seq: 10, TS: after.Add(time.Minute), Role: "user", Kind: proto.KindText,
				Text: prompts.RelayMessageText("first supervise wake", sharedSrc, "relay-1"), Source: sharedSrc},
			{ID: "line10#1", Seq: 10, TS: after.Add(time.Minute), Role: "user", Kind: proto.KindText,
				Text: prompts.RelayMessageText("second supervise wake", sharedSrc, "relay-2"), Source: sharedSrc},
		}
		if !IsSupervisionRoundInput(items, 0) || !IsSupervisionRoundInput(items, 1) {
			t.Fatalf("same-source distinct relays = (%v, %v), want (true, true)",
				IsSupervisionRoundInput(items, 0), IsSupervisionRoundInput(items, 1))
		}
		if id, ok := SupervisionRoundRelayID(SupervisionRoundOpeningInput(items, 1)); !ok || id != "relay-2" {
			t.Fatalf("second relay opening = (%q, %v), want (%q, true)", id, ok, "relay-2")
		}
	})
}
