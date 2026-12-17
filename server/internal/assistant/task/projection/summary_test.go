package projection

import (
	"encoding/json"
	"reflect"
	"testing"
	"time"

	todoview "github.com/nwverse/persona/server/internal/assistant/todo/projection"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestCountUsesTheProjectedCorePhase(t *testing.T) {
	done := time.Date(2026, 9, 1, 0, 0, 0, 0, time.UTC)
	decision := assistantwire.TodoSummary{
		Phase: assistantwire.TodoPhaseNeedsYou, Section: assistantwire.TodoListSectionNeedsYou,
	}
	ready := assistantwire.TodoSummary{Phase: assistantwire.TodoPhaseReady}
	waiting := assistantwire.TodoSummary{Phase: assistantwire.TodoPhaseWaiting}
	gate := &assistantwire.TodoWait{Kind: assistantwire.TodoWaitKindExternalEvent}
	// A failed start its supervisor cancelled before #5322 closed one at the review: the view reads it cancelled (#24264).
	cancelledStart := todoview.Facts{DoneAt: &done, StartError: "Worker did not start", Supervision: &todoview.Supervision{
		Supervisor: "conv", State: "cancelled", Reviews: []todoview.Review{{At: done.Add(time.Minute), Verdict: "cancelled"}}}}
	for _, tc := range []struct {
		name     string
		facts    todoview.Facts
		view     assistantwire.TodoSummary
		wait     *assistantwire.TodoWait
		wantWait assistantwire.TaskWaitKind
		phase    assistantwire.CoreTaskPhase
		counts   assistantwire.TaskListCounts
	}{
		{
			name: "deferred decision",
			view: assistantwire.TodoSummary{
				Phase: assistantwire.TodoPhaseNeedsYou, Section: assistantwire.TodoListSectionCanWait, Reason: assistantwire.TodoReasonCanWait,
			},
			phase: assistantwire.CoreTaskPhaseNeedsYou, counts: assistantwire.TaskListCounts{Open: 1, NeedsYou: 1},
		},
		{
			name: "awaits reply",
			view: assistantwire.TodoSummary{
				Phase: assistantwire.TodoPhaseNeedsYou, Section: assistantwire.TodoListSectionCanWait, Reason: assistantwire.TodoReasonAwaitsReply,
			},
			phase: assistantwire.CoreTaskPhaseNeedsYou, counts: assistantwire.TaskListCounts{Open: 1, NeedsYou: 1},
		},
		{
			name: "supervisor review", view: decision,
			facts: todoview.Facts{Supervision: &todoview.Supervision{State: "pending_review"}},
			phase: assistantwire.CoreTaskPhaseWorking, counts: assistantwire.TaskListCounts{Open: 1},
		},
		{
			name: "owner verification", view: waiting, wait: gate,
			facts: todoview.Facts{Supervision: &todoview.Supervision{State: "user_check"}},
			phase: assistantwire.CoreTaskPhasePendingReview, counts: assistantwire.TaskListCounts{Open: 1, NeedsYou: 1},
		},
		{
			name: "finished run", view: ready,
			phase: assistantwire.CoreTaskPhaseIdle, counts: assistantwire.TaskListCounts{Open: 1},
		},
		{
			name: "dependency wait", view: waiting, wait: gate, wantWait: assistantwire.TaskWaitKindDependency,
			phase: assistantwire.CoreTaskPhaseWaiting, counts: assistantwire.TaskListCounts{Open: 1},
		},
		{
			name: "unseen delivery", view: decision,
			facts: todoview.Facts{DoneAt: &done},
			phase: assistantwire.CoreTaskPhaseDone, counts: assistantwire.TaskListCounts{Closed: 1},
		},
		{
			name: "closed with an old wait and verification request", view: waiting, wait: gate,
			facts: todoview.Facts{DoneAt: &done, Supervision: &todoview.Supervision{State: "user_check"}},
			phase: assistantwire.CoreTaskPhaseDone, counts: assistantwire.TaskListCounts{Closed: 1},
		},
		{
			name: "cancelled", view: waiting, wait: gate,
			facts: todoview.Facts{DoneAt: &done, CancelledAt: &done},
			phase: assistantwire.CoreTaskPhaseCancelled, counts: assistantwire.TaskListCounts{Closed: 1},
		},
		{
			name: "failed start its supervisor cancelled", view: todoview.View(cancelledStart, done.Add(30*24*time.Hour)),
			facts: cancelledStart,
			phase: assistantwire.CoreTaskPhaseCancelled, counts: assistantwire.TaskListCounts{Closed: 1},
		},
		{
			name: "failed start", view: decision,
			facts: todoview.Facts{DoneAt: &done, StartError: "Worker did not start"},
			phase: assistantwire.CoreTaskPhaseNeedsYou, counts: assistantwire.TaskListCounts{Open: 1, NeedsYou: 1},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			summary := Summary("assistant", &tc.facts, tc.view, tc.wait, tc.wait != nil)
			var counts assistantwire.TaskListCounts
			Count(&counts, summary.Phase)
			if summary.Phase != tc.phase || counts != tc.counts {
				t.Fatalf("phase = %q, counts = %+v, want %q and %+v", summary.Phase, counts, tc.phase, tc.counts)
			}
			if tc.wantWait == "" && summary.Wait != nil || tc.wantWait != "" && (summary.Wait == nil || summary.Wait.Kind != tc.wantWait) {
				t.Fatalf("wait = %+v, want wait kind %q", summary.Wait, tc.wantWait)
			}
		})
	}
}

