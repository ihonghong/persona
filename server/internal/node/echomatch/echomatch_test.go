package echomatch

import (
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/transcript"
)

func TestToolResultImageNotMatchedAsUserSend(t *testing.T) {
	now := time.Date(2026, 12, 17, 3, 0, 0, 0, time.UTC)

	toolResultLine := []proto.Item{
		{ID: "tr-1#0", Seq: 5, TS: now, Role: "user", Kind: proto.KindToolResult, ToolUseID: "toolu_1", Text: "image loaded"},
		{ID: "tr-1#1", Seq: 5, TS: now, Role: "user", Kind: proto.KindImage, ToolUseID: "toolu_1"},
	}
	userImageLine := []proto.Item{
		{ID: "u-img#0", Seq: 6, TS: now, Role: "user", Kind: proto.KindImage},
	}

	t.Run("Lines excludes tool-result image line but keeps user image line", func(t *testing.T) {
		all := append(append([]proto.Item(nil), toolResultLine...), userImageLine...)
		got := Lines(all, "persona")
		if len(got) != 1 || got[0].Key() != "u-img" {
			t.Fatalf("Lines returned %d lines (%+v), want only [u-img]", len(got), got)
		}
	})

	t.Run("Fits rejects tool-result image for pending image-only send", func(t *testing.T) {
		imgSend := NewSend("", "", 1)
		if Fits(imgSend, toolResultLine, nil) {
			t.Fatal("Fits matched a pending image-only send to a tool-result image line")
		}
		if !Fits(imgSend, userImageLine, nil) {
			t.Fatal("Fits rejected a real user image line for a pending image-only send")
		}
	})

	t.Run("SplitSpans ignores tool-result images when matching coalesced sends", func(t *testing.T) {
		coalescedWithToolImage := []proto.Item{
			{ID: "mix#0", Seq: 7, TS: now, Role: "user", Kind: proto.KindText, Text: "first message"},
			{ID: "mix#1", Seq: 7, TS: now, Role: "user", Kind: proto.KindImage, ToolUseID: "toolu_2"},
		}
		sends := []Send{
			NewSend("first message", "", 0),
			NewSend("", "", 1),
		}
		if spans := SplitSpans(coalescedWithToolImage, sends, nil); spans != nil {
			t.Fatalf("SplitSpans matched a tool-result image as a pending image send: %v", spans)
		}

		coalescedUserImages := []proto.Item{
			{ID: "ok#0", Seq: 8, TS: now, Role: "user", Kind: proto.KindText, Text: "first message"},
			{ID: "ok#1", Seq: 8, TS: now, Role: "user", Kind: proto.KindImage},
		}
		spans := SplitSpans(coalescedUserImages, sends, nil)
		if len(spans) != 2 || len(spans[0]) != 1 || spans[0][0] != "ok#0" || len(spans[1]) != 1 || spans[1][0] != "ok#1" {
			t.Fatalf("SplitSpans(real user image) = %v, want [[ok#0] [ok#1]]", spans)
		}
	})

	t.Run("Lines still keeps compact notice and user text", func(t *testing.T) {
		items := []proto.Item{
			{ID: "c1#0", Seq: 1, TS: now, Role: "system", Kind: proto.KindNotice, Text: transcript.CompactNotice},
			{ID: "u1#0", Seq: 2, TS: now, Role: "user", Kind: proto.KindText, Text: "hello"},
		}
		got := Lines(items, "persona")
		if len(got) != 2 {
			t.Fatalf("Lines returned %d lines, want 2", len(got))
		}
	})
}
