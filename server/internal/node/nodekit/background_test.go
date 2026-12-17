package nodekit

import (
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

func TestAttachBackgroundMetadataKeepsCompanionInventory(t *testing.T) {
	rows := []proto.BackgroundTask{{ID: "build"}, {ID: "preview"}}
	s := proto.Session{Background: rows}
	AttachBackgroundMetadata(&s, []proto.BackgroundTask{{ID: "preview", Daemon: true}, {ID: "rewound", Daemon: true}}, nil)
	if len(s.Background) != 2 || s.Background[0].Daemon || !s.Background[1].Daemon || rows[1].Daemon {
		t.Fatalf("joined rows %+v, cached rows %+v", s.Background, rows)
	}
}

func TestAgyBackgroundHelpers(t *testing.T) {
	if got := AgyToolName(" default_api:manage_task "); got != "manage_task" {
		t.Fatalf("AgyToolName = %q, want manage_task", got)
	}
	if !AgyStepIsDone("DONE") || !AgyStepIsDone("CORTEX_STEP_STATUS_DONE") || AgyStepIsDone("CORTEX_STEP_STATUS_ERROR") {
		t.Fatal("AgyStepIsDone mismatch")
	}
	if !AgyLiveStatus("RUNNING") || !AgyLiveStatus("CORTEX_STEP_STATUS_RUNNING") || !AgyLiveStatus("CORTEX_STEP_STATUS_PENDING") || AgyLiveStatus("DONE") {
		t.Fatal("AgyLiveStatus mismatch")
	}
	for _, tc := range []struct {
		raw  string
		want proto.BackgroundTaskStatus
		ok   bool
	}{
		{"CORTEX_STEP_STATUS_DONE", proto.BackgroundTaskStatusCompleted, true},
		{"CORTEX_STEP_STATUS_ERROR", proto.BackgroundTaskStatusFailed, true},
		{"CORTEX_STEP_STATUS_CANCELED", proto.BackgroundTaskStatusKilled, true},
		{"CORTEX_STEP_STATUS_CANCELLED", proto.BackgroundTaskStatusKilled, true},
		{"CORTEX_STEP_STATUS_RUNNING", "", false},
	} {
		got, ok := AgyTerminalStatus(tc.raw)
		if got != tc.want || ok != tc.ok {
			t.Fatalf("AgyTerminalStatus(%q) = (%q, %v), want (%q, %v)", tc.raw, got, ok, tc.want, tc.ok)
		}
	}
	for _, tc := range []struct {
		raw, errText string
		want         proto.BackgroundTaskStatus
		ok           bool
	}{
		{"CORTEX_STEP_STATUS_DONE", "", proto.BackgroundTaskStatusCompleted, true},
		{"CORTEX_STEP_STATUS_DONE", "exit status 1", proto.BackgroundTaskStatusFailed, true},
		{"FINISHED", "boom", proto.BackgroundTaskStatusFailed, true},
		{"CORTEX_STEP_STATUS_CANCELED", "aborted", proto.BackgroundTaskStatusKilled, true},
		{"CORTEX_STEP_STATUS_RUNNING", "partial", "", false},
	} {
		got, ok := AgyStepTerminalStatus(tc.raw, tc.errText)
		if got != tc.want || ok != tc.ok {
			t.Fatalf("AgyStepTerminalStatus(%q, %q) = (%q, %v), want (%q, %v)", tc.raw, tc.errText, got, ok, tc.want, tc.ok)
		}
	}
	if AgyPlannerFailed("", "") || AgyPlannerFailed("DONE", "") || AgyPlannerFailed("CORTEX_STEP_STATUS_DONE", "") || AgyPlannerFailed("CORTEX_STEP_STATUS_RUNNING", "") {
		t.Fatal("AgyPlannerFailed falsely flagged non-failed planner")
	}
	if !AgyPlannerFailed("DONE", "boom") || !AgyPlannerFailed("CORTEX_STEP_STATUS_ERROR", "") || !AgyPlannerFailed("CORTEX_STEP_STATUS_CANCELLED", "") {
		t.Fatal("AgyPlannerFailed missed failed planner")
	}
	if !AgyDoneErrorOutput("Error: denied") || !AgyDoneErrorOutput("Failed to kill subagent x") || AgyDoneErrorOutput("Successfully killed 1 subagent(s).") {
		t.Fatal("AgyDoneErrorOutput mismatch")
	}
}
