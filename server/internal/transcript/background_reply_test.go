package transcript

import (
	"encoding/json"
	"testing"

	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestBackgroundPlaceholderFoldsOnPageAndIncrementalWatch(t *testing.T) {
	for _, tc := range []struct {
		name, source, answer, wantKind string
		ownerSubscribed, ownerQuoted   bool
	}{
		{"supervision placeholder", proto.SourceSupervision, "No response requested.", proto.KindThinking, false, false},
		{"scheduled placeholder", proto.SourcePatrol, " [no content]。 ", proto.KindThinking, false, false},
		{"relay placeholder", proto.SourceConversation, "no content", proto.KindThinking, false, false},
		{"notice placeholder", proto.SourceNotice, "No response requested.", proto.KindThinking, false, false},
		{"owner card answer placeholder", proto.SourceNotice, "No response requested.", proto.KindText, true, false},
		{"owner quoted relay placeholder", proto.SourceConversation, "No response requested.", proto.KindText, false, true},
		{"substantive notice reply", proto.SourceNotice, "The release needs your approval.", proto.KindText, false, false},
		{"substantive supervision reply", proto.SourceSupervision, "The backup passed verification.", proto.KindText, false, false},
		{"phrase in a substantive reply", proto.SourceSupervision, "No response requested. That is what the log said.", proto.KindText, false, false},
		{"direct input", "", "No response requested.", proto.KindText, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ask := "Check the result."
			if tc.source != "" {
				ask = prompts.MessageSourceText(ask, &proto.MessageSource{Kind: tc.source, ConversationID: "peer",
					OwnerSubscribed: tc.ownerSubscribed, OwnerQuoted: tc.ownerQuoted})
			}
			lines := &tline{}
			lines.user("u1", "", "An earlier question.", 1)
			lines.reply("a1", "u1", "An earlier answer.", 2)
			lines.user("u2", "a1", ask, 3)
			lines.toolUse("t1", "u2", "call", 4)
			lines.toolResult("r1", "t1", "call", "OK", 5)
			lines.reply("a2", "r1", tc.answer, 6)
			f := NewFile(writeLines(t, lines))
			items, err := f.Refresh()
			if err != nil {
				t.Fatal(err)
			}
			tail := items[len(items)-1:]
			got := f.FoldBackgroundPlaceholders(tail)[0] // the watch sends only the new reply
			if got.Kind != tc.wantKind || got.ID != tail[0].ID || tail[0].Kind != proto.KindText {
				t.Fatalf("projected kind %q, want %q with stable ID and original item", got.Kind, tc.wantKind)
			}
			page := f.FoldBackgroundPlaceholders(items)
			if page[len(page)-1].Kind != tc.wantKind || BackgroundReplyMissing(page) != (tc.wantKind == proto.KindThinking) {
				t.Fatalf("page and completion disagree with the incremental projection")
			}
		})
	}
}

func TestBackgroundPlaceholderStopsAtTheNextUserInput(t *testing.T) {
	source := &proto.MessageSource{Kind: proto.SourceSupervision}
	lines := &tline{}
	lines.user("u1", "", prompts.MessageSourceText("Check the result.", source), 1)
	lines.reply("a1", "u1", "No response requested.", 2)
	lines.user("u2", "a1", "Quote the exact result.", 3)
	lines.reply("a2", "u2", "No response requested.", 4)
	f := NewFile(writeLines(t, lines))
	items, err := f.Refresh()
	if err != nil {
		t.Fatal(err)
	}
	page := f.FoldBackgroundPlaceholders(items)
	if page[1].Kind != proto.KindThinking || page[3].Kind != proto.KindText || BackgroundReplyMissing(page) {
		t.Fatal("the background source reached past a new direct input")
	}
}

