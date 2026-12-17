package outboundcompose

import (
	"sync"
	"time"
)

const (
	DefaultCircuitWindow     = 5 * time.Minute
	DefaultCircuitThreshold  = 0.30
	DefaultCircuitMinSamples = 5
	DefaultCircuitCooldown   = 60 * time.Second
)

type circuitEvent struct {
	at       time.Time
	fallback bool
}

// CircuitOption configures a CircuitBreaker.
type CircuitOption func(*CircuitBreaker)

func WithCircuitWindow(d time.Duration) CircuitOption {
	return func(b *CircuitBreaker) {
		if d > 0 {
			b.window = d
		}
	}
}

func WithCircuitThreshold(rate float64) CircuitOption {
	return func(b *CircuitBreaker) {
		if rate > 0 && rate <= 1 {
			b.threshold = rate
		}
	}
}

func WithCircuitMinSamples(n int) CircuitOption {
	return func(b *CircuitBreaker) {
		if n > 0 {
			b.minSamples = n
		}
	}
}

func WithCircuitCooldown(d time.Duration) CircuitOption {
	return func(b *CircuitBreaker) {
		if d > 0 {
			b.cooldown = d
		}
	}
}

func WithCircuitClock(now func() time.Time) CircuitOption {
	return func(b *CircuitBreaker) {
		if now != nil {
			b.now = now
		}
	}
}

// CircuitSnapshot is an immutable point-in-time view of a CircuitBreaker's state.
type CircuitSnapshot struct {
	open            bool
	halfOpen        bool
	windowTotal     int
	windowFallbacks int
	fallbackRate    float64
}

func (s CircuitSnapshot) Open() bool            { return s.open }
func (s CircuitSnapshot) HalfOpen() bool        { return s.halfOpen }
func (s CircuitSnapshot) WindowTotal() int      { return s.windowTotal }
func (s CircuitSnapshot) WindowFallbacks() int  { return s.windowFallbacks }
func (s CircuitSnapshot) FallbackRate() float64 { return s.fallbackRate }

// CircuitBreaker tracks outbound composer attempts vs fallbacks over a 5-minute sliding window,
// opening when fallback_rate > 30% (above minSamples) and allowing a single half-open probe after
// cooldown. All methods are concurrency-safe and use an injectable clock.
type CircuitBreaker struct {
	mu            sync.Mutex
	window        time.Duration
	threshold     float64
	minSamples    int
	cooldown      time.Duration
	now           func() time.Time
	events        []circuitEvent
	open          bool
	halfOpen      bool
	probeInFlight bool
	openUntil     time.Time
}

// NewCircuitBreaker creates a CircuitBreaker with Phase 1 defaults (5m window, >30% threshold,
// min 5 samples, 60s cooldown).
func NewCircuitBreaker(opts ...CircuitOption) *CircuitBreaker {
	b := &CircuitBreaker{
		window:     DefaultCircuitWindow,
		threshold:  DefaultCircuitThreshold,
		minSamples: DefaultCircuitMinSamples,
		cooldown:   DefaultCircuitCooldown,
		now:        time.Now,
	}
	for _, opt := range opts {
		if opt != nil {
			opt(b)
		}
	}
	return b
}

// Allow reports whether a compose attempt may proceed and whether it is the sole half-open probe.
func (b *CircuitBreaker) Allow() (allowed bool, halfOpenProbe bool) {
	if b == nil {
		return true, false
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	now := b.now()
	b.pruneLocked(now)

	if !b.open && !b.halfOpen {
		return true, false
	}
	if b.open {
		if now.Before(b.openUntil) {
			return false, false
		}
		b.open = false
		b.halfOpen = true
		b.probeInFlight = true
		return true, true
	}
	// Half-open: permit only one concurrent probe.
	if b.probeInFlight {
		return false, false
	}
	b.probeInFlight = true
	return true, true
}

// CancelProbe releases an in-flight half-open probe cleanly without closing the circuit or
// clearing the failure window (for example when a probe aborts due to ErrModelUnconfigured).
func (b *CircuitBreaker) CancelProbe() {
	if b == nil {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.halfOpen && b.probeInFlight {
		b.probeInFlight = false
	}
}

// RecordSuccess records a successful compose call. A successful half-open probe closes the circuit
// and resets the sliding window cleanly; stale non-probe completions never hijack open/half-open state.
func (b *CircuitBreaker) RecordSuccess(wasProbe bool) {
	if b == nil {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	now := b.now()
	if wasProbe {
		if !b.halfOpen {
			return
		}
		b.open = false
		b.halfOpen = false
		b.probeInFlight = false
		b.openUntil = time.Time{}
		b.events = append(b.events[:0], circuitEvent{at: now, fallback: false})
		return
	}
	if b.open || b.halfOpen {
		return
	}
	b.pruneLocked(now)
	b.events = append(b.events, circuitEvent{at: now, fallback: false})
}

// RecordFallback records a compose fallback (timeout, guard failure, length breach, or provider error).
// A failed half-open probe immediately re-opens the circuit for another cooldown period; stale
// non-probe fallbacks never hijack half-open state or extend an active open cooldown.
func (b *CircuitBreaker) RecordFallback(wasProbe bool) {
	if b == nil {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	now := b.now()
	if wasProbe {
		if !b.halfOpen {
			return
		}
		b.open = true
		b.halfOpen = false
		b.probeInFlight = false
		b.openUntil = now.Add(b.cooldown)
		b.pruneLocked(now)
		b.events = append(b.events, circuitEvent{at: now, fallback: true})
		return
	}
	if b.open || b.halfOpen {
		return
	}
	b.pruneLocked(now)
	b.events = append(b.events, circuitEvent{at: now, fallback: true})
	total := len(b.events)
	if total < b.minSamples {
		return
	}
	fallbacks := 0
	for _, ev := range b.events {
		if ev.fallback {
			fallbacks++
		}
	}
	if float64(fallbacks)/float64(total) > b.threshold {
		b.open = true
		b.halfOpen = false
		b.probeInFlight = false
		b.openUntil = now.Add(b.cooldown)
	}
}

// Snapshot returns a thread-safe summary of the circuit breaker's current sliding window and state.
func (b *CircuitBreaker) Snapshot() CircuitSnapshot {
	if b == nil {
		return CircuitSnapshot{}
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	now := b.now()
	b.pruneLocked(now)
	open := b.open && now.Before(b.openUntil)
	halfOpen := b.halfOpen || (b.open && !now.Before(b.openUntil))
	total := len(b.events)
	fallbacks := 0
	for _, ev := range b.events {
		if ev.fallback {
			fallbacks++
		}
	}
	var rate float64
	if total > 0 {
		rate = float64(fallbacks) / float64(total)
	}
	return CircuitSnapshot{
		open:            open,
		halfOpen:        halfOpen,
		windowTotal:     total,
		windowFallbacks: fallbacks,
		fallbackRate:    rate,
	}
}

func (b *CircuitBreaker) pruneLocked(now time.Time) {
	cutoff := now.Add(-b.window)
	keep := 0
	for keep < len(b.events) && b.events[keep].at.Before(cutoff) {
		keep++
	}
	if keep > 0 {
		copy(b.events, b.events[keep:])
		b.events = b.events[:len(b.events)-keep]
	}
}
