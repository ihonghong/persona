package closeoutgate

import (
	"strings"
	"testing"
	"time"
)

func TestBindPlanRepairsOpenSupervisedTarget(t *testing.T) {
	next := "Diagnose the missing log"
	target := NewFollowUp("todo_1", "todo_parent", "", "Follow-up", "some notes", "agent", "",
		nil, nil, nil, nil, false, false, true)
	plan := target.BindPlanFor(next)
	if !plan.SetPartOf() {
		t.Fatal("missing part_of must be repaired")
	}
	if !strings.Contains(plan.Note(), next) {
		t.Fatalf("note must carry exact next action, got %q", plan.Note())
	}
}

func TestBindPlanAlreadyLinkedOnlyAppendsNote(t *testing.T) {
	next := "Diagnose the missing log"
	target := NewFollowUp("todo_1", "todo_parent", "todo_parent", "Follow-up", "notes", "agent", "",
		nil, nil, nil, nil, false, false, true)
	plan := target.BindPlanFor(next)
	if plan.SetPartOf() {
		t.Fatal("part_of already correct: must not rewrite it")
	}
	if !strings.Contains(plan.Note(), next) {
		t.Fatalf("missing exact next in notes must still be appended, got %q", plan.Note())
	}
}

func TestBindPlanSkipsClosedOrUnsupervised(t *testing.T) {
	next := "do x"
	closedAt := time.Now()
	closed := NewFollowUp("todo_1", "p", "", "t", "", "", "", nil, nil, nil, &closedAt, false, false, true)
	if p := closed.BindPlanFor(next); p.SetPartOf() || p.Note() != "" {
		t.Fatalf("closed target must not be auto-bound, got %+v", p)
	}
	unsupervised := NewFollowUp("todo_2", "p", "", "t", "", "", "", nil, nil, nil, nil, false, false, false)
	if p := unsupervised.BindPlanFor(next); p.SetPartOf() || p.Note() != "" {
		t.Fatalf("unsupervised target must not be auto-bound, got %+v", p)
	}
}

// TestAutoBindThenOneClosePasses is the rule-level closed loop for the
// incident scenario: an open supervised follow-up that lacks the exact next
// action first produces one unbound gap; applying the structured auto-bind
// (part_of + note) makes the same finding closeable in one review call.
func TestAutoBindThenOneClosePasses(t *testing.T) {
	next := "Diagnose the missing log"
	openTarget := NewFollowUp("todo_1", "p", "", "Follow-up", "generic notes", "agent", "",
		nil, nil, nil, nil, false, false, true)

	before := ForFinding(NewFacts("f1", "Late freeze", next).
		FollowUp("todo_1", true, true, true, false, openTarget.HandoffBound(next), false).Build())
	if len(before) != 1 || before[0].Kind() != KindFollowUpUnbound {
		t.Fatalf("unbound follow-up must report exactly one unbound gap, got %+v", before)
	}

	plan := openTarget.BindPlanFor(next)
	if !plan.SetPartOf() || !strings.Contains(plan.Note(), next) {
		t.Fatalf("auto-bind plan incomplete: %+v", plan)
	}
	// The executor writes part_of=parent and appends plan.Note() to notes;
	// rebuild the fact set the way the root adapter does after those writes.
	bound := NewFollowUp("todo_1", "p", "p", "Follow-up",
		strings.TrimRight("generic notes", "\n")+"\n"+plan.Note(), "agent", "",
		nil, nil, nil, nil, false, false, true)
	after := ForFinding(NewFacts("f1", "Late freeze", next).
		FollowUp("todo_1", true, true, true, true, bound.HandoffBound(next), false).Build())
	if len(after) != 0 {
		t.Fatalf("after the structured auto-bind the finding must pass, got %+v", after)
	}
}

func TestOpenUnsupervisedFollowUpStillRejected(t *testing.T) {
	got := ForFinding(NewFacts("f2", "Block", "next y").
		FollowUp("todo_9", true, true, false, false, false, false).Build())
	if len(got) != 1 || got[0].Kind() != KindFollowUpUnsupervised {
		t.Fatalf("open unsupervised follow-up must still be rejected, got %+v", got)
	}
}
