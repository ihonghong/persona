package triagepace

import (
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

// Triage only decides, and what a pass learns counts only once its commit runs, after the item's row is saved (N1): a
// sort or a keep whose row failed leaves the Book as it was, so a reply to the owner that came with it is still new to
// the next pass and is asked about, and an item whose answer was undone is not held to a cooldown it never started.
func TestNothingCountsBeforeItsRowIsSaved(t *testing.T) {
	clock := newClock()
	defer SetClock(clock.Now)()
	b := &Book{}
	ctx := "[12-14 09:00] Alice：plan (id=om_1)\n[12-14 09:01] 我：I will deploy at 3pm (id=om_2)\n"
	b.Sorted("lark:g", ctx, clock.Now())
	clock.Advance(11 * time.Minute)
	reply := "[12-14 09:12] Carol：please approve now, prod is blocked (id=om_9, 回复 om_2)"
	ctx += reply + "\n"
	move := NewMove(kindGroup, "please approve now, prod is blocked", ctx, "12", "11").Lark(larkGroup())
	if step := b.Triage("lark:g", move, owner, DefaultCooldown, clock.Now()); !step.Asks() || step.Why() != "reply" {
		t.Fatalf("the reply: %+v", step)
	}
	_ = b.Sort("lark:g", Saw(ctx, nil)) // the model answered, but the row failed: the commit never runs
	clock.Advance(time.Minute)
	if step := b.Triage("lark:g", move, owner, DefaultCooldown, clock.Now()); !step.Asks() || step.Why() != "reply" {
		t.Fatalf("after a sort whose row failed: %+v (want the reply asked again)", step)
	}
	// A keep whose row failed covers nothing either: chatter kept, then not saved, leaves the reply new.
	chatter := ctx + "[12-14 09:14] Bob：lunch? (id=om_10)\n"
	_ = b.Keep("lark:g", NewMove(kindGroup, "lunch?", chatter, "13", "11").Lark(larkGroup()))
	if step := b.Triage("lark:g", NewMove(kindGroup, "lunch?", chatter, "13", "11").Lark(larkGroup()), owner, DefaultCooldown,
		clock.Now()); !step.Asks() || step.Why() != "reply" {
		t.Fatalf("after a keep whose row failed: %+v", step)
	}
	// Not a group: a sort that was undone starts no cooldown, so the next pass asks (due), not 10 minutes later.
	b.Sorted("github:pr", "Bob: hi\n", clock.Now().Add(-11*time.Minute))
	_ = b.Sort("github:pr", Saw("Bob: hi\nBob: any news?\n", nil))
	if step := b.Triage("github:pr", NewMove("comment", "any news?", "Bob: hi\nBob: any news?\n", "2", "1"), owner, DefaultCooldown,
		clock.Now()); !step.Asks() || step.Why() != "due" {
		t.Fatalf("not a group, after an undone sort: %+v", step)
	}
	// Triage itself records nothing, even when it keeps: the Book is as it was until the keep's commit runs.
	k := &Book{}
	k.Sorted("lark:k", "[12-14 09:00] Bob：hi (id=om_1)\n", clock.Now())
	was, _ := k.sorts.get("lark:k")
	kept := NewMove(kindGroup, "lunch?", "[12-14 09:00] Bob：hi (id=om_1)\n[12-14 09:01] Bob：lunch? (id=om_2)\n", "2", "1").Lark(larkGroup())
	if step := k.Triage("lark:k", kept, owner, DefaultCooldown, clock.Now()); !step.Keeps() {
		t.Fatalf("chatter: %+v", step)
	}
	if is, _ := k.sorts.get("lark:k"); !slices.Equal(is.lines, was.lines) || !is.at.Equal(was.at) {
		t.Fatal("Triage recorded its keep before the row was saved")
	}
	// Committed, both count: the cooldown runs from the commit and the lines are seen.
	b.Sort("github:pr", Saw("Bob: hi\nBob: any news?\n", nil))()
	if step := b.Triage("github:pr", NewMove("comment", "thanks", "Bob: hi\nBob: any news?\nBob: thanks\n", "3", "2"), owner,
		DefaultCooldown, clock.Now()); !step.Waits() {
		t.Fatalf("after a committed sort: %+v", step)
	}
}

// Keeping by rule is for a group's own talk: an item in "Needs you" (its downgrade is the model's) or one under the
// owner's own triage rules waits the cooldown and is then asked, never kept (N3). A Lark item that is not a group chat
// is never kept, whatever its kind (N9).
func TestKeepLeavesTheOwnersRulesAndNeedsYouToTheModel(t *testing.T) {
	clock := newClock()
	for _, tc := range []struct {
		name string
		move Move
	}{
		{"in Needs you", NewMove(kindGroup, "done, nothing for you", "x\n", "12", "11").Lark(larkGroup()).Graded(tierAction, false)},
		{"under the owner's rules", NewMove(kindGroup, "P0 chargeback spotted", "x\n", "12", "11").Lark(larkGroup()).Graded(tierFYI, true)},
		{"a connector group under the owner's rules", NewMove(kindGroup, "lunch?", "x\n", "12", "11").Rule(tierFYI, false).Graded(tierFYI, true)},
		{"a Lark mention outside a group", NewMove(kindMention, "follow-up", "x\n", "12", "11").Lark(&assistantwire.InboxLark{AtMe: true, MentionPosition: "10"})},
	} {
		b := &Book{}
		b.sorted("item", Saw("x\n", tc.move.lark), clock.Now()) // the model was shown what the item had then
		if step := b.Triage("item", tc.move, owner, DefaultCooldown, clock.Now().Add(time.Minute)); !step.Waits() {
			t.Errorf("%s, inside the cooldown: %+v (want it to wait, not be kept)", tc.name, step)
		}
		if step := b.Triage("item", tc.move, owner, DefaultCooldown, clock.Now().Add(11*time.Minute)); !step.Asks() || step.Why() != "due" {
			t.Errorf("%s, after the cooldown: %+v", tc.name, step)
		}
	}
	plain := NewMove(kindGroup, "lunch?", "x\n", "12", "11").Lark(larkGroup()).Graded(tierFYI, false)
	if step := (&Book{}).Triage("item", plain, owner, DefaultCooldown, clock.Now()); !step.Keeps() {
		t.Fatalf("a group's own talk under no rules of the owner's: %+v", step)
	}
}

// A Lark @ whose position is not a number counts as seen once a committed sort or keep covered it (N8): the chatter
// after it is kept, not asked about again and again.
func TestAnUnreadableMentionIsSeenOnceCovered(t *testing.T) {
	clock := newClock()
	b := &Book{}
	lark := &assistantwire.InboxLark{IsGroup: true, AtMe: true, MentionPosition: "om_1"}
	ctx := "[12-14 09:00] Alice：@owner check (id=om_1)\n[12-14 09:00] Bob：+1 (id=om_2)\n"
	b.Sort("lark:nd", Saw(ctx, lark))() // the model sorted the @ and the line after it: sorted is om_2, not the @'s position
	for i, sorted := range []string{"om_2", "om_3", "om_4"} {
		next := "om_" + strconv.Itoa(i+3)
		ctx += "[12-14 09:0" + strconv.Itoa(i+1) + "] Bob：chatter (id=" + next + ")\n"
		move := NewMove(kindMention, "chatter", ctx, next, sorted).Lark(lark)
		step := b.Triage("lark:nd", move, owner, DefaultCooldown, clock.Now())
		if !step.Keeps() {
			t.Fatalf("chatter %d after the covered @: %+v", i+1, step)
		}
		b.Keep("lark:nd", move)()
	}
	// A new @ at another position is new.
	lark.MentionPosition = "om_9"
	if step := b.Triage("lark:nd", NewMove(kindMention, "hey", ctx+"x\n", "om_9", "om_5").Lark(lark), owner, DefaultCooldown,
		clock.Now()); !step.Asks() || step.Why() != "mention" {
		t.Fatalf("a new @: %+v", step)
	}
}

// What is new since the last sort is read in order (N10): a line that scrolled off the top of a window and is said
// again at its bottom is new, as is a repeated last line and an edit; what stayed is not.
func TestSinceReadsInOrder(t *testing.T) {
	var window []string
	window = append(window, "Alice: Lex please check")
	for i := 1; i < 20; i++ {
		window = append(window, "Bob: msg "+strconv.Itoa(i))
	}
	slid := append(append([]string{}, window[2:]...), "Alice: Lex please check", "Carol: ok")
	for _, tc := range []struct {
		name, old, cur, want string
	}{
		{"a window that slid", joinLines(window), joinLines(slid), "Alice: Lex please check\nCarol: ok"},
		{"a repeated last line", "A\nok\n", "A\nok\nLex?\nok\n", "Lex?\nok"},
		{"an edit", "A\nB\nC\n", "A\nB2\nC\n", "B2"},
		{"nothing new", "A\nB\n", "A\nB\n", ""},
	} {
		if got := since(tc.cur, hashLines(tc.old)); got != tc.want {
			t.Errorf("%s: since = %q, want %q", tc.name, got, tc.want)
		}
	}
}

// The Book drops the id put least recently: an item that keeps moving stays while one-off ids pass the bound (N11).
func TestBookKeepsWhatKeepsMoving(t *testing.T) {
	clock, b := newClock(), &Book{}
	b.Sorted("busy-group", "x\n", clock.Now())
	for i := range maxTracked - 1 { // the Book is full
		b.Sorted("one-off:"+strconv.Itoa(i), "x\n", clock.Now())
	}
	b.Sorted("busy-group", "x\n", clock.Now()) // it moved again
	b.Sorted("one-off:new", "x\n", clock.Now())
	if _, ok := b.sorts.get("busy-group"); !ok {
		t.Fatal("the item that kept moving was dropped")
	}
	if _, ok := b.sorts.get("one-off:0"); ok {
		t.Fatal("the id put least recently was kept")
	}
	b.Forget("busy-group")
	if _, ok := b.sorts.get("busy-group"); ok {
		t.Fatal("Forget kept it")
	}
}

// A policy of the owner's outranks the pacing (R3-1): an item it puts in "Needs you" is sorted at once, in a group or
// outside one, inside the cooldown; one under a policy that would grade it otherwise (Graded's rules) is never kept by
// rule, but waits the cooldown and is then sorted.
func TestAPolicyOfTheOwnersOutranksThePacing(t *testing.T) {
	clock := newClock()
	for _, tc := range []struct {
		name string
		move Move
	}{
		{"a Lark group", NewMove(kindGroup, "Q4 numbers by noon", "x\n", "12", "11").Lark(larkGroup())},
		{"a connector's group", NewMove(kindGroup, "Q4 numbers by noon", "x\n", "12", "11").Rule(tierFYI, false)},
		{"a connector's thread", NewMove("comment", "Q4 numbers by noon", "x\n", "12", "11").Rule(tierFYI, false)},
	} {
		b := &Book{}
		b.Sorted("item", "x\n", clock.Now())
		inside := clock.Now().Add(time.Minute)
		if step := b.Triage("item", tc.move.Graded(tierFYI, true).Policy(true), owner, DefaultCooldown, inside); !step.Asks() ||
			step.Why() != "policy" {
			t.Errorf("%s, a sender the owner put in Needs you: %+v", tc.name, step)
		}
		if step := b.Triage("item", tc.move.Graded(tierFYI, true), owner, DefaultCooldown, inside); !step.Waits() {
			t.Errorf("%s, a policy that grades it otherwise: %+v (want it to wait, not be kept)", tc.name, step)
		}
	}
}

// An @ of the owner counts as seen only when the model was shown it (R3-2): what an ask showed is taken when its
// prompt is built (Saw), so an @ edited in while the model answered is new to the next pass, even at the position the
// answer sorted; an @ the Book holds nothing about (the hub restarted) is asked about once, then seen.
func TestAnAtTheModelWasNotShownIsNew(t *testing.T) {
	clock := newClock()
	for _, pos := range []string{"11", "om_11"} {
		b, lark := &Book{}, &assistantwire.InboxLark{IsGroup: true}
		ctx := "[12-14 09:11] Bob：Lex, maintenance tonight (id=om_11)\n"
		seen := Saw(ctx, lark) // the prompt is built
		lark.AtMe, lark.MentionPosition = true, pos
		b.Sort("lark:g", seen)() // the answer, saved
		ctx += "[12-14 09:12] Carol：sounds good (id=om_12)\n"
		move := NewMove(kindGroup, "sounds good", ctx, "12", pos).Lark(lark)
		if step := b.Triage("lark:g", move, owner, DefaultCooldown, clock.Now()); !step.Asks() || step.Why() != "mention" {
			t.Errorf("at %s, an @ edited in while the model answered: %+v", pos, step)
		}
		restarted := &Book{}
		if step := restarted.Triage("lark:g", move, owner, DefaultCooldown, clock.Now()); !step.Asks() || step.Why() != "mention" {
			t.Errorf("at %s, after a restart: %+v", pos, step)
		}
		restarted.Sort("lark:g", Saw(ctx, lark))()
		ctx += "[12-14 09:13] Bob：+1 (id=om_13)\n"
		if step := restarted.Triage("lark:g", NewMove(kindGroup, "+1", ctx, "13", "12").Lark(lark), owner, DefaultCooldown,
			clock.Now()); !step.Keeps() {
			t.Errorf("at %s, chatter after the @ was asked about: %+v", pos, step)
		}
	}
}
