package conversationhistory

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/rpc"
)

type classifiedRefusal struct {
	code string
	err  error
}

func (e *classifiedRefusal) Error() string { return e.code }
func (e *classifiedRefusal) Unwrap() error {
	if e.err != nil {
		return e.err
	}
	return &rpc.Error{Code: "bad_request", Message: "conversation is not active"}
}
func (e *classifiedRefusal) RefusalCode() string { return e.code }

func TestClassifyReadFailure(t *testing.T) {
	otherData := json.RawMessage(`{"reason":"` + devicewire.RefusalOtherManager + `"}`)
	tests := []struct {
		name  string
		err   error
		class int
		key   string
	}{
		{"private segment", &classifiedRefusal{code: "private_segment"}, ReadFailurePermanent, "private_segment"},
		{"retired segment", fmt.Errorf("history call: %w", &classifiedRefusal{code: "retired"}), ReadFailurePermanent, "retired"},
		{"another manager's machine", fmt.Errorf("history call: %w", &classifiedRefusal{code: devicewire.RefusalOtherManager}), ReadFailurePermanent, devicewire.RefusalOtherManager},
		{"another manager's machine wrapping ErrNoDevice", fmt.Errorf("read: %w", &classifiedRefusal{code: devicewire.RefusalOtherManager, err: assistantwire.ErrNoDevice}), ReadFailurePermanent, devicewire.RefusalOtherManager},
		{"rpc another manager's machine", &rpc.Error{Code: assistantwire.CodeNoDevice, Message: "another manager's", Data: otherData}, ReadFailurePermanent, devicewire.RefusalOtherManager},
		{"rpc private segment", &rpc.Error{Code: "private_segment", Message: "private"}, ReadFailurePermanent, "private_segment"},
		{"rpc retired", &rpc.Error{Code: "retired", Message: "retired"}, ReadFailurePermanent, "retired"},
		{"bare no such machine sentinel", fmt.Errorf("%w %q", assistantwire.ErrNoDevice, "n37-049-029"), ReadFailureTransient, ""},
		{"bare rpc no device", &rpc.Error{Code: assistantwire.CodeNoDevice, Message: "no such machine"}, ReadFailureTransient, ""},
		{"offline with other manager data", &rpc.Error{Code: assistantwire.CodeMachineOffline, Message: "offline", Data: otherData}, ReadFailureTransient, ""},
		{"missing transcript", &rpc.Error{Code: "not_found", Message: "missing"}, ReadFailureMissing, "missing"},
		{"offline node", errors.New("computer offline"), ReadFailureTransient, ""},
		{"timeout", context.DeadlineExceeded, ReadFailureTransient, ""},
		{"moved history", db.ErrConversationHistoryChanged, ReadFailureTransient, ""},
		{"other bad request", &rpc.Error{Code: "bad_request", Message: "invalid"}, ReadFailureTransient, ""},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			class, key := ClassifyReadFailure(tc.err)
			if class != tc.class || key != tc.key {
				t.Fatalf("ClassifyReadFailure(%v) = %d, %q; want %d, %q", tc.err, class, key, tc.class, tc.key)
			}
			if got := Missing(tc.err); got != (tc.class == ReadFailureMissing) {
				t.Fatalf("Missing(%v) = %v, class %d", tc.err, got, class)
			}
		})
	}
}

func TestPermanentReadRetryAfterCapsExponentialBackoff(t *testing.T) {
	want := []time.Duration{5 * time.Minute, 10 * time.Minute, 20 * time.Minute, 40 * time.Minute,
		80 * time.Minute, 160 * time.Minute, 320 * time.Minute, 360 * time.Minute, 360 * time.Minute}
	var previous time.Duration
	for i, expected := range want {
		previous = PermanentReadRetryAfter(previous)
		if previous != expected {
			t.Fatalf("step %d: retry after %s, want %s", i, previous, expected)
		}
	}
}

func TestPermanentReadLogDueThrottlesEachKey(t *testing.T) {
	t0 := time.Date(2026, 12, 10, 4, 0, 0, 0, time.UTC)
	if !PermanentReadLogDue(time.Time{}, t0) {
		t.Fatal("the first refusal must be logged")
	}
	if PermanentReadLogDue(t0, t0.Add(30*time.Minute)) {
		t.Fatal("the same refusal logged twice inside the throttle window")
	}
	if !PermanentReadLogDue(t0, t0.Add(time.Hour)) {
		t.Fatal("a repeated refusal after the throttle window must be loggable")
	}
}
