package integration_test

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
)

// breakSaves makes every write of an Inbox row fail in the database until mend is called: a passing outage of the
// store, injected below the Inbox (a trigger on its table), so the Inbox's own write path sees it as it would.
func (e *env) breakSaves() (mend func()) {
	e.t.Helper()
	for _, sql := range []string{
		`CREATE OR REPLACE FUNCTION triagepace_refuse() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RAISE EXCEPTION 'injected: the store is down'; END $$`,
		`CREATE TRIGGER triagepace_refuse BEFORE INSERT OR UPDATE ON inbox_items FOR EACH ROW EXECUTE FUNCTION triagepace_refuse()`,
	} {
		if _, err := e.obs.Exec(e.t.Context(), sql); err != nil {
			e.t.Fatal(err)
		}
	}
	return func() {
		if _, err := e.obs.Exec(context.Background(), `DROP TRIGGER triagepace_refuse ON inbox_items`); err != nil {
			e.t.Fatal(err)
		}
	}
}

// sortUnsaved is a round whose triage answer is not saved: the model answers while the store refuses rows, so the
// Inbox undoes the change ("it is undone and comes again on the next pass").
func (e *env) sortUnsaved() {
	e.t.Helper()
	hold, holding := make(chan struct{}), make(chan struct{}, 1)
	e.model.set(func(m *model) { m.hold, m.holding = hold, holding })
	e.collect()
	<-holding // the round's own rows are saved; the model is answering
	mend := e.breakSaves()
	close(hold)
	assistant.WaitInbox(e.svc)
	mend()
}

// tierIf answers action for a triage prompt that holds token, else FYI.
func tierIf(token string) func(string) string {
	return func(user string) string {
		if strings.Contains(user, token) {
			return "action"
		}
		return "fyi"
	}
}

// An answer whose row could not be saved is undone, and the pacing does not hold it as seen (N1): the next pass asks
// about the reply to the owner again and saves "Needs you", where the group's rules would else keep its FYI over it
// with no call; an item outside a group is asked on the next pass, not after a cooldown that undone answer started.
func TestAnAnswerWhoseRowFailedIsAskedAgain(t *testing.T) {
	e := newEnv(t, nil)
	g := e.larkChat("ops", "group", true)
	_, own := g.say(e.clock.Now(), "", "I will deploy at 3pm", msgOpt{mine: true})
	g.say(e.clock.Now(), "Bob", "morning", msgOpt{})
	e.round()
	e.clock.Advance(11 * time.Minute)
	tok, _ := g.say(e.clock.Now(), "Carol", "please approve now, prod is blocked", msgOpt{replyTo: own})
	e.model.set(func(m *model) { m.tier = tierIf(tok) })
	e.sortUnsaved()
	if row := e.item(g); row.Tier == "action" || row.TriagedAt == row.Last {
		t.Fatalf("the unsaved answer is stored: tier %q triaged_at %q last %q", row.Tier, row.TriagedAt, row.Last)
	}
	before, _ := e.model.counts()
	e.clock.Advance(time.Minute)
	e.round()
	after, _ := e.model.counts()
	if row := e.item(g); after != before+1 || row.Tier != "action" || row.TriagedAt != row.Last {
		t.Fatalf("the pass after: %d call(s), stored tier %q triaged_at %q last %q (want the reply asked again and saved)",
			after-before, row.Tier, row.TriagedAt, row.Last)
	}

	f := newEnv(t, nil)
	pr := f.thread("gh", "pr-1", "comment", "")
	pr.say(f.clock.Now(), "Bob", "a first look", msgOpt{})
	f.round()
	f.clock.Advance(11 * time.Minute)
	ptok, _ := pr.say(f.clock.Now(), "Bob", "any news on the fix?", msgOpt{})
	f.model.set(func(m *model) { m.tier = tierIf(ptok) })
	f.sortUnsaved()
	before, _ = f.model.counts()
	f.clock.Advance(time.Minute)
	f.round()
	after, _ = f.model.counts()
	if row := f.item(pr); after != before+1 || row.Tier != "action" || row.TriagedAt != row.Last {
		t.Fatalf("not a group, the pass after: %d call(s), stored tier %q triaged_at %q last %q (want it asked, not held to a cooldown)",
			after-before, row.Tier, row.TriagedAt, row.Last)
	}
}

// Keeping a grade by rule is for a group's own talk (N3): an item in "Needs you" waits out the cooldown and is then
// asked, so a teammate's "done, nothing for you" can take it out of "Needs you"; an item under its source's own triage
// rules is asked too, never kept by the hub's.
func TestNeedsYouAndTheOwnersRulesAreNotKeptByRule(t *testing.T) {
	e := newEnv(t, nil)
	e.model.set(func(m *model) {
		m.tier = func(user string) string {
			switch {
			case strings.Contains(user, "nothing for you"):
				return "fyi"
			case strings.Contains(user, "sign this off"), strings.Contains(user, "chargeback"):
				return "action"
			}
			return "fyi"
		}
	})
	g := e.larkChat("release", "group", true)
	g.say(e.clock.Now(), "Dana", "can you sign this off", msgOpt{atMe: true})
	e.round()
	if row := e.item(g); row.Tier != "action" {
		t.Fatalf("the @: tier %q", row.Tier)
	}
	e.clock.Advance(time.Minute)
	g.say(e.clock.Now(), "Bob", "already signed by me, nothing for you", msgOpt{})
	e.round()
	if row := e.item(g); row.TriagedAt == row.Last {
		t.Fatalf("inside the cooldown the teammate's message was kept by rule (tier %q)", row.Tier)
	}
	e.clock.Advance(10 * time.Minute)
	e.round()
	if row := e.item(g); row.Tier != "fyi" || row.TriagedAt != row.Last {
		t.Fatalf("after the cooldown: tier %q triaged_at %q last %q (want the model's FYI)", row.Tier, row.TriagedAt, row.Last)
	}

	r := e.thread("chatops", "billing", "group", "fyi")
	r.rules = "Anything about a chargeback is Needs you."
	r.say(e.clock.Now(), "Bob", "morning", msgOpt{})
	e.round()
	e.clock.Advance(time.Minute)
	r.say(e.clock.Now(), "Carol", "a chargeback just came in", msgOpt{})
	e.round()
	e.clock.Advance(10 * time.Minute)
	e.round()
	if row := e.item(r); row.Tier != "action" || row.TriagedAt != row.Last {
		t.Fatalf("under its own rules: tier %q triaged_at %q last %q (want the model asked)", row.Tier, row.TriagedAt, row.Last)
	}
}
