package integration_test

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/settings"
	"github.com/nwverse/persona/server/internal/proto"
)

func spawnGuardTodo(t *testing.T, svc *assistant.Service, devs *parkWatchIntegrationDevices, title string) string {
	t.Helper()
	args := mustJSON(t, map[string]any{
		"summary": title,
		"tasks": []map[string]any{{
			"title": title, "role": "worker", "machine": "server", "cwd": "/home/dev/work",
			"prompt": "Execute " + title, "done_when": []string{"The external job reaches terminal state"}, "expect_minutes": 30,
		}},
	})
	res := svc.Tool(context.Background(), assistant.ToolCall{Name: "task_plan", MachineID: "server", SessionID: "main-sess", Arguments: args})
	if res.IsError {
		t.Fatalf("task_plan failed: %+v", res)
	}
	id := todoIDRe.FindString(toolResultText(res))
	if id == "" {
		t.Fatalf("missing todo id: %s", toolResultText(res))
	}
	waitUntilTrue(t, "worker bound to "+id, func() bool {
		item := fetchTodoView(t, svc, id)
		agents, _ := item["agents"].([]any)
		return len(agents) > 0
	})
	return id
}

func reviewPark(t *testing.T, svc *assistant.Service, args map[string]any) proto.ToolResult {
	t.Helper()
	raw := mustJSON(t, args)
	return svc.Tool(context.Background(), assistant.ToolCall{Name: "task_review", MachineID: "server", SessionID: "main-sess", Arguments: raw})
}

// A supervisor that shapes an external-job wait as date+internal must be refused with watch guidance and must
// never reach the owner postponement consent path (#33716). The refusal precedes the tier/consent branch.
func TestTaskReviewDateInternalExternalJobRefusedWithWatchNoCard(t *testing.T) {
	svc, _, devs, _, _ := seedParkWatchService(t, settings.OrchestrationAutonomous, false)
	todoID := spawnGuardTodo(t, svc, devs, "Wait for the Hive batch")
	until := time.Now().UTC().Add(12 * time.Hour).Format(time.RFC3339)

	res := reviewPark(t, svc, map[string]any{
		"todo_id":    todoID,
		"verdict":    "parked",
		"waiting_on": "date",
		"until":      until,
		"reason":     "Waiting for the Hive batch job to finish before deploying",
		"evidence": map[string]any{
			"kind": "date", "next_actor": "internal", "target": "Hive job 8821",
			"wake": "The Hive job reports SUCCESS",
		},
	})
	if !res.IsError {
		t.Fatalf("date+internal external-job park must be refused, got %+v", res)
	}
	msg := toolResultText(res)
	if !strings.Contains(msg, "evidence.kind=watch") || !strings.Contains(msg, `"trigger":"match"`) {
		t.Fatalf("refusal must guide to evidence.kind=watch with an example: %s", msg)
	}
	item := fetchTodoView(t, svc, todoID)
	sup, _ := item["supervision"].(map[string]any)
	if state, _ := sup["state"].(string); state == "needs_user" {
		t.Fatalf("a misrouted external wait must not raise the postponement card, state=%q", state)
	}
}

// The genuine supervisor-owned internal postponement is not caught by the external-job guard: under autonomous it
// parks directly (or reaches the consent path under guided), never with the watch-refusal message.
func TestTaskReviewGenuineInternalDelayNotMisrouted(t *testing.T) {
	svc, _, devs, _, _ := seedParkWatchService(t, settings.OrchestrationAutonomous, false)
	todoID := spawnGuardTodo(t, svc, devs, "Internal schedule postponement")
	until := time.Now().UTC().Add(12 * time.Hour).Format(time.RFC3339)

	res := reviewPark(t, svc, map[string]any{
		"todo_id":    todoID,
		"verdict":    "parked",
		"waiting_on": "date",
		"until":      until,
		"reason":     "Our deployment queue is done for tonight; our next step can wait until morning",
		"evidence": map[string]any{
			"kind": "date", "next_actor": "internal", "target": "our next deployment batch",
			"wake": "The supervisor chooses to continue in the morning",
		},
	})
	if res.IsError && strings.Contains(toolResultText(res), "evidence.kind=watch") {
		t.Fatalf("genuine internal delay must not be redirected to watch: %s", toolResultText(res))
	}
}

