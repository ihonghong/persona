package sessionhandoff_test

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/sessionhandoff"
)

func TestSessionHandoffLegacyTarget(t *testing.T) {
	agent := proto.Session{Cwd: "/project", Launcher: "custom", Agent: "claude", SpaceKind: "herdr"}
	side := proto.Session{Assistant: true, Space: "research"}
	for _, before := range []proto.Session{agent, side} {
		after := before
		after.Title = "renamed"
		if !sessionhandoff.SameTarget(&before, &after) {
			t.Fatal("a title update invalidated the source")
		}
		if before.Assistant {
			after.Space = "other"
		} else {
			after.Launcher = "other"
		}
		if sessionhandoff.SameTarget(&before, &after) {
			t.Fatal("accepted a changed launch target")
		}
	}
	if sessionhandoff.SameTarget(&agent, &side) || sessionhandoff.SameTarget(&side, &agent) {
		t.Fatal("accepted a change of conversation kind")
	}
}

func TestSessionHandoffRole(t *testing.T) {
	for _, tc := range []struct {
		input string
		want  assistantwire.HandoffRole
		label string
	}{
		{"user", assistantwire.HandoffRoleUser, "User"},
		{"assistant", assistantwire.HandoffRoleAssistant, "Assistant"},
		{"tool", assistantwire.HandoffRoleUnknown, "Unknown speaker"},
		{"unknown", assistantwire.HandoffRoleUnknown, "Unknown speaker"},
		{"", assistantwire.HandoffRoleUnknown, "Unknown speaker"},
	} {
		t.Run(tc.input, func(t *testing.T) {
			var turn assistantwire.HandoffTurn
			if err := json.Unmarshal([]byte(`{"role":"`+tc.input+`","text":"notes"}`), &turn); err != nil || turn.Role != tc.want {
				t.Fatalf("decoded role %q, want %q, err %v", turn.Role, tc.want, err)
			}
			// Locally constructed turns can also have an unrecognized or missing role.
			turn.Role = assistantwire.HandoffRole(tc.input)
			got := sessionhandoff.Prompt(assistantwire.HandoffContext{Recent: []assistantwire.HandoffTurn{turn}})
			if !strings.Contains(got, "\n"+tc.label+": notes\n") {
				t.Fatalf("wrong attribution: %s", got)
			}
		})
	}
}
