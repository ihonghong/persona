package codexgoal

import (
	"context"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/codexwake"
)

// wakeFenceTTL bounds a wake fence when the wait-cleared sync that removes it is lost. It covers the bounded wake
// recovery attempts, and it is persisted with the fence, so a restart does not extend it.
const wakeFenceTTL = 10 * time.Minute

// wakeFence matches late pause syncs to the wake episode that resumed the goal.
type wakeFence struct {
	base    string
	expires time.Time
}

// covers reports whether a pause generation belongs to the fenced episode. A session shared by several tasks pauses
// under the joined generation of all their waits (SessionWait); a task whose wait the wake already consumed is still
// inside that wake, so one shared wait identity is enough to hold the pause back.
func (f wakeFence) covers(generation string) bool {
	fenced := strings.Split(f.base, waitSeparator)
	return slices.ContainsFunc(strings.Split(generation, waitSeparator), func(wait string) bool {
		return slices.Contains(fenced, wait)
	})
}

// WakeFenceBook holds the fences for confirmed wake resumes. A pause sync for the same base generation can still be
// in flight from a task write that raced the resume barrier; without the fence it re-pauses the goal 1-3 s into the
// wake turn (#30468). Each fence is also written beside the session's codex_wake_recovery row and read back once per
// session and process, so the reconnect reconciliation after a manager restart cannot pause a wake that is still
// working (#33849). The zero book is ready to use; a nil store keeps the fences in memory only.
type WakeFenceBook struct {
	mu     sync.Mutex
	fences map[assistantwire.SessionRef]wakeFence
	// restored holds the sessions whose stored fence this process already has: read once, or armed here since.
	restored map[assistantwire.SessionRef]bool
}

// Arm records a confirmed resume for one wake generation and persists it. A failed write is logged and leaves the
// fence in memory: this process still holds the pause back.
func (b *WakeFenceBook) Arm(ctx context.Context, store codexwake.FenceStore, logf func(string, ...any), ref assistantwire.SessionRef, generation string, now time.Time) {
	fence := wakeFence{base: codexwake.WaitOf(generation), expires: now.Add(wakeFenceTTL)}
	if fence.base == "" {
		return
	}
	b.mu.Lock()
	if b.fences == nil {
		b.fences, b.restored = map[assistantwire.SessionRef]wakeFence{}, map[assistantwire.SessionRef]bool{}
	}
	b.fences[ref], b.restored[ref] = fence, true
	b.mu.Unlock()
	if store == nil {
		return
	}
	if err := store.SetCodexWakeFence(ctx, ref.MachineID, ref.SessionID, fence.base, fence.expires); err != nil {
		logf("Codex wake fence for %s was not persisted: %v", ref.SessionID, err)
	}
}

// restore reads the session's stored fence the first time this process asks about it. A failed read is logged and
// tried again by the next call; it never invents a fence.
func (b *WakeFenceBook) restore(ctx context.Context, store codexwake.FenceStore, logf func(string, ...any), ref assistantwire.SessionRef) {
	b.mu.Lock()
	known := b.restored[ref]
	b.mu.Unlock()
	if known || store == nil {
		return
	}
	base, expires, err := store.GetCodexWakeFence(ctx, ref.MachineID, ref.SessionID)
	if err != nil {
		logf("Codex wake fence for %s could not be read: %v", ref.SessionID, err)
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.restored[ref] {
		return // armed or read meanwhile: memory is the newer fact
	}
	if b.fences == nil {
		b.fences, b.restored = map[assistantwire.SessionRef]wakeFence{}, map[assistantwire.SessionRef]bool{}
	}
	b.restored[ref] = true
	if base != "" {
		b.fences[ref] = wakeFence{base: base, expires: expires}
	}
}

// Fenced reports whether a pause generation belongs to a just-resumed wake episode. An expired fence is removed and
// no longer blocks the pause.
func (b *WakeFenceBook) Fenced(ctx context.Context, store codexwake.FenceStore, logf func(string, ...any), ref assistantwire.SessionRef, generation string, now time.Time) bool {
	b.restore(ctx, store, logf, ref)
	b.mu.Lock()
	defer b.mu.Unlock()
	fence, ok := b.fences[ref]
	if !ok {
		return false
	}
	if now.After(fence.expires) {
		delete(b.fences, ref)
		return false
	}
	return fence.covers(generation)
}

// Clear drops the fence once the task snapshot leaves the wait, so the current wait state can re-assert the pause,
// and clears the stored one with it. It reports whether a fence was present.
func (b *WakeFenceBook) Clear(ctx context.Context, store codexwake.FenceStore, logf func(string, ...any), ref assistantwire.SessionRef) bool {
	b.restore(ctx, store, logf, ref)
	b.mu.Lock()
	_, ok := b.fences[ref]
	delete(b.fences, ref)
	b.mu.Unlock()
	if !ok || store == nil {
		return ok
	}
	if err := store.SetCodexWakeFence(ctx, ref.MachineID, ref.SessionID, "", time.Time{}); err != nil {
		logf("Codex wake fence for %s was not cleared in the store: %v", ref.SessionID, err)
	}
	return ok
}

// PausedGoalWakeGuidance is the one-line protocol note appended to a wake that reaches a Codex goal
// still paused by the owner. It is English model-facing protocol text, like the wake wrapper itself.
const PausedGoalWakeGuidance = "Note: the Codex thread goal is paused, but a paused goal does not pause the task or cancel this message: continue the assigned work from its current state unless the owner explicitly asked to stop."

// AppendPausedGoalWakeGuidance adds the note idempotently so a retried/second send never duplicates it.
func AppendPausedGoalWakeGuidance(text string) string {
	if strings.Contains(text, PausedGoalWakeGuidance) {
		return text
	}
	return strings.TrimRight(text, "\n") + "\n" + PausedGoalWakeGuidance
}
