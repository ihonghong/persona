package triagepace

import (
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

var owner = []string{"Alex Example", "Lex", "阿勒", "ＡＢＣ", "アレックス", "Jos\u00e9"}

// sortedOnce is th after its first sort by the model at clock's now.
func sortedOnce(t *testing.T, b *Book, model *fakeModel, th *thread, clock *fakeClock) {
	t.Helper()
	th.move("[12-14 09:00] Bob：hello (id=om_1)", false)
	if asked := pass(b, model, []*thread{th}, owner, DefaultCooldown, clock.Now()); !slices.Equal(asked, []string{th.id}) {
		t.Fatalf("first sort of %s: asked %v", th.id, asked)
	}
}

func larkGroup() *assistantwire.InboxLark { return &assistantwire.InboxLark{IsGroup: true} }

// An item the model sorted waits the cooldown: moves within it are not sorted, and the first pass after it sorts them
// all with one call.
func TestCooldownSuppressesResort(t *testing.T) {
	clock, model, b := newClock(), &fakeModel{}, &Book{}
	gh := &thread{id: "github:pr-1", kind: "comment", answer: tierFYI}
	sortedOnce(t, b, model, gh, clock)
	for range 4 { // a comment every two minutes: each pass finds it within the cooldown
		clock.Advance(2 * time.Minute)
		gh.move("another comment", false)
		if asked := pass(b, model, []*thread{gh}, owner, DefaultCooldown, clock.Now()); len(asked) != 0 {
			t.Fatalf("at %v: asked %v within the cooldown", clock.Now(), asked)
		}
	}
	if step := b.Triage(gh.id, gh.asMove(), owner, DefaultCooldown, clock.Now()); !step.Waits() || step.Why() != "cooldown" {
		t.Fatalf("step within the cooldown: %+v", step)
	}
	clock.Advance(2 * time.Minute) // ten minutes after the first sort
	if asked := pass(b, model, []*thread{gh}, owner, DefaultCooldown, clock.Now()); len(asked) != 1 || model.calls != 2 || gh.unsorted() {
		t.Fatalf("after the cooldown: asked %v, %d call(s), unsorted %v", asked, model.calls, gh.unsorted())
	}
}

// A zero cooldown paces nothing (C3): every change is asked about, a group's chatter too, and nothing is kept by rule.
func TestZeroCooldownPacesNothing(t *testing.T) {
	for _, th := range []*thread{
		{id: "github", kind: "comment", answer: tierFYI},
		{id: "lark-group", kind: kindGroup, lark: larkGroup(), answer: tierFYI},
		{id: "rule-group", kind: kindGroup, rule: tierNoise, answer: tierNoise},
	} {
		clock, model, b := newClock(), &fakeModel{}, &Book{}
		sortedOnce(t, b, model, th, clock)
		for range 3 {
			clock.Advance(time.Minute)
			th.move("lunch?", false)
			if step := b.Triage(th.id, th.asMove(), owner, 0, clock.Now()); !step.Asks() || step.Why() != "unpaced" {
				t.Fatalf("%s with a zero cooldown: %+v", th.id, step)
			}
			pass(b, model, []*thread{th}, owner, 0, clock.Now())
		}
		if model.calls != 4 {
			t.Fatalf("%s with a zero cooldown: %d call(s), want 4", th.id, model.calls)
		}
	}
}

// What is aimed at the owner is sorted at once, inside the cooldown, in a group chat too (where it would else be kept).
func TestImmediatePathsBypassCooldownAndKeep(t *testing.T) {
	cases := []struct {
		name, why, line string
		th              *thread
		atMe            bool
		mention         string // a Lark at_me position the connector gave ("-" none)
	}{
		{name: "lark direct message", why: "direct", th: &thread{kind: kindDM, lark: &assistantwire.InboxLark{}}},
		{name: "connector direct message", why: "direct", th: &thread{kind: kindDM}},
		{name: "mail to the owner", why: "direct", th: &thread{kind: "mail", mailDirect: true, rule: tierFYI}},
		{name: "lark group @ at the newest move", why: "mention", atMe: true, th: &thread{kind: kindGroup, lark: larkGroup()}},
		{name: "lark @ with no position (C2)", why: "mention", mention: "", th: &thread{kind: kindMention, lark: larkGroup()}},
		{name: "lark @ with an unreadable position (C2)", why: "mention", mention: "om_100", th: &thread{kind: kindMention, lark: larkGroup()}},
		{name: "document mention", why: "mention", th: &thread{kind: "doc", rule: tierAction}},
		{name: "connector rule aims it at the owner", why: "mention", th: &thread{kind: "review_requested", rule: tierAction}},
		{name: "connector chat mention", why: "mention", th: &thread{kind: kindMention}},
		{name: "names the owner", why: "named", line: "can Alex Example sign this off?", th: &thread{kind: kindGroup, lark: larkGroup()}},
		{name: "names an alias", why: "named", line: "lex, the build is red again", th: &thread{kind: "comment"}},
		{name: "names an alias in a sentence without spaces", why: "named", line: "阿勒看一下这个", th: &thread{kind: kindBot}},
		{name: "full-width alias (H4)", why: "named", line: "Abc please check", th: &thread{kind: kindGroup, lark: larkGroup()}},
		{name: "half-width katakana (H4)", why: "named", line: "ｱﾚｯｸｽ 確認お願いします", th: &thread{kind: kindGroup, lark: larkGroup()}},
		{name: "decomposed accent (H4)", why: "named", line: "Jose\u0301 can you review?", th: &thread{kind: kindGroup, lark: larkGroup()}},
		{name: "quoted reply to the owner's message (C3)", why: "reply", line: "[12-14 09:05] Carol：yes, see above (id=om_9, 回复 om_2)",
			th: &thread{kind: kindGroup, lark: larkGroup()}},
		{name: "thread reply under the owner's message (C3)", why: "reply", line: "[12-14 09:05] Carol：following up (id=om_9, 话题 om_2)",
			th: &thread{kind: kindGroup, lark: larkGroup()}},
		{name: "the connector's @ note on the sender", why: "reply", line: "[12-14 09:05] Carol（@了我）：hi (id=om_9)",
			th: &thread{kind: kindGroup, lark: larkGroup()}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			clock, model, b := newClock(), &fakeModel{}, &Book{}
			tc.th.id, tc.th.answer = "item", tierFYI
			sortedOnce(t, b, model, tc.th, clock)
			tc.th.move("[12-14 09:01] 我：I will look at the rollout (id=om_2)", false)
			tc.th.sorted = tc.th.pos // the owner's own line came in sorted
			b.Sorted(tc.th.id, tc.th.context, clock.Now())
			clock.Advance(30 * time.Second) // well inside the cooldown
			tc.th.move(cmpText(tc.line, "[12-14 09:05] Carol：the newest move (id=om_9)"), tc.atMe)
			if tc.mention != "" || tc.why == "mention" && tc.th.lark != nil && !tc.atMe {
				tc.th.lark.AtMe, tc.th.lark.MentionPosition = true, tc.mention
			}
			if step := b.Triage(tc.th.id, tc.th.asMove(), owner, DefaultCooldown, clock.Now()); !step.Asks() || step.Why() != tc.why {
				t.Fatalf("step %+v, want asks (%s)", step, tc.why)
			}
			if asked := pass(b, model, []*thread{tc.th}, owner, DefaultCooldown, clock.Now()); len(asked) != 1 || model.calls != 2 {
				t.Fatalf("asked %v, %d call(s): not sorted at once", asked, model.calls)
			}
		})
	}
}

