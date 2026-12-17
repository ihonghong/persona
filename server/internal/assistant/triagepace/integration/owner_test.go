package integration_test

import (
	"strconv"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/connector"
)

// A policy of the owner's has the last word on a grade (docs/assistant/inbox.md "Policies": a Lark group can be FYI
// while one person in it is always Needs you), so the pacing never keeps a grade by rule over it: a message from a
// sender the owner put in "Needs you" is sorted at once, in a Lark group, in a connector's group with a rule tier of
// its own and outside a group inside the cooldown, and the policy makes it "Needs you"; a message from a sender a
// policy would grade otherwise is not kept by rule either, but waits the cooldown and is then sorted.
func TestAPolicyOfTheOwnersOutranksTheRules(t *testing.T) {
	sender := func(source, value, tier string) assistant.InboxPolicy {
		return assistant.InboxPolicy{ID: source + "-" + value, Source: source, Tag: connector.TagSender, Value: value, Name: value,
			Tier: tier}
	}
	e := newEnv(t, nil, sender("lark", "ou_ceo", "action"), sender("lark", "ou_bot", "noise"),
		sender("chatops", "u_ceo", "action"), sender("gh", "u_ceo", "action"))
	g := e.larkChat("exec", "group", true)
	ops := e.thread("chatops", "room", "group", "fyi")
	pr := e.thread("gh", "pr-7", "comment", "fyi")
	g.lark.SenderID = "ou_bob"
	ops.tags = []connector.Tag{{Key: connector.TagSender, Value: "u_bob"}}
	pr.tags = ops.tags
	for _, c := range []*convo{g, ops, pr} {
		c.say(e.clock.Now(), "Bob", "morning", msgOpt{})
	}
	e.round()
	for _, c := range []*convo{g, ops, pr} {
		if row := e.item(c); row.Tier != "fyi" || row.TriagedAt != row.Last {
			t.Fatalf("%s, first sort: tier %q triaged_at %q last %q", c.thread, row.Tier, row.TriagedAt, row.Last)
		}
	}
	e.clock.Advance(time.Minute)
	g.lark.SenderID, ops.tags = "ou_ceo", []connector.Tag{{Key: connector.TagSender, Value: "u_ceo"}}
	pr.tags = ops.tags
	for _, c := range []*convo{g, ops, pr} {
		c.say(e.clock.Now(), "CEO", "please have the Q4 numbers ready before noon", msgOpt{})
	}
	before, _ := e.model.counts()
	e.round()
	after, _ := e.model.counts()
	if after != before+3 {
		t.Errorf("the CEO's messages, inside the cooldown: %d call(s), want 3 (each sorted at once)", after-before)
	}
	for _, c := range []*convo{g, ops, pr} {
		if row := e.item(c); row.Tier != "action" || row.TriagedAt != row.Last {
			t.Errorf("%s, the CEO's message: tier %q triaged_at %q last %q (want the policy's Needs you)", c.thread, row.Tier,
				row.TriagedAt, row.Last)
		}
	}

	f := newEnv(t, nil, sender("lark", "ou_bot", "noise"))
	b := f.larkChat("standup", "group", true)
	b.lark.SenderID = "ou_bob"
	b.say(f.clock.Now(), "Bob", "morning", msgOpt{})
	f.round()
	f.clock.Advance(time.Minute)
	b.lark.SenderID = "ou_bot"
	b.say(f.clock.Now(), "Reminder", "stand-up in five minutes", msgOpt{})
	f.round()
	if row := f.item(b); row.TriagedAt == row.Last {
		t.Fatalf("a sender the owner's policy grades noise, inside the cooldown: kept by rule at %q", row.Tier)
	}
	f.clock.Advance(10 * time.Minute)
	f.round()
	if row := f.item(b); row.Tier != "noise" || row.TriagedAt != row.Last {
		t.Fatalf("after the cooldown: tier %q triaged_at %q last %q (want it sorted, the policy's noise)", row.Tier, row.TriagedAt,
			row.Last)
	}
}

// An @ of the owner the model was not shown is not taken as seen (R3-2): when a message is edited to @ the owner while
// the model is answering about the item (the same newest message, its Lark details changed), the answer covers what
// the prompt showed, and the chatter that comes next is asked about, not kept by rule.
func TestAnAtTheModelWasNotShownIsAskedAbout(t *testing.T) {
	e := newEnv(t, nil)
	g := e.larkChat("release", "group", true)
	g.say(e.clock.Now(), "Bob", "morning", msgOpt{})
	e.round()
	e.clock.Advance(time.Minute)
	g.say(e.clock.Now(), "Bob", "Lex, the maintenance window is tonight", msgOpt{})
	hold, holding := make(chan struct{}), make(chan struct{}, 1)
	e.model.set(func(m *model) { m.hold, m.holding = hold, holding })
	e.collect()
	<-holding                                                        // the model is answering about the named message, shown with no @
	g.lark.AtMe, g.lark.MentionPosition = true, strconv.Itoa(g.last) // edited to @ the owner: the same newest message
	e.collect()
	close(hold)
	assistant.WaitInbox(e.svc)
	if row := e.item(g); row.Tier != "fyi" || row.TriagedAt != row.Last {
		t.Fatalf("the answer about the named message: tier %q triaged_at %q last %q", row.Tier, row.TriagedAt, row.Last)
	}
	e.clock.Advance(time.Minute)
	tok, _ := g.say(e.clock.Now(), "Carol", "sounds good", msgOpt{})
	e.model.set(func(m *model) { m.tier = tierIf(tok) })
	before, _ := e.model.counts()
	e.round()
	after, _ := e.model.counts()
	if row := e.item(g); after != before+1 || row.Tier != "action" || row.TriagedAt != row.Last {
		t.Fatalf("the chatter after the unseen @: %d call(s), tier %q triaged_at %q last %q (want the @ asked about)",
			after-before, row.Tier, row.TriagedAt, row.Last)
	}
}