// An idle task says why it is idle, so stopped work does not read "not started"; since comes only from stored facts
// (#24266).
func TestIdleSaysWhy(t *testing.T) {
	at := time.Date(2026, 11, 11, 9, 0, 0, 0, time.UTC)
	todo := assistantwire.TodoSummary{Phase: assistantwire.TodoPhaseTodo, Section: assistantwire.TodoListSectionTodo, Reason: assistantwire.TodoReasonRest}
	linked := []todoview.Agent{{MachineID: "box", SessionID: "s1"}}
	for _, tc := range []struct {
		name  string
		facts todoview.Facts
		view  assistantwire.TodoSummary
		want  *assistantwire.CoreTaskIdle
	}{
		{name: "nothing yet", view: todo,
			want: &assistantwire.CoreTaskIdle{Reason: assistantwire.CoreTaskIdleReasonNotStarted}},
		{name: "failed start past its 48 hours", facts: todoview.Facts{DoneAt: &at, StartError: "no such directory"}, view: todo,
			want: &assistantwire.CoreTaskIdle{Reason: assistantwire.CoreTaskIdleReasonStartFailed, Since: at}},
		{name: "queued", facts: todoview.Facts{StartQueuedAt: at},
			view: assistantwire.TodoSummary{Phase: assistantwire.TodoPhaseTodo, Reason: assistantwire.TodoReasonQueued},
			want: &assistantwire.CoreTaskIdle{Reason: assistantwire.CoreTaskIdleReasonQueued, Since: at}},
		{name: "computer away, no stored time", facts: todoview.Facts{Agents: linked, OrphanReason: "offline"}, view: todo,
			want: &assistantwire.CoreTaskIdle{Reason: assistantwire.CoreTaskIdleReasonComputerOffline}},
		{name: "Agents gone", facts: todoview.Facts{Agents: linked, OrphanReason: "closed", OrphanSince: at}, view: todo,
			want: &assistantwire.CoreTaskIdle{Reason: assistantwire.CoreTaskIdleReasonStopped, Since: at}},
		{name: "finished turn nobody closed", facts: todoview.Facts{Agents: linked},
			view: assistantwire.TodoSummary{Phase: assistantwire.TodoPhaseReady, Reason: assistantwire.TodoReasonFinishedUnseen, Since: at},
			want: &assistantwire.CoreTaskIdle{Reason: assistantwire.CoreTaskIdleReasonFinished, Since: at}},
		{name: "worked and stopped", facts: todoview.Facts{Agents: linked, Sessions: []proto.Session{{MachineID: "box", SessionID: "s1", UpdatedAt: at}}}, view: todo,
			want: &assistantwire.CoreTaskIdle{Reason: assistantwire.CoreTaskIdleReasonStopped, Since: at}},
		{name: "put off to Someday", facts: todoview.Facts{Agents: linked},
			view: assistantwire.TodoSummary{Phase: assistantwire.TodoPhaseSomeday}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := Summary("assistant", &tc.facts, tc.view, nil, false)
			if got.Phase != assistantwire.CoreTaskPhaseIdle || !reflect.DeepEqual(got.Idle, tc.want) {
				t.Fatalf("phase %s idle %+v, want idle %+v", got.Phase, got.Idle, tc.want)
			}
		})
	}
	working := Summary("assistant", &todoview.Facts{Agents: linked}, assistantwire.TodoSummary{Phase: assistantwire.TodoPhaseWorking}, nil, false)
	if working.Idle != nil {
		t.Fatalf("working task says why it is idle: %+v", working.Idle)
	}
}

