package triagepace

import (
	"sync/atomic"
	"time"

	"github.com/nwverse/persona/server/internal/ai"
	"github.com/nwverse/persona/server/internal/assistant/inboxcontext"
)

// The backoffs of failed asks. Admission: a new item the hub holds back because the model failed on it and it has no
// rule tier to stand in is asked again in the next collection round once (a blip passes unnoticed), then AdmitLeast
// later, doubling up to AdmitMost, instead of every round. Routing: an external routing event that failed is tried
// again RouteLeast later, doubling up to RouteMost, each stage of its route on its own run.
const (
	AdmitLeast = time.Minute
	AdmitMost  = 30 * time.Minute
	RouteLeast = time.Minute
	RouteMost  = 30 * time.Minute
)

// The rule-tiered items (a rule tier stands in while the model failed on them, RuleOf) are asked again on the first
// pass after the model answers anything, else RuledLeast after the last failure, the wait doubling with each pass
// whose retries got no answer, up to RuledMost: a model that keeps failing (a removed model answers 404 to every call)
// costs at most PerPass calls that often, besides the new items each round asks about once. PerPass is also how many
// stale items (sorted under older criteria) one triage pass sorts again.
const (
	RuledLeast = 10 * time.Minute
	RuledMost  = 2 * time.Hour
	PerPass    = 8
)

// Backoff is the wait after fails failures in a row (one or more): least after the first, doubling with each, at most
// most. jitter in [0, 1) spreads it over a tenth either way (0.5 is none); at the cap it spreads it over the tenth
// below most, so the retries of failures that came together do not all land on the cap together.
func Backoff(fails int, least, most time.Duration, jitter float64) time.Duration {
	wait := least
	for n := 1; n < fails && wait < most; n++ {
		wait *= 2
	}
	if wait >= most {
		return most - time.Duration(jitter*0.1*float64(most))
	}
	return min(wait+time.Duration((jitter-0.5)*0.2*float64(wait)), most)
}

// unpaced turns the admission and routing backoffs off (Unpace).
var unpaced atomic.Bool

// Unpace turns the backoffs of held-back new items and of external routing events off until restore is called: every
// held item is asked again every round and a failed routing event is tried again RouteLeast later, as the Inbox did
// before them, so a replay can measure the two side by side. For tests, like SetClock.
func Unpace() (restore func()) {
	prev := unpaced.Swap(true)
	return func() { unpaced.Store(prev) }
}

// AdmitHeld says whether held-back new item id still waits out the backoff of its failed asks at now, with the last
// failure's state and words, which the hub keeps showing for it (GET /api/v1/inbox triage) meanwhile.
func (b *Book) AdmitHeld(id string, now time.Time) (state, why string, held bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	h, ok := b.held.get(id)
	if !ok || !now.Before(h.until) || unpaced.Load() {
		return "", "", false
	}
	return h.state, h.why, true
}

