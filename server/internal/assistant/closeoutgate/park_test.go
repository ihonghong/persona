package closeoutgate

import "testing"

func TestSupervisorParkBypassesReviewGate(t *testing.T) {
	// An explicit supervisor task_review(parked) must reach the park even when
	// the findings report is reported-but-not-confirmed or stale.
	if !SupervisorParkBypassesReviewGate(true) {
		t.Fatal("explicit supervisor park must bypass the review-version gate")
	}
	// Automatic parks must not: they keep the strict #15578 rule.
	if SupervisorParkBypassesReviewGate(false) {
		t.Fatal("automatic/non-supervisor park must not bypass the review gate")
	}
}

func TestParkKeepsFindingsDecision(t *testing.T) {
	cases := []struct {
		name                  string
		supervisor, external  bool
		allDisposed, wantKeep bool
	}{
		{"supervisor with open findings", true, false, false, true},
		{"verified external wait covers one", false, true, false, true},
		{"all disposed", false, false, true, true},
		{"automatic park with open findings", false, false, false, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := ParkKeepsFindings(tc.supervisor, tc.external, tc.allDisposed); got != tc.wantKeep {
				t.Fatalf("ParkKeepsFindings = %v, want %v", got, tc.wantKeep)
			}
		})
	}
}

func TestAllowParkWithFindingsStillHonorsExternalCarveOut(t *testing.T) {
	if !AllowParkWithFindings(NewParkFacts(false, true, true)) {
		t.Fatal("verified external wait must be allowed even without the supervisor switch")
	}
	if AllowParkWithFindings(NewParkFacts(false, true, false)) {
		t.Fatal("switch off with unresolved findings and no external cover must refuse")
	}
	if !AllowParkWithFindings(NewParkFacts(true, true, false)) {
		t.Fatal("switch on must allow a supervisor park with unresolved findings")
	}
}
