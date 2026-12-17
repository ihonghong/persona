package fleetstate

import (
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

func TestSupersededRule(t *testing.T) {
	cases := []struct {
		name      string
		closed    bool
		detached  bool
		successor bool
		want      bool
	}{
		{name: "done todo", closed: true, want: true},
		{name: "cancelled todo", closed: true, want: true},
		{name: "reassigned to a new active agent", detached: true, successor: true, want: true},
		{name: "released without successor stays", detached: true, want: false},
		{name: "active link keeps needs you", want: false},
		{name: "active link with a parallel worker keeps needs you", successor: true, want: false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := Superseded(tc.closed, tc.detached, tc.successor); got != tc.want {
				t.Fatalf("Superseded(%v,%v,%v) = %v, want %v",
					tc.closed, tc.detached, tc.successor, got, tc.want)
			}
		})
	}
}

func hasKey(keys map[[2]string]struct{}, machine, session string) bool {
	_, ok := keys[[2]string{machine, session}]
	return ok
}

func task(closed bool, agents ...OwnedAgent) OwnedTask {
	return NewOwnedTask(closed, agents)
}

func agent(machine, session string, active bool) OwnedAgent {
	return NewOwnedAgent(machine, session, active)
}

// The four mandated fault-injection scenarios, plus the cross-to-do protection.
func TestSupersededKeysScenarios(t *testing.T) {
	const m = "box"
	t.Run("reassigned", func(t *testing.T) {
		keys := SupersededKeys([]OwnedTask{task(false,
			agent(m, "old", false), // released
			agent(m, "new", true),
		)})
		if !hasKey(keys, m, "old") {
			t.Fatalf("reassigned old session must be superseded: %+v", keys)
		}
		if hasKey(keys, m, "new") {
			t.Fatalf("the active successor must stay: %+v", keys)
		}
	})
	t.Run("closed", func(t *testing.T) {
		keys := SupersededKeys([]OwnedTask{task(true, agent(m, "done-agent", true))})
		if !hasKey(keys, m, "done-agent") {
			t.Fatalf("closed todo session must be superseded: %+v", keys)
		}
	})
	t.Run("cancelled", func(t *testing.T) {
		keys := SupersededKeys([]OwnedTask{task(true, agent(m, "cancel-agent", true))})
		if !hasKey(keys, m, "cancel-agent") {
			t.Fatalf("cancelled todo session must be superseded: %+v", keys)
		}
	})
	t.Run("active open todo stays", func(t *testing.T) {
		keys := SupersededKeys([]OwnedTask{task(false, agent(m, "active", true))})
		if hasKey(keys, m, "active") {
			t.Fatalf("active open todo session must stay: %+v", keys)
		}
	})
	t.Run("detached without successor stays", func(t *testing.T) {
		keys := SupersededKeys([]OwnedTask{task(false, agent(m, "orphan", false))})
		if hasKey(keys, m, "orphan") {
			t.Fatalf("detached link without a successor must stay: %+v", keys)
		}
	})
	t.Run("reused on another open todo stays", func(t *testing.T) {
		keys := SupersededKeys([]OwnedTask{
			task(true, agent(m, "reused", false)),
			task(false, agent(m, "reused", true)),
		})
		if hasKey(keys, m, "reused") {
			t.Fatalf("session actively owning another open todo must stay: %+v", keys)
		}
	})
}

func TestDowngradeStateLeavesNeedsYou(t *testing.T) {
	seen := time.Now()
	waiting := proto.Session{Status: proto.StatusBlocked, PendingInteractions: 1}
	if got := AgentState(waiting, seen); got != proto.StateNeedsYou {
		t.Fatalf("precondition: AgentState = %q, want needs_you", got)
	}
	if got := DowngradeState(waiting, seen); got == proto.StateNeedsYou {
		t.Fatalf("DowngradeState still reports needs_you: %q", got)
	}
	working := proto.Session{Status: proto.StatusWorking}
	if got := DowngradeState(working, seen); got != proto.StateWorking {
		t.Fatalf("working state changed to %q", got)
	}
	// A stale blocked terminal settles to a definite resting state, not unknown.
	blocked := proto.Session{Status: proto.StatusBlocked, UpdatedAt: seen.Add(-time.Hour)}
	if got := DowngradeState(blocked, seen); got != proto.StateIdle {
		t.Fatalf("stale blocked downgrade = %q, want idle", got)
	}
}
