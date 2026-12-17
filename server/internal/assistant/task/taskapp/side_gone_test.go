package taskapp

import (
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

func TestUnconfirmedSideRow(t *testing.T) {
	t.Run("degraded non-assistant row is unconfirmed", func(t *testing.T) {
		// The #33509 shape: a Codex home snapshot_expired rebuilds the row without its
		// Assistant identity while it still carries the live herdr pane id.
		row := proto.Session{SessionID: "01a27977-a2ec-7331-afc4-d9dd3e830b7c", Agent: "codex", PaneID: "herdr:1"}
		if !UnconfirmedSideRow(row) {
			t.Fatal("degraded row without Assistant must be unconfirmed, not gone")
		}
	})
	t.Run("live assistant row is confirmed", func(t *testing.T) {
		row := proto.Session{SessionID: "side1", Assistant: true, Agent: "codex"}
		if UnconfirmedSideRow(row) {
			t.Fatal("an assistant row is not an unconfirmed degraded row")
		}
	})
	t.Run("explicit deletion stays authoritative", func(t *testing.T) {
		row := proto.Session{SessionID: "side1"}
		row.SetDeleted(true)
		if UnconfirmedSideRow(row) {
			t.Fatal("a deleted row must remain an authoritative gone signal")
		}
	})
}

func TestSideConversationListedStatus(t *testing.T) {
	degraded := proto.Session{SessionID: "s", Agent: "codex", PaneID: "p"}
	if got := SideConversationListedStatus(degraded); got != "" {
		t.Fatalf("degraded row status = %q, want empty", got)
	}
	live := proto.Session{SessionID: "s", Assistant: true}
	if got := SideConversationListedStatus(live); got != "" {
		t.Fatalf("live row status = %q, want empty", got)
	}
	gone := proto.Session{SessionID: "s"}
	gone.SetDeleted(true)
	if got := SideConversationListedStatus(gone); got != "gone" {
		t.Fatalf("deleted row status = %q, want gone", got)
	}
}

func TestAbsencePassConfirms(t *testing.T) {
	if !AbsencePassConfirms(true, false, true) {
		t.Fatal("a ready list that omits id plus a missing probe confirms the pass")
	}
	cases := []struct {
		name                 string
		ready, listed, probe bool
	}{
		{"incomplete list", false, false, true},
		{"id listed", true, true, true},
		{"probe unknown", true, false, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if AbsencePassConfirms(tc.ready, tc.listed, tc.probe) {
				t.Fatalf("%s must not confirm the pass", tc.name)
			}
		})
	}
}

func TestAdvanceAbsenceStreak(t *testing.T) {
	if AbsenceConfirmTicks != 2 {
		t.Fatalf("AbsenceConfirmTicks = %d, want 2 consecutive passes", AbsenceConfirmTicks)
	}
	n, reached := AdvanceAbsenceStreak(0, true)
	if n != 1 || reached {
		t.Fatalf("first confirming pass: n=%d reached=%v, want 1,false", n, reached)
	}
	n, reached = AdvanceAbsenceStreak(n, true)
	if n != 2 || !reached {
		t.Fatalf("second confirming pass: n=%d reached=%v, want 2,true", n, reached)
	}
	if n, reached = AdvanceAbsenceStreak(2, false); n != 0 || reached {
		t.Fatalf("a non-confirming pass must reset the streak: n=%d reached=%v", n, reached)
	}
	if n, reached = AdvanceAbsenceStreak(1, false); n != 0 || reached {
		t.Fatalf("any inconclusive pass breaks consecutiveness: n=%d", n)
	}
	// A reset streak must not reach on a single later pass.
	if _, reached = AdvanceAbsenceStreak(0, true); reached {
		t.Fatal("one pass after a reset must not confirm")
	}
}

func TestAwayFromList(t *testing.T) {
	working := proto.Session{SessionID: "s", Assistant: true, Status: proto.StatusWorking}
	idle := proto.Session{SessionID: "s", Assistant: true, Status: proto.StatusIdle}
	degraded := proto.Session{SessionID: "s", Agent: "codex", PaneID: "p", Status: proto.StatusUnknown}
	if found, away := AwayFromList([]proto.Session{working}, "s"); !found || away {
		t.Fatalf("working row found=%v away=%v, want found not away", found, away)
	}
	if found, away := AwayFromList([]proto.Session{idle}, "s"); !found || !away {
		t.Fatalf("idle row found=%v away=%v, want away", found, away)
	}
	if found, away := AwayFromList([]proto.Session{degraded}, "s"); !found || away {
		t.Fatalf("degraded row found=%v away=%v, want found but not away", found, away)
	}
	if found, _ := AwayFromList([]proto.Session{idle}, "other"); found {
		t.Fatal("missing id must report not found")
	}
}

func TestAbsenceStreaksGate(t *testing.T) {
	var st AbsenceStreaks
	if got := st.Gate("side1", "gone", true); got != "" {
		t.Fatalf("first confirming pass must stay gated, got %q", got)
	}
	if got := st.Gate("side1", "gone", true); got != "gone" {
		t.Fatalf("second consecutive pass must release gone, got %q", got)
	}
	// A non-confirming or authoritative verdict resets the streak.
	if got := st.Gate("side1", "", false); got != "" {
		t.Fatalf("non-gone verdict passes through as %q", got)
	}
	if got := st.Gate("side1", "gone", true); got != "" {
		t.Fatal("the streak must reset after an inconclusive pass")
	}
	// An authoritative tombstone/archived verdict is not subject to the streak.
	if got := st.Gate("side2", "archived", false); got != "archived" {
		t.Fatalf("archived must pass through immediately, got %q", got)
	}
}

func TestPlanRestore(t *testing.T) {
	type facts struct {
		callerMain, hasTarget, open, ordinaryOrigin, currentMain, targetIsOrigin bool
	}
	allow := func(mut func(*facts)) int {
		f := facts{true, true, true, true, true, true}
		mut(&f)
		return PlanRestore(f.callerMain, f.hasTarget, f.open, f.ordinaryOrigin, f.currentMain, f.targetIsOrigin)
	}
	if d := allow(func(*facts) {}); d != RestoreAllowed {
		t.Fatalf("happy path = %d, want allowed", d)
	}
	cases := []struct {
		name string
		mut  func(*facts)
		want int
	}{
		{"not main", func(f *facts) { f.callerMain = false }, RestoreNotMainCaller},
		{"no target", func(f *facts) { f.hasTarget = false }, RestoreNoTarget},
		{"closed", func(f *facts) { f.open = false }, RestoreClosed},
		{"ineligible target", func(f *facts) { f.ordinaryOrigin = false }, RestoreNotOrdinarySide},
		{"non-origin target", func(f *facts) { f.targetIsOrigin = false }, RestoreNotOrdinarySide},
		{"reassigned", func(f *facts) { f.currentMain = false }, RestoreReassigned},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := allow(tc.mut); got != tc.want {
				t.Fatalf("PlanRestore = %d, want %d", got, tc.want)
			}
		})
	}
}
