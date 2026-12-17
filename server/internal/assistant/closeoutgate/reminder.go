package closeoutgate

import (
	"fmt"
	"time"
)

// ReminderSignal is the neutral payload of the one-shot supervisor nudge for a
// repeated closeout refusal. Fields are unexported with accessors so the
// package adds no exported-field record.
type ReminderSignal struct {
	key    string
	detail string
}

// NewReminderSignal builds the dedup key and copy for a rejection streak.
func NewReminderSignal(count int, lastAt time.Time) ReminderSignal {
	return ReminderSignal{
		key:    fmt.Sprintf("closeout-reject|%s|n%d", lastAt.UTC().Format(time.RFC3339Nano), count),
		detail: fmt.Sprintf("Closeout was refused %d time(s); the task still waits for your disposition. Review the complete gap list and call task_review with the matching findings disposition.", count),
	}
}

// Key returns the fingerprint used to dedupe the nudge.
func (r ReminderSignal) Key() string { return r.key }

// Detail returns the nudge copy.
func (r ReminderSignal) Detail() string { return r.detail }
