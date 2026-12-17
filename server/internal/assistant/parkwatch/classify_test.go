package parkwatch

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

const testHash = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"

func result(exit int, summary string) proto.RoutineCheckResult {
	return proto.RoutineCheckResult{ExitCode: exit, OutputHash: testHash, Summary: summary, Reason: strings.Split(summary, "\n")[0]}
}

func TestObserveExitCodePredicateKeepsExitOne(t *testing.T) {
	for _, tc := range []struct {
		name string
		want int
		exit int
		hit  bool
	}{{"zero matches", 0, 0, true}, {"one matches", 1, 1, true}, {"one is not zero", 0, 1, false}} {
		t.Run(tc.name, func(t *testing.T) {
			got := Observe("exit_code", tc.want, "", result(tc.exit, "pending"), nil)
			if got.FailureCode() != "" || got.Hit() != tc.hit {
				t.Fatalf("verdict = %+v, want hit=%t without failure", got, tc.hit)
			}
		})
	}
}

func TestObserveMatchAndChangedTreatNonzeroAsFailure(t *testing.T) {
	for _, trigger := range []string{"match", "changed"} {
		t.Run(trigger, func(t *testing.T) {
			got := Observe(trigger, 0, testHash, result(1, "no match"), nil)
			if got.FailureCode() != assistantwire.TodoWaitWatchFailureCodeExecutionFailed || got.Hit() {
				t.Fatalf("exit 1 must fail and not hit: %+v", got)
			}
			if !strings.Contains(got.FailureMessage(), "no match") {
				t.Fatalf("failure loses node output: %q", got.FailureMessage())
			}
		})
	}
}

func TestParseDiagnosticFailsEvenWithZeroExitAndExitCodeTrigger(t *testing.T) {
	for _, output := range []string{"CLI_PARSE_ERROR: unknown option --jq", "error: unrecognized arguments: --jq"} {
		for _, trigger := range []string{"match", "changed", "exit_code"} {
			got := Observe(trigger, 0, "", result(0, output), nil)
			if got.FailureCode() == "" || !strings.Contains(got.FailureMessage(), output) {
				t.Fatalf("%s/%q: verdict = %+v", trigger, output, got)
			}
			if err := Preflight(trigger, result(0, output), nil); err == nil || !strings.Contains(err.Error(), output) {
				t.Fatalf("preflight did not reject with original diagnostic: %v", err)
			}
		}
	}
}

func TestObserveFailureClassesAndRawDetail(t *testing.T) {
	got := Observe("match", 0, "", result(2, "permission denied\nsecond line"), context.DeadlineExceeded)
	if got.FailureCode() != assistantwire.TodoWaitWatchFailureCodeTimeout || !strings.Contains(got.FailureMessage(), "permission denied") {
		t.Fatalf("timeout verdict = %+v", got)
	}
	got = Observe("match", 0, "", result(2, "bad status"), nil)
	if got.FailureCode() != assistantwire.TodoWaitWatchFailureCodeInvalidResult || !strings.Contains(got.FailureMessage(), "status 2") {
		t.Fatalf("status 2 verdict = %+v", got)
	}
	got = Observe("match", 0, "", proto.RoutineCheckResult{ExitCode: 0, OutputHash: "not-a-hash"}, nil)
	if got.FailureCode() != assistantwire.TodoWaitWatchFailureCodeInvalidResult {
		t.Fatalf("bad hash verdict = %+v", got)
	}
}

func TestChangedBaselineAndMatchHit(t *testing.T) {
	nextHash := strings.Repeat("a", 64)
	next := result(0, "next")
	next.OutputHash = nextHash
	got := Observe("changed", 0, testHash, next, nil)
	if !got.Hit() || got.Baseline() != nextHash {
		t.Fatalf("different hash did not hit: %+v", got)
	}
	got = Observe("changed", 0, "", result(0, "first"), nil)
	if got.Hit() || got.Baseline() != testHash {
		t.Fatalf("first observation must only establish baseline: %+v", got)
	}
	match := result(0, "ready")
	match.Matched = true
	if got = Observe("match", 0, "", match, nil); !got.Hit() {
		t.Fatalf("matched zero exit did not hit: %+v", got)
	}
}

func TestObserveFailureCodesAndSuccessReset(t *testing.T) {
	for _, tc := range []struct {
		err  error
		code assistantwire.TodoWaitWatchFailureCode
	}{
		{context.DeadlineExceeded, assistantwire.TodoWaitWatchFailureCodeTimeout},
		{context.Canceled, assistantwire.TodoWaitWatchFailureCodeCancelled},
		{ErrUnavailable, assistantwire.TodoWaitWatchFailureCodeUnavailable},
		{ErrInvalidResult, assistantwire.TodoWaitWatchFailureCodeInvalidResult},
		{errors.New("runner failed"), assistantwire.TodoWaitWatchFailureCodeExecutionFailed},
	} {
		previous := result(0, "pending")
		previous.OutputHash = testHash
		failed := Observe("changed", 0, testHash, previous, tc.err)
		if failed.FailureCode() != tc.code || failed.Hit() || failed.Baseline() != "" {
			t.Fatalf("failure %v: %+v", tc.err, failed)
		}
		ok := Observe("changed", 0, testHash, previous, nil)
		if ok.FailureCode() != "" || ok.Baseline() != testHash {
			t.Fatalf("success did not reset: %+v", ok)
		}
	}
}

func TestObserveCommandNotFoundIsTerminalFailure(t *testing.T) {
	// A missing command (shell status 127) is a normal result with a nonzero
	// exit, not a Go transport error. It must classify as a visible terminal
	// failure so the three-failure alert and AgentWait failure path fire instead
	// of the watch silently evaluating hit=false until its deadline.
	got := Observe("match_regex", 0, "", result(127, "sh: definitely_no_such_cmd_xyz: command not found"), nil)
	if got.Hit() || got.FailureCode() != assistantwire.TodoWaitWatchFailureCodeInvalidResult || !got.Terminal() {
		t.Fatalf("exit 127 verdict = %+v, want terminal invalid-result failure", got)
	}
	if !strings.Contains(got.FailureMessage(), "127") {
		t.Fatalf("exit 127 diagnostic lost: %q", got.FailureMessage())
	}
	if err := Preflight("match_regex", result(127, "command not found"), nil); err == nil {
		t.Fatal("command-not-found watch passed admission preflight")
	}
}

func TestPreflightAllowsPredicateStatusButRejectsMatchFailure(t *testing.T) {
	if err := Preflight("exit_code", result(1, "still pending"), nil); err != nil {
		t.Fatalf("exit 1 is a valid exit_code observation: %v", err)
	}
	if err := Preflight("match", result(1, "not ready"), nil); err == nil {
		t.Fatal("match preflight accepted nonzero exit")
	}
	if err := Preflight("changed", result(0, "ok"), ErrUnavailable); err == nil || !strings.Contains(err.Error(), ErrUnavailable.Error()) {
		t.Fatalf("unavailable preflight = %v", err)
	}
}
