package compaction

import (
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

func TestHandoffReadsTheLastSummaryAndWhatCameAfter(t *testing.T) {
	items := []proto.Item{
		{Seq: 1, Role: "user", Kind: proto.KindText, Text: "压缩前的问题"},
		{Seq: 5, Role: "user", Kind: proto.KindText, Text: "<persona-context kind=\"context\" title=\"接上旧主对话\" url=\"\">\n更早的\n</persona-context>\n<persona-context>\n快照\n</persona-context>\n之后的问题"},
		{Seq: 6, Role: "assistant", Kind: proto.KindToolUse, Text: "工具"},
		{Seq: 7, Role: "assistant", Kind: proto.KindText, Text: strings.Repeat("长", handoffTurnMax+50)},
		{Seq: 8, Role: "system", Kind: proto.KindNotice, Text: "提示"},
		{Seq: 9, Role: "user", Kind: proto.KindText, Text: "<persona-context kind=\"context\" title=\"接上旧主对话\" url=\"\">\n更早的\n</persona-context>\n<persona-context>\n快照\n</persona-context>\n"},
	}
	got := RecentTurns(items, 4, false)
	if len(got) != 2 || got[0] != (HandoffTurn{Role: "user", Text: "之后的问题"}) || got[1].Role != "assistant" ||
		len([]rune(got[1].Text)) != handoffTurnMax+1 {
		t.Fatalf("recent: %+v", got)
	}
	var many []proto.Item
	for i := range 40 {
		many = append(many, proto.Item{Seq: i + 1, Role: "user", Kind: proto.KindText, Text: strings.Repeat("字", 700)})
	}
	got = RecentTurns(many, 0, false)
	total := 0
	for _, t := range got {
		total += len([]rune(t.Text))
	}
	if len(got) == 0 || len(got) > handoffTurns || total > handoffRecentMax || got[len(got)-1].Text != many[39].Text {
		t.Fatalf("bounded, newest kept: %d messages, %d characters", len(got), total)
	}
}

// With skip_background (assistant.main_handoff_skips_background) the recent messages a new main conversation carries
// are the owner's own exchanges: a round the owner did not start (here supervision and a patrol) is left out with the
// replies and tools it ran; without it, every round's text is carried as before.
func TestHandoffCanLeaveTheBackgroundRoundsOut(t *testing.T) {
	items := []proto.Item{
		{Seq: 1, Role: "user", Kind: proto.KindText, Text: "plan the trip", ClientMsgID: "m1"},
		{Seq: 2, Role: "assistant", Kind: proto.KindText, Text: "Here is a plan."},
		{Seq: 3, Role: "user", Kind: proto.KindText, Text: "check the build task", Source: &proto.MessageSource{Kind: proto.SourceSupervision}},
		{Seq: 4, Role: "assistant", Kind: proto.KindToolUse, Text: "tool"},
		{Seq: 5, Role: "user", Kind: proto.KindToolResult, Text: "result"},
		{Seq: 6, Role: "assistant", Kind: proto.KindText, Text: "The build task is on track."},
		{Seq: 7, Role: "user", Kind: proto.KindText, Text: "daily check", Source: &proto.MessageSource{Kind: proto.SourcePatrol}},
		{Seq: 8, Role: "assistant", Kind: proto.KindText, Text: "Nothing new."},
		{Seq: 9, Role: "user", Kind: proto.KindText, Text: "book the hotel", ClientMsgID: "m2"},
		{Seq: 10, Role: "assistant", Kind: proto.KindText, Text: "Booked."},
	}
	text := func(turns []HandoffTurn) []string {
		var out []string
		for _, turn := range turns {
			out = append(out, turn.Text)
		}
		return out
	}
	all := text(RecentTurns(items, 0, false))
	if want := []string{"plan the trip", "Here is a plan.", "check the build task", "The build task is on track.", "daily check", "Nothing new.", "book the hotel", "Booked."}; strings.Join(all, "|") != strings.Join(want, "|") {
		t.Fatalf("every round: %q", all)
	}
	own := text(RecentTurns(items, 0, true))
	if want := []string{"plan the trip", "Here is a plan.", "book the hotel", "Booked."}; strings.Join(own, "|") != strings.Join(want, "|") {
		t.Fatalf("the owner's own: %q", own)
	}
	// a round that started before the last summary is still followed past it: its reply is left out too
	if own := text(RecentTurns(items, 4, true)); strings.Join(own, "|") != "book the hotel|Booked." {
		t.Fatalf("after the summary: %q", own)
	}
}
