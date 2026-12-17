package segmentrotate

import (
	"context"
	"slices"
	"sync"
	"time"
)

// SettledRecord summarizes one persisted settled AutoFresh rotation attempt for restart-safe cooldown checks.
type SettledRecord struct {
	at        time.Time
	succeeded bool
}

// NewSettledRecord constructs a SettledRecord from its persisted timestamp and outcome.
func NewSettledRecord(at time.Time, succeeded bool) SettledRecord {
	return SettledRecord{at: at, succeeded: succeeded}
}

// PersistedCooldownActive reports whether persisted settled AutoFresh attempts for a conversation still hold
// an active success cooldown or exponential failure backoff at now (preserving cooldown across manager restarts).
func PersistedCooldownActive(records []SettledRecord, now time.Time, cooldown, failureBase time.Duration) bool {
	if len(records) == 0 {
		return false
	}
	ordered := slices.Clone(records)
	slices.SortFunc(ordered, func(a, b SettledRecord) int { return a.at.Compare(b.at) })
	var (
		consecutiveFailures int
		cooldownUntil       time.Time
	)
	for _, rec := range ordered {
		if rec.at.IsZero() {
			continue
		}
		if rec.succeeded {
			consecutiveFailures = 0
			cooldownUntil = rec.at.Add(cooldown)
		} else {
			consecutiveFailures++
			cooldownUntil = rec.at.Add(FailureBackoff(failureBase, consecutiveFailures))
		}
	}
	return !cooldownUntil.IsZero() && now.Before(cooldownUntil)
}

// Ref identifies a conversation or physical segment on a machine.
type Ref struct {
	machine string
	session string
}

// NewRef constructs a Ref from machine and session names.
func NewRef(machine, session string) Ref {
	return Ref{machine: machine, session: session}
}

func (r Ref) Machine() string { return r.machine }
func (r Ref) Session() string { return r.session }

// ActiveSegment carries the active physical segment identity and cache keys for metrics probing.
type ActiveSegment struct {
	epoch            int64
	phys             Ref
	rev              int64
	updated          time.Time
	tokens           int64
	taskBoundaryOnly bool
}

// NewActiveSegment constructs an ActiveSegment snapshot.
func NewActiveSegment(phys Ref, rev int64, updated time.Time) ActiveSegment {
	return ActiveSegment{phys: phys, rev: rev, updated: updated}
}

// WithEpoch pins the logical route across a potentially slow physical history probe.
func (a ActiveSegment) WithEpoch(epoch int64) ActiveSegment {
	a.epoch = epoch
	return a
}

// WithTaskBoundaryOnly marks whether eligibility came from the shorter clean task-boundary window
// rather than the full wall-clock idle window.
func (a ActiveSegment) WithTaskBoundaryOnly(v bool) ActiveSegment {
	a.taskBoundaryOnly = v
	return a
}

// WithTokens records the active segment's observed token footprint (context + cumulative output).
func (a ActiveSegment) WithTokens(tokens int64) ActiveSegment {
	if tokens < 0 {
		tokens = 0
	}
	a.tokens = tokens
	return a
}

func (a ActiveSegment) Physical() Ref          { return a.phys }
func (a ActiveSegment) Rev() int64             { return a.rev }
func (a ActiveSegment) Updated() time.Time     { return a.updated }
func (a ActiveSegment) Tokens() int64          { return a.tokens }
func (a ActiveSegment) TaskBoundaryOnly() bool { return a.taskBoundaryOnly }

// Trigger ties the measurements to the segment that supplied them.
type Trigger struct {
	segment            ActiveSegment
	compactions, items int
}

func NewTrigger(seg ActiveSegment, compactions, items int) Trigger {
	return Trigger{segment: seg, compactions: compactions, items: items}
}

func (t Trigger) Matches(seg ActiveSegment) bool { return t.segment == seg }
func (t Trigger) Counts() (int, int)             { return t.compactions, t.items }

