package closeoutgate

import (
	"sync"
	"time"
)

// SweepThrottle bounds a periodic full-inventory scan. The zero value is
// ready to use. It is safe for concurrent use.
type SweepThrottle struct {
	mu   sync.Mutex
	last time.Time
}

// Allow reports whether a sweep may run at now and records now as the latest
// run when it does. A run within every of the previous run is skipped.
func (t *SweepThrottle) Allow(now time.Time, every time.Duration) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	if !t.last.IsZero() && now.Sub(t.last) < every {
		return false
	}
	t.last = now
	return true
}