func cmpText(text, or string) string {
	if text != "" {
		return text
	}
	return or
}

// A Lark item keeps at_me while it is open: an @ at a position already sorted does not make later chatter urgent,
// whether the positions are decimal or the very one last sorted.
func TestOldMentionIsNotNew(t *testing.T) {
	for _, pos := range []string{"1", "om_1"} {
		clock, model, b := newClock(), &fakeModel{}, &Book{}
		g := &thread{id: "lark:group", kind: kindMention, lark: larkGroup(), answer: tierAction}
		g.move("@Alex Example please look", true)
		g.lark.MentionPosition = pos
		pass(b, model, []*thread{g}, owner, DefaultCooldown, clock.Now())
		m := NewMove(g.kind, "lunch anyone?", g.context+"lunch anyone?\n", "2", pos).Lark(g.lark)
		if step := b.Triage(g.id, m, owner, DefaultCooldown, clock.Now().Add(time.Minute)); !step.Keeps() {
			t.Fatalf("chatter after an @ at %s already sorted: %+v, want keeps", pos, step)
		}
	}
}

// A group chat's FYI or noise without an @ of the owner keeps the item's grade by rule: no model call, during the
// cooldown or after it; the item's first sort still asks.
func TestGroupNoiseKeepsGrade(t *testing.T) {
	cases := []struct {
		name string
		th   *thread
	}{
		{"lark group chatter", &thread{kind: kindGroup, lark: larkGroup()}},
		{"lark bot in a group", &thread{kind: kindBot, lark: larkGroup()}},
		{"connector group, FYI by its rule", &thread{kind: kindGroup, rule: tierFYI}},
		{"connector group, noise by its rule", &thread{kind: kindGroup, rule: tierNoise}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			clock, model, b := newClock(), &fakeModel{}, &Book{}
			tc.th.id, tc.th.answer = "item", tierAction
			sortedOnce(t, b, model, tc.th, clock)
			for _, after := range []time.Duration{time.Minute, time.Hour} {
				clock.Advance(after)
				tc.th.move("the usual chatter", false)
				if asked := pass(b, model, []*thread{tc.th}, owner, DefaultCooldown, clock.Now()); len(asked) != 0 {
					t.Fatalf("%v later: asked %v", after, asked)
				}
				if tc.th.unsorted() || tc.th.tier != tierAction {
					t.Fatalf("%v later: unsorted %v, tier %q (want the grade kept)", after, tc.th.unsorted(), tc.th.tier)
				}
			}
			if model.calls != 1 {
				t.Fatalf("%d model call(s), want only the first sort", model.calls)
			}
		})
	}
}

