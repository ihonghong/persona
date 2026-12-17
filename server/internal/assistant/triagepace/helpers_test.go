package triagepace

import (
	"strconv"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

// fakeClock is the tests' clock: it moves only when told, so no test sleeps or waits on a timer.
type fakeClock struct{ now time.Time }

func newClock() *fakeClock { return &fakeClock{now: time.Date(2026, 12, 14, 9, 0, 0, 0, time.UTC)} }

func (c *fakeClock) Now() time.Time          { return c.now }
func (c *fakeClock) Advance(d time.Duration) { c.now = c.now.Add(d) }

// fakeModel stands in for the triage model: it counts every call and fails while down.
type fakeModel struct {
	calls int
	down  bool
}

// ask is one call; it answers tier, or fails (ok false) while the model is down.
func (m *fakeModel) ask(tier string) (string, bool) {
	m.calls++
	if m.down {
		return "", false
	}
	return tier, true
}

// thread is one Inbox item as a triage pass sees it: its newest move, the position last sorted and its grade.
type thread struct {
	id, kind, text string
	lark           *assistantwire.InboxLark
	mailDirect     bool
	rule           string // the hub's rule tier for the item (ruleTier)
	ruleless       bool   // its connector gave no rule tier
	answer         string // what the fake model answers about it
	pos            int    // its newest move's position
	sorted         int    // the position last sorted (0: never)
	ruleOf         bool   // a failed call left a provisional rule tier
	tier           string
	context        string // the conversation's text, a line a move
}

func (t *thread) last() string { return strconv.Itoa(t.pos) }
func (t *thread) triaged() string {
	if t.sorted == 0 {
		return ""
	}
	return strconv.Itoa(t.sorted)
}
func (t *thread) unsorted() bool { return t.pos > t.sorted }

// move adds a line to t's conversation; atMe marks it as Lark's unread @ of the owner at its position.
func (t *thread) move(line string, atMe bool) {
	t.pos++
	t.text = line
	t.context += line + "\n"
	if t.lark != nil && atMe {
		t.lark.AtMe, t.lark.MentionPosition = true, t.last()
	}
}

func (t *thread) asMove() Move {
	return NewMove(t.kind, t.text, t.context, t.last(), t.triaged()).Lark(t.lark).MailDirect(t.mailDirect).
		Rule(t.rule, t.ruleless).Pending(t.ruleOf)
}

// pass is one triage pass over threads as the Inbox runs it (triageInbox, triage): a thread with an unsorted move gets
// its Step; Asks call the model and, on an answer, commit it (Sort, of what the model was shown); a failure leaves a
// provisional tier (RuleOf) and records nothing; Keeps stamp the move sorted; Waits leave it. It returns the ids asked.
func pass(b *Book, model *fakeModel, threads []*thread, owner []string, cooldown time.Duration, now time.Time) []string {
	var asked []string
	for _, t := range threads {
		if !t.unsorted() {
			continue
		}
		switch step := b.Triage(t.id, t.asMove(), owner, cooldown, now); {
		case step.Keeps():
			b.Keep(t.id, t.asMove())() // its row saved
			t.sorted = t.pos
		case step.Asks():
			seen := Saw(t.context, t.lark) // what the prompt shows
			if tier, ok := model.ask(t.answer); ok {
				b.sorted(t.id, seen, now) // its row saved
				t.tier, t.sorted, t.ruleOf = tier, t.pos, false
			} else {
				t.ruleOf = true
			}
			asked = append(asked, t.id)
		}
	}
	return asked
}
