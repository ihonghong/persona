package outboundcompose

import (
	"testing"
	"time"
)

func TestCircuitBreakerWindowThresholdCooldownAndHalfOpenProbe(t *testing.T) {
	now := time.Date(2026, 6, 1, 10, 0, 0, 0, time.UTC)
	cb := NewCircuitBreaker(
		WithCircuitClock(func() time.Time { return now }),
		WithCircuitWindow(5*time.Minute),
		WithCircuitThreshold(0.30),
		WithCircuitMinSamples(5),
		WithCircuitCooldown(60*time.Second),
	)

	// Below minSamples (4 fallbacks) -> stays closed.
	for i := 0; i < 4; i++ {
		allowed, probe := cb.Allow()
		if !allowed || probe {
			t.Fatalf("step %d: got allowed=%v probe=%v, want true/false", i, allowed, probe)
		}
		cb.RecordFallback(false)
		now = now.Add(time.Second)
	}
	if snap := cb.Snapshot(); snap.Open() {
		t.Fatalf("breaker opened below minSamples: %+v", snap)
	}

	// Reset fresh breaker to test exact boundary: 3/10 = 30.0% stays closed; 4/10 = 40.0% opens.
	cb = NewCircuitBreaker(
		WithCircuitClock(func() time.Time { return now }),
		WithCircuitMinSamples(10),
	)
	for i := 0; i < 7; i++ {
		cb.RecordSuccess(false)
	}
	for i := 0; i < 3; i++ {
		cb.RecordFallback(false)
	}
	if snap := cb.Snapshot(); snap.Open() {
		t.Fatalf("breaker opened at exact 30%% boundary (want > 30%%): %+v", snap)
	}
	// One more fallback -> 4/11 = 36.4% > 30% -> opens!
	cb.RecordFallback(false)
	if snap := cb.Snapshot(); !snap.Open() {
		t.Fatalf("breaker failed to open above 30%%: %+v", snap)
	}

	// During cooldown, all calls denied.
	now = now.Add(30 * time.Second)
	if allowed, _ := cb.Allow(); allowed {
		t.Fatal("expected Allow()=false during cooldown")
	}

	// After 60s cooldown, exactly ONE half-open probe is admitted; concurrent callers are denied.
	now = now.Add(31 * time.Second)
	allowed, probe := cb.Allow()
	if !allowed || !probe {
		t.Fatalf("first call after cooldown: got allowed=%v probe=%v, want true/true", allowed, probe)
	}
	if allowed2, probe2 := cb.Allow(); allowed2 || probe2 {
		t.Fatalf("concurrent second caller during half-open probe: got allowed=%v probe=%v, want false/false", allowed2, probe2)
	}

	// Probe failure re-opens circuit for another full cooldown.
	cb.RecordFallback(true)
	if snap := cb.Snapshot(); !snap.Open() || snap.HalfOpen() {
		t.Fatalf("expected re-opened circuit after failed probe, got %+v", snap)
	}
	now = now.Add(30 * time.Second)
	if allowed, _ := cb.Allow(); allowed {
		t.Fatal("expected Allow()=false during second cooldown")
	}

	// After second cooldown, probe succeeds -> circuit closes and window resets.
	now = now.Add(31 * time.Second)
	allowed, probe = cb.Allow()
	if !allowed || !probe {
		t.Fatalf("second probe: got allowed=%v probe=%v, want true/true", allowed, probe)
	}
	cb.RecordSuccess(true)
	snap := cb.Snapshot()
	if snap.Open() || snap.HalfOpen() || snap.WindowTotal() != 1 || snap.WindowFallbacks() != 0 {
		t.Fatalf("expected closed reset window after probe success, got %+v", snap)
	}
}

func TestCircuitBreakerSlidingWindowEvictsOldFallbacks(t *testing.T) {
	now := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	cb := NewCircuitBreaker(
		WithCircuitClock(func() time.Time { return now }),
		WithCircuitWindow(5*time.Minute),
		WithCircuitMinSamples(5),
	)

	// Record 4 fallbacks at t=0.
	for i := 0; i < 4; i++ {
		cb.RecordFallback(false)
	}
	// Advance past 5m window -> old fallbacks expire; 1 new fallback should NOT trip breaker.
	now = now.Add(5*time.Minute + time.Second)
	cb.RecordFallback(false)
	snap := cb.Snapshot()
	if snap.Open() || snap.WindowTotal() != 1 || snap.WindowFallbacks() != 1 {
		t.Fatalf("expired events were not pruned from sliding window: %+v", snap)
	}
}

func TestCircuitBreakerStaleInFlightCannotHijackHalfOpenAndCancelProbe(t *testing.T) {
	now := time.Date(2026, 6, 1, 14, 0, 0, 0, time.UTC)
	cb := NewCircuitBreaker(
		WithCircuitClock(func() time.Time { return now }),
		WithCircuitMinSamples(2),
		WithCircuitCooldown(60*time.Second),
	)

	// Open the circuit.
	cb.RecordFallback(false)
	cb.RecordFallback(false)
	if !cb.Snapshot().Open() {
		t.Fatal("expected circuit to be open")
	}

	// Stale non-probe fallback while open MUST NOT extend cooldown.
	now = now.Add(30 * time.Second)
	cb.RecordFallback(false)
	now = now.Add(31 * time.Second) // t = 61s: past original 60s cooldown!
	allowed, probe := cb.Allow()
	if !allowed || !probe {
		t.Fatalf("stale fallback extended cooldown: allowed=%v probe=%v, want true/true", allowed, probe)
	}

	// While half-open probe is in-flight, a stale non-probe success MUST NOT close the circuit or clear probeInFlight.
	cb.RecordSuccess(false)
	if snap := cb.Snapshot(); !snap.HalfOpen() {
		t.Fatalf("stale non-probe success hijacked half-open state: %+v", snap)
	}
	if allowed2, _ := cb.Allow(); allowed2 {
		t.Fatal("stale non-probe success cleared probeInFlight while real probe still active")
	}

	// Stale non-probe fallback during half-open MUST NOT re-open circuit either.
	cb.RecordFallback(false)
	if snap := cb.Snapshot(); snap.Open() || !snap.HalfOpen() {
		t.Fatalf("stale non-probe fallback hijacked half-open state: %+v", snap)
	}

	// CancelProbe releases probeInFlight cleanly WITHOUT closing the circuit (remains half-open for next probe).
	cb.CancelProbe()
	if snap := cb.Snapshot(); !snap.HalfOpen() || snap.Open() {
		t.Fatalf("CancelProbe must keep half-open state, got %+v", snap)
	}
	allowed3, probe3 := cb.Allow()
	if !allowed3 || !probe3 {
		t.Fatalf("expected next probe admitted after CancelProbe, got allowed=%v probe=%v", allowed3, probe3)
	}
	cb.RecordSuccess(true)
	if snap := cb.Snapshot(); snap.Open() || snap.HalfOpen() {
		t.Fatalf("expected real probe success to close circuit, got %+v", snap)
	}
}