func TestSummaryShowsFailedSupervisedStartAsIdle(t *testing.T) {
	failedAt := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name  string
		state *assistantwire.TodoDisplayState
	}{
		{name: "legacy"},
		{name: "canonical", state: &assistantwire.TodoDisplayState{
			Lifecycle: "open", ExecutionState: "start_failed", Section: "needs_you",
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			facts := todoview.Facts{
				CreatedAt: failedAt.Add(-time.Hour), UpdatedAt: failedAt, DoneAt: &failedAt, StartError: "Agent did not start",
				Canonical: tc.state, Supervision: &todoview.Supervision{Supervisor: "owner"},
			}
			want := &assistantwire.CoreTaskIdle{Reason: assistantwire.CoreTaskIdleReasonStartFailed, Since: failedAt}
			check := func(now time.Time) {
				t.Helper()
				summary := Summary("assistant", &facts, todoview.View(facts, now), nil, false)
				if summary.Phase != assistantwire.CoreTaskPhaseIdle || !reflect.DeepEqual(summary.Idle, want) {
					t.Errorf("phase = %q, idle = %+v, want idle %+v", summary.Phase, summary.Idle, want)
				}
			}
			check(failedAt.Add(time.Minute))
			facts.Supervision.State = "pending_review"
			check(failedAt.Add(49 * time.Hour))
		})
	}
}

func TestSummaryUsesCurrentExecutionAfterAFailedStart(t *testing.T) {
	now := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	failedAt := now.Add(-time.Hour)
	for _, tc := range []struct {
		name      string
		execution assistantwire.TodoExecutionCode
		section   assistantwire.TodoDisplaySection
		phase     assistantwire.CoreTaskPhase
		idle      *assistantwire.CoreTaskIdle
	}{
		{"queued retry", "queued", "todo", assistantwire.CoreTaskPhaseIdle,
			&assistantwire.CoreTaskIdle{Reason: assistantwire.CoreTaskIdleReasonQueued, Since: now}},
		{"running retry", "running", "working", assistantwire.CoreTaskPhaseWorking, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			facts := todoview.Facts{StartError: "Previous Agent did not start", DoneAt: &failedAt, UpdatedAt: now,
				Canonical: &assistantwire.TodoDisplayState{Lifecycle: "open", ExecutionState: tc.execution, Section: tc.section}}
			summary := Summary("assistant", &facts, todoview.View(facts, now), nil, false)
			if summary.Phase != tc.phase || !reflect.DeepEqual(summary.Idle, tc.idle) {
				t.Fatalf("phase = %q, idle = %+v, want %q %+v", summary.Phase, summary.Idle, tc.phase, tc.idle)
			}
		})
	}
}

