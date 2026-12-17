package codexgoal

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

// fenceStore is the codex_wake_recovery fence columns in memory, with the reads and writes counted.
type fenceStore struct {
	fences      map[assistantwire.SessionRef]wakeFence
	reads, sets int
	fail        error
}

func (s *fenceStore) GetCodexWakeFence(_ context.Context, machine, session string) (string, time.Time, error) {
	s.reads++
	fence := s.fences[assistantwire.SessionRef{MachineID: machine, SessionID: session}]
	return fence.base, fence.expires, s.fail
}

func (s *fenceStore) SetCodexWakeFence(_ context.Context, machine, session, generation string, expires time.Time) error {
	s.sets++
	if s.fail != nil {
		return s.fail
	}
	if s.fences == nil {
		s.fences = map[assistantwire.SessionRef]wakeFence{}
	}
	s.fences[assistantwire.SessionRef{MachineID: machine, SessionID: session}] = wakeFence{base: generation, expires: expires}
	return nil
}

func quiet(string, ...any) {}

func TestWakeFenceBookTTLGenerationIsolationAndClear(t *testing.T) {
	ctx := context.Background()
	ref := assistantwire.SessionRef{MachineID: "box", SessionID: "thread-1"}
	b := &WakeFenceBook{}
	now := time.Now()
	b.Arm(ctx, nil, quiet, ref, "wake:wait:old", now)
	if !b.Fenced(ctx, nil, quiet, ref, "wait:old", now) {
		t.Fatal("fence should match inside TTL")
	}
	if b.Fenced(ctx, nil, quiet, ref, "wait:old", now.Add(wakeFenceTTL+time.Second)) {
		t.Fatal("expired fence must not block the pause")
	}
	b.Arm(ctx, nil, quiet, ref, "wake:wait:old", now)
	if b.Fenced(ctx, nil, quiet, ref, "wait:new", now) {
		t.Fatal("a different generation must not be fenced by the old episode")
	}
	if !b.Clear(ctx, nil, quiet, ref) {
		t.Fatal("clear should report the armed fence")
	}
	if b.Clear(ctx, nil, quiet, ref) {
		t.Fatal("second clear must report no fence")
	}
}

func TestWakeFenceBookIsKeyedPerSession(t *testing.T) {
	ctx := context.Background()
	b := &WakeFenceBook{}
	now := time.Now()
	b.Arm(ctx, nil, quiet, assistantwire.SessionRef{MachineID: "box", SessionID: "a"}, "wake:wait:1", now)
	if b.Fenced(ctx, nil, quiet, assistantwire.SessionRef{MachineID: "box", SessionID: "b"}, "wait:1", now) {
		t.Fatal("fence must not apply to another session")
	}
	if b.Fenced(ctx, nil, quiet, assistantwire.SessionRef{MachineID: "other", SessionID: "a"}, "wait:1", now) {
		t.Fatal("fence must not match another machine")
	}
}

// A manager restart is a fresh book over the same store: the fence armed before it still holds the same wait's pause
// back, a different wait is not fenced, and the stored expiry and a stored clear both still end it (#33849).
func TestWakeFenceSurvivesAManagerRestart(t *testing.T) {
	ctx := context.Background()
	ref := assistantwire.SessionRef{MachineID: "box", SessionID: "thread-1"}
	store := &fenceStore{}
	now := time.Now()
	new(WakeFenceBook).Arm(ctx, store, quiet, ref, "wake:park:1:retry2", now)

	restarted := &WakeFenceBook{}
	if !restarted.Fenced(ctx, store, quiet, ref, "park:1", now.Add(time.Minute)) {
		t.Fatal("the restart dropped the fence: its reconciliation would pause the wake that is still working")
	}
	if restarted.Fenced(ctx, store, quiet, ref, "park:2", now.Add(time.Minute)) {
		t.Fatal("a new wait must not be fenced by the stored episode")
	}
	if restarted.Fenced(ctx, store, quiet, assistantwire.SessionRef{MachineID: "box", SessionID: "other"}, "park:1", now) {
		t.Fatal("the stored fence leaked to another session")
	}
	if store.reads != 2 {
		t.Fatalf("the store was read %d times, want once per session", store.reads)
	}

	// The expiry is the stored one: a restart does not give a lost clear another ten minutes.
	if new(WakeFenceBook).Fenced(ctx, store, quiet, ref, "park:1", now.Add(wakeFenceTTL+time.Second)) {
		t.Fatal("a restored fence outlived its stored expiry")
	}

	// A clear reaches the store, so the next process does not restore the fence either.
	if !restarted.Clear(ctx, store, quiet, ref) || restarted.Fenced(ctx, store, quiet, ref, "park:1", now) {
		t.Fatal("clear left the fence in this process")
	}
	if new(WakeFenceBook).Fenced(ctx, store, quiet, ref, "park:1", now) {
		t.Fatal("clear left the fence in the store")
	}
	// A book that never saw the fence still clears the stored one: the wait ended after the restart.
	new(WakeFenceBook).Arm(ctx, store, quiet, ref, "wake:park:3", now)
	if !new(WakeFenceBook).Clear(ctx, store, quiet, ref) || store.fences[ref].base != "" {
		t.Fatalf("a restarted book did not clear the stored fence: %+v", store.fences[ref])
	}
	// With no fence anywhere a clear writes nothing: it runs on every sync of a session that is not waiting.
	sets := store.sets
	if again := new(WakeFenceBook); again.Clear(ctx, store, quiet, ref) || again.Clear(ctx, store, quiet, ref) || store.sets != sets {
		t.Fatalf("a clear with nothing to clear wrote to the store (%d writes)", store.sets-sets)
	}
}