// Host is the minimal surface Book.Sweep needs from the Assistant service.
type Host interface {
	Ready(ctx context.Context) bool
	Policy() Policy
	Targets(ctx context.Context, policy Policy) []Ref
	Eligible(ctx context.Context, logical Ref, now time.Time, policy Policy) (ActiveSegment, bool)
	ProbeMetrics(ctx context.Context, seg ActiveSegment, policy Policy) (compactions, itemCount int, ok bool)
	StartRotation(ctx context.Context, logical Ref, now time.Time, policy Policy, trigger Trigger) bool
}

type entry struct {
	phys                Ref
	rev                 int64
	updated             time.Time
	probeChecks         probeChecks
	compactions         int
	itemCount           int
	probed              bool
	retryProbeAt        time.Time
	cooldownUntil       time.Time
	consecutiveFailures int
	lastCompaction      *time.Time
}

// The checks can change which metrics are read even when the segment has not changed.
type probeChecks struct {
	maxItems         int
	countCompactions bool
	taskBoundaryOnly bool
}

// Book tracks per-conversation cooldowns, exponential failure backoff, and idle metrics cache.
// Its zero value is ready to use with zero background overhead when disabled.
type Book struct {
	mu             sync.Mutex
	entries        map[Ref]*entry
	lastConfigWarn string
	overridePolicy *Policy
	now            func() time.Time
}

// SetNow overrides the clock (used by tests).
func (b *Book) SetNow(fn func() time.Time) {
	b.mu.Lock()
	b.now = fn
	b.mu.Unlock()
}

// SetOverridePolicy overrides file-based policy resolution (used by tests).
func (b *Book) SetOverridePolicy(p *Policy) {
	b.mu.Lock()
	b.overridePolicy = p
	b.mu.Unlock()
}

// OverridePolicy returns the test policy override, if set.
func (b *Book) OverridePolicy() (Policy, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.overridePolicy == nil {
		return Policy{}, false
	}
	return *b.overridePolicy, true
}

// Now returns the current time from the configured clock or time.Now().
func (b *Book) Now() time.Time {
	b.mu.Lock()
	fn := b.now
	b.mu.Unlock()
	if fn != nil {
		return fn()
	}
	return time.Now()
}

// NoteConfigWarning deduplicates repeated config parse warnings and reports whether msg changed.
func (b *Book) NoteConfigWarning(msg string) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.lastConfigWarn == msg {
		return false
	}
	b.lastConfigWarn = msg
	return true
}

func (b *Book) entryLocked(ref Ref) *entry {
	if b.entries == nil {
		b.entries = map[Ref]*entry{}
	}
	e := b.entries[ref]
	if e == nil {
		e = &entry{}
		b.entries[ref] = e
	}
	return e
}

// ClaimCompaction lets just one session-list observer handle a failed attempt.
// A cooldown expiring or a delayed older list must not rearm the same recovery.
func (b *Book) ClaimCompaction(ref Ref, at time.Time) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	e := b.entryLocked(ref)
	if e.lastCompaction != nil && !at.After(*e.lastCompaction) {
		return false
	}
	e.lastCompaction = &at
	return true
}

// CoolingDown reports whether ref is still inside a success or failure cooldown window at now.
func (b *Book) CoolingDown(ref Ref, now time.Time) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	e := b.entries[ref]
	return e != nil && now.Before(e.cooldownUntil)
}

// NoteSuccess resets failure backoff, clears stale segment probe caches, and arms the success cooldown.
func (b *Book) NoteSuccess(ref Ref, now time.Time, cooldown time.Duration) {
	b.mu.Lock()
	defer b.mu.Unlock()
	e := b.entryLocked(ref)
	e.consecutiveFailures = 0
	e.probed = false
	e.phys = Ref{}
	e.rev = 0
	e.updated = time.Time{}
	e.compactions = 0
	e.itemCount = 0
	e.cooldownUntil = now.Add(cooldown)
}

