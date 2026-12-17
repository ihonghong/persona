package hubttft

import (
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

func TestHubTTFTFallbackAndNodePassthrough(t *testing.T) {
	var tr Tracker
	t0 := time.Date(2026, 11, 21, 14, 0, 0, 0, time.UTC)

	// Historical replay without live send/delta stays omitted.
	hist := []proto.Item{{ID: "h1#0", Seq: 1, TS: t0, Role: "assistant", Kind: proto.KindText, Text: "historical"}}
	if tr.Annotate("m1", "s1", hist, false) || hist[0].TTFTMS != nil {
		t.Fatalf("historical replay must omit ttft_ms: %v", hist[0].TTFTMS)
	}

	// Hub fallback path: send armed -> first delta -> session.items without node ttft_ms.
	tr.Arm("m1", "s1", t0)
	ms, ok := tr.FirstToken("m1", "s1", t0.Add(310*time.Millisecond))
	if !ok || ms != 310 {
		t.Fatalf("hub firstToken = %d (%v), want 310 (true)", ms, ok)
	}
	live := []proto.Item{
		{ID: "u1#0", Seq: 1, TS: t0, Role: "user", Kind: proto.KindText, Text: "hello"},
		{ID: "a1#0", Seq: 2, TS: t0.Add(320 * time.Millisecond), Role: "assistant", Kind: proto.KindText, Text: "world"},
	}
	if !tr.Annotate("m1", "s1", live, true) || live[1].TTFTMS == nil || *live[1].TTFTMS != 310 {
		t.Fatalf("hub fallback failed to attach ttft_ms: %+v", live[1].TTFTMS)
	}

	// Node-provided TTFTMS takes precedence and is never overwritten by Hub fallback.
	tr.Arm("m1", "s2", t0)
	tr.FirstToken("m1", "s2", t0.Add(500*time.Millisecond))
	fromNode := []proto.Item{
		{ID: "a2#0", Seq: 1, TS: t0.Add(510 * time.Millisecond), Role: "assistant", Kind: proto.KindText, Text: "fast", TTFTMS: proto.Int64(190)},
		{ID: "a2#1", Seq: 2, TS: t0.Add(700 * time.Millisecond), Role: "assistant", Kind: proto.KindText, Text: "tail"},
	}
	tr.Annotate("m1", "s2", fromNode, true)
	if fromNode[0].TTFTMS == nil || *fromNode[0].TTFTMS != 190 {
		t.Fatalf("node-provided ttft_ms overwritten: %v", fromNode[0].TTFTMS)
	}
	if fromNode[1].TTFTMS != nil {
		t.Fatalf("second item should stay nil after node ttft_ms consumed turn: %v", *fromNode[1].TTFTMS)
	}
}

func TestHubTTFTItemBeforeDeltaAndLatestPageBind(t *testing.T) {
	var tr Tracker
	t0 := time.Date(2026, 11, 22, 10, 0, 0, 0, time.UTC)

	// Item-before-delta ordering: session.items arrives first while armed, then session.delta arrives.
	tr.Arm("m1", "s-order", t0)
	pushed := []proto.Item{
		{ID: "old#0", Seq: 1, TS: t0.Add(-30 * time.Second), Role: "assistant", Kind: proto.KindText, Text: "prior"},
		{ID: "a1#0", Seq: 2, TS: t0.Add(200 * time.Millisecond), Role: "assistant", Kind: proto.KindText, Text: "reply"},
	}
	tr.Annotate("m1", "s-order", pushed, true)
	ms, ok := tr.FirstToken("m1", "s-order", t0.Add(240*time.Millisecond))
	if !ok || ms != 240 {
		t.Fatalf("firstToken = %d (%v), want 240 (true)", ms, ok)
	}
	// Follow-up read of a1#0 (even with allowBind=false) returns 240ms; second item stays nil.
	reread := []proto.Item{
		{ID: "a1#0", Seq: 2, TS: t0.Add(200 * time.Millisecond), Role: "assistant", Kind: proto.KindText, Text: "reply"},
		{ID: "a1#1", Seq: 3, TS: t0.Add(500 * time.Millisecond), Role: "assistant", Kind: proto.KindText, Text: "extra"},
	}
	if !tr.Annotate("m1", "s-order", reread, false) || reread[0].TTFTMS == nil || *reread[0].TTFTMS != 240 {
		t.Fatalf("item-before-delta lost ttft_ms on reread: %+v", reread[0].TTFTMS)
	}
	if reread[1].TTFTMS != nil {
		t.Fatalf("second item must stay nil after awaiting item bound: %v", *reread[1].TTFTMS)
	}

	// Native node ttft_ms arriving while armed consumes the turn so a late delta is ignored.
	tr.Arm("m1", "s-native", t0)
	nativeItems := []proto.Item{
		{ID: "n1#0", Seq: 1, TS: t0.Add(150 * time.Millisecond), Role: "assistant", Kind: proto.KindText, Text: "ok", TTFTMS: proto.Int64(145)},
	}
	tr.Annotate("m1", "s-native", nativeItems, true)
	if _, late := tr.FirstToken("m1", "s-native", t0.Add(400*time.Millisecond)); late {
		t.Fatal("late delta should be ignored after native ttft_ms consumed armed turn")
	}
}

func TestHubTTFTDisarmClearsBoundFallbackAndNativeOverwritesFallback(t *testing.T) {
	t0 := time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC)

	t.Run("disarm clears fallback bound via delta-then-item", func(t *testing.T) {
		var tr Tracker
		tr.Arm("m1", "s-q1", t0)
		if _, ok := tr.FirstToken("m1", "s-q1", t0.Add(80*time.Millisecond)); !ok {
			t.Fatal("expected FirstToken to record pending fallback")
		}
		live := []proto.Item{{ID: "prev#0", Seq: 1, TS: t0.Add(90 * time.Millisecond), Role: "assistant", Kind: proto.KindText, Text: "prior turn"}}
		if !tr.Annotate("m1", "s-q1", live, true) || live[0].TTFTMS == nil || *live[0].TTFTMS != 80 {
			t.Fatalf("expected temporary fallback bind before disarm, got %+v", live[0].TTFTMS)
		}
		// Queued/refused send disarms t0: the bogus fallback binding must be rolled back.
		tr.Disarm("m1", "s-q1", t0)
		reread := []proto.Item{{ID: "prev#0", Seq: 1, TS: t0.Add(90 * time.Millisecond), Role: "assistant", Kind: proto.KindText, Text: "prior turn"}}
		if tr.Annotate("m1", "s-q1", reread, false) || reread[0].TTFTMS != nil {
			t.Fatalf("Disarm leaked bound fallback ttft_ms after delta-then-item: %v", reread[0].TTFTMS)
		}
	})

	t.Run("disarm clears fallback bound via item-then-delta", func(t *testing.T) {
		var tr Tracker
		tr.Arm("m1", "s-q2", t0)
		pushed := []proto.Item{{ID: "prev#1", Seq: 1, TS: t0.Add(50 * time.Millisecond), Role: "assistant", Kind: proto.KindText, Text: "prior turn"}}
		tr.Annotate("m1", "s-q2", pushed, true)
		if _, ok := tr.FirstToken("m1", "s-q2", t0.Add(75*time.Millisecond)); !ok {
			t.Fatal("expected FirstToken to bind awaiting item")
		}
		tr.Disarm("m1", "s-q2", t0)
		reread := []proto.Item{{ID: "prev#1", Seq: 1, TS: t0.Add(50 * time.Millisecond), Role: "assistant", Kind: proto.KindText, Text: "prior turn"}}
		if tr.Annotate("m1", "s-q2", reread, false) || reread[0].TTFTMS != nil {
			t.Fatalf("Disarm leaked bound fallback ttft_ms after item-then-delta: %v", reread[0].TTFTMS)
		}
	})

	t.Run("disarm with different timestamp preserves prior turn binding", func(t *testing.T) {
		var tr Tracker
		tr.Arm("m1", "s-keep", t0)
		tr.FirstToken("m1", "s-keep", t0.Add(300*time.Millisecond))
		turn1 := []proto.Item{{ID: "t1#0", Seq: 1, TS: t0.Add(310 * time.Millisecond), Role: "assistant", Kind: proto.KindText, Text: "turn 1"}}
		tr.Annotate("m1", "s-keep", turn1, true)
		t1 := t0.Add(2 * time.Second)
		tr.Arm("m1", "s-keep", t1)
		tr.Disarm("m1", "s-keep", t1)
		reread := []proto.Item{{ID: "t1#0", Seq: 1, TS: t0.Add(310 * time.Millisecond), Role: "assistant", Kind: proto.KindText, Text: "turn 1"}}
		if !tr.Annotate("m1", "s-keep", reread, false) || reread[0].TTFTMS == nil || *reread[0].TTFTMS != 300 {
			t.Fatalf("Disarm of newer send erased prior turn binding: %+v", reread[0].TTFTMS)
		}
	})

	t.Run("native ttft_ms overwrites cached fallback and survives disarm", func(t *testing.T) {
		var tr Tracker
		tr.Arm("m1", "s-nat", t0)
		tr.FirstToken("m1", "s-nat", t0.Add(260*time.Millisecond))
		first := []proto.Item{{ID: "m1#0", Seq: 1, TS: t0.Add(270 * time.Millisecond), Role: "assistant", Kind: proto.KindText, Text: "reply"}}
		tr.Annotate("m1", "s-nat", first, true)
		if first[0].TTFTMS == nil || *first[0].TTFTMS != 260 {
			t.Fatalf("expected initial fallback 260, got %+v", first[0].TTFTMS)
		}
		native := []proto.Item{{ID: "m1#0", Seq: 1, TS: t0.Add(270 * time.Millisecond), Role: "assistant", Kind: proto.KindText, Text: "reply", TTFTMS: proto.Int64(185)}}
		tr.Annotate("m1", "s-nat", native, true)
		tr.Disarm("m1", "s-nat", t0)
		reread := []proto.Item{{ID: "m1#0", Seq: 1, TS: t0.Add(270 * time.Millisecond), Role: "assistant", Kind: proto.KindText, Text: "reply"}}
		if !tr.Annotate("m1", "s-nat", reread, false) || reread[0].TTFTMS == nil || *reread[0].TTFTMS != 185 {
			t.Fatalf("expected native ttft_ms 185 to overwrite fallback and survive disarm, got %+v", reread[0].TTFTMS)
		}
	})
}
