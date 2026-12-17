package codexdaemon

import (
	"math/rand/v2"
	"time"
)

// JoinConcurrency bounds how many background joins one app-server runs at
// once, so a restart with hundreds of resumable panes never stampedes it.
const JoinConcurrency = 4

// Jitter spreads a retry wait. It is injected so tests can make it deterministic.
type Jitter func(base time.Duration) time.Duration

// DefaultJitter returns a uniform spread of up to a quarter of base.
func DefaultJitter(base time.Duration) time.Duration {
	if base <= 0 {
		return 0
	}
	span := base / 4
	if span <= 0 {
		return 0
	}
	return time.Duration(rand.Int64N(int64(span) + 1))
}

// Backoff is capped exponential backoff for the fails-th failed join, plus the
// injected jitter. A non-positive base disables backoff. The shift is capped at
// four doublings and the wait never exceeds max (or base when max is smaller).
func Backoff(fails int, base, maxWait time.Duration, jitter Jitter) time.Duration {
	if base <= 0 {
		return 0
	}
	shift := min(max(fails-1, 0), 4)
	wait := base << shift
	capWait := max(maxWait, base)
	if wait > capWait || wait < base {
		wait = capWait
	}
	if jitter != nil {
		if extra := jitter(wait); extra > 0 {
			wait += extra
		}
	}
	return wait
}