// A to-do the assistant saved with an outside wait ("waiting for the deploy") reads on the Tasks page as Waiting with
// what it waits for, the way the page words it ("Waiting · the deploy"), not as Open.
func TestSummaryShowsTheRecordedExternalWait(t *testing.T) {
	now := time.Date(2026, 12, 9, 9, 0, 0, 0, time.UTC)
	facts := todoview.Facts{ID: "todo_release", Title: "Release check", CreatedAt: now.Add(-time.Hour), UpdatedAt: now.Add(-time.Hour),
		WaitingKind: "external", WaitingOn: "the deploy"}
	got := Summary("assistant", &facts, todoview.View(facts, now), todoview.Wait(facts, now), false)
	want := &assistantwire.CoreTaskWait{Kind: assistantwire.TaskWaitKindExternal, Reason: "the deploy"}
	if got.Phase != assistantwire.CoreTaskPhaseWaiting || got.Idle != nil || !reflect.DeepEqual(got.Wait, want) {
		t.Fatalf("summary = %+v (wait %+v), want waiting on %+v", got, got.Wait, want)
	}
	facts.WaitingKind, facts.WaitingOn = "", ""
	if open := Summary("assistant", &facts, todoview.View(facts, now), todoview.Wait(facts, now), false); open.Phase != assistantwire.CoreTaskPhaseIdle || open.Wait != nil {
		t.Fatalf("with no wait recorded: %+v", open)
	}
}

// The additive scalar fields carry the same objective facts the rich To-dos read exposes, so consumers can migrate
// off /todos without a lossy projection (#34278, Plan C).
func TestSummaryProjectsAdditiveFields(t *testing.T) {
	created := time.Date(2026, 12, 1, 10, 0, 0, 0, time.FixedZone("UTC+2", 2*3600))
	done := time.Date(2026, 12, 2, 11, 30, 0, 0, time.UTC)
	cancelled := time.Date(2026, 12, 3, 9, 0, 0, 0, time.UTC)
	due := time.Date(2026, 12, 4, 8, 15, 0, 0, time.UTC)
	facts := todoview.Facts{
		ID: "todo_x", Title: "Ship it", CreatedAt: created, DoneAt: &done, CancelledAt: &cancelled, DueAt: &due,
		Project: "proj-backend", EffectiveDirectionID: "dir_growth", EffectiveDirectionName: "Growth",
		Ask: &todoview.Ask{Question: "Approve?"},
	}
	got := Summary("assistant", &facts, assistantwire.TodoSummary{Phase: assistantwire.TodoPhaseNeedsYou}, nil, false)
	if !got.CreatedAt.Equal(created.UTC()) {
		t.Errorf("created_at = %v, want %v UTC", got.CreatedAt, created.UTC())
	}
	if !got.DoneAt.Equal(done) || !got.CancelledAt.Equal(cancelled) || !got.DueAt.Equal(due) {
		t.Errorf("times = done %v cancelled %v due %v", got.DoneAt, got.CancelledAt, got.DueAt)
	}
	if got.Project != "proj-backend" || got.EffectiveDirectionID != "dir_growth" || got.EffectiveDirectionName != "Growth" {
		t.Errorf("labels = project %q dir %q name %q", got.Project, got.EffectiveDirectionID, got.EffectiveDirectionName)
	}
	if !got.AskPending {
		t.Error("ask_pending = false, want true when facts carry an open ask")
	}

	raw, err := json.Marshal(got)
	if err != nil {
		t.Fatal(err)
	}
	var wire map[string]any
	if err := json.Unmarshal(raw, &wire); err != nil {
		t.Fatal(err)
	}
	for key, want := range map[string]any{
		"created_at": "2026-12-01T08:00:00Z", "done_at": done.Format(time.RFC3339),
		"cancelled_at": cancelled.Format(time.RFC3339), "due_at": due.Format(time.RFC3339),
		"project": "proj-backend", "effective_direction_id": "dir_growth",
		"effective_direction_name": "Growth", "ask_pending": true,
	} {
		if wire[key] != want {
			t.Errorf("wire[%q] = %v, want %v", key, wire[key], want)
		}
	}
}

