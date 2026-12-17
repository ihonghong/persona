package usageparse

import "time"

// timeNanos carries a parsed wire time into the core model's Unix-nanoseconds field. A zero time is unknown and stays
// 0, the core's one meaning of "no time".
func timeNanos(t time.Time) int64 {
	if t.IsZero() {
		return 0
	}
	return t.UnixNano()
}
