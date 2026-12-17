package triagepace

import (
	"errors"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/ai"
	"github.com/nwverse/persona/server/internal/assistant/inboxcontext"
)

// The wait doubles from least to most and stays there; jitter spreads it by at most a tenth and never past most.
func TestBackoffGrowsAndCaps(t *testing.T) {
	var got []time.Duration
	for fails := 1; fails <= 9; fails++ {
		got = append(got, Backoff(fails, time.Minute, 30*time.Minute, 0))
	}
	want := []time.Duration{54 * time.Second, 108 * time.Second, 216 * time.Second, 432 * time.Second, 864 * time.Second,
		30 * time.Minute, 30 * time.Minute, 30 * time.Minute, 30 * time.Minute}
	if !slices.Equal(got, want) {
		t.Fatalf("backoff at jitter 0: %v, want %v", got, want)
	}
	if Backoff(0, time.Minute, time.Hour, 0.5) != time.Minute || Backoff(1000, time.Minute, time.Hour, 0) != time.Hour {
		t.Fatalf("edges: %v, %v", Backoff(0, time.Minute, time.Hour, 0.5), Backoff(1000, time.Minute, time.Hour, 0))
	}
	for _, j := range []float64{0, 0.25, 0.5, 0.75, 0.999} {
		for fails := 1; fails <= 8; fails++ {
			w := Backoff(fails, time.Minute, 30*time.Minute, j)
			base := time.Minute << min(fails-1, 5)
			if base >= 30*time.Minute {
				base = 30 * time.Minute
			}
			if w > 30*time.Minute || w < base*9/10 || w > base*11/10 {
				t.Fatalf("jitter %v, %d failure(s): %v around %v", j, fails, w, base)
			}
		}
	}
}

// At the cap the jitter spreads the retries over the tenth below it instead of piling half of them on the cap (M2).
func TestBackoffSpreadsAtTheCap(t *testing.T) {
	atCap, buckets := 0, map[time.Duration]int{}
	const samples = 1000
	for i := range samples {
		w := Backoff(6, RouteLeast, RouteMost, float64(i)/samples)
		if w == RouteMost {
			atCap++
		}
		if w < RouteMost*9/10 || w > RouteMost {
			t.Fatalf("capped wait %v outside (27m, 30m]", w)
		}
		buckets[w/time.Minute]++
	}
	if atCap > samples/100 || len(buckets) < 3 {
		t.Fatalf("%d of %d capped waits land exactly on the cap; buckets %v", atCap, samples, buckets)
	}
}

// A held-back new item the model failed on is not asked every round: asked again the next round once, it then waits
// 1, 2, 4… minutes up to the cap, and keeps showing its last failure meanwhile. An answer ends the backoff (H2).
func TestAdmissionBackoff(t *testing.T) {
	clock, model := newClock(), &fakeModel{down: true}
	b := &Book{jitter: func() float64 { return 0.5 }}
	round := func() {
		state, why, held := b.AdmitHeld("plugin:1", clock.Now())
		asked := !held
		if asked {
			if _, ok := model.ask(tierFYI); ok {
				state, why = "", ""
			} else {
				state, why = inboxcontext.TriageFailed, "the model failed"
			}
		}
		if state == "" && asked {
			b.Admitted("plugin:1", Saw("Bob: hi\n", nil), true)() // let in, its row saved
		} else {
			b.Held("plugin:1", state, why, asked, clock.Now())
		}
	}
	defer SetClock(clock.Now)()
	// One collection round a minute for 63 minutes of outage: asked at 0, 1, 2, 4, 8, 16, 32 and 62 minutes.
	for range 63 {
		round()
		clock.Advance(time.Minute)
	}
	if model.calls != 8 {
		t.Fatalf("%d asks in 63 rounds of outage, want 8", model.calls)
	}
	state, why, held := b.AdmitHeld("plugin:1", clock.Now())
	if !held || state != inboxcontext.TriageFailed || why != "the model failed" {
		t.Fatalf("held %v with %q %q", held, state, why)
	}
	// The model is back: asked as soon as the wait is over, admitted, and the backoff is gone with it.
	model.down = false
	clock.Advance(AdmitMost)
	round()
	if _, _, held := b.AdmitHeld("plugin:1", clock.Now()); held || model.calls != 9 {
		t.Fatalf("after an answer: held %v, %d calls", held, model.calls)
	}
	if _, ok := b.held.get("plugin:1"); ok {
		t.Fatal("the backoff outlived the answer")
	}
	if last, ok := b.sorts.get("plugin:1"); !ok || !last.at.Equal(clock.Now()) {
		t.Fatalf("the answer is not the item's first sort: %+v", last)
	}
}

