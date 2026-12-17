package node

import (
	agytranscript "github.com/nwverse/persona/server/internal/agentexec/agy/transcript"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/transcript"
)

// summarizeAgyTurn forwards the pure turn-evidence derivation to the execution
// domain package.
func summarizeAgyTurn(steps []agyStep) agyTurnEvidence {
	return agytranscript.SummarizeTurn(steps)
}

// classifyAgyTurnErrorKind forwards turn-error classification.
func classifyAgyTurnErrorKind(text string) string {
	return agytranscript.ClassifyTurnErrorKind(text)
}

// applyAgyActivity puts the newest landed tool call on the row as its activity, as putActivity does for a Claude
// transcript's row: the line is transcript.Activity's wording (a tool name and a few bounded words, never a command's
// output), and ActivityOriginal the words it quotes (#26900). The machine's live replies switch covers it: off, the row
// says no step, as before the switch existed.
func (n *Node) applyAgyActivity(s *proto.Session, turn agyTurnEvidence) {
	if n.live.agyOff.Load() {
		s.Activity, s.ActivityAt = "", nil
		s.SetActivityParts("", "")
		return
	}
	s.Activity, s.ActivityAt = turn.Activity(), nil
	if s.Activity == "" {
		s.SetActivityParts("", "")
		return
	}
	if !turn.ActivityAt().IsZero() {
		at := turn.ActivityAt().UTC()
		s.ActivityAt = &at
	}
	s.SetActivityParts(transcript.ActivityParts(turn.Activity(), turn.ActivityWords()))
}

// applyAgyTurnEvidence annotates the engine state for readers. The engine still supplies the control state.
func (n *Node) applyAgyTurnEvidence(s *proto.Session, conversation string, turn agyTurnEvidence) {
	if conversation == "" || n.agyConversation(s.SessionID, s.PaneID) != conversation {
		return
	}
	s.LastText = turn.LastText()
	n.applyAgyActivity(s, turn)
	if s.Status != proto.StatusWorking && (turn.TurnError() != "" || turn.TurnErrorKind() != "") {
		s.TurnError = firstNonEmpty(s.TurnError, turn.TurnError())
		s.TurnErrorKind = firstNonEmpty(s.TurnErrorKind, turn.TurnErrorKind())
		s.TurnErrorCode = firstNonEmpty(s.TurnErrorCode, turn.TurnErrorCode())
		if s.TurnErrorResetsAt == nil && turn.TurnErrorResetsAt() != nil {
			t := *turn.TurnErrorResetsAt()
			s.TurnErrorResetsAt = &t
		}
		s.TurnErrorAfterWork = s.TurnErrorAfterWork || turn.TurnErrorAfterWork()
		s.TurnErrorResumes = s.TurnErrorResumes || turn.TurnErrorResumes()
	}
	n.mu.Lock()
	report := n.agyReports[s.PaneID]
	n.mu.Unlock()
	if report.conversation != conversation || turn.InputDigest() == "" || report.promptDigest != turn.InputDigest() ||
		turn.InputSeq() == 0 || turn.InputAt().IsZero() || turn.InputAt().After(report.at) ||
		report.invocationSteps < turn.InputSeq() || report.invocationSteps > turn.LastSeq() {
		return
	}
	switch s.Status {
	case proto.StatusWorking:
		s.NativeTurnVerified = report.event == "PreInvocation" && turn.FinalSeq() <= report.invocationSteps && turn.CancelledSeq() <= report.invocationSteps
	case proto.StatusDone:
		s.NativeTurnVerified = report.event == "Stop" && report.settled && turn.FinalSeq() > report.invocationSteps &&
			!turn.ReplyAt().IsZero() && !turn.ReplyAt().After(report.at)
	}
}