// NoteFailure increments consecutive failure count and arms exponential backoff.
func (b *Book) NoteFailure(ref Ref, now time.Time, baseCooldown time.Duration) time.Duration {
	b.mu.Lock()
	defer b.mu.Unlock()
	e := b.entryLocked(ref)
	e.consecutiveFailures++
	backoff := FailureBackoff(baseCooldown, e.consecutiveFailures)
	e.cooldownUntil = now.Add(backoff)
	return backoff
}

// FailureBackoff computes bounded exponential backoff starting at base.
func FailureBackoff(base time.Duration, failures int) time.Duration {
	if base <= 0 {
		base = time.Duration(DefaultFailureCooldownMinutes) * time.Minute
	}
	capDuration := max(MaxFailureBackoff, base*4)
	backoff := base
	for i := 1; i < failures && backoff < capDuration; i++ {
		if backoff > capDuration/2 {
			backoff = capDuration
			break
		}
		backoff *= 2
	}
	if backoff > capDuration {
		backoff = capDuration
	}
	return backoff
}

// Sweep evaluates eligible resident conversations and starts idle fresh_segment rotations when thresholds hold.
func (b *Book) Sweep(ctx context.Context, host Host, now time.Time) int {
	policy := host.Policy()
	if !policy.Enabled() || !host.Ready(ctx) {
		return 0
	}
	targets := host.Targets(ctx, policy)
	if len(targets) == 0 {
		return 0
	}
	sweepCtx, cancel := context.WithTimeout(ctx, SweepTimeout)
	defer cancel()
	started := 0
	for _, ref := range targets {
		if sweepCtx.Err() != nil {
			break
		}
		if b.CoolingDown(ref, now) {
			continue
		}
		seg, ok := host.Eligible(sweepCtx, ref, now, policy)
		if !ok {
			continue
		}
		trigger := NewTrigger(seg, 0, 0)
		if policy.MinCompactions() > 0 || !seg.TaskBoundaryOnly() && trigger.Reason(policy) == "" {
			if n, items, ok := b.metrics(sweepCtx, host, ref, seg, now, policy); ok {
				trigger = NewTrigger(seg, n, items)
			}
		}
		if trigger.Reason(policy) != "" && host.StartRotation(sweepCtx, ref, now, policy, trigger) {
			started++
		}
	}
	return started
}

func (t Trigger) Reason(policy Policy) string {
	return policy.TriggerReasonFor(t.compactions, t.items, t.segment.Tokens(), t.segment.TaskBoundaryOnly())
}

func (b *Book) metrics(ctx context.Context, host Host, logical Ref, seg ActiveSegment, now time.Time, policy Policy) (compactions, itemCount int, ok bool) {
	checks := probeChecks{
		maxItems: policy.MaxItems(), countCompactions: policy.MinCompactions() > 0, taskBoundaryOnly: seg.TaskBoundaryOnly(),
	}
	b.mu.Lock()
	e := b.entryLocked(logical)
	sameProbe := e.phys == seg.phys && e.rev == seg.rev && e.updated.Equal(seg.updated) && e.probeChecks == checks
	if sameProbe && e.probed {
		c, n := e.compactions, e.itemCount
		b.mu.Unlock()
		return c, n, true
	}
	if sameProbe && !e.retryProbeAt.IsZero() && now.Before(e.retryProbeAt) {
		b.mu.Unlock()
		return 0, 0, false
	}
	b.mu.Unlock()

	compactions, itemCount, ok = host.ProbeMetrics(ctx, seg, policy)

	b.mu.Lock()
	e = b.entryLocked(logical)
	e.phys, e.rev, e.updated = seg.phys, seg.rev, seg.updated
	e.probeChecks = checks
	if ok {
		e.compactions, e.itemCount, e.probed = compactions, itemCount, true
		e.retryProbeAt = time.Time{}
	} else {
		e.probed = false
		e.retryProbeAt = now.Add(ProbeRetryDelay)
	}
	b.mu.Unlock()
	return compactions, itemCount, ok
}
