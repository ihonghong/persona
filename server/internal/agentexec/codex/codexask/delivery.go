package codexask

import (
	"cmp"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/proto"
)

// QuestionOccurrence is the identity subset of an open rollout ask used by
// HasQuestion. The node adapts transcript.CodexAsk values to it.
type QuestionOccurrence = questionOccurrence

type questionOccurrence struct {
	CallID string
	At     time.Time
}

// HasQuestion reports whether an open ask matches callID/at: an ask without a
// timestamp matches any occurrence of the same call id.
func HasQuestion(open []QuestionOccurrence, callID string, at time.Time) bool {
	return slices.ContainsFunc(open, func(ask QuestionOccurrence) bool {
		return ask.CallID == callID && (ask.At.IsZero() || ask.At.Equal(at))
	})
}

// CompareQuestionFact orders facts by session, call, time and index.
func CompareQuestionFact(a, b proto.CodexQuestionFact) int {
	return cmp.Or(cmp.Compare(a.SessionID, b.SessionID), cmp.Compare(a.CallID, b.CallID),
		a.CreatedAt.Compare(b.CreatedAt), cmp.Compare(a.Index, b.Index))
}

// LiveApprovalPane reports whether a host agent is a live non-botmux Codex
// terminal occupant.
func LiveApprovalPane(a host.Agent) bool {
	return a.Agent == "codex" && a.PaneID != "" && host.ParsePane(a.PaneID).Kind != host.Botmux
}
