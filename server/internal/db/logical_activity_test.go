package db

import (
	"testing"
	"time"
)

func TestLogicalActivityTrackerPrefersItemTimestampsAndIgnoresSentinels(t *testing.T) {
	itemEarly := time.Date(2026, 12, 3, 23, 15, 36, 0, time.UTC)
	itemLate := time.Date(2026, 12, 4, 12, 59, 29, 109_000_000, time.UTC)
	bulkSync := time.Date(2026, 12, 5, 23, 52, 47, 0, time.UTC)
	seenLater := time.Date(2026, 12, 6, 8, 51, 53, 0, time.UTC)
	epochZero := time.Unix(0, 0).UTC()
	goZero := time.Time{}

	var tracker logicalActivityTracker
	tracker.notePayload([]byte(`not-json`))
	tracker.notePayload([]byte(`{"ts":""}`))
	tracker.notePayload([]byte(`{"ts":"0001-01-01T00:00:00Z"}`))
	tracker.notePayload([]byte(`{"ts":"1970-01-01T00:00:00Z"}`))
	tracker.notePayload([]byte(`{"ts":"2026-12-03T23:15:36Z"}`))
	tracker.notePayload([]byte(`{"ts":"2026-12-04T12:59:29.109Z"}`))
	tracker.noteFallback(&bulkSync)
	tracker.noteFallback(&seenLater)
	tracker.noteFallback(&epochZero)
	tracker.noteFallback(&goZero)

	if got := tracker.best(); !got.Equal(itemLate) {
		t.Fatalf("best() = %v, want latest item timestamp %v (not bulkSync/seenLater)", got, itemLate)
	}

	var fallbackOnly logicalActivityTracker
	fallbackOnly.notePayload([]byte(`{"id":"x","kind":"text"}`))
	fallbackOnly.noteFallback(&epochZero)
	fallbackOnly.noteFallback(&goZero)
	fallbackOnly.noteFallback(&itemEarly)
	fallbackOnly.noteFallback(&bulkSync)
	if got := fallbackOnly.best(); !got.Equal(bulkSync) {
		t.Fatalf("fallback best() = %v, want %v", got, bulkSync)
	}

	var empty logicalActivityTracker
	empty.notePayload([]byte(`{"ts":"0001-01-01T00:00:00Z"}`))
	empty.noteFallback(&epochZero)
	empty.noteFallback(&goZero)
	if got := empty.best(); !got.IsZero() {
		t.Fatalf("sentinel-only best() = %v, want zero time", got)
	}
}

func TestLogicalActivityTrackerNoteTimestamp(t *testing.T) {
	strPtr := func(s string) *string { return &s }
	want := time.Date(2026, 12, 4, 12, 59, 29, 109_000_000, time.UTC)

	var tracker logicalActivityTracker
	tracker.noteTimestamp(nil)
	tracker.noteTimestamp(strPtr(""))
	tracker.noteTimestamp(strPtr("not-a-timestamp"))
	tracker.noteTimestamp(strPtr("0001-01-01T00:00:00Z"))
	tracker.noteTimestamp(strPtr("1970-01-01T00:00:00Z"))
	tracker.noteTimestamp(strPtr(" 2026-12-04T12:59:29.109Z "))
	tracker.noteTimestamp(strPtr("2026-12-03T23:15:36Z"))

	if got := tracker.best(); !got.Equal(want) {
		t.Fatalf("best() = %v, want %v", got, want)
	}
}