// A round that held an item made no call: whatever it reports for it counts nothing, however long the round's other
// calls took (H1). Only a failed or slow call counts.
func TestAdmissionCountsOnlyCalls(t *testing.T) {
	clock := newClock()
	b := &Book{jitter: func() float64 { return 0.5 }}
	b.Held("plugin:1", inboxcontext.TriageFailed, "500", true, clock.Now())
	b.Held("plugin:1", inboxcontext.TriageFailed, "500", true, clock.Now()) // fails 2: until +1m
	t1 := clock.Now().Add(59 * time.Second)
	state, why, held := b.AdmitHeld("plugin:1", t1)
	if !held {
		t.Fatal("not held")
	}
	b.Held("plugin:1", state, why, false, clock.Now().Add(61*time.Second)) // the round ends after the hold did
	b.Held("plugin:2", inboxcontext.TriagePaused, "busy", true, clock.Now())
	b.Held("plugin:2", inboxcontext.TriageUnconfigured, "no model", true, clock.Now())
	h, _ := b.held.get("plugin:1")
	if h.fails != 2 || h.until != clock.Now().Add(time.Minute) {
		t.Fatalf("a held round counted as a failure: %+v", h)
	}
	if _, ok := b.held.get("plugin:2"); ok {
		t.Fatal("a held connection or no model backs off")
	}
}

// A failing external routing event is retried 1, 2, 4… minutes later up to the cap; a failure in another stage, or in
// the same stage after it went through (Route with no error), starts from the least wait again (H2); a call the model never got
// (no model, a held connection) waits the least without counting.
func TestRouteBackoff(t *testing.T) {
	clock := newClock()
	b := &Book{jitter: func() float64 { return 0.5 }}
	fail := errors.New("upstream 503")
	var waits []time.Duration
	for range 8 {
		at := b.RouteRetry("event:1", "triage", fail, clock.Now())
		waits = append(waits, at.Sub(clock.Now()))
		clock.now = at
	}
	want := []time.Duration{time.Minute, 2 * time.Minute, 4 * time.Minute, 8 * time.Minute, 16 * time.Minute,
		RouteMost * 95 / 100, RouteMost * 95 / 100, RouteMost * 95 / 100}
	if !slices.Equal(waits, want) {
		t.Fatalf("waits %v, want %v", waits, want)
	}
	if at := b.RouteRetry("event:1", "watch", fail, clock.Now()); at.Sub(clock.Now()) != RouteLeast {
		t.Fatalf("a failure in the next stage waits %v", at.Sub(clock.Now()))
	}
	b.RouteRetry("event:1", "triage", fail, clock.Now())
	b.RouteRetry("event:1", "triage", fail, clock.Now())
	_, _ = b.Route("event:1", "triage", nil, clock.Now()) // it went through
	if at := b.RouteRetry("event:1", "triage", fail, clock.Now()); at.Sub(clock.Now()) != RouteLeast {
		t.Fatalf("a triage failure after triage went through waits %v", at.Sub(clock.Now()))
	}
	_, unconfigured := ai.New(ai.Config{}).Complete(t.Context(), "", "", 1)
	if !ai.IsNotConfigured(unconfigured) {
		t.Fatalf("not a not-configured error: %v", unconfigured)
	}
	for _, err := range []error{&ai.PausedError{}, unconfigured} {
		for range 3 {
			if at := b.RouteRetry("event:2", "triage", err, clock.Now()); at.Sub(clock.Now()) != RouteLeast {
				t.Fatalf("%v: no call waits %v", err, at.Sub(clock.Now()))
			}
		}
	}
	clock.Advance(RouteMost + time.Hour)
	if at := b.RouteRetry("event:1", "triage", fail, clock.Now()); at.Sub(clock.Now()) != RouteLeast {
		t.Fatalf("a new run waits %v", at.Sub(clock.Now()))
	}
}

