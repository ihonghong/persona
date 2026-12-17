package agysubagent

import (
	"strings"

	"github.com/nwverse/persona/server/internal/proto"
)

// DesktopNeedsParent reports whether an Antigravity Desktop session row still needs
// transcript parent metadata to resolve subagent attribution. Blocked or asking-parent
// rows stay parent-less while waiting for user approval (#4494, #5120).
func DesktopNeedsParent(s proto.Session) bool {
	if s.StartedByPersona || s.Status == proto.StatusBlocked || s.AskingParentSessionID() != "" {
		return false
	}
	return !s.IsSubagent || !s.AgentIntroduced() || s.ParentSessionID == ""
}

// ApplyDesktopParent attributes a Desktop session row to its parent conversation when
// transcript metadata records a distinct parent, the session was not started by Persona,
// and the session is not blocked waiting for user input.
func ApplyDesktopParent(s *proto.Session, conversation, parentID, prefix string) {
	if s == nil || parentID == "" || s.StartedByPersona ||
		s.Status == proto.StatusBlocked || s.AskingParentSessionID() != "" ||
		strings.EqualFold(parentID, conversation) {
		return
	}
	s.IsSubagent = true
	s.SetAgentIntroduced(true)
	if s.ParentSessionID == "" {
		s.ParentSessionID = prefix + strings.ToLower(parentID)
	}
}
