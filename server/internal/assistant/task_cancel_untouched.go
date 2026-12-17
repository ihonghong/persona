package assistant

import (
	"context"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/task/gates"
	"github.com/nwverse/persona/server/internal/proto"
)

// freshDispatchAgent accepts only the first dispatch to a newly planned to-do.
// Work that transferred, restarted, delivered, or entered review keeps the ordinary guard.
func (s *Service) freshDispatchAgent(t Todo, now time.Time) SessionRef {
	if t.DoneAt != nil || t.PlanID == "" || t.CreatedAt.IsZero() || now.Sub(t.CreatedAt) >= taskUserIdle ||
		t.ReopenedAt != nil || len(t.Agents) != 1 || t.Check != nil || t.Delivery != nil || t.PRURL != "" ||
		t.Supervision == nil || t.Supervision.State != "" || len(t.Supervision.Reviews) != 0 || t.Supervision.Progress != nil ||
		len(s.taskFilesNow(t.ID)) != 0 {
		return SessionRef{}
	}
	a := t.Agents[0]
	if !a.active() || a.SessionID == "" || a.LinkedAt.Before(t.CreatedAt) {
		return SessionRef{}
	}
	return SessionRef{MachineID: a.MachineID, SessionID: a.SessionID}
}

// untouchedDispatch checks the full short transcript outside the to-do writer.
// The original plan prompt is allowed to be present before the Agent starts work.
func (s *Service) untouchedDispatch(ctx context.Context, t Todo) SessionRef {
	ref := s.freshDispatchAgent(t, time.Now())
	if ref.SessionID == "" || s.sessionActivitySnapshotReasonExcept(ref.MachineID, ref.SessionID, time.Now(), true, false) != "" {
		return SessionRef{}
	}
	plan, err := s.loadPlan(ctx, t.PlanID)
	if err != nil {
		return SessionRef{}
	}
	var prompt, inputID string
	for _, task := range plan.Tasks {
		if task.TodoID == t.ID && task.ReuseTodo == "" && task.Continues == "" {
			prompt, inputID = strings.TrimSpace(task.Prompt), task.WaitInputID
			break
		}
	}
	if prompt == "" {
		return SessionRef{}
	}
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	var transcript struct {
		Items   []proto.Item `json:"items"`
		HasMore bool         `json:"has_more"`
	}
	if err := s.call(ctx, ref.MachineID, DeviceSessionItems,
		map[string]any{"session_id": ref.SessionID, "limit": 80, "lazy_images": true}, &transcript); err != nil ||
		transcript.Items == nil || transcript.HasMore {
		return SessionRef{}
	}
	if !gates.UntouchedDispatchItems(transcript.Items, prompt, inputID, func(text string) bool {
		return len(taskFilePaths(text)) != 0
	}) {
		return SessionRef{}
	}
	return ref
}