func blockedReportArgs(t *testing.T, text string) json.RawMessage {
	t.Helper()
	return mustJSON(t, map[string]any{"kind": "blocked", "text": text})
}

// waitUntilDigest polls on a ticker for up to 40s: the supervision digest gather window is 15s.
func waitUntilDigest(t *testing.T, desc string, cond func() bool) {
	t.Helper()
	deadline := time.NewTimer(40 * time.Second)
	defer deadline.Stop()
	tick := time.NewTicker(50 * time.Millisecond)
	defer tick.Stop()
	for {
		if cond() {
			return
		}
		select {
		case <-deadline.C:
			t.Fatalf("timed out waiting for %s", desc)
		case <-tick.C:
		}
	}
}

// Without any bound wake, a blocked report still gets the unscheduled-wait nudge in the supervisor digest.
func TestUnscheduledWaitNudgePresentWithoutBoundWake(t *testing.T) {
	svc, _, devs, _, hub := seedParkWatchService(t, settings.OrchestrationAutonomous, false)
	_, workerSess := spawnSupervisedTodo(t, svc, devs, "Plain blocked report")
	res := callAgentMCP(t, svc, "server", workerSess, "report_to_supervisor", blockedReportArgs(t, "Waiting for the CI run to finish"))
	if res.IsError {
		t.Fatalf("blocked report failed: %+v", res)
	}
	waitUntilDigest(t, "supervisor digest carries the unscheduled nudge", func() bool {
		return strings.Contains(hub.sentTextJoined(), "record task_review parked")
	})
}

// Once the Agent owns an active wait_until watch, a later blocked report must not add the park nudge again.
func TestUnscheduledWaitNudgeSuppressedWithActiveWaitUntil(t *testing.T) {
	svc, st, devs, _, hub := seedParkWatchService(t, settings.OrchestrationAutonomous, false)
	if err := st.PutSetting(context.Background(), "assistant", map[string]any{
		"machine_id": "server", "main": "main-sess", "leaders": []string{"lead-sess"},
		"orchestration_policy": settings.OrchestrationAutonomous, "wait_until": true,
	}); err != nil {
		t.Fatal(err)
	}
	_, workerSess := spawnSupervisedTodo(t, svc, devs, "Wait for build 101")
	waitArgs := mustJSON(t, map[string]any{
		"reason": "Waiting for build 101 to finish", "until": "1h", "target": "Build 101",
		"watch": map[string]any{"machine": "server", "command": "custom-cli build status 101", "trigger": "changed", "interval_s": 60, "timeout_s": 10},
	})
	if res := callAgentMCP(t, svc, "server", workerSess, "wait_until", waitArgs); res.IsError {
		t.Fatalf("wait_until failed: %+v", res)
	}
	hub.sendMu.Lock()
	hub.sentTexts = nil
	hub.sendMu.Unlock()

	res := callAgentMCP(t, svc, "server", workerSess, "report_to_supervisor", blockedReportArgs(t, "Still waiting for build 101"))
	if res.IsError {
		t.Fatalf("blocked report after wait_until failed: %+v", res)
	}
	// Wait for this report's own digest to be delivered, then assert the nudge is absent.
	waitUntilDigest(t, "report digest delivered", func() bool {
		return strings.Contains(hub.sentTextJoined(), "Still waiting for build 101")
	})
	got := hub.sentTextJoined()
	if strings.Contains(got, "record task_review parked") || strings.Contains(got, "No observable wait") {
		t.Fatalf("active wait_until must suppress the park nudge: %s", got)
	}
}