// Empty optional scalars stay absent on the wire: the fields are additive omitempty/omitzero and must not introduce
// zero values or the year-one time.
func TestSummaryOmitsEmptyAdditiveFields(t *testing.T) {
	got := Summary("assistant", &todoview.Facts{ID: "todo_y", Title: "Plain"}, assistantwire.TodoSummary{Phase: assistantwire.TodoPhaseTodo}, nil, false)
	if !got.CreatedAt.IsZero() || !got.DoneAt.IsZero() || !got.CancelledAt.IsZero() || !got.DueAt.IsZero() {
		t.Fatalf("optional times should be zero: %+v", got)
	}
	if got.Project != "" || got.EffectiveDirectionID != "" || got.EffectiveDirectionName != "" || got.AskPending {
		t.Fatalf("optional scalars should be empty: %+v", got)
	}
	raw, err := json.Marshal(got)
	if err != nil {
		t.Fatal(err)
	}
	var wire map[string]any
	if err := json.Unmarshal(raw, &wire); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"created_at", "done_at", "cancelled_at", "due_at", "project", "effective_direction_id", "effective_direction_name", "ask_pending"} {
		if _, ok := wire[key]; ok {
			t.Errorf("wire should omit %q, got %v", key, wire[key])
		}
	}
}

// WithoutEffectiveDirections is the extension-list visibility gate: it removes only the resolved direction pair and
// leaves the other additive fields intact.
func TestWithoutEffectiveDirectionsHidesOnlyDirection(t *testing.T) {
	got := Summary("assistant", &todoview.Facts{
		ID: "todo_dir", Title: "Dir", Project: "proj", EffectiveDirectionID: "dir_growth",
		EffectiveDirectionName: "Growth", Ask: &todoview.Ask{Question: "?"},
	}, assistantwire.TodoSummary{Phase: assistantwire.TodoPhaseNeedsYou}, nil, false)
	hidden := WithoutEffectiveDirections(got)
	if hidden.EffectiveDirectionID != "" || hidden.EffectiveDirectionName != "" {
		t.Fatalf("direction pair not cleared: %+v", hidden)
	}
	if hidden.Project != "proj" || !hidden.AskPending || hidden.ID != got.ID {
		t.Fatalf("other fields changed: %+v vs %+v", hidden, got)
	}
	if got.EffectiveDirectionID == "" {
		t.Fatal("input summary was mutated by the value receiver")
	}
	raw, err := json.Marshal(hidden)
	if err != nil {
		t.Fatal(err)
	}
	var wire map[string]any
	if err := json.Unmarshal(raw, &wire); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"effective_direction_id", "effective_direction_name"} {
		if _, ok := wire[key]; ok {
			t.Errorf("wire should omit %q after hiding, got %v", key, wire[key])
		}
	}
	if wire["project"] != "proj" || wire["ask_pending"] != true {
		t.Errorf("non-direction fields lost on wire: %v", wire)
	}
}

// Fingerprint is the moved root digest and must cover the new fields so a projection change invalidates revisions.
func TestFingerprintCoversAdditiveFields(t *testing.T) {
	base := Summary("assistant", &todoview.Facts{ID: "todo_z", Title: "T"}, assistantwire.TodoSummary{Phase: assistantwire.TodoPhaseTodo}, nil, false)
	withProject := base
	withProject.Project = "proj"
	withAsk := base
	withAsk.AskPending = true
	if Fingerprint(base) == Fingerprint(withProject) {
		t.Error("fingerprint unchanged when project changes")
	}
	if Fingerprint(base) == Fingerprint(withAsk) {
		t.Error("fingerprint unchanged when ask_pending changes")
	}
	if Fingerprint(base) != Fingerprint(base) {
		t.Error("fingerprint is not deterministic")
	}
}
