package logicalrow

import (
	"errors"
	"slices"
	"testing"

	"github.com/nwverse/persona/server/internal/conversationlog/logwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestConversationSpaceIDsDeduplicatesInOrder(t *testing.T) {
	c := &db.LogicalConversation{
		MachineID: "MacMiniWork1",
		SessionID: "root-id",
		Segments: []logwire.Segment{
			activeSegment("s1", "mini3", "root-id"),
			activeSegment("s2", "mini3", "seg-2"),
		},
	}
	got := ConversationSpaceIDs(c, "", "root-id", "extra-id")
	want := []string{"root-id", "extra-id", "seg-2"}
	if !slices.Equal(got, want) {
		t.Fatalf("ConversationSpaceIDs = %v, want %v", got, want)
	}
}

func TestChooseSpace(t *testing.T) {
	strictness := func(space string) int {
		if space == "" {
			t.Fatal("the default space has no track policy")
		}
		if space == "private" {
			return 2
		}
		return 0
	}
	noted := map[string]string{"root": "", "a": "alpha", "b": "beta", "part": "private"}
	for _, tc := range []struct {
		name     string
		ids      []string
		existing string
		want     string
		known    bool
	}{
		{"unknown", []string{"missing"}, "", "", false},
		{"confirmed default", []string{"root", "missing"}, "", "", true},
		{"named beats default", []string{"root", "b"}, "", "beta", true},
		{"strict segment", []string{"root", "part"}, "alpha", "private", true},
		{"strict existing", []string{"a"}, "private", "private", true},
		{"existing alone", nil, "beta", "beta", true},
		{"tie by name", []string{"b", "a"}, "", "alpha", true},
		{"tie with existing", []string{"a"}, "beta", "alpha", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, known := ChooseSpace(tc.ids, tc.existing, noted, strictness)
			if got != tc.want || known != tc.known {
				t.Fatalf("got (%q, %t), want (%q, %t)", got, known, tc.want, tc.known)
			}
		})
	}
}

func TestSpaceBatchIsolatesRoots(t *testing.T) {
	var batch SpaceBatch
	rows := []proto.Session{{SessionID: "a"}, {SessionID: "physical", Space: "other"}, {SessionID: "b"}, {SessionID: "c"}}
	for _, i := range []int{0, 2} {
		id := rows[i].SessionID
		batch.Add(i, &db.LogicalConversation{SessionID: id, Segments: []logwire.Segment{
			activeSegment("segment", "box", id+"-part"),
		}}, id)
	}
	batch.Add(3, nil, "c")
	if !slices.Equal(batch.LookupIDs(), []string{"a", "a-part", "b", "b-part", "c"}) {
		t.Fatalf("unexpected lookup IDs: %v", batch.LookupIDs())
	}
	noted := map[string]string{"a": "", "a-part": "private", "b": ""}
	rank := func(string) int { return 0 }
	batch.Apply(rows, nil, noted, nil, rank)
	if rows[0].Space != "private" || rows[1].Space != "other" || rows[2].Space != "" || rows[3].Space != "" {
		t.Fatal("inventory applied a space to the wrong row")
	}
	known := make([]bool, len(rows))
	batch.Apply(rows, known, noted, nil, rank)
	if !slices.Equal(known, []bool{true, false, true, false}) {
		t.Fatalf("expected a private root, a skipped row, a confirmed default and a miss, got %v", known)
	}
}

func TestSpaceBatchPartialRead(t *testing.T) {
	var batch SpaceBatch
	rows := []proto.Session{{SessionID: "a", Space: "existing"}, {SessionID: "b"}}
	batch.Add(0, &db.LogicalConversation{SessionID: "a", Segments: []logwire.Segment{
		activeSegment("segment", "box", "missing"),
	}}, "a")
	batch.Add(1, nil, "b")
	known := make([]bool, len(rows))
	batch.Apply(rows, known, map[string]string{"a": "alpha", "b": "private"}, errors.New("unavailable"), func(string) int { return 0 })
	if known[0] || rows[0].Space != "existing" || !known[1] || rows[1].Space != "private" {
		t.Fatalf("partial lookup: known=%v spaces=%q,%q", known, rows[0].Space, rows[1].Space)
	}
}
