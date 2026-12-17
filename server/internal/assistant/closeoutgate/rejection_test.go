package closeoutgate

import (
	"encoding/json"
	"testing"
	"time"
)

func TestRejectionRecordAndReminderRound(t *testing.T) {
	r := &Rejection{}
	base := time.Unix(1_800_000_000, 0).UTC()
	if r.Count() != 0 || r.DueForReminder(base.Add(time.Hour)) {
		t.Fatal("empty rejection must not remind")
	}
	r.Record("first reason", base)
	last := base.Add(time.Minute)
	r.Record("second reason", last)
	if r.Count() != 2 || r.LastReason() != "second reason" || !r.LastAt().Equal(last) {
		t.Fatalf("record state wrong: %d %q %v", r.Count(), r.LastReason(), r.LastAt())
	}
	if r.DueForReminder(last.Add(9 * time.Minute)) {
		t.Fatal("must not remind before 10m from the last rejection")
	}
	if !r.DueForReminder(last.Add(10 * time.Minute)) {
		t.Fatal("must remind at 10m after the last rejection")
	}
	r.MarkReminded(last.Add(10 * time.Minute))
	if r.DueForReminder(last.Add(30 * time.Minute)) {
		t.Fatal("one reminder per round only")
	}
	// A new rejection starts a fresh round and clears the marker.
	r.Record("third", last.Add(20*time.Minute))
	if !r.RemindedAt().IsZero() {
		t.Fatal("new rejection must clear reminded marker")
	}
	if r.DueForReminder(last.Add(29 * time.Minute)) {
		t.Fatal("new round needs a fresh 10m wait")
	}
	if !r.DueForReminder(last.Add(30 * time.Minute)) {
		t.Fatal("new round due after 10m")
	}
	if got := HealthLabel(r.Count()); got != "结项被拒，等主管处理" {
		t.Fatalf("health = %q", got)
	}
}

func TestRejectionJSONRoundTrip(t *testing.T) {
	at := time.Unix(1_800_000_123, 456_000_000).UTC()
	r := NewRejection(3, "needs exact next action", at, time.Time{})
	raw, err := json.Marshal(r)
	if err != nil {
		t.Fatal(err)
	}
	var got Rejection
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatal(err)
	}
	if got.Count() != 3 || got.LastReason() != "needs exact next action" || !got.LastAt().Equal(at) {
		t.Fatalf("round trip lost state: %+v", got)
	}
}
