package agyplan

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

// rawArgs builds the typed RawMessage argument map from the same dynamic literals
// the wire decoder produces.
func rawArgs(t *testing.T, v any) map[string]json.RawMessage {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]json.RawMessage
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatal(err)
	}
	return m
}

// outMap decodes a MapTool result for assertions.
func outMap(t *testing.T, raw json.RawMessage) map[string]any {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatal(err)
	}
	return m
}

func TestMapToolUpdateStepsAndArtifactRequestFeedback(t *testing.T) {
	// Native array steps
	name, out, ok := MapTool("update_steps", rawArgs(t, map[string]any{
		"steps": []any{
			map[string]any{"title": "Inspect code", "status": "done"},
			map[string]any{"title": "Implement fix", "status": "in_progress"},
			map[string]any{"title": "Optional cleanup", "status": "skipped"},
			map[string]any{"title": "Initial probe", "status": "failed"},
			map[string]any{"title": "Verify checks", "status": "pending"},
		},
	}))
	if !ok || name != "TodoWrite" {
		t.Fatalf("MapTool(update_steps) = (%q, %v), want TodoWrite", name, ok)
	}
	var decoded struct {
		Todos []struct {
			Content string `json:"content"`
			Status  string `json:"status"`
		} `json:"todos"`
	}
	if err := json.Unmarshal(out, &decoded); err != nil {
		t.Fatal(err)
	}
	wantStatuses := []string{"completed", "in_progress", "pending", "pending", "pending"}
	if len(decoded.Todos) != len(wantStatuses) {
		t.Fatalf("todos len = %d, want %d", len(decoded.Todos), len(wantStatuses))
	}
	for i, w := range wantStatuses {
		if decoded.Todos[i].Status != w {
			t.Fatalf("todo[%d].status = %q, want %q", i, decoded.Todos[i].Status, w)
		}
	}

	// JSON-stringified steps + default_api: prefix
	encodedSteps := `[{"title":"Build","status":"done"},{"title":"Test","status":"in_progress"}]`
	if name, _, ok := MapTool("default_api:update_steps", rawArgs(t, map[string]any{"steps": encodedSteps})); !ok || name != "TodoWrite" {
		t.Fatalf("MapTool(default_api:update_steps) = (%q, %v), want TodoWrite", name, ok)
	}

	// Malformed update_steps stays unmapped
	if _, _, ok := MapTool("update_steps", rawArgs(t, map[string]any{"steps": []any{map[string]any{"title": "Bad", "status": "bogus"}}})); ok {
		t.Fatal("malformed status should not map to TodoWrite")
	}

	// Artifact write with RequestFeedback: true -> ExitPlanMode
	name, out, ok = MapTool("write_file", rawArgs(t, map[string]any{
		"Path":             "/tmp/implementation_plan.md",
		"Content":          "# Plan\n\n1. Fix parser",
		"ArtifactMetadata": map[string]any{"RequestFeedback": true, "Summary": "Plan", "UserFacing": true},
	}))
	if !ok || name != "ExitPlanMode" {
		t.Fatalf("MapTool(write_file RequestFeedback) = (%q, %v, %v)", name, out, ok)
	}
	om := outMap(t, out)
	if om["plan"] != "# Plan\n\n1. Fix parser" || om["file_path"] != "/tmp/implementation_plan.md" {
		t.Fatalf("MapTool(write_file RequestFeedback) = (%q, %+v, %v)", name, om, ok)
	}

	// Compact-export JSON-encoded ArtifactMetadata string
	name, out, ok = MapTool("default_api:edit_file", rawArgs(t, map[string]any{
		"TargetFile":       "/tmp/plan.md",
		"Replacement":      "## Updated Plan",
		"new_string":       "## Updated Plan",
		"ArtifactMetadata": `{"RequestFeedback":true}`,
	}))
	if !ok || name != "ExitPlanMode" || outMap(t, out)["plan"] != "## Updated Plan" {
		t.Fatalf("MapTool(edit_file string ArtifactMetadata) = (%q, %v, %v)", name, out, ok)
	}

	// RequestFeedback: false stays unmapped
	if _, _, ok := MapTool("write_file", rawArgs(t, map[string]any{
		"Path":             "/tmp/walkthrough.md",
		"Content":          "# Walkthrough",
		"ArtifactMetadata": map[string]any{"RequestFeedback": false},
	})); ok {
		t.Fatal("RequestFeedback: false should not map to ExitPlanMode")
	}
}

