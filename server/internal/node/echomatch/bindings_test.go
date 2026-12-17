package echomatch

import (
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

func TestRestoredStartBindings(t *testing.T) {
	var b Bindings
	input := proto.Item{Role: "user", Kind: proto.KindText, ID: "first#0", Text: "inspect the report"}
	media := proto.Item{Role: "user", Kind: proto.KindImage, ID: "first#1"}
	later := input
	later.ID = "other#0"
	page := []proto.Item{media, input, later}
	if &b.Apply(page)[0] != &page[0] {
		t.Fatal("empty bindings copied the page")
	}
	src := &proto.MessageSource{Kind: proto.SourceConversation, ConversationID: "peer"}
	b.Bind("first", nil, "original", src, true)
	got := b.Apply(page)
	if got[0].ClientMsgID != "original" || got[1].ClientMsgID != "original" || got[1].Source != src || got[2].ClientMsgID != "" {
		t.Fatal("input identity did not stay on the matched line")
	}
	if page[0].ClientMsgID != "" || page[1].Source != nil || &got[0] != &b.Apply(got)[0] {
		t.Fatal("mutated original or copied a previously tagged page")
	}
	page[1].ClientMsgID = "native"
	got = b.Apply(page)
	if &got[0] != &page[0] || got[1].ClientMsgID != "native" || got[0].ClientMsgID != "" || got[0].Source != nil {
		t.Fatal("a start replaced or split an explicit native identity")
	}
}

func TestRestoredStartParts(t *testing.T) {
	var b Bindings
	b.Bind("merged", []string{"merged#0", "merged#1"}, "started", nil, true)
	b.Bind("merged", []string{"merged#2"}, "later", nil, false)
	page := []proto.Item{
		{ID: "merged#0", ClientMsgID: "native", Role: "user", Kind: proto.KindText},
		{ID: "merged#1", Role: "user", Kind: proto.KindImage},
		{ID: "merged#2", Role: "user", Kind: proto.KindText},
		{ID: "merged#3", Role: "user", Kind: proto.KindText},
	}
	got := b.Apply(page)
	if got[0].ClientMsgID != "native" || got[1].ClientMsgID != "" || got[2].ClientMsgID != "later" || got[3].ClientMsgID != "" {
		t.Fatal("a conflicting start affected another send")
	}
}
