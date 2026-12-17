package node

import (
	"context"
	"time"

	"github.com/nwverse/persona/server/internal/compaction"
	"github.com/nwverse/persona/server/internal/compaction/discussion"
)

// compactRecoveryHookOutput is consumed only after its socket reply is written. A hook that cannot reach the
// manager within the start budget leaves recovery pending for the next platform input.
type compactRecoveryHookOutput struct {
	HookSpecificOutput  map[string]any `json:"hookSpecificOutput"`
	session, checkpoint string
}

func (n *Node) compactRecoveryStart(parent context.Context, req sockRequest, in hookInput) *compactRecoveryHookOutput {
	if req.ReportOnly || in.HookEventName != "SessionStart" || in.Source != "compact" || in.AgentID != "" || in.SessionID == "" || n.peer == nil || !n.isAssistantSession(string(in.SessionID)) {
		return nil
	}
	st, ok := n.state.get(string(in.SessionID))
	isGuest, _, _, _, _ := n.guestSessionInfo(string(in.SessionID), in.Cwd)
	if !ok || isGuest {
		return nil
	}
	if st.RecoveryPending == "" && st.RecoveryHookPending {
		return nil
	}
	if st.RecoveryPending == "" {
		n.state.update(string(in.SessionID), func(v *sessionState) bool {
			if v.RecoveryPending != "" {
				return false
			}
			v.RecoveryPending = newUUID()
			// Claude can run SessionStart before its compact_boundary reaches the stream reader.
			v.RecoveryHookPending = true
			return true
		})
		st, _ = n.state.get(string(in.SessionID))
	}
	ctx, cancel := context.WithTimeout(parent, 1500*time.Millisecond)
	defer cancel()
	var answer contextAnswer
	err := n.peer.Call(ctx, "assistant.context", map[string]any{"session_id": in.SessionID, "recovery_id": st.RecoveryPending, "recovery_only": true, "checkpoint": compaction.Recovery(n.dir, string(in.SessionID), st.CompactProfile, st.DiscussionLedger)}, &answer)
	if err != nil || ctx.Err() != nil || answer.Recovery == "" || answer.RecoveryID != st.RecoveryPending {
		return nil
	}
	return &compactRecoveryHookOutput{HookSpecificOutput: map[string]any{"hookEventName": "SessionStart", "additionalContext": answer.Recovery}, session: string(in.SessionID), checkpoint: answer.RecoveryID}
}

func (n *Node) compactRecoveryHookDelivered(out *compactRecoveryHookOutput) {
	n.state.update(out.session, func(v *sessionState) bool {
		if v.RecoveryPending != out.checkpoint {
			return false
		}
		v.RecoveryPending = ""
		return true
	})
}

// Publish only to the session that supplied the transcript. The file stripe
// serializes hook and idle captures, including the state writer notification.
func (n *Node) captureCompactEvidence(ctx context.Context, id string, st sessionState) bool {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	if n.awaitStateLoaded(ctx) != nil || ctx.Err() != nil {
		return false
	}
	var prior string
	load := func() string {
		current, _ := n.state.get(id)
		prior = current.DiscussionLedger
		return prior
	}
	save := func(record string) bool {
		accepted := false
		n.state.update(id, func(v *sessionState) bool {
			accepted = ctx.Err() == nil && n.state.loading == nil && v.DiscussionLedger == prior && v.CompactProfile == compaction.Discussion() && v.Guest == nil && !v.SegmentRetired && v.Incarnation == st.Incarnation
			if !accepted || v.DiscussionLedger == record {
				return false
			}
			v.DiscussionLedger = record
			return true
		})
		return accepted
	}
	return compaction.CaptureSession(ctx, n.dir, id, n.claudeTranscript(id, true), st.CompactProfile, load, save)
}

func (n *Node) preCompact(ctx context.Context, id string, st sessionState) any {
	if !compaction.CaptureForHook(ctx, func(scan context.Context) bool { return n.captureCompactEvidence(scan, id, st) }) {
		n.logger.Printf("pre-compaction checkpoint unavailable")
	}
	current, ok := n.state.get(id)
	if ok && st.CompactProfile == compaction.Discussion() && current.CompactProfile == st.CompactProfile && current.CompactInstructions != "" && current.Guest == nil && !current.SegmentRetired && current.Incarnation == st.Incarnation {
		return discussion.HookOutput(id, current.DiscussionLedger)
	}
	return nil
}