func TestMapToolArtifactEditPlanExtraction(t *testing.T) {
	cases := []struct {
		name     string
		tool     string
		args     map[string]any
		wantPlan string
		wantPath string
	}{
		{
			name: "edit_file with Replacement only",
			tool: "edit_file",
			args: map[string]any{
				"Path":             "/tmp/plan.md",
				"Target":           "## Old Plan",
				"Replacement":      "## Updated Plan",
				"ArtifactMetadata": map[string]any{"RequestFeedback": true, "Summary": "Plan update"},
			},
			wantPlan: "## Updated Plan",
			wantPath: "/tmp/plan.md",
		},
		{
			name: "edit_file with native Edits slice",
			tool: "default_api:edit_file",
			args: map[string]any{
				"Path": "/tmp/plan.md",
				"Edits": []any{
					map[string]any{"Target": "a", "Replacement": "## Part 1"},
					map[string]any{"Target": "b", "Replacement": "   "},
					map[string]any{"Target": "c", "Replacement": "## Part 2"},
				},
				"ArtifactMetadata": map[string]any{"RequestFeedback": true, "Summary": "Two sections"},
			},
			wantPlan: "## Part 1\n\n## Part 2",
			wantPath: "/tmp/plan.md",
		},
		{
			name: "edit_file with JSON-stringified Edits",
			tool: "edit_file",
			args: map[string]any{
				"Path":             "/tmp/plan.md",
				"Edits":            `[{"Target":"old","Replacement":"## Compact Edit"}]`,
				"ArtifactMetadata": `{"RequestFeedback":true,"Summary":"Compact"}`,
			},
			wantPlan: "## Compact Edit",
			wantPath: "/tmp/plan.md",
		},
		{
			name: "multi_replace_file_content with native ReplacementChunks",
			tool: "multi_replace_file_content",
			args: map[string]any{
				"TargetFile": "/tmp/plan.md",
				"ReplacementChunks": []any{
					map[string]any{"TargetContent": "x", "ReplacementContent": "## Chunk 1"},
					map[string]any{"TargetContent": "y", "ReplacementContent": "## Chunk 2"},
				},
				"ArtifactMetadata": map[string]any{"RequestFeedback": true, "Summary": "Chunks"},
			},
			wantPlan: "## Chunk 1\n\n## Chunk 2",
			wantPath: "/tmp/plan.md",
		},
		{
			name: "multi_replace_file_content with JSON-stringified ReplacementChunks",
			tool: "default_api:multi_replace_file_content",
			args: map[string]any{
				"TargetFile":        "/tmp/plan.md",
				"ReplacementChunks": `[{"TargetContent":"x","ReplacementContent":"## Compact Chunk"}]`,
				"ArtifactMetadata":  `{"RequestFeedback":true}`,
			},
			wantPlan: "## Compact Chunk",
			wantPath: "/tmp/plan.md",
		},
		{
			name: "deletion edit falls back to ArtifactMetadata Summary",
			tool: "edit_file",
			args: map[string]any{
				"Path":             "/tmp/plan.md",
				"Target":           "## Deprecated Phase",
				"Replacement":      "",
				"ArtifactMetadata": map[string]any{"RequestFeedback": true, "Summary": "Remove deprecated phase"},
			},
			wantPlan: "Remove deprecated phase",
			wantPath: "/tmp/plan.md",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			name, out, ok := MapTool(tc.tool, rawArgs(t, tc.args))
			if !ok || name != "ExitPlanMode" {
				t.Fatalf("MapTool(%q) = (%q, %v), want ExitPlanMode", tc.tool, name, ok)
			}
			got := outMap(t, out)
			if got["plan"] != tc.wantPlan {
				t.Fatalf("plan = %q, want %q", got["plan"], tc.wantPlan)
			}
			if got["file_path"] != tc.wantPath {
				t.Fatalf("file_path = %q, want %q", got["file_path"], tc.wantPath)
			}
		})
	}
}