// The rule-tiered retries (moved here from the Inbox unchanged): none before the backoff is over, the wait doubling
// with each pass that got no answer, reset by any answer.
func TestRuledBackoff(t *testing.T) {
	clock, b := newClock(), &Book{}
	ruled := []string{"a", "b"}
	at := func(string) time.Time { return clock.Now() }
	if got := RuledDue(b, ruled, clock.Now(), at); len(got) != 2 {
		t.Fatalf("first pass: %v", got)
	}
	b.DeferRuled(clock.Now())
	if got := RuledDue(b, ruled, clock.Now().Add(time.Minute), at); len(got) != 0 {
		t.Fatalf("during the backoff: %v", got)
	}
	if wait, fails := b.RuledWait(clock.Now()); wait != RuledLeast || fails != 1 {
		t.Fatalf("wait %v, fails %d", wait, fails)
	}
	b.EndRuledWait()
	clock.Advance(time.Minute)
	if got := RuledDue(b, ruled, clock.Now(), at); len(got) != 2 {
		t.Fatalf("after the wait: %v", got)
	}
	if wait, fails := b.RuledWait(clock.Now()); wait != 2*RuledLeast || fails != 2 {
		t.Fatalf("second wait %v, fails %d", wait, fails)
	}
	b.RuledAnswered()
	if wait, fails := b.RuledWait(clock.Now()); wait > 0 || fails != 0 {
		t.Fatalf("after an answer: wait %v, fails %d", wait, fails)
	}
}

// The Book's maps stay within maxTracked whatever comes in, dropping the earliest first, and a put stays cheap past
// the bound (M1): no pass over the whole map under the lock.
func TestBookMapsAreBounded(t *testing.T) {
	clock, b := newClock(), &Book{jitter: func() float64 { return 0.5 }}
	const burst = 3 * maxTracked
	for i := range burst {
		id := "item:" + strconv.Itoa(i)
		b.Sorted(id, "Bob: hi\n", clock.Now())
		b.RouteRetry(id, "triage", errors.New("x"), clock.Now())
		b.Held(id, inboxcontext.TriageFailed, "x", true, clock.Now())
	}
	if b.sorts.len() != maxTracked || b.routed.len() != maxTracked || b.held.len() != maxTracked {
		t.Fatalf("sizes %d %d %d, want %d", b.sorts.len(), b.routed.len(), b.held.len(), maxTracked)
	}
	if _, ok := b.sorts.get("item:0"); ok {
		t.Fatal("the earliest id was kept")
	}
	if _, ok := b.sorts.get("item:" + strconv.Itoa(burst-1)); !ok {
		t.Fatal("the newest id was dropped")
	}
	if len(b.sorts.order) > 2*maxTracked+1 {
		t.Fatalf("the order grew to %d", len(b.sorts.order))
	}
	// Deleting and adding the same ids again never lets the order grow without bound.
	for range 5 {
		for i := range maxTracked {
			id := "again:" + strconv.Itoa(i)
			b.RouteRetry(id, "watch", errors.New("x"), clock.Now())
			_, _ = b.Route(id, "watch", nil, clock.Now()) // it went through
		}
	}
	if len(b.routed.order) > 2*maxTracked+1 || b.routed.len() > maxTracked {
		t.Fatalf("after churn: order %d, size %d", len(b.routed.order), b.routed.len())
	}
}

// Each delivery an external plan makes is a success of its own (N4): after five failed owner deliveries, the owner
// delivery that goes through ends the run, so the first failure of the FYI delivery after it waits the least, not the
// cap. A success of one stage leaves another stage's run as it is, so a step that fails after each triage still backs
// off.
func TestRouteSuccessEndsItsStagesRun(t *testing.T) {
	clock, b := newClock(), &Book{jitter: func() float64 { return 0.5 }}
	fail := errors.New("delivery failed")
	for range 5 {
		if _, err := b.Route("event:1", "deliver", fail, clock.Now()); err != fail {
			t.Fatalf("the error was not passed on: %v", err)
		}
	}
	if retry, err := b.Route("event:1", "deliver", nil, clock.Now()); err != nil || !retry.IsZero() {
		t.Fatalf("a success: %v %v", retry, err)
	}
	if retry, _ := b.Route("event:1", "deliver", fail, clock.Now()); retry.Sub(clock.Now()) != RouteLeast {
		t.Fatalf("the first failure after a delivery went through waits %v, want %v", retry.Sub(clock.Now()), RouteLeast)
	}
	var waits []time.Duration
	for range 4 {
		_, _ = b.Route("event:2", "selection", nil, clock.Now())
		_, _ = b.Route("event:2", "triage", nil, clock.Now())
		retry, _ := b.Route("event:2", "plan", fail, clock.Now())
		waits = append(waits, retry.Sub(clock.Now()))
	}
	if !slices.Equal(waits, []time.Duration{time.Minute, 2 * time.Minute, 4 * time.Minute, 8 * time.Minute}) {
		t.Fatalf("a plan that fails after each triage waits %v", waits)
	}
}

