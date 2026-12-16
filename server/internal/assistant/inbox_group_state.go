package assistant

import (
	"context"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/inboxreconcile"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/connector"
	"github.com/nwverse/persona/server/internal/prompts"
)

// applyGroupStates takes the source's state reports out of its batches. A report names an existing grouped event and
// carries only what the owner did in the source; all item content and rules in it are ignored. Normal batches are
// returned untouched for relateBatches.
//
// Reports repeat until the event takes new messages. A reply is therefore recorded once per Last position (RepliedOf,
// which outlives the chain's cap), and a read only while Read is false; group.append clears Read when new messages
// arrive. A read caused by Persona's own reply, or following a reply already recorded at that position, only sets Read.
// With the AI twin off, these changes are still recorded. With the twin off, an existing conversation gets no note or
// wake and is not moved to Looking.
func (s *Service) applyGroupStates(ctx context.Context, src assistantwire.InboxSource, things []connector.InboxThing) ([]connector.InboxThing, []*InboxItem) {
	rest, states := inboxreconcile.PartitionGroupStates(things, func(t connector.InboxThing) bool {
		return t.Group != nil && t.Group.Batch == "" && len(t.Group.New) == 0
	})
	if len(states) == 0 {
		return rest, nil
	}

	agentCfg := s.inboxConfig(ctx).Agent
	twinEnabled := agentCfg.Enabled
	loc := s.location(ctx)
	now := time.Now()
	b := &s.inbox
	b.mu.Lock()
	defer b.mu.Unlock()
	defer b.settleRound()
	var changed []*InboxItem
	fresh := map[*InboxItem]bool{}
	for _, t := range states {
		it := b.items[t.ID]
		if it == nil || !it.open() || it.Group == nil || it.Group.Connector != src.ID ||
			!sameConversation(it.Group.Thread, t.Thread) || !it.holdsLast(t.Last) {
			continue
		}
		replied := t.Done == connector.DoneReplied
		if !replied && !t.Read {
			continue
		}
		hasConversation := it.Agent != nil && it.Agent.SessionID != ""
		reuseSlot := inboxConversationRunning(it)
		own := ownSend(it, t.Last)
		if replied && own {
			continue // A confirmed reply Persona sent keeps the event waiting for the other side.
		}

		if replied {
			if groupStateHasSelfReply(it, it.Last) {
				continue
			}
			b.noteOwnerChatActive(it, t.At, now)
			b.roundWrite(it)
			b.noteSelfReplied(it, now)
			entry := &it.Chain[len(it.Chain)-1]
			entry.Via, entry.Link.Type, entry.Link.Position = it.Source, LinkSource, t.Last
			it.RepliedOf = it.Last
			action := inboxreconcile.DecideGroupRepliedAction(it.Suggestion != nil, replaceableReplyDraft(it, it.Suggestion),
				it.Suggestion != nil && it.Suggestion.Kind == SuggestConclusion && !it.Suggestion.Handback,
				legacySuggestion(it) != nil, it.Handling != nil && it.Handling.State == HandlingAgent)
			if action.ClearSuggestion() {
				if it.Suggestion != nil && it.Suggestion.OnDemand {
					rememberRejectedReplyDraft(it, it.Suggestion.Text)
				}
				it.Suggestion = nil
				clearDraft(it)
			} else if action.DisarmAutoStart() && it.Suggestion != nil && it.Suggestion.Kind == SuggestAgent && it.Suggestion.AutoStartAt != nil {
				it.Suggestion.AutoStartAt, it.Suggestion.AutoStartPaused = nil, ""
			}
			resetInboxFollowChecks(it)
			if hasConversation {
				if action.SynthesizeFollow() {
					follow := defaultInboxFollow(now)
					if it.Follow != nil {
						follow.Who, follow.Next = it.Follow.Who, it.Follow.Next
					}
					it.Follow = follow
				}
				if action.KeepAgent() {
					b.setHandling(it, HandlingAgent, "", now)
				} else if action.SetWaiting() {
					b.setHandling(it, HandlingWaiting, "", now)
				}
				if twinEnabled {
					b.queueInboxWake(it, inboxNote{Name: prompts.NoteSelfReplied, Text: inboxreconcile.GroupStateReplyStamp(t.At, now, loc)}, reuseSlot, now)
					fresh[it] = it.Agent.DeferredAt != nil
				}
			} else if action.ClearSuggestion() {
				it.done(now, connector.DoneReplied)
				b.closeHandling(it, "self_replied", now)
			}
		} else {
			if it.Read {
				continue
			}
			b.roundWrite(it)
			it.Read = true
			hasPendingWake := it.Agent != nil && (it.Agent.Wake || it.Agent.DeferredAt != nil || it.Agent.State == AgentQueued)
			legacyRunning := it.Handling == nil && it.Agent != nil && it.Agent.State == AgentRunning
			switch inboxreconcile.DecideGroupReadAction(own || groupStateHasSelfReply(it, it.Last), currentSuggestion(it) != nil,
				it.handlingActive() || reuseSlot || legacyRunning, hasConversation, twinEnabled, it.Follow != nil, hasPendingWake, it.Tier) {
			case inboxreconcile.GroupReadWake():
				b.queueInboxWake(it, inboxNote{Name: prompts.NoteSelfRead}, reuseSlot, now)
				fresh[it] = it.Agent.DeferredAt != nil
			case inboxreconcile.GroupReadFile():
				b.file(it, now, connector.DoneRead)
				b.closeHandling(it, "read", now)
			}
		}
		if !containsItem(changed, it) {
			changed = append(changed, it)
		}
	}
	b.admitFreshInboxWakes(agentCfg, now, fresh)
	return rest, changed
}

// groupStateHasSelfReply reports whether last already has the reply's idempotency marker.
func groupStateHasSelfReply(it *InboxItem, last string) bool {
	return inboxreconcile.GroupStateHasSelfReply(it.SettledOf, it.RepliedOf, last, it.Chain, positionAfter,
		func(e InboxChainEntry) bool {
			return e.Kind == ChainSelfReplied && e.Link != nil && e.Link.Position == last
		})
}
