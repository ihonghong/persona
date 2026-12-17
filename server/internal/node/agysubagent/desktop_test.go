package agysubagent

import (
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

func TestDesktopNeedsParent(t *testing.T) {
	complete := proto.Session{IsSubagent: true, ParentSessionID: "desktop-agy-parent"}
	complete.SetAgentIntroduced(true)

	missingIntro := proto.Session{IsSubagent: true, ParentSessionID: "desktop-agy-parent"}
	missingParent := proto.Session{IsSubagent: true}
	missingParent.SetAgentIntroduced(true)
	missingFlag := proto.Session{ParentSessionID: "desktop-agy-parent"}
	missingFlag.SetAgentIntroduced(true)
	askingRow := proto.Session{Cwd: "/repo", Title: "Waiting", Status: proto.StatusBlocked}
	askingRow.SetAskingParentSessionID("desktop-agy-parent")
	askingOnly := proto.Session{Cwd: "/repo", Title: "Asking"}
	askingOnly.SetAskingParentSessionID("desktop-agy-parent")

	for _, tc := range []struct {
		name string
		row  proto.Session
		want bool
	}{
		{name: "unattributed desktop row", row: proto.Session{Cwd: "/repo", Title: "Audit"}, want: true},
		{name: "missing agent introduced", row: missingIntro, want: true},
		{name: "missing parent session id", row: missingParent, want: true},
		{name: "missing is_subagent flag", row: missingFlag, want: true},
		{name: "already fully attributed", row: complete, want: false},
		{name: "started by persona", row: proto.Session{StartedByPersona: true}, want: false},
		{name: "blocked waiting for approval", row: proto.Session{Status: proto.StatusBlocked}, want: false},
		{name: "blocked with asking parent", row: askingRow, want: false},
		{name: "asking parent set", row: askingOnly, want: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := DesktopNeedsParent(tc.row); got != tc.want {
				t.Fatalf("DesktopNeedsParent(%+v) = %v, want %v", tc.row, got, tc.want)
			}
		})
	}
}

func TestApplyDesktopParent(t *testing.T) {
	const (
		convID   = "22222222-3333-4444-8555-666666666666"
		parentID = "AAAA1111-2222-4333-8444-555566667777"
		prefix   = "desktop-agy-"
	)

	t.Run("attributes subagent and lowercases parent id", func(t *testing.T) {
		s := proto.Session{SessionID: prefix + convID, Cwd: "/repo", Title: "Summary"}
		ApplyDesktopParent(&s, convID, parentID, prefix)
		if !s.IsSubagent || !s.AgentIntroduced() || s.ParentSessionID != "desktop-agy-aaaa1111-2222-4333-8444-555566667777" {
			t.Fatalf("unexpected attribution: isSub=%v intro=%v parent=%q", s.IsSubagent, s.AgentIntroduced(), s.ParentSessionID)
		}
	})

	t.Run("preserves existing parent id while backfilling flags", func(t *testing.T) {
		s := proto.Session{SessionID: prefix + convID, ParentSessionID: "desktop-agy-explicit"}
		ApplyDesktopParent(&s, convID, parentID, prefix)
		if !s.IsSubagent || !s.AgentIntroduced() || s.ParentSessionID != "desktop-agy-explicit" {
			t.Fatalf("unexpected attribution: isSub=%v intro=%v parent=%q", s.IsSubagent, s.AgentIntroduced(), s.ParentSessionID)
		}
	})

	t.Run("ignores started-by-persona, blocked, asking-parent, self-parent, and empty parent", func(t *testing.T) {
		asking := proto.Session{Status: proto.StatusBlocked}
		asking.SetAskingParentSessionID("desktop-agy-root")
		for _, tc := range []struct {
			name     string
			row      proto.Session
			parentID string
		}{
			{name: "started by persona", row: proto.Session{StartedByPersona: true}, parentID: parentID},
			{name: "blocked status", row: proto.Session{Status: proto.StatusBlocked}, parentID: parentID},
			{name: "blocked with asking parent", row: asking, parentID: parentID},
			{name: "self parent", row: proto.Session{}, parentID: "22222222-3333-4444-8555-666666666666"},
			{name: "empty parent", row: proto.Session{}, parentID: ""},
		} {
			s := tc.row
			wantAsking := s.AskingParentSessionID()
			ApplyDesktopParent(&s, convID, tc.parentID, prefix)
			if s.IsSubagent || s.AgentIntroduced() || s.ParentSessionID != "" || s.AskingParentSessionID() != wantAsking {
				t.Fatalf("%s mutated row: %+v", tc.name, s)
			}
		}
		ApplyDesktopParent(nil, convID, parentID, prefix)
	})
}
