package integration_test

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/db"
)

// parkWatchStore makes the stale-accept fake store satisfy the watch durable
// storage gate. Watch observation itself is unavailable in the fake fleet, and
// preflight treats an unavailable node as a polling-retry condition, so the
// park still commits.
func (s *staleAcceptStore) PutParkWatch(context.Context, db.ParkWatchRow) error { return nil }
func (s *staleAcceptStore) ClaimParkWatches(context.Context, time.Time) ([]db.ParkWatchRow, error) {
	return nil, nil
}
func (s *staleAcceptStore) FinishParkWatch(context.Context, db.ParkWatchRow) (bool, error) {
	return true, nil
}
func (s *staleAcceptStore) ParkWatchApproved(context.Context, string, string) (bool, error) {
	return true, nil
}
func (s *staleAcceptStore) ApproveParkWatch(context.Context, string, string, string, time.Time) error {
	return nil
}
func (s *staleAcceptStore) ControlParkWatch(context.Context, string, time.Time, bool, time.Time) (bool, error) {
	return false, nil
}

// #33827: a maintenance compaction edge can leave resumed_at before the task
// is parked on a file watch. A later supervisor-requested confirmation round
// is judged but the watch-park short-circuit used to skip every clearing path,
// so task_review accepted was refused forever with "new round of work". The
// judged confirmation round must reconcile the stale marker and accept.
func TestStaleAcceptAfterWatchParkCompactionMarkerAndConfirmation(t *testing.T) {
	s, hub, todoID, sid := setupSupervisedStaleEnv(t, `{"verdict":"done","reason":"round one done"}`)
	ctx := t.Context()
	ref := assistant.SessionRef{MachineID: "box", SessionID: sid}

	// Round 1 finishes and enters pending_review.
	s.TurnStarted(ctx, ref)
	runDoneCheck(t, s, todoID)
	if got := readStaleTodo(t, s, todoID); got.Supervision.State != "pending_review" || got.Supervision.ResumedAt != nil {
		t.Fatalf("after round 1: %+v", got.Supervision)
	}

	// A maintenance/compaction working edge starts round 2 and stamps resumed_at.
	s.TurnStarted(ctx, ref)
	if got := readStaleTodo(t, s, todoID); got.Supervision.ResumedAt == nil {
		t.Fatalf("compaction edge should stamp resumed_at: %+v", got.Supervision)
	}

	// The supervisor parks on a watch. The park commit keeps the pre-park marker
	// (parked reviews do not clear resumed_at), matching the field incident.
	parkArgs := map[string]any{
		"todo_id":    todoID,
		"verdict":    "parked",
		"reason":     "Wait for the watched file to change",
		"until":      "1h",
		"waiting_on": "external_event",
		"evidence": map[string]any{
			"kind":       "watch",
			"target":     "STATE-TABLE.md",
			"wake":       "the file changes",
			"next_actor": "external",
			"watch": map[string]any{
				"machine":    "box",
				"command":    "stat -c %Y /tmp/state-table.md",
				"trigger":    "changed",
				"interval_s": 60,
				"timeout_s":  10,
			},
		},
	}
	if res, err := runToolOn(t, s, "server", "main0001", "task_review", parkArgs); err != nil {
		t.Fatalf("watch park failed: %v (%s)", err, res)
	}
	got := readStaleTodo(t, s, todoID)
	if got.Supervision.State != "parked" || got.Supervision.ResumedAt == nil {
		t.Fatalf("watch park should retain the pre-park marker: %+v", got.Supervision)
	}

	// Accept is refused while the fossil marker stands.
	if res, err := runToolOn(t, s, "server", "main0001", "task_review", map[string]any{
		"todo_id": todoID, "verdict": "accepted", "note": "LGTM", "checks": acceptChecks(),
	}); err == nil || !strings.Contains(err.Error(), "new round of work") {
		t.Fatalf("expected fossil-marker refusal, got res=%q err=%v", res, err)
	}

	// The supervisor asks for a one-line confirmation; the worker answers with
	// no new work and the round is judged not_done. The watch-park branch must
	// still reconcile resumed_at.
	hub.setJudge(`{"verdict":"not_done","reason":"confirmation only, no new deliverable"}`, false)
	s.TurnStarted(ctx, ref)
	runDoneCheck(t, s, todoID)
	if got := readStaleTodo(t, s, todoID); got.Supervision.ResumedAt != nil {
		t.Fatalf("judged confirmation round must clear the stale marker: %+v", got.Supervision)
	}

	// The acceptance answering the supervision record now commits.
	if res, err := runToolOn(t, s, "server", "main0001", "task_review", map[string]any{
		"todo_id": todoID, "verdict": "accepted", "note": "Confirmed no new work; criteria met", "checks": acceptChecks(),
	}); err != nil {
		t.Fatalf("accept after confirmation failed: %v (%s)", err, res)
	}
	if cur := readStaleTodo(t, s, todoID); cur.DoneAt == nil || cur.Supervision.State != "accepted" {
		t.Fatalf("accept did not close the todo: %+v", cur)
	}
}
