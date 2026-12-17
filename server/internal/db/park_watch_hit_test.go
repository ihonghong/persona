package db

import (
	"context"
	"encoding/json"
	"testing"
	"time"
)

// seedHitWatch inserts one open to-do with a parked watch row carrying the given observation and wake key.
func seedHitWatch(t *testing.T, d *DB, todoID, origin, machine string, obs map[string]any, wakeKey string, parkAt time.Time) {
	t.Helper()
	ctx := context.Background()
	if err := d.CreateTodo(ctx, TodoRow{ID: todoID, Title: "threshold watch", Origin: origin, CreatedAt: parkAt, UpdatedAt: parkAt}); err != nil {
		t.Fatal(err)
	}
	cond, _ := json.Marshal(ParkWatchCondition{Machine: machine, Command: "mem", Trigger: "match_regex", MatchRegex: `^(3[89])$`})
	if err := d.PutParkWatch(ctx, ParkWatchRow{
		TodoID: todoID, ParkAt: parkAt, Machine: machine, Command: "mem", Condition: cond,
		Until: parkAt.Add(30 * 24 * time.Hour), NextAt: parkAt,
	}); err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(obs)
	if _, err := d.pool.Exec(ctx,
		`UPDATE park_watches SET observation=$2, wake_key=$3 WHERE todo_id=$1`, todoID, raw, wakeKey); err != nil {
		t.Fatal(err)
	}
}

func TestRecentParkWatchHitAuthorization(t *testing.T) {
	d := open(t)
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Microsecond)
	const machine, session = "box", "main-chat"
	parkAt := now.Add(-2 * time.Hour)

	// The real incident shape: a hit stamped at checked_at with hit_at, wake key present.
	hitAt := now.Add(-3 * time.Minute)
	seedHitWatch(t, d, "todo-hit", session, machine,
		map[string]any{"hit": true, "checked_at": hitAt, "hit_at": hitAt}, "hit@abc", parkAt)

	// A later poll fell below the threshold and flipped hit=false, but hit_at retains the episode.
	if _, err := d.pool.Exec(ctx, `UPDATE park_watches SET observation=$1 WHERE todo_id='todo-hit'`,
		parkHitJSON(map[string]any{"hit": false, "checked_at": now.Add(-1 * time.Minute), "hit_at": hitAt})); err != nil {
		t.Fatal(err)
	}

	ok, err := d.RecentParkWatchHit(ctx, machine, session, now, 30*time.Minute)
	if err != nil || !ok {
		t.Fatalf("hit episode retained after a non-hit poll: ok=%v err=%v", ok, err)
	}

	// Inside the window but for another session: no authority.
	if ok, _ := d.RecentParkWatchHit(ctx, machine, "other-chat", now, 30*time.Minute); ok {
		t.Fatal("unrelated session authorized")
	}
	// Another machine: no authority.
	if ok, _ := d.RecentParkWatchHit(ctx, "other-box", session, now, 30*time.Minute); ok {
		t.Fatal("unrelated machine authorized")
	}
	// Outside the window: no authority.
	if ok, _ := d.RecentParkWatchHit(ctx, machine, session, now.Add(31*time.Minute), 30*time.Minute); ok {
		t.Fatal("stale hit authorized")
	}
	// Empty session never authorizes.
	if ok, _ := d.RecentParkWatchHit(ctx, machine, "", now, 30*time.Minute); ok {
		t.Fatal("empty session authorized")
	}

	// A linked agent session on todo_agents also authorizes.
	if _, err := d.pool.Exec(ctx,
		`INSERT INTO todo_agents(todo_id,machine_id,session_id,linked_at) VALUES('todo-hit',$1,$2,$3)`,
		machine, "agent-chat", now); err != nil {
		t.Fatal(err)
	}
	if ok, _ := d.RecentParkWatchHit(ctx, machine, "agent-chat", now, 30*time.Minute); !ok {
		t.Fatal("linked agent session not authorized")
	}
}

func TestRecentParkWatchHitGuards(t *testing.T) {
	d := open(t)
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Microsecond)
	const machine, session = "box", "main-chat"
	parkAt := now.Add(-2 * time.Hour)

	// No wake key: the hit never woke a review turn.
	seedHitWatch(t, d, "todo-no-wake", session, machine,
		map[string]any{"hit": true, "checked_at": now.Add(-time.Minute)}, "", parkAt)
	if ok, _ := d.RecentParkWatchHit(ctx, machine, session, now, 30*time.Minute); ok {
		t.Fatal("hit without wake_key authorized")
	}

	// Old row without hit_at, still a hit: fall back to checked_at within the window.
	seedHitWatch(t, d, "todo-legacy", "legacy-chat", machine,
		map[string]any{"hit": true, "checked_at": now.Add(-2 * time.Minute)}, "hit@old", parkAt)
	if ok, _ := d.RecentParkWatchHit(ctx, machine, "legacy-chat", now, 30*time.Minute); !ok {
		t.Fatal("legacy hit (checked_at fallback) not authorized")
	}
	if ok, _ := d.RecentParkWatchHit(ctx, machine, "legacy-chat", now.Add(31*time.Minute), 30*time.Minute); ok {
		t.Fatal("legacy stale hit authorized")
	}

	// Old row whose latest poll is a non-hit and has no hit_at: no retained episode, not authorized.
	seedHitWatch(t, d, "todo-legacy-cleared", "cleared-chat", machine,
		map[string]any{"hit": false, "checked_at": now.Add(-time.Minute)}, "hit@old", parkAt)
	if ok, _ := d.RecentParkWatchHit(ctx, machine, "cleared-chat", now, 30*time.Minute); ok {
		t.Fatal("legacy row with no hit_at and latest non-hit authorized")
	}

	// A completed to-do is no longer an owner-subscribed watch.
	seedHitWatch(t, d, "todo-done", "done-chat", machine,
		map[string]any{"hit": true, "hit_at": now.Add(-time.Minute)}, "hit@done", parkAt)
	if _, err := d.pool.Exec(ctx, `UPDATE todos SET done_at=$1 WHERE id='todo-done'`, now); err != nil {
		t.Fatal(err)
	}
	if ok, _ := d.RecentParkWatchHit(ctx, machine, "done-chat", now, 30*time.Minute); ok {
		t.Fatal("completed todo authorized")
	}
}

func parkHitJSON(v any) []byte {
	b, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	return b
}
