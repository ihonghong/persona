package integration_test

import (
	"context"
	"encoding/json"
	"net/http"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/devices"
	"github.com/nwverse/persona/server/internal/proto"
)

// watchDeadlockHub is a settle hub whose WatchCheck result is armed by the test.
type watchDeadlockHub struct {
	*settleIntegrationHub
	watchExit atomic.Int32
}

func (h *watchDeadlockHub) DeviceCall(ctx context.Context, p assistant.DeviceCall) (json.RawMessage, error) {
	if p.Method == proto.MethodWatchCheck {
		res := proto.RoutineCheckResult{
			ExitCode:   int(h.watchExit.Load()),
			OutputHash: "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef",
			Summary:    "observed",
		}
		b, _ := json.Marshal(res)
		return b, nil
	}
	return h.settleIntegrationHub.DeviceCall(ctx, p)
}

// watchDeadlockDevices routes node calls to the controllable hub and announces watch support.
type watchDeadlockDevices struct {
	*settleIntegrationDevices
	wdHub *watchDeadlockHub
}

func (d *watchDeadlockDevices) NodeAnnounced(string, string) bool { return true }

func (d *watchDeadlockDevices) CallNode(ctx context.Context, machine, method string, raw json.RawMessage) (json.RawMessage, error) {
	return d.wdHub.DeviceCall(ctx, assistant.DeviceCall{Device: machine, Method: method, Params: raw})
}

func setupWatchDeadlockEnv(t *testing.T) (*assistant.Service, *watchDeadlockHub, string, string) {
	t.Helper()
	database := openIsolatedManagerDB(t)
	ctx := t.Context()
	if err := database.PutSetting(ctx, "assistant", map[string]any{
		"machine_id":              "server",
		"main":                    "main0001",
		"done_delay_ms":           1,
		"park_watch_auto_approve": true,
	}); err != nil {
		t.Fatal(err)
	}
	base := newSettleIntegrationHub(t, `{"verdict":"done","reason":"round two done"}`)
	hub := &watchDeadlockHub{settleIntegrationHub: base}
	hub.watchExit.Store(1) // disarmed: an exit-1 watch does not hit want-exit-0
	hub.setSessions("server", proto.Session{
		SessionID: "main0001", MachineID: "server", Assistant: true,
		Status: proto.StatusIdle, State: proto.StateIdle, Cwd: "/home/u/.persona/assistant",
	})
	const sid = "wrk-watch-1"
	now := time.Now().UTC()
	hub.setSessions("box", proto.Session{
		SessionID: sid, MachineID: "box", Agent: "claude",
		Status: proto.StatusIdle, State: proto.StateIdle, Cwd: "/code/app",
		Capabilities: &proto.SessionCapabilities{Read: true, Send: true}, UpdatedAt: now, Rev: 10,
	})
	hub.setItems(sid, closedCodexItems(now, "turn-1", "Round one done.")...)
	baseDevs := &settleIntegrationDevices{Devices: devices.New(devices.Options{}), hub: hub.settleIntegrationHub}
	devs := &watchDeadlockDevices{settleIntegrationDevices: baseDevs, wdHub: hub}
	s := assistant.New(assistant.Options{
		Hub: hub, Devices: devs, Store: func() assistant.Store { return database }, Logf: safeTestLogf(t),
	})
	t.Cleanup(s.Close)
	if _, err := runToolOn(t, s, "server", "main0001", "agent_send", map[string]any{
		"machine": "box", "session_id": sid, "text": "Fix the bug",
		"task": map[string]any{"title": "Fix bug", "done_when": []string{"tests pass"}},
	}); err != nil {
		t.Fatalf("agent_send adopt: %v", err)
	}
	todoID := waitTodoIDIn(t, s)
	return s, hub, todoID, sid
}

func waitTodoIDIn(t *testing.T, s *assistant.Service) string {
	t.Helper()
	code, body := resumeHTTPJSON(t, s, http.MethodGet, "/api/v1/todos", nil)
	if code != http.StatusOK {
		t.Fatalf("GET todos = %d: %s", code, body)
	}
	var list struct {
		Todos []staleTodoDetail `json:"todos"`
	}
	if err := json.Unmarshal(body, &list); err != nil || len(list.Todos) != 1 {
		t.Fatalf("expected 1 todo, body=%s err=%v", body, err)
	}
	return list.Todos[0].ID
}

// parkAtOf returns the latest review's At (the park round timestamp) for the watch control endpoint.
func parkAtOf(t *testing.T, s *assistant.Service, todoID string) time.Time {
	t.Helper()
	got := readStaleTodo(t, s, todoID)
	if len(got.Supervision.Reviews) == 0 {
		t.Fatal("no reviews")
	}
	at, err := time.Parse(time.RFC3339Nano, got.Supervision.Reviews[len(got.Supervision.Reviews)-1].At)
	if err != nil {
		at, err = time.Parse(time.RFC3339, got.Supervision.Reviews[len(got.Supervision.Reviews)-1].At)
		if err != nil {
			t.Fatalf("parse park at %q: %v", got.Supervision.Reviews[len(got.Supervision.Reviews)-1].At, err)
		}
	}
	return at
}

