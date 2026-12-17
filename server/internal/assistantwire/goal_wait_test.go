package assistantwire

import (
	"encoding/json"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

func TestGoalSyncReplyGoalOnTheWire(t *testing.T) {
	for status, want := range map[string]GoalSyncStatus{
		proto.GoalActive:        GoalSyncStatusActive,
		proto.GoalPaused:        GoalSyncStatusPaused,
		proto.GoalBlocked:       GoalSyncStatusBlocked,
		proto.GoalUsageLimited:  GoalSyncStatusUsageLimited,
		proto.GoalBudgetLimited: GoalSyncStatusBudgetLimited,
		proto.GoalComplete:      GoalSyncStatusComplete,
		"a_newer_status":        GoalSyncStatusUnknown,
	} {
		if got := ParseGoalSyncStatus(status); got != want {
			t.Errorf("ParseGoalSyncStatus(%q) = %q, want %q", status, got, want)
		}
		var reply GoalSyncReply
		if err := json.Unmarshal([]byte(`{"action":"unchanged","goal":"`+status+`"}`), &reply); err != nil || reply.Goal != want {
			t.Errorf("a reply with goal %q reads %q, %v; want %q", status, reply.Goal, err, want)
		}
		if raw, err := json.Marshal(reply); err != nil || string(raw) != `{"action":"unchanged","goal":"`+string(want)+`"}` {
			t.Errorf("goal %q goes out as %s, %v", want, raw, err)
		}
	}
}

// A node too old to report the goal's status, or with none to report, leaves the field out on both ends.
func TestGoalSyncReplyWithoutAGoalStatus(t *testing.T) {
	var reply GoalSyncReply
	if err := json.Unmarshal([]byte(`{"action":"resumed"}`), &reply); err != nil || reply.Goal != "" || ParseGoalSyncStatus("") != "" {
		t.Fatalf("reply = %+v, %v; want no status", reply, err)
	}
	if raw, err := json.Marshal(reply); err != nil || string(raw) != `{"action":"resumed"}` {
		t.Fatalf("no status goes out as %s, %v", raw, err)
	}
}
