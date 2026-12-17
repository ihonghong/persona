package collab

import (
	"context"
	"slices"

	"github.com/nwverse/persona/server/internal/collabwire"
)

// PostDirectedMessage records an owner interjection directed at zero or one
// approved participant. Only the command's structured addressee may wake an
// Agent. Quoted names and @ mentions in the question itself have no authority.
func (e *Engine) PostDirectedMessage(ctx context.Context, runID collabwire.GroupRunID, req collabwire.PostMessageRequest) (collabwire.PostMessageResult, error) {
	defer e.lock()()
	g, found, err := e.store.GetGroup(ctx, req.GroupID)
	if err != nil {
		return collabwire.PostMessageResult{}, err
	}
	if !found || g.ActiveRunID != "" {
		return collabwire.PostMessageResult{}, ErrInvalidTransition
	}
	owner, found, err := e.store.GetMember(ctx, g.ID, req.SenderID)
	if err != nil {
		return collabwire.PostMessageResult{}, err
	}
	if !found || owner.Role != collabwire.GroupMemberRoleOwner || owner.Kind != collabwire.ParticipantKindHuman {
		return collabwire.PostMessageResult{}, ErrUnauthorizedSpeaker
	}
	run, found, err := e.store.GetRun(ctx, runID)
	if err != nil {
		return collabwire.PostMessageResult{}, err
	}
	if !found || run.GroupID != g.ID || run.Policy.Mode != collabwire.RunPolicyModeRoundtable || len(req.Mentions) > 1 {
		return collabwire.PostMessageResult{}, ErrInvalidTransition
	}
	if len(req.Mentions) == 1 && req.Mentions[0] != run.Policy.ChairID && !slices.Contains(run.Policy.ParticipantOrder, req.Mentions[0]) {
		return collabwire.PostMessageResult{}, ErrUnauthorizedSpeaker
	}
	return e.commitPostLocked(ctx, req, false)
}
