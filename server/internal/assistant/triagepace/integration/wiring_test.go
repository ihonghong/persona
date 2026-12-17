package integration_test

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
)

// actionIf answers action for a prompt that names the alias Lex, else FYI.
func actionIf(user string) string {
	if strings.Contains(user, "Lex") {
		return "action"
	}
	return "fyi"
}

// A group chat's chatter keeps the item's grade by rule, and that is saved like a sort: the row says so, and a
// restarted hub does not take it back (C4). A zero cooldown keeps nothing by rule and asks about every change (C3).
func TestKeptGradeIsSavedAndSurvivesARestart(t *testing.T) {
	e := newEnv(t, nil)
	g := e.larkChat("g1", "group", true)
	g.say(e.clock.Now(), "Bob", "morning all", msgOpt{})
	e.round()
	if n, _ := e.model.counts(); n != 1 {
		t.Fatalf("first sort: %d call(s)", n)
	}
	e.clock.Advance(time.Minute)
	g.say(e.clock.Now(), "Carol", "lunch anyone?", msgOpt{})
	e.round()
	row := e.item(g)
	if n, _ := e.model.counts(); n != 1 || row.TriagedAt != row.Last || row.Last != "102" || row.RuleOf != "" {
		t.Fatalf("chatter: %d call(s), stored triaged_at %q last %q rule_of %q", n, row.TriagedAt, row.Last, row.RuleOf)
	}
	e.svc = e.start() // the hub restarts on the same database
	e.round()
	if n, _ := e.model.counts(); n != 1 || e.item(g).TriagedAt != "102" {
		t.Fatalf("after a restart: %d call(s), triaged_at %q", n, e.item(g).TriagedAt)
	}

	z := newEnv(t, settings{"inbox_triage_cooldown_minutes": 0})
	zg := z.larkChat("g2", "group", true)
	zg.say(z.clock.Now(), "Bob", "morning all", msgOpt{})
	z.round()
	for i := range 3 {
		z.clock.Advance(time.Minute)
		zg.say(z.clock.Now(), "Carol", "lunch anyone?", msgOpt{})
		z.round()
		if n, _ := z.model.counts(); n != 2+i {
			t.Fatalf("zero cooldown, change %d: %d call(s)", i+1, n)
		}
	}
}

// A message naming the owner that arrives while the model sorts the item, and is then followed by chatter before the
// answer comes, is not lost: the answer is for an older state and is dropped, nothing counts as sorted, and the next
// pass asks about everything since the last committed sort (C1).
func TestChatterDuringASortDoesNotSwallowANamedMessage(t *testing.T) {
	e := newEnv(t, nil)
	e.model.set(func(m *model) { m.tier = actionIf })
	g := e.larkChat("ops", "group", true)
	g.say(e.clock.Now(), "Bob", "morning", msgOpt{})
	e.round()
	e.clock.Advance(11 * time.Minute)
	tok, _ := g.say(e.clock.Now(), "Alice", "Lex please approve the emergency rollback", msgOpt{})
	hold, holding := make(chan struct{}), make(chan struct{}, 1)
	e.model.set(func(m *model) { m.hold, m.holding = hold, holding })
	e.collect()
	<-holding // the model is answering about the named message
	e.clock.Advance(30 * time.Second)
	g.say(e.clock.Now(), "Carol", "nice meme", msgOpt{})
	e.collect() // the item moves on while the model answers
	close(hold)
	assistant.WaitInbox(e.svc)
	e.clock.Advance(30 * time.Second)
	e.round()
	if row := e.item(g); row.Tier != "action" || row.TriagedAt != row.Last {
		t.Fatalf("after the race: tier %q triaged_at %q last %q (want the named message sorted)", row.Tier, row.TriagedAt, row.Last)
	}
	if _, ok := e.model.seenAt(tok); !ok {
		t.Fatal("the model never saw the named message")
	}
	// A model that fails on the named message leaves it unsorted too: later chatter is not kept by rule over it.
	f := newEnv(t, nil)
	f.model.set(func(m *model) { m.tier = actionIf })
	fg := f.larkChat("ops2", "group", true)
	fg.say(f.clock.Now(), "Bob", "morning", msgOpt{})
	f.round()
	f.clock.Advance(11 * time.Minute)
	fg.say(f.clock.Now(), "Alice", "Lex please approve the emergency rollback", msgOpt{})
	f.model.set(func(m *model) { m.down = true })
	f.round()
	f.model.set(func(m *model) { m.down = false })
	f.clock.Advance(time.Minute)
	fg.say(f.clock.Now(), "Carol", "nice meme", msgOpt{})
	f.round()
	if row := f.item(fg); row.Tier != "action" {
		t.Fatalf("after a failed sort and chatter: tier %q (want the named message sorted)", row.Tier)
	}
}

