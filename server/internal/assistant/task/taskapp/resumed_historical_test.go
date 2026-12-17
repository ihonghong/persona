package taskapp

import (
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

// TestStaleHistoricalPeerReleasedForResumedRecovery documents why an older linked session that is stale-unknown or
// stopped/history-only must not pin supervision.resumed_at once a newer current agent is settled. Genuinely active
// older links stay blocking (fail-closed).
func TestStaleHistoricalPeerReleasedForResumedRecovery(t *testing.T) {
	now := time.Now().UTC()
	oldAt := now.Add(-2 * time.Hour)
	newAt := now.Add(-time.Minute)
	agentAt := func(i int) (string, string, bool, time.Time) {
		switch i {
		case 0:
			return "box", "old-hist", true, oldAt
		case 1:
			return "box", "current", true, newAt
		}
		return "", "", false, time.Time{}
	}
	cases := []struct {
		name     string
		oldRow   proto.Session
		wantGone bool
	}{
		{
			name:     "stale unknown old row released",
			oldRow:   proto.Session{MachineID: "box", SessionID: "old-hist", Status: proto.StatusUnknown, State: proto.StateUnknown, UpdatedAt: oldAt},
			wantGone: true,
		},
		{
			name:     "offline history old row released",
			oldRow:   proto.Session{MachineID: "box", SessionID: "old-hist", Status: proto.StatusOffline, State: proto.StateOffline, SourceKind: "codex_history", UpdatedAt: oldAt},
			wantGone: true,
		},
		{
			name:     "active working old row stays",
			oldRow:   proto.Session{MachineID: "box", SessionID: "old-hist", Status: proto.StatusWorking, State: proto.StateWorking, PaneID: "%1", UpdatedAt: now},
			wantGone: false,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			current := proto.Session{MachineID: "box", SessionID: "current", Agent: "claude", Status: proto.StatusIdle, State: proto.StateIdle, UpdatedAt: now}
			gone := SupersededAgents(2, agentAt, []proto.Session{tc.oldRow, current})
			if got := gone[[2]string{"box", "old-hist"}]; got != tc.wantGone {
				t.Fatalf("old-hist gone=%v, want %v (gone=%v)", got, tc.wantGone, gone)
			}
		})
	}
}
