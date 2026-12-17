package triagepace

import (
	"testing"
	"time"
)

// How far the grouping model read a conversation only moves forward and keeps what the rules related (R3-4): a batch
// the rules related with no position leaves everything up to the model's next batch unread by the model, and one the
// rules related at or before a batch the model related (it came late) leaves its messages unread too.
func TestModelReadKeepsWhatTheRulesRelated(t *testing.T) {
	type batch struct {
		last    string
		byModel bool
	}
	for _, tc := range []struct {
		name         string
		batches      []batch
		read, unread []string
	}{
		{"rules, then the model", []batch{{"100", true}, {"120", false}, {"150", true}}, []string{"130", "150"},
			[]string{"110", "120", "151"}},
		{"a rules batch with no position", []batch{{"100", true}, {"120", false}, {"", false}, {"150", true}, {"180", true}},
			[]string{"160", "180"}, []string{"115", "140", "150"}},
		{"a rules batch after a later model batch", []batch{{"150", true}, {"120", false}}, []string{"130", "150"},
			[]string{"115", "120"}},
		{"a model batch after a later one", []batch{{"150", true}, {"120", true}}, []string{"130", "150"}, []string{"151"}},
	} {
		b := &Book{}
		for _, r := range tc.batches {
			b.Related("lark", "chat:A", r.last, r.byModel)
		}
		read := b.ModelRead("lark", "chat:A")
		for _, pos := range tc.read {
			if !read(pos) {
				t.Errorf("%s: ModelRead(%s) = false, want true", tc.name, pos)
			}
		}
		for _, pos := range tc.unread {
			if read(pos) {
				t.Errorf("%s: ModelRead(%s) = true, want false", tc.name, pos)
			}
		}
	}
}

// A window that scrolled is read as one too (R3-5): when the lines that stayed at its top repeat lines that scrolled
// off, a line said again at its bottom is new, and naming the owner there asks the model.
func TestSinceReadsAWindowThatScrolledPastRepeats(t *testing.T) {
	old := joinLines([]string{"Bob: +1", "Alice: ok", "Alice: Lex please approve the rollback", "Bob: +1", "Alice: ok"})
	cur := joinLines([]string{"Bob: +1", "Alice: ok", "Alice: Lex please approve the rollback", "Carol: ok"})
	if got, want := since(cur, hashLines(old)), "Alice: Lex please approve the rollback\nCarol: ok"; got != want {
		t.Errorf("since = %q, want %q", got, want)
	}
	clock, b := newClock(), &Book{}
	b.Sorted("chatops:room", old, clock.Now())
	m := NewMove(kindGroup, "Carol: ok", cur, "12", "10").Rule(tierFYI, false)
	if step := b.Triage("chatops:room", m, owner, DefaultCooldown, clock.Now().Add(time.Minute)); !step.Asks() || step.Why() != "named" {
		t.Errorf("the owner named again at the window's bottom: %+v", step)
	}
}