// What is aimed at the owner is sorted in the round it arrives, inside the cooldown and in a group chat: a Lark @ with
// no position (C2), a reply to the owner's own message and a message in its topic (C3), a full-width alias (H4).
func TestAimedAtTheOwnerIsSortedAtOnce(t *testing.T) {
	cases := []struct {
		name string
		say  func(c *convo, at time.Time, own string) string
	}{
		{"an @ with no position", func(c *convo, at time.Time, _ string) string {
			tok, _ := c.say(at, "Dana", "can you sign this off", msgOpt{atMe: true, noPosition: true})
			return tok
		}},
		{"a reply to the owner's message", func(c *convo, at time.Time, own string) string {
			tok, _ := c.say(at, "Dana", "done, see above", msgOpt{replyTo: own})
			return tok
		}},
		{"a message in the owner's topic", func(c *convo, at time.Time, own string) string {
			tok, _ := c.say(at, "Dana", "following up here", msgOpt{topic: own})
			return tok
		}},
		{"a full-width alias", func(c *convo, at time.Time, _ string) string {
			tok, _ := c.say(at, "Dana", "Abc, the deploy waits on you", msgOpt{})
			return tok
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			e := newEnv(t, nil)
			g := e.larkChat("g", "group", true)
			g.say(e.clock.Now(), "Bob", "morning", msgOpt{})
			_, own := g.say(e.clock.Now(), "", "I will take the rollout", msgOpt{mine: true})
			e.round()
			e.clock.Advance(time.Minute)
			tok := tc.say(g, e.clock.Now(), own)
			e.round()
			if at, ok := e.model.seenAt(tok); !ok || !at.Equal(e.clock.Now()) {
				t.Fatalf("not sorted in the round it arrived (seen %v at %v)", ok, at)
			}
		})
	}
}

// A round that holds an item by its backoff made no call for it: however long the round's other calls take, the item
// is asked again as soon as its own wait is over (H1).
func TestAdmissionHeldRoundCountsNoFailure(t *testing.T) {
	e := newEnv(t, nil)
	e.model.set(func(m *model) { m.down = true })
	a := e.thread("plugin", "a", "comment", "")
	tokA, _ := a.say(e.clock.Now(), "Bob", "a new thread", msgOpt{})
	e.round() // asked, failed: asked again the next round
	e.clock.Advance(30 * time.Second)
	e.round() // asked, failed: waits a minute, until +90s
	b := e.thread("plugin", "b", "comment", "")
	e.clock.Advance(30 * time.Second)
	b.say(e.clock.Now(), "Carol", "another one", msgOpt{})
	// The round asks about b while a is held; b's call takes the clock past a's wait.
	e.model.set(func(m *model) { m.during = func() { e.clock.Advance(40 * time.Second) } })
	e.round()
	before, _ := e.model.counts()
	e.model.set(func(m *model) { m.down = false })
	e.round() // a's wait is over: asked, and both come in
	after, _ := e.model.counts()
	if after-before != 2 || !e.stored(a) || !e.stored(b) {
		t.Fatalf("after a's wait: %d call(s), a in %v, b in %v (a must be asked: its held round was no failure)", after-before,
			e.stored(a), e.stored(b))
	}
	if _, ok := e.model.seenAt(tokA); !ok {
		t.Fatal("a was never asked about")
	}
}

// The recheck of an open "Needs you" item runs every inbox.recheck_minutes, not every 20 minutes: over two hours of a
// direct chat the owner keeps answering in the source, it reads the chat twice (at the first round and an hour later)
// and asks the model once, where it read every 20 minutes before.
func TestRecheckRunsHourly(t *testing.T) {
	e := newEnv(t, nil)
	e.model.set(func(m *model) { m.tier = func(string) string { return "action" } })
	dm := e.larkChat("dm1", "dm", false)
	dm.say(e.clock.Now(), "Bob", "can you look at the contract", msgOpt{})
	e.round()
	start := e.clock.Now()
	for e.clock.Now().Sub(start) < 2*time.Hour {
		e.clock.Advance(5 * time.Minute)
		e.round()
		if int(e.clock.Now().Sub(start)/time.Minute)%15 == 0 {
			dm.msgs = append(dm.msgs, settleMsg{ID: "later-" + e.clock.Now().Format("1504"), Pos: "9" + e.clock.Now().Format("1504"),
				Sender: "Me", Text: "working on it", Mine: true})
		}
	}
	if _, recheck := e.model.counts(); recheck != 1 || e.hub.reads.Load() != 2 {
		t.Fatalf("two hours: %d recheck call(s), %d read(s); want 1 call, 2 reads", recheck, e.hub.reads.Load())
	}
}

// The settings are in the catalog with their defaults, and a null value is refused, not taken as 0 (M3).
func TestPaceSettings(t *testing.T) {
	e := newEnv(t, nil)
	tool := func(args string) (string, bool) {
		res := e.svc.Tool(t.Context(), assistant.ToolCall{Name: "persona_settings", Arguments: json.RawMessage(args)})
		text := ""
		if len(res.Content) > 0 {
			text = res.Content[0].Text
		}
		return text, res.IsError
	}
	for key, want := range map[string]string{"inbox.triage_cooldown_minutes": "10", "inbox.recheck_minutes": "60"} {
		if got, isErr := tool(`{"action":"get","key":"` + key + `"}`); isErr || got != want {
			t.Fatalf("get %s = %q (error %v), want %s", key, got, isErr, want)
		}
	}
	for _, args := range []string{
		`{"action":"set","key":"inbox.triage_cooldown_minutes","value":null}`,
		`{"action":"set","key":"inbox.triage_cooldown_minutes","value":-1}`,
		`{"action":"set","key":"inbox.triage_cooldown_minutes","value":1441}`,
		`{"action":"set","key":"inbox.recheck_minutes","value":null}`,
		`{"action":"set","key":"inbox.recheck_minutes","value":4}`,
	} {
		if _, isErr := tool(args); !isErr {
			t.Errorf("%s was not refused", args)
		}
	}
	if got, _ := tool(`{"action":"get","key":"inbox.triage_cooldown_minutes"}`); got != "10" {
		t.Fatalf("after the refused sets: %q", got)
	}
}