func TestStepPairingSnapshotsPlanInfoAndErrors(t *testing.T) {
	t1 := time.Date(2026, 12, 15, 10, 0, 1, 0, time.UTC)
	t2 := time.Date(2026, 12, 15, 10, 0, 2, 0, time.UTC)
	t3 := time.Date(2026, 12, 15, 10, 0, 3, 0, time.UTC)
	t4 := time.Date(2026, 12, 15, 10, 0, 4, 0, time.UTC)

	idx := func(n int) *int { return &n }
	var p StepPairing
	// Parallel calls: slot 0 run_command, slot 1 update_steps; step 3 (slot 1) finishes before step 2 (slot 0).
	p.StartPlanner(1, idx(0), 2)
	p.Record(0, "call_1_0", "run_command", json.RawMessage(`{"CommandLine":"echo hi"}`), t1)
	p.Record(1, "call_1_1", "update_steps", json.RawMessage(`{"steps":[{"title":"Step A","status":"done"},{"title":"Step B","status":"in_progress"},{"title":"Step C","status":"skipped"}]}`), t1)

	callID, snap := p.Resolve(3, idx(2), "fallback", "", "DONE", "OK", t2)
	if callID != "call_1_1" {
		t.Fatalf("paired callID = %q, want call_1_1", callID)
	}
	if snap == nil || snap.Done != 1 || snap.Total != 3 || snap.Current != "Step B" || len(snap.Items) != 3 {
		t.Fatalf("unexpected snapshot: %+v", snap)
	}
	if snap.Items[0].ID != "todo:0" || snap.Items[0].Status != proto.PlanSnapshotItemStatusCompleted ||
		snap.Items[1].ID != "todo:1" || snap.Items[1].Status != proto.PlanSnapshotItemStatusInProgress ||
		snap.Items[2].ID != "todo:2" || snap.Items[2].Status != proto.PlanSnapshotItemStatusPending {
		t.Fatalf("unexpected snapshot items: %+v", snap.Items)
	}
	info := p.Plan()
	if info == nil || info.Done != 1 || info.Total != 3 || info.Current != "Step B" || !info.At.Equal(t2) ||
		len(info.Items) != 3 || info.Items[2].Status != proto.PlanStepSkipped {
		t.Fatalf("unexpected PlanInfo: %+v", info)
	}

	// Failed/rejected update_steps must NOT emit a snapshot or overwrite/clear PlanInfo.
	p.Reset()
	p.StartPlanner(4, idx(3), 1)
	p.Record(0, "call_4_0", "update_steps", json.RawMessage(`{"steps":[]}`), t3)
	if _, failedSnap := p.Resolve(5, idx(4), "fallback", "rejected", "ERROR", "rejected", t3); failedSnap != nil {
		t.Fatalf("failed call emitted snapshot: %+v", failedSnap)
	}
	if _, jsonErrSnap := p.Resolve(5, idx(4), "fallback", "", "DONE", `{"success":false,"error":"bad"}`, t3); jsonErrSnap != nil {
		t.Fatalf("JSON failure emitted snapshot: %+v", jsonErrSnap)
	}
	if p.Plan() == nil || p.Plan().Total != 3 {
		t.Fatalf("failed call altered PlanInfo: %+v", p.Plan())
	}

	// Confirmed empty update_steps emits an empty PlanSnapshot and clears PlanInfo.
	p.Reset()
	p.StartPlanner(6, idx(5), 1)
	p.Record(0, "call_6_0", "update_steps", json.RawMessage(`{"steps":"[]"}`), t4)
	callID, clearSnap := p.Resolve(7, idx(6), "fallback", "", "DONE", "OK", t4)
	if callID != "call_6_0" || clearSnap == nil || clearSnap.Total != 0 || clearSnap.Items == nil || len(clearSnap.Items) != 0 {
		t.Fatalf("clear call = (%q, %+v), want empty non-nil snapshot", callID, clearSnap)
	}
	if p.Plan() != nil {
		t.Fatalf("confirmed empty update_steps did not clear PlanInfo: %+v", p.Plan())
	}

	// Nil slot at index 0 must not shift index 1's call onto an orphan result at seq planner+1.
	p.Reset()
	p.StartPlanner(10, idx(9), 2)
	p.Record(1, "call_10_1", "update_steps", json.RawMessage(`{"steps":[{"title":"Real","status":"in_progress"}]}`), t4)
	if gotID, gotSnap := p.Resolve(11, idx(10), "orphan", "", "DONE", "OK", t4); gotID != "orphan" || gotSnap != nil {
		t.Fatalf("nil slot result = (%q, %+v), want orphan/nil", gotID, gotSnap)
	}
	if gotID, gotSnap := p.Resolve(12, idx(11), "orphan", "", "DONE", "OK", t4); gotID != "call_10_1" || gotSnap == nil || gotSnap.Current != "Real" {
		t.Fatalf("sibling slot result = (%q, %+v), want call_10_1/Real", gotID, gotSnap)
	}
}