func TestBackgroundReplyMissingDoesNotSuppressAnEarlierDirectTurn(t *testing.T) {
	patrol := proto.Item{Role: "user", Kind: proto.KindText,
		Text: prompts.MessageSourceText("Check the pending work", &proto.MessageSource{Kind: proto.SourcePatrol})}
	direct := proto.Item{Role: "user", Kind: proto.KindText, Text: "Show me the details"}
	answer := proto.Item{Role: "assistant", Kind: proto.KindText, Text: "Here are the details"}
	for _, tc := range []struct {
		name  string
		items []proto.Item
		want  bool
	}{
		{name: "next patrol input has not answered the direct turn", items: []proto.Item{direct, answer, patrol}, want: false},
		{name: "background input with no answer stays quiet", items: []proto.Item{patrol}, want: true},
		{name: "another unanswered background turn stays quiet", items: []proto.Item{patrol, answer, patrol}, want: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := BackgroundReplyMissing(tc.items); got != tc.want {
				t.Fatalf("BackgroundReplyMissing = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestRoutineConversationReplyKeepsExplicitPromotion(t *testing.T) {
	relayed := proto.Item{Role: "user", Kind: proto.KindText,
		Text: prompts.MessageSourceText("Report the result", &proto.MessageSource{Kind: proto.SourceConversation, ConversationID: "leader"})}
	answer := proto.Item{Role: "assistant", Kind: proto.KindText, Text: "The check passed"}
	notify := proto.Item{Role: "assistant", Kind: proto.KindToolUse, ToolName: "notify_user", ToolUseID: "notify-1"}
	notified := proto.Item{Role: "user", Kind: proto.KindToolResult, ToolUseID: "notify-1", Text: "sent"}
	scheduled := proto.Item{Role: "user", Kind: proto.KindText,
		Text: prompts.MessageSourceText("Run the daily check", &proto.MessageSource{Kind: proto.SourcePatrol})}
	for _, tc := range []struct {
		name  string
		items []proto.Item
		want  bool
	}{
		{name: "routine relay", items: []proto.Item{relayed, answer}, want: true},
		{name: "unanswered relay after owner answer", items: []proto.Item{{Role: "user", Kind: proto.KindText, Text: "Show the result."}, answer, relayed}, want: false},
		{name: "unanswered relay after public result", items: []proto.Item{relayed, notify, notified, answer, relayed}, want: false},
		{name: "unanswered relay after routine result", items: []proto.Item{relayed, answer, relayed}, want: true},
		{name: "no completed reply yet", items: []proto.Item{relayed}, want: false},
		{name: "successful owner notification", items: []proto.Item{relayed, notify, notified, answer}, want: false},
		{name: "failed owner notification", items: []proto.Item{relayed, notify, proto.Item{Role: "user", Kind: proto.KindToolResult, ToolUseID: "notify-1", Text: "offline", IsError: true}, answer}, want: true},
		{name: "scheduled round", items: []proto.Item{scheduled, answer}, want: false},
		{name: "authoritative folded promotion", items: []proto.Item{relayed, {Role: "assistant", Kind: proto.KindFold, Fold: &proto.Fold{SupervisionUser: true}}, answer}, want: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := RoutineConversationReply(tc.items); got != tc.want {
				t.Fatalf("RoutineConversationReply = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestFinishedRelayUsesThePreviousAnswerOnANodePage(t *testing.T) {
	lines := &tline{}
	lines.user("u1", "", "Show the summary.", 1)
	lines.reply("a1", "u1", "Here is the summary.", 2)
	relay := prompts.MessageSourceText("Send a status update.", &proto.MessageSource{Kind: proto.SourceConversation, ConversationID: "peer"})
	lines.user("r1", "a1", relay, 3)
	f := NewFile(writeLines(t, lines))
	if _, err := f.Refresh(); err != nil {
		t.Fatal(err)
	}
	page, _, _ := f.PageTurns(0, 2, 2000)
	if len(page) != 3 {
		t.Fatalf("completed pair and pending relay: %v", page)
	}
	for _, extra := range [][]proto.Item{
		nil,
		{{Kind: proto.KindNotice, TurnDuration: &proto.TurnDuration{UserItemID: page[0].ID}}},
		{{Kind: proto.KindThinking, Role: "assistant", Text: "Checking the new item."}, {Kind: proto.KindText, Role: "assistant", Text: "Looking it up.", Narration: true}},
	} {
		items := append(append([]proto.Item{}, page...), extra...)
		if BackgroundReplyMissing(items) || RoutineConversationReply(items) {
			t.Fatal("an unanswered relay took the alert for the earlier direct reply")
		}
	}
}

func TestUnansweredRelayKeepsThePreviousFailureOrPromotionVisible(t *testing.T) {
	request := proto.Item{ID: "first", Role: "user", Kind: proto.KindText, Text: "Report the result.", Source: &proto.MessageSource{Kind: proto.SourceConversation}}
	next := request
	next.ID = "next"
	for _, tc := range []struct {
		name    string
		outcome []proto.Item
	}{
		{"runtime error text", []proto.Item{{Role: "assistant", Kind: proto.KindText, Text: "API Error: 529 overloaded"}}},
		{"interruption notice", []proto.Item{{Kind: proto.KindNotice, Text: InterruptedNotice}}},
		{"model refusal", []proto.Item{{Role: "assistant", Kind: proto.KindNotice, ModelRefusal: &proto.ModelRefusal{}}}},
		{"promoted without further text", []proto.Item{{Kind: proto.KindToolUse, ToolName: "notify_user", ToolUseID: "notice"}, {Role: "user", Kind: proto.KindToolResult, ToolUseID: "notice", Text: "sent"}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			items := append([]proto.Item{request}, tc.outcome...)
			items = append(items, next)
			if BackgroundReplyMissing(items) || RoutineConversationReply(items) {
				t.Fatal("the unfinished relay hid a completed failure or an owner-visible result")
			}
		})
	}
}

func TestBackgroundReplyMultipartAndCoalescedInputs(t *testing.T) {
	direct := proto.Item{ID: "u0#0", Seq: 1, Role: "user", Kind: proto.KindText, Text: "Show the report."}
	answer := proto.Item{ID: "a0#0", Seq: 2, Role: "assistant", Kind: proto.KindText, Text: "Here is the report."}
	patrolSrc := &proto.MessageSource{Kind: proto.SourcePatrol}
	convSrc := &proto.MessageSource{Kind: proto.SourceConversation, ConversationID: "peer"}

	t.Run("coalesced_owner_image_not_misclassified_as_background", func(t *testing.T) {
		items := []proto.Item{
			{ID: "u1#0", Seq: 10, Role: "user", Kind: proto.KindText, Text: "Relay check.", Source: convSrc},
			{ID: "u1#1", Seq: 10, Role: "user", Kind: proto.KindImage, ClientMsgID: "owner-msg-1"},
			{ID: "a1#0", Seq: 11, Role: "assistant", Kind: proto.KindText, Text: "No response requested."},
		}
		if BackgroundReplyMissing(items) {
			t.Fatal("owner image with ClientMsgID coalesced onto background line was misclassified as background")
		}
		items[2].Text = "Here is what the screenshot shows."
		if RoutineConversationReply(items) {
			t.Fatal("owner image with ClientMsgID coalesced onto conversation relay was silenced as routine relay")
		}
	})

	t.Run("unsequenced_owner_image_after_patrol", func(t *testing.T) {
		items := []proto.Item{
			{ID: "p1", Role: "user", Kind: proto.KindText, Text: "Check work.", Source: patrolSrc},
			{ID: "img1", Role: "user", Kind: proto.KindImage},
			{ID: "a1", Role: "assistant", Kind: proto.KindText, Text: "No response requested."},
		}
		if BackgroundReplyMissing(items) {
			t.Fatal("unsequenced owner image (Seq=0) must not inherit preceding patrol source")
		}
	})

	t.Run("trailing_multipart_patrol_text_plus_image_preserves_owner_turn", func(t *testing.T) {
		items := []proto.Item{
			direct,
			answer,
			{ID: "p1#0", Seq: 3, Role: "user", Kind: proto.KindText, Text: "Check work.", Source: patrolSrc},
			{ID: "p1#1", Seq: 3, Role: "user", Kind: proto.KindImage},
		}
		if BackgroundReplyMissing(items) {
			t.Fatal("trailing multipart patrol (text+image) silenced earlier direct owner turn")
		}
	})

	t.Run("trailing_multipart_patrol_image_plus_text_preserves_owner_turn", func(t *testing.T) {
		items := []proto.Item{
			direct,
			answer,
			{ID: "p1#media0", Seq: 3, Role: "user", Kind: proto.KindImage},
			{ID: "p1#0", Seq: 3, Role: "user", Kind: proto.KindText, Text: "Check work.", Source: patrolSrc},
		}
		if BackgroundReplyMissing(items) {
			t.Fatal("trailing multipart patrol (image+text) silenced earlier direct owner turn")
		}
	})

	t.Run("trailing_multipart_patrol_image_plus_text_after_background_stays_quiet", func(t *testing.T) {
		items := []proto.Item{
			{ID: "p1#0", Seq: 1, Role: "user", Kind: proto.KindText, Text: "First patrol.", Source: patrolSrc},
			{ID: "a1#0", Seq: 2, Role: "assistant", Kind: proto.KindText, Text: "No response requested."},
			{ID: "p2#media0", Seq: 3, Role: "user", Kind: proto.KindImage},
			{ID: "p2#0", Seq: 3, Role: "user", Kind: proto.KindText, Text: "Second patrol.", Source: patrolSrc},
		}
		if !BackgroundReplyMissing(items) {
			t.Fatal("trailing image-first patrol after silent patrol must stay quiet instead of treating orphaned media item as direct turn")
		}
	})

	t.Run("image_first_relay_closed_by_media_user_item_id", func(t *testing.T) {
		items := []proto.Item{
			direct,
			answer,
			{ID: "1@abc#media0", Seq: 3, Role: "user", Kind: proto.KindImage},
			{ID: "1@abc#0", Seq: 3, Role: "user", Kind: proto.KindText, Text: "Status ping.", Source: convSrc},
			{ID: "2@abc#turn_duration", Seq: 4, Role: "system", Kind: "turn_duration", TurnDuration: &proto.TurnDuration{UserItemID: "1@abc#media0"}},
		}
		if !BackgroundReplyMissing(items) {
			t.Fatal("image-first relay closed by media UserItemID should count as completed background turn without reply")
		}
	})

	t.Run("unanswered_image_first_relay_after_routine_reply", func(t *testing.T) {
		items := []proto.Item{
			{ID: "r1#0", Seq: 1, Role: "user", Kind: proto.KindText, Text: "Routine check.", Source: convSrc},
			{ID: "a1#0", Seq: 2, Role: "assistant", Kind: proto.KindText, Text: "All green."},
			{ID: "3@abc#media0", Seq: 3, Role: "user", Kind: proto.KindImage},
			{ID: "3@abc#0", Seq: 3, Role: "user", Kind: proto.KindText, Text: "Follow-up ping.", Source: convSrc},
		}
		if !RoutineConversationReply(items) {
			t.Fatal("unanswered image-first relay must unwind as one group to expose completed routine reply above")
		}
	})

	t.Run("clipped_thinking_not_treated_as_placeholder_outcome", func(t *testing.T) {
		items := []proto.Item{
			direct,
			answer,
			{ID: "r1#0", Seq: 3, Role: "user", Kind: proto.KindText, Text: "Check status.", Source: convSrc},
			{ID: "t1#0", Seq: 4, Role: "assistant", Kind: proto.KindThinking, Text: "No response requested", FullSize: 500},
		}
		if BackgroundReplyMissing(items) {
			t.Fatal("clipped thinking block (FullSize > 0) must not count as a placeholder relay outcome")
		}
	})

	t.Run("stale_prior_turn_duration_after_trailing_patrol_preserves_owner_turn", func(t *testing.T) {
		base := []proto.Item{
			direct,
			answer,
			{ID: "p1#0", Seq: 3, Role: "user", Kind: proto.KindText, Text: "Check work.", Source: patrolSrc},
			{ID: "p1#1", Seq: 3, Role: "user", Kind: proto.KindImage},
		}
		stale := append(append([]proto.Item{}, base...), proto.Item{
			ID: "td0", Seq: 4, Role: "system", Kind: "turn_duration",
			TurnDuration: &proto.TurnDuration{UserItemID: direct.ID},
		})
		if BackgroundReplyMissing(stale) {
			t.Fatal("stale prior-turn duration after unanswered trailing patrol silenced direct owner turn")
		}
		closed := append(append([]proto.Item{}, base...), proto.Item{
			ID: "td1", Seq: 4, Role: "system", Kind: "turn_duration",
			TurnDuration: &proto.TurnDuration{UserItemID: "p1#0"},
		})
		if !BackgroundReplyMissing(closed) {
			t.Fatal("patrol closed by its own duration without reply should remain quiet")
		}
	})

	t.Run("fold_background_placeholders_preserves_echo_identity_on_coalesced_line", func(t *testing.T) {
		relay := prompts.MessageSourceText("Relay check.", convSrc)
		lines := &tline{}
		raw, err := json.Marshal(map[string]any{
			"type": "user", "uuid": "u1", "timestamp": ts(1),
			"message": map[string]any{"role": "user", "content": []any{
				map[string]any{"type": "text", "text": relay},
				map[string]any{"type": "image", "source": map[string]any{"type": "base64", "media_type": "image/png", "data": "AA=="}},
			}},
		})
		if err != nil {
			t.Fatal(err)
		}
		lines.add(string(raw))
		lines.reply("a1", "u1", "No response requested.", 2)
		f := NewFile(writeLines(t, lines))
		items, err := f.Refresh()
		if err != nil {
			t.Fatal(err)
		}
		if len(items) != 3 || items[1].Kind != proto.KindImage || items[2].Kind != proto.KindText {
			t.Fatalf("unexpected parsed items: %+v", items)
		}
		// Control: untagged image belongs to the background relay, so placeholder folds.
		if folded := f.FoldBackgroundPlaceholders(items); folded[2].Kind != proto.KindThinking {
			t.Fatalf("untagged background text+image should fold placeholder, got %q", folded[2].Kind)
		}
		// Page read with echo-tagged owner image on the same coalesced line must stay visible.
		tagged := append([]proto.Item{}, items...)
		tagged[1].ClientMsgID = "owner-img-1"
		if got := f.FoldBackgroundPlaceholders(tagged); got[2].Kind != proto.KindText {
			t.Fatalf("echo-tagged owner image on coalesced line should keep placeholder visible, got %q", got[2].Kind)
		}
		// Incremental watch (reply-only tail) with echo tagger must also keep placeholder visible.
		tagger := func(before []proto.Item) []proto.Item {
			out := append([]proto.Item{}, before...)
			for i := range out {
				if out[i].ID == items[1].ID {
					out[i].ClientMsgID = "owner-img-1"
				}
			}
			return out
		}
		if got := f.FoldBackgroundPlaceholdersWith(items[2:], tagger); got[0].Kind != proto.KindText {
			t.Fatalf("incremental watch with echo tagger should keep owner placeholder visible, got %q", got[0].Kind)
		}
	})
}
