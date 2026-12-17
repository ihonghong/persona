package integration_test

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/proto"
)

// The 2026-12-16 incident: a quality supervisor sent rework with resume=true and the closed todo_id of an Agent the
// system had archived as task_retired. It must fail fast with the dead-end explanation, never emit the blocking
// todo_reopen card and never start the Agent.
func TestArchivedTaskRetiredClosedTodoSendFailsFastWithoutCard(t *testing.T) {
	env := setupClosedLeadTodo(t, proto.StopTaskCompleted, false)
	archived := proto.Session{
		SessionID: "wrk00001", MachineID: "box", Agent: "claude", Status: proto.StatusOffline, Cwd: "/code/app", Archived: true,
		Capabilities: &proto.SessionCapabilities{Send: false, StopCause: proto.StopTaskCompleted},
	}
	archived.SetArchiveSource(&proto.ArchiveSource{
		Kind: proto.ArchiveSourceTaskRetired, Action: proto.ArchiveActionTaskRetired, TodoID: proto.ArchiveTodoID(env.todoID),
	})
	env.hub.setSessions("box", archived)

	// Give any erroneous card a moment to surface; the refusal must not ask.
	card := make(chan proto.Interaction, 1)
	go func() {
		select {
		case ix := <-env.hub.ixCh:
			card <- ix
		case <-time.After(150 * time.Millisecond):
		}
	}()

	_, err := runToolJSON(t, env.svc, "lead0001", "agent_send", map[string]any{
		"machine": "box", "session_id": "wrk00001", "text": "Address the review findings",
		"resume": true, "resume_why": "it holds the investigation context", "todo_id": env.todoID,
	})
	if err == nil {
		t.Fatal("archived+closed resume must return a fast error")
	}
	for _, want := range []string{"archived (task_retired)", "already done", "Nothing was started or sent", `"continues": "` + env.todoID + `"`, "todo_reopen"} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("fast error missing %q:\n%v", want, err)
		}
	}
	if env.hub.startCount() != 0 {
		t.Fatalf("archived dead end started the Agent %d times", env.hub.startCount())
	}
	select {
	case ix := <-card:
		t.Fatalf("the dead-end resume must not emit a confirmation card, got %+v", ix)
	default:
	}
}

// Without an explicit todo_id, resumeAllowed reaches the same archived+closed dead end through the Agent's historical
// closed to-do and must give the same fast refusal.
func TestArchivedTaskRetiredResumeWithoutTodoIDFailsFast(t *testing.T) {
	env := setupClosedLeadTodo(t, proto.StopTaskCompleted, true)
	archived := proto.Session{
		SessionID: "wrk00001", MachineID: "box", Agent: "claude", Status: proto.StatusOffline, Cwd: "/code/app", Archived: true,
		Capabilities: &proto.SessionCapabilities{Send: false, StopCause: proto.StopTaskCompleted},
	}
	archived.SetArchiveSource(&proto.ArchiveSource{Kind: proto.ArchiveSourceTaskRetired, Action: proto.ArchiveActionTaskRetired})
	env.hub.setSessions("box", archived)

	_, err := runToolJSON(t, env.svc, "lead0001", "agent_send", map[string]any{
		"machine": "box", "session_id": "wrk00001", "text": "Address the review findings",
		"resume": true, "resume_why": "reuse context",
	})
	if err == nil || !strings.Contains(err.Error(), "archived (task_retired)") {
		t.Fatalf("expected archived dead-end refusal, got %v", err)
	}
	if env.hub.startCount() != 0 {
		t.Fatalf("archived dead end started the Agent %d times", env.hub.startCount())
	}
}

