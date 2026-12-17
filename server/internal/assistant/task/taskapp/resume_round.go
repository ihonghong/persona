package taskapp

import (
	"fmt"
	"strings"
	"time"
)

// ResumeMarkerSuperseded reports whether a persisted resumed_at marker already
// names a round that a later closed-and-judged round has settled, with no
// newer work edge after that round.
//
// The stale-accept refusal (#10839) protects an acceptance that answers an
// older review while a genuinely new, unjudged round is in flight. A marker is
// safe to ignore only when every condition holds:
//   - a newer work edge is not current (workCurrent false means a start newer
//     than the latest round was observed and the refusal must stand);
//   - the latest ledger round is closed and judged, so no unjudged round remains;
//   - that round's stretch is not older than the marker's round.
//
// A maintenance-only compaction or a supervisor-requested "no new work"
// confirmation leaves exactly this shape once its round settles, even when a
// watch park short-circuits the usual marker clearing (#33827).
func ResumeMarkerSuperseded(marker *time.Time, roundWork time.Time, roundClosed, roundJudged bool, workCurrent bool) bool {
	if marker == nil || !workCurrent || !roundClosed || !roundJudged {
		return false
	}
	return !roundWork.Before(*marker)
}

// StaleAcceptRefusalWithRound is StaleAcceptRefusal with an explicit settled
// round snapshot. A superseded marker does not refuse, so the acceptance can
// commit and clear the marker through the normal accepted-review path.
func StaleAcceptRefusalWithRound(todoID, verdict string, openSnap, openNow bool, resumedAt *time.Time,
	roundWork time.Time, roundClosed, roundJudged, workCurrent bool,
) error {
	if verdict != "accepted" || !(openSnap || openNow) || resumedAt == nil {
		return nil
	}
	if ResumeMarkerSuperseded(resumedAt, roundWork, roundClosed, roundJudged, workCurrent) {
		return nil
	}
	return ResumedWorkError(todoID)
}

// ResumedWorkErrorWithHint returns the refusal with an optional actionable next
// step. The hint is appended only when the caller has concrete round/agent
// evidence; the default tells the supervisor how to break the loop.
func ResumedWorkErrorWithHint(todoID, hint string) error {
	msg := fmt.Sprintf("task %s cannot be accepted: its agent started a new round of work that has not been judged yet. "+
		"Leave the task open and wait for the next supervision message", todoID)
	if strings.TrimSpace(hint) != "" {
		return fmt.Errorf("%s. Next step: %s", msg, hint)
	}
	return fmt.Errorf("%s. Next step: if the agent has stopped with no new output, ask it via agent_send to confirm "+
		"there is no further work, wait for that round's judgment, then retry task_review accepted", msg)
}

// ResumedWorkNextStep builds the actionable hint for a still-blocking marker.
func ResumedWorkNextStep(agentStopped, noNewOutput bool) string {
	switch {
	case agentStopped && noNewOutput:
		return "The worker is stopped and its latest round adds no new output. " +
			"Confirm it has no further work (for example via agent_send asking for a one-line confirmation), " +
			"then retry task_review accepted; if the latest round is still being judged, wait for that judgment."
	case agentStopped:
		return "The worker is stopped but its latest round has not been judged yet. " +
			"Wait for the supervision judgment or the next supervision message, then retry task_review accepted."
	default:
		return "Wait for the agent's current round to finish and for the next supervision message before accepting."
	}
}