func TestSnapshotAndLineBounds(t *testing.T) {
	steps := make([]any, 0, proto.PlanSnapshotItemsMax+5)
	longTitle := strings.Repeat("é", proto.PlanSnapshotTextMaxRunes+10)
	for i := range proto.PlanSnapshotItemsMax + 5 {
		title := longTitle
		status := "pending"
		if i == 0 {
			status = "done"
		} else if i == 1 {
			status = "in_progress"
		}
		steps = append(steps, map[string]any{"title": title, "status": status})
	}
	parsed, ok := ParseRaw(mustJSON(t, map[string]any{"steps": steps}))
	if !ok {
		t.Fatal("ParseArgs failed")
	}
	snap := parsed.Snapshot()
	if snap.Total != proto.PlanSnapshotItemsMax+5 || snap.Done != 1 || len(snap.Items) != proto.PlanSnapshotItemsMax {
		t.Fatalf("bounds mismatch: total=%d done=%d items=%d", snap.Total, snap.Done, len(snap.Items))
	}
	if r := []rune(snap.Items[0].Subject); len(r) != proto.PlanSnapshotTextMaxRunes || r[len(r)-1] != '…' {
		t.Fatalf("subject rune len = %d, last = %q", len(r), r[len(r)-1])
	}
	if r := []rune(snap.Current); len(r) != proto.PlanCurrentMaxRunes || r[len(r)-1] != '…' {
		t.Fatalf("current rune len = %d, last = %q", len(r), r[len(r)-1])
	}
}

func mustJSON(t *testing.T, v any) json.RawMessage {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestFresherPicksMissingOrNewerPlan(t *testing.T) {
	t1 := time.Date(2026, 12, 15, 10, 0, 0, 0, time.UTC)
	t2 := t1.Add(time.Minute)
	older := &proto.PlanInfo{Done: 1, Total: 3, Current: "Step 2", At: t1}
	newer := &proto.PlanInfo{Done: 2, Total: 3, Current: "Step 3", At: t2}

	if got := Fresher(nil, nil); got != nil {
		t.Fatalf("Fresher(nil, nil) = %+v, want nil", got)
	}
	if got := Fresher(older, nil); got != older {
		t.Fatalf("Fresher(older, nil) = %+v, want older", got)
	}
	got := Fresher(nil, older)
	if got == nil || got == older || got.Current != "Step 2" {
		t.Fatalf("Fresher(nil, older) should clone older, got %+v", got)
	}
	got = Fresher(older, newer)
	if got == nil || got == newer || got.Done != 2 || got.Current != "Step 3" {
		t.Fatalf("Fresher(older, newer) = %+v, want cloned newer", got)
	}
	if got := Fresher(newer, older); got != newer {
		t.Fatalf("Fresher(newer, older) = %+v, want newer unchanged", got)
	}
}

func TestResultSucceededCortexStepStatus(t *testing.T) {
	for _, tc := range []struct {
		status string
		want   bool
	}{
		{"", true},
		{"DONE", true},
		{"done", true},
		{"FINISHED", true},
		{"finished", true},
		{"CORTEX_STEP_STATUS_DONE", true},
		{"cortex_step_status_done", true},
		{"CORTEX_STEP_STATUS_FINISHED", true},
		{"cortex_step_status_finished", true},
		{"CORTEX_STEP_STATUS_", false},
		{"CORTEX_STEP_STATUS_ERROR", false},
		{"CORTEX_STEP_STATUS_RUNNING", false},
		{"CORTEX_STEP_STATUS_CANCELED", false},
	} {
		if got := ResultSucceeded("", tc.status, "OK"); got != tc.want {
			t.Fatalf("ResultSucceeded(%q) = %v, want %v", tc.status, got, tc.want)
		}
	}

	idx := func(n int) *int { return &n }
	t1 := time.Date(2026, 12, 16, 10, 0, 1, 0, time.UTC)
	t2 := time.Date(2026, 12, 16, 10, 0, 2, 0, time.UTC)
	var p StepPairing
	p.StartPlanner(1, idx(0), 1)
	p.Record(0, "call_1_0", "update_steps", json.RawMessage(`{"steps":[{"title":"Verify","status":"in_progress"}]}`), t1)
	callID, snap := p.Resolve(2, idx(1), "fallback", "", "CORTEX_STEP_STATUS_DONE", "OK", t2)
	if callID != "call_1_0" || snap == nil || snap.Total != 1 || snap.Current != "Verify" {
		t.Fatalf("Resolve(CORTEX_STEP_STATUS_DONE) = (%q, %+v), want call_1_0/Verify", callID, snap)
	}
	if info := p.Plan(); info == nil || info.Total != 1 || info.Current != "Verify" {
		t.Fatalf("Plan() after CORTEX_STEP_STATUS_DONE = %+v", info)
	}
}
