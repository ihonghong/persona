package db

import (
	"testing"
	"time"
)

func TestCodexWakeRecoveryPersistsAttemptAndAlert(t *testing.T) {
	d := open(t)
	ctx := t.Context()
	now := time.Now().UTC().Truncate(time.Microsecond)
	row := CodexWakeRecovery{MachineID: "box", SessionID: "thread-1", Generation: "wake:park-1",
		Attempts: 1, LastError: "permission dialog", NextAttemptAt: now.Add(time.Minute), UpdatedAt: now}
	if err := d.PutCodexWakeRecovery(ctx, row); err != nil {
		t.Fatal(err)
	}
	got, ok, err := d.GetCodexWakeRecovery(ctx, string(row.MachineID), string(row.SessionID))
	if err != nil || !ok || got.Attempts != 1 || got.Done || got.Alerted || got.LastError != row.LastError ||
		!got.NextAttemptAt.Equal(row.NextAttemptAt) {
		t.Fatalf("get row=%+v ok=%t err=%v", got, ok, err)
	}
	due, err := d.DueCodexWakeRecoveries(ctx, now, 20)
	if err != nil || len(due) != 0 {
		t.Fatalf("future attempt due=%+v err=%v", due, err)
	}
	row.Attempts, row.Done, row.Alerted = 3, true, true
	row.NextAttemptAt = now
	if err := d.PutCodexWakeRecovery(ctx, row); err != nil {
		t.Fatal(err)
	}
	due, err = d.DueCodexWakeRecoveries(ctx, now.Add(time.Hour), 20)
	if err != nil || len(due) != 0 {
		t.Fatalf("terminal row due=%+v err=%v", due, err)
	}
}

// The wake fence lives beside the recovery episode and neither write disturbs the other (#33849): a manager that
// restarts reads the fence back, and an episode write, as an older manager also makes it, keeps the fence.
func TestCodexWakeFencePersistsBesideTheRecoveryEpisode(t *testing.T) {
	d := open(t)
	ctx := t.Context()
	expires := time.Now().UTC().Add(10 * time.Minute).Truncate(time.Microsecond)
	fence := func(session string) (string, time.Time) {
		t.Helper()
		generation, at, err := d.GetCodexWakeFence(ctx, "box", session)
		if err != nil {
			t.Fatal(err)
		}
		return generation, at
	}
	if generation, _ := fence("thread-1"); generation != "" {
		t.Fatalf("a session with no row has fence %q", generation)
	}
	row := CodexWakeRecovery{MachineID: "box", SessionID: "thread-1", Generation: "wake:park-1", Attempts: 1}
	if err := d.PutCodexWakeRecovery(ctx, row); err != nil {
		t.Fatal(err)
	}
	if err := d.SetCodexWakeFence(ctx, "box", "thread-1", "park-1", expires); err != nil {
		t.Fatal(err)
	}
	row.Done, row.Alerted = true, true
	if err := d.PutCodexWakeRecovery(ctx, row); err != nil { // the episode's own write after the attempt
		t.Fatal(err)
	}
	if generation, at := fence("thread-1"); generation != "park-1" || !at.Equal(expires) {
		t.Fatalf("fence after the episode write = %q until %v, want park-1 until %v", generation, at, expires)
	}
	got, ok, err := d.GetCodexWakeRecovery(ctx, "box", "thread-1")
	if err != nil || !ok || got.Generation != "wake:park-1" || got.Attempts != 1 || !got.Done {
		t.Fatalf("the fence write changed the episode: %+v ok=%t err=%v", got, ok, err)
	}
	if err := d.SetCodexWakeFence(ctx, "box", "thread-1", "", time.Time{}); err != nil {
		t.Fatal(err)
	}
	if generation, _ := fence("thread-1"); generation != "" {
		t.Fatalf("cleared fence = %q", generation)
	}
	// A fence armed before any episode row exists starts a finished episode: nothing for the recovery scan.
	if err := d.SetCodexWakeFence(ctx, "box", "thread-2", "wait:abc", expires); err != nil {
		t.Fatal(err)
	}
	if generation, _ := fence("thread-2"); generation != "wait:abc" {
		t.Fatalf("fence without an episode = %q", generation)
	}
	due, err := d.DueCodexWakeRecoveries(ctx, time.Now().Add(time.Hour), 20)
	if err != nil || len(due) != 0 {
		t.Fatalf("a fence-only row is due for recovery: %+v err=%v", due, err)
	}
}