// What the rules cannot keep goes to the model as before, after the cooldown (C3): a plugin's group chat whose
// connector gave no rule tier, an @all, a connector's mention, and an item whose earlier activity a failed call left
// unsorted.
func TestKeepNeedsARuleAndNothingPending(t *testing.T) {
	cases := []struct {
		name string
		th   *thread
	}{
		{"connector group without a rule tier of its own", &thread{kind: kindGroup, rule: tierNoise, ruleless: true}},
		{"plugin group without a rule tier", &thread{kind: kindGroup, ruleless: true}},
		{"lark @all", &thread{kind: kindMention, lark: &assistantwire.InboxLark{IsGroup: true, AtAll: true}}},
		{"pending failed call", &thread{kind: kindGroup, lark: larkGroup(), ruleOf: true}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			clock, model, b := newClock(), &fakeModel{}, &Book{}
			tc.th.id, tc.th.answer = "item", tierFYI
			pending := tc.th.ruleOf
			sortedOnce(t, b, model, tc.th, clock)
			tc.th.ruleOf = pending
			clock.Advance(time.Minute)
			tc.th.move("@all P0: checkout is down, whoever owns billing please join", false)
			if step := b.Triage(tc.th.id, tc.th.asMove(), owner, DefaultCooldown, clock.Now()); !step.Waits() {
				t.Fatalf("within the cooldown: %+v, want waits (not kept)", step)
			}
			clock.Advance(DefaultCooldown)
			if step := b.Triage(tc.th.id, tc.th.asMove(), owner, DefaultCooldown, clock.Now()); !step.Asks() {
				t.Fatalf("after the cooldown: %+v, want asks", step)
			}
		})
	}
}

// A failed or discarded call advances nothing (C1): a message naming the owner whose sort failed is still new when
// chatter comes after it, so the next pass asks instead of keeping the grade, and the cooldown does not start.
func TestFailedCallDoesNotCoverWhatItWasAbout(t *testing.T) {
	clock, model, b := newClock(), &fakeModel{}, &Book{}
	g := &thread{id: "lark:ops", kind: kindGroup, lark: larkGroup(), answer: tierAction}
	sortedOnce(t, b, model, g, clock)
	clock.Advance(DefaultCooldown)
	g.move("[12-14 09:11] Alice：Lex please approve the emergency rollback (id=om_11)", false)
	model.down = true
	if asked := pass(b, model, []*thread{g}, owner, DefaultCooldown, clock.Now()); len(asked) != 1 {
		t.Fatalf("named message: asked %v", asked)
	}
	model.down = false
	g.move("[12-14 09:12] Carol：nice meme (id=om_12)", false)
	clock.Advance(time.Minute)
	if step := b.Triage(g.id, g.asMove(), owner, DefaultCooldown, clock.Now()); !step.Asks() || step.Why() != "named" {
		t.Fatalf("chatter after a failed sort of a named message: %+v, want asks (named)", step)
	}
	// An answer the Inbox discards (the item moved on while the model answered) is no Sorted either: same result.
	b2 := &Book{}
	b2.Sorted(g.id, "[12-14 09:00] Bob：hello (id=om_1)\n", clock.Now())
	if step := b2.Triage(g.id, g.asMove(), owner, DefaultCooldown, clock.Now()); !step.Asks() || step.Why() != "named" {
		t.Fatalf("after a discarded answer: %+v", step)
	}
}