// The store failing never loses the fence this process holds, and never invents one; the read is tried again.
func TestWakeFenceStoreFailureKeepsMemoryAndRetriesTheRead(t *testing.T) {
	ctx := context.Background()
	ref := assistantwire.SessionRef{MachineID: "box", SessionID: "thread-1"}
	store := &fenceStore{fail: errors.New("store down")}
	var logged int
	logf := func(string, ...any) { logged++ }
	now := time.Now()
	b := &WakeFenceBook{}
	b.Arm(ctx, store, logf, ref, "wake:wait:1", now)
	if !b.Fenced(ctx, store, logf, ref, "wait:1", now) || logged != 1 {
		t.Fatalf("an unpersisted fence must still hold in this process (logged %d)", logged)
	}
	other := &WakeFenceBook{}
	if other.Fenced(ctx, store, logf, ref, "wait:1", now) || other.Fenced(ctx, store, logf, ref, "wait:1", now) || store.reads != 2 {
		t.Fatalf("a failed read must report no fence and be tried again (reads=%d)", store.reads)
	}
	store.fail = nil
	store.fences = map[assistantwire.SessionRef]wakeFence{ref: {base: "wait:1", expires: now.Add(time.Minute)}}
	if !other.Fenced(ctx, store, logf, ref, "wait:1", now) {
		t.Fatal("the read that works again must restore the fence")
	}
}

// A session shared by several tasks pauses under the joined generation of their waits. While the wake of one of them
// is still working, a pause that carries any wait that wake consumed stays fenced, even when another task's wait
// changed meanwhile (#33849); once every fenced wait is gone it is a new episode.
func TestWakeFenceCoversASharedSessionsJoinedGeneration(t *testing.T) {
	ctx := context.Background()
	ref := assistantwire.SessionRef{MachineID: "box", SessionID: "thread-1"}
	b := &WakeFenceBook{}
	now := time.Now()
	b.Arm(ctx, nil, quiet, ref, "wake:park:a+wait:b", now)
	for generation, want := range map[string]bool{
		"park:a+wait:b":  true,  // the late snapshot of the same wait
		"park:a+wait:b2": true,  // the other task re-parked while the woken task's snapshot still waits
		"park:a":         true,  // the other task finished meanwhile
		"park:a2+wait:c": false, // nothing of the fenced episode is left
		"park:a2":        false,
	} {
		if got := b.Fenced(ctx, nil, quiet, ref, generation, now); got != want {
			t.Errorf("Fenced(%q) = %v, want %v", generation, got, want)
		}
	}
}

func TestAppendPausedGoalWakeGuidance(t *testing.T) {
	got := AppendPausedGoalWakeGuidance("wake body")
	if !strings.Contains(got, "paused goal does not pause the task") {
		t.Fatalf("guidance missing: %q", got)
	}
	if AppendPausedGoalWakeGuidance(got) != got {
		t.Fatal("append must be idempotent")
	}
	if !strings.HasPrefix(got, "wake body\n") {
		t.Fatalf("body should precede the note: %q", got)
	}
}
