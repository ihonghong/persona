package tokenuse

import (
	"testing"
)

// A request's lines read back from before a window: Merge raises what it gave, Saturated adds nothing more.
func TestRequest(t *testing.T) {
	var r Request
	r.Add("m1", Tokens{Output: 4})
	var o Request
	o.Add("m1", Tokens{Output: 9, Input: 1})
	r.Merge(o)
	if add, ok := r.Add("m1", Tokens{Output: 12, Input: 1}); !ok || add != (Tokens{Output: 3}) || r.ID() != "m1" {
		t.Fatalf("after merge: %+v %v", add, ok)
	}
	s := Saturated("m2")
	if _, ok := s.Add("m2", Tokens{Input: 1 << 40, Output: 1 << 40}); ok {
		t.Fatal("a saturated request adds")
	}
	if add, ok := s.Add("m3", Tokens{Input: 1}); !ok || add.Input != 1 {
		t.Fatalf("the next request: %+v %v", add, ok)
	}
	if got := (Tokens{Input: 1, Output: 2, CacheRead: 3, CacheWrite: 4, CacheWrite1h: 4, Reasoning: 2}).Total(); got != 10 {
		t.Fatalf("total %d: the four kinds, never the parts of them again", got)
	}
}

// opencode: a finished step's tokens with the reasoning in its output; an unfinished one, a compaction still running
// and one without tokens count none.
func TestOpencodeRow(t *testing.T) {
	done := int64(1763366400500)
	step := OpencodeRow{ID: "msg_1", Session: "ses_1", Type: "assistant", Created: 1763366400000, Completed: &done, Model: "model-a",
		Input: 10, Output: 20, Reasoning: 5, CacheRead: 300, CacheWrite: 40}
	r, ok := step.Record()
	if !ok || r.Tokens != (Tokens{Input: 10, Output: 25, Reasoning: 5, CacheRead: 300, CacheWrite: 40}) || r.Key != "opencode:msg_1" ||
		r.Session != "ses_1" || r.Agent != Opencode || r.TimeNanos != 1763366400000*1_000_000 {
		t.Fatalf("step = %+v %v", r, ok)
	}
	for _, row := range []OpencodeRow{
		{Type: "assistant", Input: 1},                     // under way
		{Type: "compaction", Status: "running", Input: 1}, // under way
		{Type: "assistant", Completed: &done},             // no tokens
		{Type: "user", Completed: &done, Input: 1},        // not a request
	} {
		if _, ok := row.Record(); ok {
			t.Errorf("%+v counted", row)
		}
	}
	if _, ok := (OpencodeRow{Type: "compaction", Status: "failed", Output: 3}).Record(); !ok {
		t.Error("a failed compaction's request is not counted")
	}
}