// What came since the last sort is found by lines, not by searching the old end (H3): a repeated "ok" does not hide
// the line before it, and an edited line far from the end is new.
func TestSinceIsByLines(t *testing.T) {
	b, clock := &Book{}, newClock()
	old := "Bob: ok\n"
	b.Sorted("lark:team", old, clock.Now())
	now := old + "Alice: Lex please approve the emergency rollback!\nBob: ok\n"
	m := NewMove(kindGroup, "Bob: ok", now, "12", "10").Lark(larkGroup())
	if step := b.Triage("lark:team", m, owner, DefaultCooldown, clock.Now()); !step.Asks() || step.Why() != "named" {
		t.Fatalf("a repeated tail hid the named line: %+v", step)
	}
	var long []string
	for i := range 200 {
		long = append(long, "Bob: status "+strconv.Itoa(i))
	}
	before := joinLines(long)
	b.Sorted("lark:long", before, clock.Now())
	long[3] = "Bob: status 3, and Lex owns the fix" // an edit far from the end
	long = append(long, "Carol: thanks")
	m = NewMove(kindGroup, "Carol: thanks", joinLines(long), "201", "200").Lark(larkGroup())
	if step := b.Triage("lark:long", m, owner, DefaultCooldown, clock.Now()); !step.Asks() || step.Why() != "named" {
		t.Fatalf("an edited line was not seen: %+v", step)
	}
	if got := since("a\nb\na\n", hashLines("a\nb\n")); got != "a" {
		t.Fatalf("since counts copies: %q", got)
	}
}

func joinLines(ls []string) string {
	out := ""
	for _, l := range ls {
		out += l + "\n"
	}
	return out
}

func TestNamesOwner(t *testing.T) {
	for text, want := range map[string]bool{
		"ping Lex please":    true,
		"@lex":               true,
		"Lexicon update":     false, // inside another word
		"flex box":           false,
		"阿勒你好":               true,
		"alex example, look": true,
		"Ａｌｅｘ Ｅｘａｍｐｌｅ 请看":              true, // full-width text
		"ｱﾚｯｸｽ 確認":                     true, // half-width katakana
		"Jose\u0301, review?":          true, // decomposed accent
		"Josef":                        false,
		"nothing for you today":        false,
		"ขอบคุณ阿勒":                     true, // a Thai neighbour is a boundary
		"Alex Exampl\u00e9 is someone": false,
	} {
		if got := NamesOwner(text, owner); got != want {
			t.Errorf("NamesOwner(%q) = %v, want %v", text, got, want)
		}
	}
	if NamesOwner("a b c", []string{"a", " "}) {
		t.Errorf("a one-letter name matched")
	}
	if !NamesOwner("Alex please check", []string{"Ａｌｅｘ"}) {
		t.Errorf("a full-width alias did not match")
	}
}

func TestSettingsDefaultsAndRanges(t *testing.T) {
	var s Settings
	if Cooldown(s) != 10*time.Minute || RecheckEvery(s) != 60*time.Minute {
		t.Fatalf("defaults: cooldown %v, recheck %v", Cooldown(s), RecheckEvery(s))
	}
	zero, two, tooBig := 0, 2, 5000
	s.InboxTriageCooldownMinutes, s.InboxRecheckMinutes = &zero, &two
	if Cooldown(s) != 0 || RecheckEvery(s) != DefaultRecheck {
		t.Fatalf("0 and an out-of-range 2: cooldown %v, recheck %v", Cooldown(s), RecheckEvery(s))
	}
	s.InboxTriageCooldownMinutes = &tooBig
	if Cooldown(s) != DefaultCooldown {
		t.Fatalf("out of range cooldown: %v", Cooldown(s))
	}
	var keys []string
	for _, name := range IntNames {
		keys = append(keys, CatalogKey(name))
		if *Field(&s, name) == nil {
			t.Fatalf("%s: no field", name)
		}
	}
	if !slices.Equal(keys, []string{"inbox.triage_cooldown_minutes", "inbox.recheck_minutes"}) {
		t.Fatalf("keys %v", keys)
	}
	if CatalogKey("x") != "inbox.x" { // a short name does not panic (L2)
		t.Fatalf("CatalogKey(x) = %q", CatalogKey("x"))
	}
}

// SetClock drives Now; restoring it gives the wall clock back.
func TestSetClock(t *testing.T) {
	at := time.Date(2030, 1, 1, 0, 0, 0, 0, time.UTC)
	restore := SetClock(func() time.Time { return at })
	if !Now().Equal(at) {
		t.Fatalf("Now %v", Now())
	}
	restore()
	if Now().Year() == 2030 {
		t.Fatal("not restored")
	}
}
