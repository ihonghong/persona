package codexqueue_test

import (
	"reflect"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/node/codexqueue"
	"github.com/nwverse/persona/server/internal/wireids"
)

func TestWithdrawalsExternalRemovalAndVerifyDeparture(t *testing.T) {
	var w codexqueue.Withdrawals
	now := time.Now()

	// Arbitrary IDs not noted by Persona or expected via echo are never tracked.
	cands := w.ObserveSnapshot("s1", "/h", "t1", []string{"codex-app-only"}, codexqueue.SourceSQLite, true, now, time.Hour, func(string, string) bool { return false })
	if len(cands) != 0 {
		t.Fatalf("unexpected candidates: %v", cands)
	}
	cands = w.ObserveSnapshot("s1", "/h", "t1", nil, codexqueue.SourceSQLite, true, now, time.Hour, func(string, string) bool { return false })
	if len(cands) != 0 {
		t.Fatalf("non-Persona item must never trigger verify: %v", cands)
	}

	// Persona-queued item disappears from an authoritative SQLite snapshot -> verify candidate.
	w.NoteQueued("s1", "/h", "t1", "cid-1", codexqueue.SourceSQLite, now)
	cands = w.ObserveSnapshot("s1", "/h", "t1", []string{"cid-1"}, codexqueue.SourceSQLite, true, now, time.Hour, nil)
	if len(cands) != 0 {
		t.Fatalf("present item should not trigger verify: %v", cands)
	}
	cands = w.ObserveSnapshot("s1", "/h", "t1", nil, codexqueue.SourceSQLite, true, now.Add(time.Second), time.Hour, nil)
	if len(cands) != 1 || cands[0].ClientMsgID() != "cid-1" {
		t.Fatalf("expected cid-1 candidate, got %+v", cands)
	}
	// Duplicate snapshots while verification is already running do not spawn duplicate checks.
	if dup := w.ObserveSnapshot("s1", "/h", "t1", nil, codexqueue.SourceSQLite, true, now.Add(2*time.Second), time.Hour, nil); len(dup) != 0 {
		t.Fatalf("expected no duplicate candidate while pending, got %+v", dup)
	}

	var withdrawnID string
	w.VerifyDeparture(
		cands[0],
		[]time.Duration{0, 0},
		func(string, string) (bool, bool, bool) { return false, false, true },
		func(codexqueue.Candidate) (bool, bool) { return false, true },
		func(string, string) bool { return false },
		func(_, cid string) {
			withdrawnID = cid
			w.MarkWithdrawn("s1", cid, now.Add(3*time.Second))
		},
	)
	if withdrawnID != "cid-1" {
		t.Fatalf("expected cid-1 withdrawn, got %q", withdrawnID)
	}
	got := w.MergeWithdrawn("s1", nil, nil, now.Add(4*time.Second))
	if !reflect.DeepEqual(got, []wireids.ClientMsgID{"cid-1"}) {
		t.Fatalf("MergeWithdrawn = %v, want [cid-1]", got)
	}
}

func TestWithdrawalsSafetyGuards(t *testing.T) {
	var w codexqueue.Withdrawals
	now := time.Now()

	// Consumed (Send-now) items are never flagged withdrawn when removed.
	w.NoteQueued("s1", "/h", "t1", "cid-steer", codexqueue.SourceWire, now)
	w.MarkConsumed("s1", "cid-steer", now.Add(time.Second))
	if cands := w.ObserveSnapshot("s1", "/h", "t1", nil, codexqueue.SourceWire, true, now.Add(2*time.Second), time.Hour, nil); len(cands) != 0 {
		t.Fatalf("consumed item triggered verify: %+v", cands)
	}

	// Wire-queued item is not triggered by an unrelated SQLite snapshot.
	w.NoteQueued("s1", "/h", "t1", "cid-wire", codexqueue.SourceWire, now)
	if cands := w.ObserveSnapshot("s1", "/h", "t1", nil, codexqueue.SourceSQLite, true, now.Add(time.Second), time.Hour, nil); len(cands) != 0 {
		t.Fatalf("wire item must not verify from SQLite snapshot: %+v", cands)
	}
	cands := w.ObserveSnapshot("s1", "/h", "t1", nil, codexqueue.SourceWire, true, now.Add(2*time.Second), time.Hour, nil)
	if len(cands) != 1 {
		t.Fatalf("expected wire candidate, got %+v", cands)
	}

	// If transcript finds the item, it is never withdrawn.
	called := false
	w.VerifyDeparture(
		cands[0],
		[]time.Duration{0},
		func(string, string) (bool, bool, bool) { return true, false, true },
		func(codexqueue.Candidate) (bool, bool) { return false, true },
		nil,
		func(string, string) { called = true },
	)
	if called {
		t.Fatal("item present in transcript must never be marked withdrawn")
	}

	// If queue is unreadable on re-check, do not mark withdrawn.
	w.NoteQueued("s1", "/h", "t1", "cid-unreadable", codexqueue.SourceSQLite, now)
	cands = w.ObserveSnapshot("s1", "/h", "t1", nil, codexqueue.SourceSQLite, true, now.Add(time.Second), time.Hour, nil)
	w.VerifyDeparture(
		cands[0],
		[]time.Duration{0},
		func(string, string) (bool, bool, bool) { return false, false, true },
		func(codexqueue.Candidate) (bool, bool) { return false, false },
		nil,
		func(string, string) { called = true },
	)
	if called {
		t.Fatal("unreadable queue must not mark withdrawn")
	}

	// MergeWithdrawn drops IDs that later matched a transcript line and caps to WithdrawnMax.
	base := now
	echoMap := map[string]time.Time{"matched": base, "old": base.Add(-codexqueue.WithdrawnKeep - time.Second)}
	for i := 0; i < codexqueue.WithdrawnMax+4; i++ {
		id := string(rune('a' + i))
		w.MarkWithdrawn("s2", id, base.Add(time.Duration(i)*time.Second))
	}
	got := w.MergeWithdrawn("s2", echoMap, func(_, cid string) bool { return cid == "matched" }, base.Add(time.Minute))
	if len(got) != codexqueue.WithdrawnMax {
		t.Fatalf("len(MergeWithdrawn) = %d, want %d", len(got), codexqueue.WithdrawnMax)
	}
	for _, id := range got {
		if id == "matched" || id == "old" {
			t.Fatalf("unexpected id %q in %v", id, got)
		}
	}

	// ClearWithdrawn removes a withdrawn verdict once a late rollout line self-repairs it.
	w.MarkWithdrawn("s3", "cid-repair", now)
	if !w.ClearWithdrawn("s3", "cid-repair") {
		t.Fatal("ClearWithdrawn should report true when removing an existing withdrawal")
	}
	if w.ClearWithdrawn("s3", "cid-repair") {
		t.Fatal("ClearWithdrawn should report false when already cleared")
	}
	if got := w.MergeWithdrawn("s3", nil, nil, now.Add(time.Second)); len(got) != 0 {
		t.Fatalf("MergeWithdrawn after ClearWithdrawn = %v, want empty", got)
	}
}
