package supervisequeue

import (
	"encoding/json"
	"maps"
	"slices"
	"time"
)

// DecodeSignals unmarshals a structured JSON signal list, returning false for empty or invalid payloads.
func DecodeSignals[T any](raw string) ([]T, bool) {
	if raw == "" {
		return nil, false
	}
	var list []T
	if err := json.Unmarshal([]byte(raw), &list); err != nil {
		return nil, false
	}
	return list, true
}

// EncodeSignals marshals a signal list to JSON.
func EncodeSignals[T any](list []T) string {
	raw, _ := json.Marshal(list)
	return string(raw)
}

// DeliveredTracker remembers recently delivered supervision signal keys per target
// conversation so retiring an old tried queue head on another conversation does not
// re-enqueue a signal the new supervisor already delivered concurrently.
type DeliveredTracker struct {
	byTarget map[string]map[string]time.Time
}

// Record stores delivered signal keys for target and prunes entries older than 24 hours.
func (t *DeliveredTracker) Record(target string, keys []string, now time.Time) {
	if target == "" || len(keys) == 0 {
		return
	}
	if t.byTarget == nil {
		t.byTarget = map[string]map[string]time.Time{}
	}
	m := t.byTarget[target]
	if m == nil {
		m = map[string]time.Time{}
		t.byTarget[target] = m
	}
	cutoff := now.Add(-24 * time.Hour)
	for k, at := range m {
		if at.Before(cutoff) {
			delete(m, k)
		}
	}
	for _, k := range keys {
		m[k] = now
	}
}

// Has reports whether key was recently delivered to target.
func (t *DeliveredTracker) Has(target, key string) bool {
	if len(t.byTarget[target]) == 0 {
		return false
	}
	_, ok := t.byTarget[target][key]
	return ok
}

// Snapshot returns a shallow copy of the delivered key set for target.
func (t *DeliveredTracker) Snapshot(target string) map[string]time.Time {
	return maps.Clone(t.byTarget[target])
}

// SignalKey returns the deduplication key for a supervision signal id and key.
func SignalKey(id, key string) string { return id + "\x00" + key }

// ContainsSignalKey reports whether any item in keys equals want.
func ContainsSignalKey(keys []string, want string) bool { return slices.Contains(keys, want) }

// SignalKeys extracts deduplication keys from a raw JSON signal slice.
func SignalKeys[T any](raw string, keyOf func(T) string) []string {
	sigs, _ := DecodeSignals[T](raw)
	keys := make([]string, len(sigs))
	for i, g := range sigs {
		keys[i] = keyOf(g)
	}
	return keys
}

// QueueHasSignal reports whether target already holds a matching pending or queued signal.
func QueueHasSignal[M any, S any](
	q []M,
	pending, live map[string]S,
	target, id, key string,
	sigKey func(S) string,
	sigFor func(S, string) bool,
	msgSignals func(M) ([]S, bool),
	sigID func(S) string,
) bool {
	for _, pend := range []map[string]S{pending, live} {
		if p, ok := pend[id]; ok && sigKey(p) == key && sigFor(p, target) {
			return true
		}
	}
	for _, m := range q {
		if sigs, ok := msgSignals(m); ok && slices.ContainsFunc(sigs, func(cur S) bool { return sigID(cur) == id && sigKey(cur) == key }) {
			return true
		}
	}
	return false
}
