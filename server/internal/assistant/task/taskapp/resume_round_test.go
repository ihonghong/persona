package taskapp

import (
	"strings"
	"testing"
	"time"
)

func TestResumeMarkerSuperseded(t *testing.T) {
	marker := time.Date(2026, 12, 15, 13, 6, 35, 0, time.UTC)
	laterWork := marker.Add(6 * time.Hour)

	cases := []struct {
		name        string
		marker      *time.Time
		work        time.Time
		closed      bool
		judged      bool
		workCurrent bool
		want        bool
	}{
		{name: "nil marker never superseded", marker: nil, work: laterWork, closed: true, judged: true, workCurrent: true},
		{name: "open latest round still refuses", marker: &marker, work: laterWork, closed: false, judged: true, workCurrent: true},
		{name: "closed but unjudged latest round still refuses", marker: &marker, work: laterWork, closed: true, judged: false, workCurrent: true},
		{name: "newer work edge after latest round refuses", marker: &marker, work: laterWork, closed: true, judged: true, workCurrent: false},
		{name: "latest round older than marker refuses", marker: &marker, work: marker.Add(-time.Minute), closed: true, judged: true, workCurrent: true},
		{name: "later closed judged round supersedes marker", marker: &marker, work: laterWork, closed: true, judged: true, workCurrent: true, want: true},
		{name: "round starting exactly at marker supersedes", marker: &marker, work: marker, closed: true, judged: true, workCurrent: true, want: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := ResumeMarkerSuperseded(tc.marker, tc.work, tc.closed, tc.judged, tc.workCurrent); got != tc.want {
				t.Fatalf("ResumeMarkerSuperseded = %v, want %v", got, tc.want)
			}
			err := StaleAcceptRefusalWithRound("todo_1", "accepted", true, true, tc.marker, tc.work, tc.closed, tc.judged, tc.workCurrent)
			if tc.want && err != nil {
				t.Fatalf("superseded marker must not refuse: %v", err)
			}
			if !tc.want && tc.marker != nil && err == nil {
				t.Fatal("expected stale refusal, got nil")
			}
		})
	}
}

func TestStaleAcceptRefusalWithRoundKeepsVerdictGate(t *testing.T) {
	marker := time.Now().Add(-time.Hour)
	work := time.Now().Add(-30 * time.Minute)
	for _, verdict := range []string{"rework", "needs_user", "parked", "cancelled"} {
		if err := StaleAcceptRefusalWithRound("todo_1", verdict, true, true, &marker, work, true, true, true); err != nil {
			t.Fatalf("verdict %q: %v", verdict, err)
		}
	}
	if err := StaleAcceptRefusalWithRound("todo_1", "accepted", false, false, &marker, work, true, true, false); err != nil {
		t.Fatalf("closed task: %v", err)
	}
}

func TestResumedWorkNextStepActionable(t *testing.T) {
	if got := ResumedWorkNextStep(true, true); !strings.Contains(got, "agent_send") {
		t.Fatalf("stopped/no-output hint should name the confirmation action: %s", got)
	}
	if got := ResumedWorkNextStep(true, false); !strings.Contains(got, "judgment") {
		t.Fatalf("stopped/unjudged hint should mention judgment: %s", got)
	}
	if got := ResumedWorkNextStep(false, false); !strings.Contains(got, "current round") {
		t.Fatalf("active hint should mention the current round: %s", got)
	}
}

func TestResumedWorkErrorWithHintAppendsNextStep(t *testing.T) {
	err := ResumedWorkErrorWithHint("todo_1", ResumedWorkNextStep(true, true))
	if err == nil || !strings.Contains(err.Error(), "new round of work") || !strings.Contains(err.Error(), "Next step:") {
		t.Fatalf("expected base refusal plus next step, got %v", err)
	}
	if err := ResumedWorkError("todo_1"); err == nil || !strings.Contains(err.Error(), "Next step:") {
		t.Fatalf("default refusal should carry an actionable next step: %v", err)
	}
}
