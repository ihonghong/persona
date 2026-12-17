package taskapp

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func TestSendFailureWatchRecordsAndWarns(t *testing.T) {
	w := NewSendFailureWatch()
	now := time.Date(2026, 12, 16, 11, 22, 50, 0, time.UTC)
	w.ObserveToolCall("lead1", "agent_send",
		json.RawMessage(`{"machine":"box","session_id":"d827e022"}`), "",
		assertErr("archived and closed"), now)

	got := w.ParkWarning("lead1", now.Add(time.Minute), time.UTC)
	for _, want := range []string{
		"Recent agent_send failure(s)", "d827e022", "box/d827e022", "archived and closed",
		"NOT delivered", "agent_read",
	} {
		if !strings.Contains(got, want) {
			t.Fatalf("park warning missing %q:\n%s", want, got)
		}
	}
	if w.ParkWarning("other-lead", now.Add(time.Minute), time.UTC) != "" {
		t.Fatal("failures must be scoped to the calling conversation")
	}
}

// The hub runs in UTC and its user does not: the warning gives the failure's time on the user's clock (#34094). The
// offset is one that neither UTC nor a whole-hour machine zone can match by accident.
func TestSendFailureWatchWarnsInUserZone(t *testing.T) {
	w := NewSendFailureWatch()
	failed := time.Date(2026, 12, 16, 11, 22, 50, 0, time.UTC)
	w.Observe("lead1", "box", "s1", "s1", "boom", failed)

	user := time.FixedZone("user", 5*60*60+45*60)
	got := w.ParkWarning("lead1", failed.Add(time.Minute), user)
	if want := "\n- 17:07:50 -> box/s1: boom"; !strings.Contains(got, want) {
		t.Fatalf("park warning missing %q:\n%s", want, got)
	}
}

func TestSendFailureWatchWindowExpiryAndSuccessClears(t *testing.T) {
	t0 := time.Date(2026, 12, 16, 11, 0, 0, 0, time.UTC)

	// Expiry: a failure older than the window is pruned and warns nothing.
	expiry := NewSendFailureWatch()
	expiry.Observe("lead1", "box", "old", "old", "boom", t0)
	if expiry.ParkWarning("lead1", t0.Add(31*time.Minute), time.UTC) != "" {
		t.Fatal("failure older than the window must not warn")
	}

	// A successful retry clears only that target; the other recent failure stays.
	w := NewSendFailureWatch()
	w.Observe("lead1", "box", "s1", "s1", "boom", t0)
	w.Observe("lead1", "box", "s2", "s2", "boom", t0)
	w.ObserveToolCall("lead1", "agent_send", json.RawMessage(`{"machine":"box","session_id":"s2"}`),
		"Sent to Agent on Box.", nil, t0.Add(time.Minute))
	if got := w.ParkWarning("lead1", t0.Add(2*time.Minute), time.UTC); !strings.Contains(got, "s1") || strings.Contains(got, "s2") {
		t.Fatalf("successful retry must clear only s2:\n%s", got)
	}

	// A declined card is not a delivery and must not clear the failure.
	w.Observe("lead1", "box", "s3", "s3", "blocked", t0)
	w.ObserveToolCall("lead1", "agent_send", json.RawMessage(`{"session_id":"s3"}`),
		"The user declined on the phone: nothing was sent", nil, t0.Add(time.Minute))
	if got := w.ParkWarning("lead1", t0.Add(2*time.Minute), time.UTC); !strings.Contains(got, "s3") {
		t.Fatalf("a decline must keep the failure:\n%s", got)
	}
}

func TestSendFailureWatchIgnoresOtherToolsAndEmptyCaller(t *testing.T) {
	w := NewSendFailureWatch()
	now := time.Now()
	w.ObserveToolCall("lead1", "task_review", nil, "", assertErr("x"), now)
	w.ObserveToolCall("", "agent_send", nil, "", assertErr("x"), now)
	if got := w.ParkWarning("lead1", now, time.UTC); got != "" {
		t.Fatalf("unrelated/empty-caller failure recorded: %q", got)
	}
}

type watchTestErr string

func (e watchTestErr) Error() string { return string(e) }

func assertErr(s string) error { return watchTestErr(s) }