// A parked review must surface a recent failed agent_send for the same supervisor conversation, with target and reason,
// so it cannot wait on rework that never went out, with the failure's time in the zone the user's settings name (#34094).
// Uses the in-memory fake store so it needs no Postgres.
func TestParkedReviewWarnsAboutRecentFailedAgentSend(t *testing.T) {
	// UTC+5:45 all year: no whole-hour machine zone shows the same clock.
	const userZone = "Asia/Kathmandu"
	loc, err := time.LoadLocation(userZone)
	if err != nil {
		t.Fatal(err)
	}
	fh := newResumeFakeHub()
	st := newResumeFakeStore()
	if err := st.PutSetting(t.Context(), "assistant", map[string]any{
		"machine_id": "server", "main": "main0001", "leaders": []string{"lead0001"},
		"orchestration_policy": "autonomous", "timezone": userZone,
	}); err != nil {
		t.Fatal(err)
	}
	fh.setSessions("server", proto.Session{SessionID: "lead0001", MachineID: "server", Assistant: true, Status: proto.StatusIdle, Cwd: "/home/u/.persona/assistant"})
	fh.setSessions("box", proto.Session{SessionID: "wrk00001", MachineID: "box", Agent: "claude", Status: proto.StatusIdle, PaneID: "%1", Cwd: "/code/app"})
	svc := assistant.New(assistant.Options{Hub: fh, Store: func() assistant.Store { return st }, Logf: func(string, ...any) {}})

	res, err := runToolJSON(t, svc, "lead0001", "agent_send", map[string]any{
		"machine": "box", "session_id": "wrk00001", "text": "Fix the login handler",
		"task": map[string]any{"title": "Fix login", "done_when": []string{"tests pass"}},
	})
	if err != nil {
		t.Fatalf("adopt task: %v (%s)", err, res)
	}
	list := request[struct {
		Todos []todoAPIView `json:"todos"`
	}](t, svc, "GET", "/api/v1/todos", "full", nil, 200)
	if len(list.Todos) != 1 {
		t.Fatalf("want 1 todo, got %d", len(list.Todos))
	}
	todoID := list.Todos[0].ID

	// A send to a session the hub cannot resolve fails at the tool boundary and is recorded for this conversation.
	args, _ := json.Marshal(map[string]any{
		"machine": "box", "session_id": "ghost000001", "text": "send rework", "resume": true,
	})
	sendFrom := time.Now()
	sendRes := svc.Tool(t.Context(), assistant.ToolCall{MachineID: "server", SessionID: "lead0001", Name: "agent_send", Arguments: args})
	sendTo := time.Now()
	if !sendRes.IsError {
		t.Fatalf("expected the unresolved-target send to fail, got %+v", sendRes)
	}

	parkArgs, _ := json.Marshal(map[string]any{
		"todo_id": todoID, "verdict": "parked", "waiting_on": "date",
		"until":  time.Now().UTC().Add(12 * time.Hour).Format(time.RFC3339),
		"reason": overnight, "evidence": map[string]any{"kind": "date", "next_actor": "internal"},
	})
	parkRes := svc.Tool(t.Context(), assistant.ToolCall{MachineID: "server", SessionID: "lead0001", Name: "task_review", Arguments: parkArgs})
	if parkRes.IsError || len(parkRes.Content) == 0 {
		t.Fatalf("park failed: %+v", parkRes)
	}
	out := parkRes.Content[0].Text
	for _, want := range []string{
		"Recent agent_send failure", "ghost000001", "NOT delivered", "agent_read",
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("park result missing %q:\n%s", want, out)
		}
	}
	// The failure happened in one of the seconds the send took; its line starts with that second on the user's clock.
	inUserZone := false
	for at := sendFrom.Truncate(time.Second); !at.After(sendTo); at = at.Add(time.Second) {
		inUserZone = inUserZone || strings.Contains(out, "\n- "+at.In(loc).Format("15:04:05")+" -> box/ghost000001")
	}
	if !inUserZone {
		t.Fatalf("the failed send was at %s in %s; park result:\n%s", sendFrom.In(loc).Format("15:04:05"), userZone, out)
	}
}
