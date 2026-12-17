package db

import (
	"context"
	"encoding/json"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

// Work-event evidence has no todo foreign key, so truncating todos cannot
// remove it. Every fixture must start without a previous test's decisions.
func TestTruncateForTestClearsDetachedWorkEvents(t *testing.T) {
	d, ctx := open(t), context.Background()
	at := time.Now().UTC()
	if err := d.AddWorkEvent(ctx, WorkEvent{At: at, Kind: "owner_decided", Detail: map[string]any{"decision_id": "synthetic-detached"}}); err != nil {
		t.Fatal(err)
	}
	if events, err := d.WorkEvents(ctx, at.Add(-time.Second)); err != nil || len(events) != 1 {
		t.Fatalf("fixture event missing: %+v %v", events, err)
	}
	if err := d.TruncateForTest(ctx); err != nil {
		t.Fatal(err)
	}
	if events, err := d.WorkEvents(ctx, time.Time{}); err != nil || len(events) != 0 {
		t.Fatalf("detached events survived fixture cleanup: %+v %v", events, err)
	}
}

// Since session_work has no foreign key, truncating todos leaves it behind. Every fixture must start with an empty table (#17374).
func TestTruncateForTestClearsSessionWork(t *testing.T) {
	d, ctx := open(t), context.Background()
	now := time.Now().UTC().Truncate(time.Millisecond)
	w := SessionWork{MachineID: "box", SessionID: "s1", TurnAt: now, UpdatedAt: now,
		Work: proto.WorkState{Phase: proto.WorkDone}}
	if err := d.PutSessionWork(ctx, w); err != nil {
		t.Fatal(err)
	}
	if works, err := d.SessionWorks(ctx, time.Time{}); err != nil || !slices.ContainsFunc(works, func(work SessionWork) bool {
		return work.MachineID == w.MachineID && work.SessionID == w.SessionID && work.TurnAt.Equal(now)
	}) {
		t.Fatalf("fixture session work missing: %+v %v", works, err)
	}
	if err := d.TruncateForTest(ctx); err != nil {
		t.Fatal(err)
	}
	if works, err := d.SessionWorks(ctx, time.Time{}); err != nil || len(works) != 0 {
		t.Fatalf("session work survived fixture cleanup: %+v %v", works, err)
	}
}

func TestSessionWorkRateLimitMetadataJSON(t *testing.T) {
	work := proto.WorkState{Phase: proto.WorkBlocked, On: proto.WaitTransient, Line: "Retry scheduled"}
	legacy, err := json.Marshal(work)
	if err != nil {
		t.Fatal(err)
	}
	var stored sessionWorkJSON
	if err := json.Unmarshal(legacy, &stored); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(stored.WorkState, work) || stored.RateLimitRetries != 0 || stored.RateLimitLauncher != "" {
		t.Fatalf("legacy work restored as %+v", stored)
	}

	stored.RateLimitRetries, stored.RateLimitLauncher = 2, "coding"
	encoded, err := json.Marshal(stored)
	if err != nil {
		t.Fatal(err)
	}
	var restored sessionWorkJSON
	if err := json.Unmarshal(encoded, &restored); err != nil || !reflect.DeepEqual(restored, stored) {
		t.Fatalf("retry work restored as %+v: %v", restored, err)
	}
	var oldReader proto.WorkState
	if err := json.Unmarshal(encoded, &oldReader); err != nil || !reflect.DeepEqual(oldReader, work) {
		t.Fatalf("older reader restored work as %+v: %v", oldReader, err)
	}
}

func TestSessionWorkRestoresOldModelRetry(t *testing.T) {
	d, ctx := open(t), context.Background()
	_, _ = d.pool.Exec(ctx, `TRUNCATE session_work, session_work_events`)
	now := time.Now().UTC().Truncate(time.Millisecond)
	wake := now.Add(time.Minute)
	w := SessionWork{MachineID: "box", SessionID: "retry", TurnAt: now.Add(-40 * 24 * time.Hour), WakeAt: &wake,
		Work: proto.WorkState{Phase: proto.WorkBlocked, On: proto.WaitTransient}, UpdatedAt: now,
		RateLimitRetries: 2, RateLimitLauncher: "coding"}
	if err := d.PutSessionWork(ctx, w); err != nil {
		t.Fatal(err)
	}
	if err := d.PruneSessionWork(ctx, now.Add(-30*24*time.Hour)); err != nil {
		t.Fatal(err)
	}
	got, err := d.SessionWorks(ctx, now.Add(-48*time.Hour))
	if err != nil || len(got) != 1 || got[0].WakeAt == nil ||
		got[0].RateLimitRetries != 2 || got[0].RateLimitLauncher != "coding" {
		t.Fatalf("old pending model retry lost: %+v, %v", got, err)
	}
}

func TestSessionWork(t *testing.T) {
	d, ctx := open(t), context.Background()
	_, _ = d.pool.Exec(ctx, `TRUNCATE session_work, session_work_events`)
	turn := time.Now().Add(-time.Hour).UTC().Truncate(time.Millisecond)
	wake := turn.Add(2 * time.Hour)
	w := SessionWork{MachineID: "server", SessionID: "s", TurnAt: turn, WakeAt: &wake, Retries: 1, InteractionID: "work_1",
		Work: proto.WorkState{Phase: proto.WorkBlocked, On: proto.WaitExternal, Line: "等部署", WakeAt: wake}, UpdatedAt: turn}
	if err := d.PutSessionWork(ctx, w); err != nil {
		t.Fatal(err)
	}
	w.Wakes, w.WakeAt = 2, nil // an update replaces the row
	if err := d.PutSessionWork(ctx, w); err != nil {
		t.Fatal(err)
	}
	old := w
	old.SessionID, old.TurnAt = "old", turn.Add(-40*24*time.Hour)
	_ = d.PutSessionWork(ctx, old)
	got, err := d.SessionWorks(ctx, turn.Add(-time.Minute))
	if err != nil || len(got) != 1 || got[0].Wakes != 2 || got[0].WakeAt != nil || got[0].Work.Line != "等部署" ||
		got[0].InteractionID != "work_1" || !got[0].TurnAt.Equal(turn) {
		t.Fatalf("works = %+v, %v", got, err)
	}

	_ = d.AddWorkEvent(ctx, WorkEvent{At: turn, MachineID: "server", SessionID: "s", Kind: "triaged", Detail: map[string]any{"phase": "done"}})
	_ = d.AddWorkEvent(ctx, WorkEvent{At: turn.Add(-40 * 24 * time.Hour), Kind: "sample"})
	if err := d.PruneSessionWork(ctx, turn.Add(-30*24*time.Hour)); err != nil {
		t.Fatal(err)
	}
	ev, err := d.WorkEvents(ctx, turn.Add(-60*24*time.Hour))
	if err != nil || len(ev) != 1 || ev[0].Kind != "triaged" || ev[0].Detail["phase"] != "done" {
		t.Fatalf("events = %+v, %v", ev, err)
	}
	if all, _ := d.SessionWorks(ctx, time.Time{}); len(all) != 1 {
		t.Fatalf("pruned works = %+v", all)
	}
}

// Older active wakes survive a manager restart and pruning; cancelled watches are not restored by the recent-work query.
func TestSessionWorkRestoresOldPendingWork(t *testing.T) {
	d, ctx := open(t), context.Background()
	_, _ = d.pool.Exec(ctx, `TRUNCATE session_work, session_work_events`)
	now := time.Now().UTC().Truncate(time.Millisecond)
	wake := now.Add(time.Minute)
	old := SessionWork{MachineID: "box", SessionID: "active", TurnAt: now.Add(-72 * time.Hour), WakeAt: &wake, UpdatedAt: now,
		Work: proto.WorkState{Phase: proto.WorkBlocked, On: proto.WaitExternal, CI: &proto.WorkCI{Number: 12, Message: "CI finished"}}}
	if err := d.PutSessionWork(ctx, old); err != nil {
		t.Fatal(err)
	}
	cancelled := old
	cancelled.SessionID = "cancelled"
	cancelled.WakeAt = nil
	if err := d.PutSessionWork(ctx, cancelled); err != nil {
		t.Fatal(err)
	}
	ordinary := old
	ordinary.SessionID = "ordinary"
	ordinary.Work.CI = nil
	if err := d.PutSessionWork(ctx, ordinary); err != nil {
		t.Fatal(err)
	}
	got, err := d.SessionWorks(ctx, now.Add(-48*time.Hour))
	if err != nil || len(got) != 2 ||
		!slices.ContainsFunc(got, func(w SessionWork) bool {
			return w.SessionID == "active" && w.Work.CI != nil && w.Work.CI.Message == "CI finished"
		}) ||
		!slices.ContainsFunc(got, func(w SessionWork) bool { return w.SessionID == "ordinary" && w.WakeAt != nil }) {
		t.Fatalf("restored %+v: %v", got, err)
	}
	ancient := old
	ancient.SessionID, ancient.TurnAt = "ancient", now.Add(-40*24*time.Hour)
	if err := d.PutSessionWork(ctx, ancient); err != nil {
		t.Fatal(err)
	}
	cancelled.TurnAt = ancient.TurnAt
	if err := d.PutSessionWork(ctx, cancelled); err != nil {
		t.Fatal(err)
	}
	retired := cancelled
	retired.SessionID, retired.UpdatedAt = "retired", now
	retired.Work = proto.WorkState{RetiredAt: now}
	if err := d.PutSessionWork(ctx, retired); err != nil {
		t.Fatal(err)
	}
	if err := d.PruneSessionWork(ctx, now.Add(-30*24*time.Hour)); err != nil {
		t.Fatal(err)
	}
	got, err = d.SessionWorks(ctx, now.Add(-48*time.Hour))
	if err != nil || len(got) != 4 {
		t.Fatalf("active wakes and retirement not retained: %+v, %v", got, err)
	}
}

func TestPutSessionWorkIfWakeDueDoesNotRearmAcknowledgedWake(t *testing.T) {
	d := open(t)
	ctx := context.Background()
	turn := time.Now().UTC().Truncate(time.Microsecond)
	due := turn.Add(time.Minute)
	initial := SessionWork{
		MachineID: "m1", SessionID: "s-cas", TurnAt: turn, WakeAt: &due, UpdatedAt: turn,
		Work: proto.WorkState{Phase: proto.WorkBlocked, On: proto.WaitTransient, WakeAt: due},
	}
	if err := d.PutSessionWork(ctx, initial); err != nil {
		t.Fatal(err)
	}
	acked := initial
	acked.WakeAt, acked.Work.WakeAt = nil, time.Time{}
	acked.UpdatedAt = turn.Add(time.Second)
	ok, err := d.PutSessionWorkIfWakeDue(ctx, acked)
	if err != nil || !ok {
		t.Fatalf("winner ack = ok=%v err=%v, want ok=true", ok, err)
	}
	rearm := initial
	later := turn.Add(time.Hour)
	rearm.WakeAt, rearm.Work.WakeAt = &later, later
	rearm.UpdatedAt = turn.Add(2 * time.Second)
	ok, err = d.PutSessionWorkIfWakeDue(ctx, rearm)
	if err != nil || ok {
		t.Fatalf("loser rearm = ok=%v err=%v, want ok=false", ok, err)
	}
	rows, err := d.SessionWorks(ctx, turn.Add(-time.Minute))
	if err != nil || len(rows) != 1 || rows[0].WakeAt != nil {
		t.Fatalf("after loser attempt: rows=%+v err=%v", rows, err)
	}
}