// Only an item that is held back counts its failures (N5): one a rule tier let in records none, and its admission's
// commit ends any backoff it had.
func TestOnlyAHeldItemBacksOff(t *testing.T) {
	clock, b := newClock(), &Book{jitter: func() float64 { return 0.5 }}
	b.Held("plugin:1", inboxcontext.TriageFailed, "500", true, clock.Now())
	b.Held("plugin:1", inboxcontext.TriageFailed, "500", true, clock.Now())
	b.Admitted("plugin:1", Saw("", nil), false)() // a rule tier let it in, its row saved
	if _, _, held := b.AdmitHeld("plugin:1", clock.Now()); held {
		t.Fatal("an item let in by its rule tier is still held")
	}
	b.Held("plugin:1", inboxcontext.TriageFailed, "500", true, clock.Now()) // handed in again later, it fails once
	if _, _, held := b.AdmitHeld("plugin:1", clock.Now().Add(10*time.Second)); held {
		t.Fatal("its first failure after it was let in waits: the earlier ones still count")
	}
	_ = b.Admitted("plugin:2", Saw("Bob: hi\n", nil), true) // answered, but the row failed: nothing counts
	if _, ok := b.sorts.get("plugin:2"); ok {
		t.Fatal("an admission whose row failed counts as a sort")
	}
}

// How far the grouping model read is kept per conversation (N6): a batch the rules related in one group leaves
// another's as it was, a newer message than the model's last batch is not read by it, nor is one a later rules batch
// reached, nor one at an unreadable position.
func TestModelReadIsPerConversation(t *testing.T) {
	b := &Book{}
	b.Related("lark", "chat:A", "100", true)
	b.Related("lark", "chat:B", "200", false) // B's batch went by rules
	a, other := b.ModelRead("lark", "chat:A"), b.ModelRead("lark", "chat:B")
	for pos, want := range map[string]bool{"99": true, "100": true, "101": false, "om_1": false} {
		if a(pos) != want {
			t.Errorf("chat A at %s: %v, want %v", pos, a(pos), want)
		}
	}
	if other("150") {
		t.Error("a conversation only the rules related reads as the model's")
	}
	b.Related("lark", "chat:A", "120", false) // the model is off: the next batch goes by rules
	if a := b.ModelRead("lark", "chat:A"); a("110") || !a("99") {
		t.Error("a batch the rules related after the model's reads as the model's, or the model's earlier one no more")
	}
	b.Related("lark", "chat:A", "150", true) // the model is back
	if a := b.ModelRead("lark", "chat:A"); a("110") || !a("130") {
		t.Error("the rules' batch before the model's last one reads as the model's")
	}
}

// Unpace turns the admission and routing backoffs off, for a replay of the Inbox before them.
func TestUnpace(t *testing.T) {
	clock, b := newClock(), &Book{jitter: func() float64 { return 0.5 }}
	for range 3 {
		b.Held("plugin:1", inboxcontext.TriageFailed, "500", true, clock.Now())
		b.RouteRetry("event:1", "triage", errors.New("x"), clock.Now())
	}
	restore := Unpace()
	_, _, held := b.AdmitHeld("plugin:1", clock.Now())
	retry := b.RouteRetry("event:1", "triage", errors.New("x"), clock.Now())
	restore()
	if held || retry.Sub(clock.Now()) != RouteLeast {
		t.Fatalf("unpaced: held %v, retry in %v", held, retry.Sub(clock.Now()))
	}
	if _, _, held := b.AdmitHeld("plugin:1", clock.Now()); !held {
		t.Fatal("restore did not bring the backoff back")
	}
}
