package taskapp

import (
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"

	w "github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

const externalDigestDefault = time.Hour

// CodeDeliveryRef identifies an exact review or issue on a code delivery provider.
func CodeDeliveryRef(ref w.ExternalRef) bool {
	switch ref.Provider {
	case "github", "gitlab":
		return ref.Item.Kind == w.ExternalKindPull || ref.Item.Kind == w.ExternalKindIssue || ref.Provider == "gitlab" && ref.Item.Kind == "merge_request"
	default:
		return false
	}
}

// CodeActionSignal accepts structured PR checks or reviews, never guesses from the update text.
func CodeActionSignal(ref w.ExternalRef, kind string, event w.ExternalEventID) bool {
	if !CodeDeliveryRef(ref) || ref.Item.Kind == w.ExternalKindIssue {
		return false
	}
	switch kind {
	case "ci_failed", "merge_conflict", "review_requested":
		return true
	default:
		id, ok := strings.CutPrefix(string(event), "review:")
		n, err := strconv.ParseUint(id, 10, 64)
		return ok && err == nil && n > 0
	}
}

// HumanConversationRef identifies the communication sources that need a routing verdict even for one candidate.
func HumanConversationRef(ref w.ExternalRef, kind string) bool {
	if ref.Provider == "mail" || ref.Provider == "lark" || ref.Container.Kind == "chat" {
		return true
	}
	switch kind {
	case "dm", "group", "mention":
		return true
	default:
		return false
	}
}

// InboxTaskBinding returns the closest policy override for a manually selected task.
func InboxTaskBinding(path []w.ExternalRef, bindings []w.ExternalBinding, task w.TaskID) *w.ExternalBinding {
	for _, ref := range path {
		for i := range bindings {
			b := &bindings[i]
			if b.ExternalRef == ref && b.TargetKind == w.ExternalTargetTodo && b.TargetID == w.ExternalTargetID(task) {
				return b
			}
		}
	}
	return nil
}

// DirectExternalAgent applies the delivery preference inside the code-entity boundary.
func DirectExternalAgent(ref w.ExternalRef, route w.ExternalDeliveryRoute, parked bool) bool {
	if parked {
		return false
	}
	switch route {
	case "", w.ExternalDeliveryAuto, w.ExternalDeliveryAgentIfLive:
		return CodeDeliveryRef(ref)
	default:
		return false
	}
}

// LiveExternalAgent admits only a listed session that can accept a normal send.
func LiveExternalAgent(session proto.Session) bool {
	if session.SessionID == "" || session.ReadOnlyReason != "" || session.Starting {
		return false
	}
	switch session.Status {
	case proto.StatusIdle, proto.StatusWorking, proto.StatusBlocked, proto.StatusDone:
		return true
	default:
		return false
	}
}

// ResumeExternalPlan recognizes a gate decision or an attempt that must be reconciled.
func ResumeExternalPlan(plan *w.ExternalInboxPlan) bool {
	return plan != nil && (plan.Admitted || plan.Owner != nil && (plan.Owner.Tried || plan.Owner.Delivered))
}

// PassiveExternalPlan keeps the planned destinations but moves unattempted work into the feed.
func PassiveExternalPlan(plan w.ExternalInboxPlan) w.ExternalInboxPlan {
	plan.Ask = false
	if owner := plan.Owner; owner != nil && !owner.Tried && !owner.Delivered {
		if !owner.AutoTodo {
			plan.FYI = append(slices.Clone(plan.FYI), w.ExternalInboxDelivery{Target: owner.Target, Scope: owner.Scope})
		}
		plan.Owner = nil
	}
	return plan
}

// SelectExternalWatches deterministically matches active watch rules along the event path
// using ExternalPreFilter without invoking any model.
func SelectExternalWatches(ev w.ExternalInboxEvent, watches []w.ExternalWatch) []w.ExternalWatch {
	if len(watches) == 0 || len(ev.Path) == 0 {
		return nil
	}
	var matched []w.ExternalWatch
	seen := map[w.ExternalWatchID]bool{}
	for _, rule := range watches {
		if rule.Status != w.ExternalWatchActive || seen[rule.ID] {
			continue
		}
		if !slices.Contains(ev.Path, rule.ExternalRef) {
			continue
		}
		if !ExternalFilterMatches(&rule.PreFilter, ev) {
			continue
		}
		seen[rule.ID] = true
		matched = append(matched, rule)
	}
	return matched
}

func ExternalPolicyTime(at time.Time, policy w.ExternalPolicy) (time.Time, bool) {
	switch *policy.Mode {
	case "realtime":
		return at, true
	case "digest":
		interval := externalDigestDefault
		if policy.DigestIntervalMinutes != nil {
			interval = time.Duration(*policy.DigestIntervalMinutes) * time.Minute
		}
		return at.Truncate(interval).Add(interval), true
	default:
		return time.Time{}, false
	}
}

func ExternalEventMentions(ownerMentioned, everyoneMentioned bool, kind string) []string {
	var mentions []string
	if ownerMentioned {
		mentions = append(mentions, w.ExternalMentionMe)
	}
	if everyoneMentioned {
		mentions = append(mentions, w.ExternalMentionAll)
	}
	if w.InboxItemKind(kind) == w.InboxItemKindDM {
		mentions = append(mentions, w.ExternalMentionDirect)
	}
	return mentions
}

func ExternalFilterMatches(filter *w.ExternalPreFilter, ev w.ExternalInboxEvent) bool {
	if filter == nil {
		return true
	}
	// Keywords and @ mentions are looked for in the title and the newest message: its full text when the source sent
	// it (Body), else its short preview (Summary), as before. Payload is never searched: it also holds the
	// conversation's earlier messages, so a word said once would match every later update in that conversation.
	newest := ev.Summary
	if strings.TrimSpace(ev.Body) != "" {
		newest = ev.Body
	}
	text := strings.ToLower(ev.Title + "\n" + newest)
	if len(filter.Keywords) > 0 && !slices.ContainsFunc(filter.Keywords, func(keyword string) bool {
		return strings.Contains(text, strings.ToLower(keyword))
	}) {
		return false
	}
	if len(filter.Senders) > 0 && !slices.ContainsFunc(filter.Senders, func(term string) bool {
		return slices.ContainsFunc(ev.Senders, func(sender string) bool { return strings.EqualFold(sender, term) })
	}) {
		return false
	}
	if len(filter.Kinds) > 0 && !slices.ContainsFunc(filter.Kinds, func(kind string) bool {
		return strings.EqualFold(string(ev.Kind), kind)
	}) {
		return false
	}
	if len(filter.Mentions) == 0 {
		return true
	}
	mentions := strings.FieldsFunc(text, func(r rune) bool {
		return r != '@' && r != '_' && r != '-' && !unicode.IsLetter(r) && !unicode.IsDigit(r)
	})
	return slices.ContainsFunc(filter.Mentions, func(term string) bool {
		term = strings.TrimPrefix(strings.ToLower(term), "@")
		if term == w.ExternalMentionDirect {
			return slices.Contains(ev.Mentions, term)
		}
		return slices.Contains(mentions, "@"+term) || slices.Contains(ev.Mentions, term)
	})
}