// TestWatchWakePendingReviewReconcilesFossilResumedAt is the red-to-green regression for the Hub recovery deadlock:
// a watch-parked task keeps resumed_at across the park and the parked round's judgment (the watch-park judgment
// short-circuit). The watch fires and the wake moves the task to pending_review without clearing the marker. The old
// state gate made recoverUnjudgedResumed skip forever in pending_review, permanently refusing accepted. Recovery must
// reconcile the fossil marker and acceptance must commit.
func TestWatchWakePendingReviewReconcilesFossilResumedAt(t *testing.T) {
	restore := assistant.SetSuperviseTimings(10*time.Millisecond, 50*time.Millisecond, 50*time.Millisecond)
	t.Cleanup(restore)

	s, hub, todoID, sid := setupWatchDeadlockEnv(t)
	ctx := t.Context()
	ref := assistant.SessionRef{MachineID: "box", SessionID: sid}

	s.TurnStarted(ctx, ref)
	runDoneCheck(t, s, todoID)
	if got := readStaleTodo(t, s, todoID); got.Supervision.State != "pending_review" || got.Supervision.ResumedAt != nil {
		t.Fatalf("round 1: %+v", got.Supervision)
	}

	s.TurnStarted(ctx, ref)
	if got := readStaleTodo(t, s, todoID); got.Supervision.ResumedAt == nil {
		t.Fatalf("round 2 start should stamp resumed_at: %+v", got.Supervision)
	}

	parkArgs := map[string]any{
		"todo_id":    todoID,
		"verdict":    "parked",
		"reason":     "Wait for the deploy",
		"until":      "1h",
		"waiting_on": "external_event",
		"evidence": map[string]any{
			"kind":       "watch",
			"target":     "DEPLOY.md",
			"wake":       "the deploy finishes",
			"next_actor": "external",
			"watch": map[string]any{
				"machine":    "box",
				"command":    "stat -c %Y /tmp/deploy.md",
				"trigger":    "exit_code",
				"exit_code":  0,
				"interval_s": 60,
				"timeout_s":  10,
			},
		},
	}
	if res, err := runToolOn(t, s, "server", "main0001", "task_review", parkArgs); err != nil {
		t.Fatalf("watch park: %v (%s)", err, res)
	}
	if got := readStaleTodo(t, s, todoID); got.Supervision.State != "parked" || got.Supervision.ResumedAt == nil {
		t.Fatalf("watch park should retain marker: %+v", got.Supervision)
	}

	// The round is judged while parked. The transcript gains a fresh turn (the same round-1 fixture would be the already
	// judged turn and would not stamp a judgment after the marker). The ledger records the judgment, but
	// superviseJudged's watch-park early return keeps the fossil marker.
	hub.setItems(sid, closedCodexItems(time.Now().UTC(), "turn-2", "Round two verified.")...)
	runDoneCheck(t, s, todoID)
	if got := readStaleTodo(t, s, todoID); got.Supervision.ResumedAt == nil {
		t.Fatalf("parked judgment should leave the fossil marker: %+v", got.Supervision)
	}

	// Arm the watch to hit and trigger one authoritative check through the control endpoint.
	hub.watchExit.Store(0)
	parkAt := parkAtOf(t, s, todoID)
	code, body := resumeHTTPJSON(t, s, http.MethodPost, "/api/v1/todos/"+todoID+"/watch/check", map[string]any{
		"park_at": parkAt.UTC().Format(time.RFC3339Nano),
	})
	if code != http.StatusAccepted && code != http.StatusOK {
		t.Fatalf("watch check = %d: %s", code, body)
	}

	runCtx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() { defer close(done); s.Run(runCtx) }()
	t.Cleanup(func() { cancel(); <-done })

	waitSettleUntil(t, "watch wake to pending_review with marker", 10*time.Second, func() bool {
		got := readStaleTodo(t, s, todoID)
		return got.Supervision.State == "pending_review" && got.Supervision.ResumedAt != nil
	})
	waitSettleUntil(t, "fossil resumed_at reconciled after watch wake", 10*time.Second, func() bool {
		return readStaleTodo(t, s, todoID).Supervision.ResumedAt == nil
	})

	if res, err := runToolOn(t, s, "server", "main0001", "task_review", map[string]any{
		"todo_id": todoID, "verdict": "accepted", "note": "Deploy observed and verified", "checks": acceptChecks(),
	}); err != nil {
		t.Fatalf("accept after watch-wake reconciliation failed: %v (%s)", err, res)
	}
	if cur := readStaleTodo(t, s, todoID); cur.DoneAt == nil || cur.Supervision.State != "accepted" {
		t.Fatalf("accept did not close the todo: %+v", cur)
	}
}