// Held records that new item id is held back after the model was asked about it at now (asked; one held by its
// backoff, or with no model or a held connection, made no call and changes nothing) and failed or was too slow
// (inboxcontext.TriageFailed, TriageTimeout): it is asked again the next round the first time in a row, then waits
// AdmitLeast, doubling up to AdmitMost. Only an item that is held back counts: one a rule tier let in is not.
func (b *Book) Held(id, state, why string, asked bool, now time.Time) {
	if !asked || state != inboxcontext.TriageFailed && state != inboxcontext.TriageTimeout {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	h, _ := b.held.get(id)
	h = fail(h, now, AdmitMost, "", state, why)
	h.until = now // the first failure in a row: the next round asks again
	if h.fails > 1 {
		h.until = now.Add(Backoff(h.fails-1, AdmitLeast, AdmitMost, b.draw()))
	}
	b.held.put(id, h)
}

// Admitted is the commit of new item id's admission, run once its row is saved: its backoff ends, and when sorted (the
// model answered about seen, what it was shown: Saw) that is its first sort (Sort). Admitted by a rule tier or
// unsorted, it records no sort.
func (b *Book) Admitted(id string, seen Seen, sorted bool) (commit func()) {
	sort := b.Sort(id, seen)
	return func() {
		b.mu.Lock()
		b.held.del(id)
		b.mu.Unlock()
		if sorted {
			sort()
		}
	}
}

// Route records how stage (selection, watch, triage, plan, deliver, or a later step's own name) of external routing
// event key went at now and passes err on, with when to try the event again after a failure. A success ends a run of
// failures of that stage, so its next failure waits RouteLeast again (each delivery a plan makes is a success of its
// own). A failure waits RouteLeast after the first in a row of its stage, doubling up to RouteMost; one in another
// stage than the last starts a run of its own, and a call the model never got (no model set up, a held connection)
// waits RouteLeast without counting.
func (b *Book) Route(key, stage string, err error, now time.Time) (retry time.Time, _ error) {
	if err == nil {
		b.mu.Lock()
		defer b.mu.Unlock()
		if h, ok := b.routed.get(key); ok && h.stage == stage {
			b.routed.del(key)
		}
		return time.Time{}, nil
	}
	return b.RouteRetry(key, stage, err, now), err
}

// RouteRetry is Route for a failure: when external routing event key is tried again after err at now in stage.
func (b *Book) RouteRetry(key, stage string, err error, now time.Time) time.Time {
	b.mu.Lock()
	defer b.mu.Unlock()
	if ai.IsNotConfigured(err) || ai.IsPaused(err) || unpaced.Load() {
		return now.Add(RouteLeast)
	}
	h, _ := b.routed.get(key)
	h = fail(h, now, RouteMost, stage, "", "")
	h.until = now.Add(Backoff(h.fails, RouteLeast, RouteMost, b.draw()))
	b.routed.put(key, h)
	return h.until
}

// readTo is how far the grouping model and the rules related a group conversation: the newest position the model
// related (model) and the rules did (rules), and gap, the newest position the rules related at or before one the model
// related ("" none). blind: the rules related a batch whose position is not known since the model's last batch.
type readTo struct {
	model, rules, gap string
	blind             bool
}

// Related records that a batch of group conversation thread of connector, through position last, was related by the
// grouping model (byModel: its events were all written) or else by rules (the connector's fallback, structural grouping,
// or the model's plan whose events could not all be written). The positions only move forward, whatever order the
// batches come in: a batch the rules related at or before one the model did leaves everything up to it unread by the
// model, and one with no position everything up to the model's next batch.
func (b *Book) Related(connector, thread, last string, byModel bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	key := connector + "\x00" + thread
	r, _ := b.groups.get(key)
	switch {
	case !byModel && last == "":
		r.blind = true
	case !byModel:
		r.rules = newest(r.rules, last)
		if r.model != "" && !inboxcontext.PositionAfter(last, r.model) {
			r.gap = newest(r.gap, last) // late: the model's batches after it did not read it
		}
	case last != "":
		r.gap = newest(r.gap, r.rules) // the rules' batches came before this one
		if r.blind {
			r.gap, r.blind = newest(r.gap, last), false
		}
		r.model = newest(r.model, last)
	}
	b.groups.put(key, r)
}

// newest is the later of positions a and b ("" none).
func newest(a, b string) string {
	if a == "" || b != "" && inboxcontext.PositionAfter(b, a) {
		return b
	}
	return a
}

// ModelRead is whether the grouping model read the message at a position of group conversation thread of connector:
// it is at or before the model's last batch and after any batch the rules related before that. A message newer than
// the model's last batch, in a batch the rules related, or at an unreadable position was not read by it.
func (b *Book) ModelRead(connector, thread string) func(pos string) bool {
	b.mu.Lock()
	r, _ := b.groups.get(connector + "\x00" + thread)
	b.mu.Unlock()
	return func(pos string) bool {
		return decimal(pos) && decimal(r.model) && !inboxcontext.PositionAfter(pos, r.model) &&
			(r.gap == "" || decimal(r.gap) && inboxcontext.PositionAfter(pos, r.gap))
	}
}

// fail is h after one more failure at now in stage, whose wait the caller sets. A run whose last wait ended more than
// most ago, or whose failures were in another stage, is over: this failure is the first of a new one.
func fail(h hold, now time.Time, most time.Duration, stage, state, why string) hold {
	if h.stage != stage || !h.until.IsZero() && now.Sub(h.until) > most {
		h = hold{}
	}
	h.fails++
	h.stage, h.state, h.why = stage, state, why
	return h
}

// RuledAnswered says the model answered: the rule-tiered items' turn is the next pass.
func (b *Book) RuledAnswered() {
	b.mu.Lock()
	b.ruled = hold{}
	b.mu.Unlock()
}

// DeferRuled puts the rule-tiered items' next retry at least RuledLeast after a failure at now.
func (b *Book) DeferRuled(now time.Time) {
	b.mu.Lock()
	if at := now.Add(RuledLeast); at.After(b.ruled.until) {
		b.ruled.until = at
	}
	b.mu.Unlock()
}

// RuledDue is the rule-tiered items one pass asks the model about again: none before their backoff is over, else the
// newest PerPass by updatedAt; the next ones wait twice as long as these did, unless the model answers meanwhile.
func RuledDue[T any](b *Book, ruled []T, now time.Time, updatedAt func(T) time.Time) []T {
	b.mu.Lock()
	defer b.mu.Unlock()
	var batch []T
	batch, b.ruled.fails, b.ruled.until = inboxcontext.RuledDueBatch(ruled, now, b.ruled.until, b.ruled.fails, RuledLeast,
		RuledMost, PerPass, updatedAt)
	return batch
}

// RuledWait is how long the rule-tiered items still wait at now (zero or less: the next pass retries them), and how
// many passes in a row their retries got no answer.
func (b *Book) RuledWait(now time.Time) (time.Duration, int) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.ruled.until.Sub(now), b.ruled.fails
}

// EndRuledWait lets the next pass retry the rule-tiered items now; the count of failed passes stays.
func (b *Book) EndRuledWait() {
	b.mu.Lock()
	b.ruled.until = time.Time{}
	b.mu.Unlock()
}
