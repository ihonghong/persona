package clientop

import (
	"context"
	"fmt"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

func TestWorkSessionHealthIgnoresValidationRefusals(t *testing.T) {
	for _, result := range []*assistantwire.AgentStartResult{nil, {ID: "start"}} {
		for _, err := range []error{context.Canceled, context.DeadlineExceeded, rpc.ErrClosed, rpc.ErrSuspended} {
			if StartReport(&assistantwire.StartEnded{Result: result}, err) {
				t.Errorf("reported an uncertain outcome: %v", err)
			}
		}
		for _, code := range []string{"work_model_unavailable", proto.CodeResumeUnknown, "terminal_not_ready"} {
			report := assistantwire.StartEnded{MachineID: "box", Launcher: "work", Result: result}
			err := fmt.Errorf("node: %w", &rpc.Error{Code: code, Message: "refused"})
			want := result != nil || code == "terminal_not_ready"
			if got := StartReport(&report, err); got != want || got && (report.Code != code || report.Error != err.Error()) {
				t.Errorf("report %s: sent=%v want=%v, %+v", code, got, want, report)
			}
		}
	}
}
