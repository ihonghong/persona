//go:build !assistant_shard || assistant_supervise

package assistant

import (
	"cmp"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/prompts"
)

func TestSupervisorReviewKeepsOwnerResultOpen(t *testing.T) {
	for _, tc := range []struct {
		name      string
		readonly  bool
		requested bool
		audience  string
		reviewer  string
		inboxKind string
		outcome   string
		blocked   bool
	}{
		{name: "requested investigation", readonly: true, requested: true, blocked: true},
		{name: "unavailable result", readonly: true, requested: true, outcome: outcomeCannot, blocked: true},
		{name: "external group task", inboxKind: KindMention, blocked: true},
		{name: "internal read-only inspection", readonly: true},
		{name: "requested writable task", requested: true},
		{name: "direct chat link", inboxKind: KindDM},
		{name: "caller consumes", readonly: true, requested: true, audience: db.AudienceAutonomous},
		{name: "direction consumes", readonly: true, requested: true, audience: db.AudienceAutonomous, reviewer: "lead0001"},
		{name: "direction delivers to owner", readonly: true, requested: true, audience: db.AudienceHuman, reviewer: "lead0001", blocked: true},
		{name: "supervisor-initiated owner report", readonly: true, audience: db.AudienceHuman, reviewer: "lead0001", blocked: true},
		{name: "autonomous group task", readonly: true, requested: true, audience: db.AudienceAutonomous, inboxKind: KindMention, blocked: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			s, f := transferEnv(t)
			self := cmp.Or(tc.reviewer, "conv1")
			task := PlanTask{Title: "Check the sample", Prompt: "Compare the sample with the reference.", Cwd: "/code/app",
				Readonly: tc.readonly, UserRequested: tc.requested, Audience: tc.audience}
			todo := startReviewPlanTask(t, s, self, task)
			if tc.audience != "" && todo.Audience != tc.audience {
				t.Fatalf("dispatched audience = %q, want %q", todo.Audience, tc.audience)
			}
			if tc.inboxKind != "" {
				id := "connector:sample"
				if err := s.inboxReady(ctx); err != nil {
					t.Fatal(err)
				}
				s.inbox.mu.Lock()
				s.inbox.items[id] = &InboxItem{ID: id, Kind: tc.inboxKind}
				s.inbox.mu.Unlock()
				if _, err := s.editTodo(ctx, todo.ID, db.TodoEdit{InboxItem: &id}); err != nil {
					t.Fatal(err)
				}
			}
			waitsForReview(t, s, f, todo.ID, investigationAnswer)
			if tc.readonly {
				reportCleanFindings(t, s, todo)
			}
			entry, ok := s.digestEntry(ctx, superviseSignal{Todo: todo.ID, Kind: sigReview}, "")
			digest := prompts.RenderSupervise(prompts.Supervise{Entries: []prompts.SuperviseEntry{entry}})
			hasAudience := todo.Audience != ""
			if !ok || strings.Contains(digest, "audience="+todo.Audience) != hasAudience {
				t.Fatalf("review digest has the wrong audience for %q: %s", todo.Audience, digest)
			}
			details, err := runJSON(t, s, self, "todo_get", map[string]any{"id": todo.ID})
			if err != nil || strings.Contains(details, "audience: "+todo.Audience) != hasAudience {
				t.Fatalf("todo_get has the wrong audience for %q: %s (%v)", todo.Audience, details, err)
			}
			fields := map[string]any{"todo_id": todo.ID, "verdict": reviewAccepted, "note": investigationAnswer, "outcome": tc.outcome}
			_, err = runJSON(t, s, self, "task_review", fields)
			if !tc.blocked {
				if err != nil || todoNow(s, todo.ID).DoneAt == nil {
					t.Fatalf("ordinary review did not close: %v", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), "the owner needs this task's result") {
				t.Fatalf("bare accepted should direct the supervisor to an owner card, got %v", err)
			}
			current := todoNow(s, todo.ID)
			if current.DoneAt != nil || len(current.Supervision.Reviews) != 0 {
				t.Fatalf("refusal wrote a review or closed the task: %+v", current.Supervision)
			}

			if tc.outcome == outcomeCannot && strings.Contains(err.Error(), "user_check") {
				t.Fatal("a failed delivery must not ask the owner to pass it")
			}
			if tc.inboxKind == KindMention || tc.outcome == outcomeCannot {
				reviewTask(t, s, todo.ID, map[string]any{"verdict": reviewNeedsUser, "why_owner": "priority",
					"reason": "Is a second comparison needed?", "recommend": "Keep the result"})
				ask, ok := s.todoAsks(ctx)[todo.ID]
				if !ok || ask.Outcome != outcomeDecide || todoNow(s, todo.ID).DoneAt != nil {
					t.Fatalf("expected an open owner decision, got %+v", ask)
				}
				result, err := s.chooseOption(ctx, todo.ID, ask.AskedAt.Format(timeKeyLayout), ask.Recommend)
				if err != nil || !result.taken {
					t.Fatalf("owner option was not taken: %+v, %v", result, err)
				}
				if _, err = runJSON(t, s, self, "task_review", fields); err != nil ||
					todoNow(s, todo.ID).DoneAt == nil {
					t.Fatalf("review did not close after the owner chose: %v", err)
				}
				return
			}

			fields["user_check"] = true
			if _, err = runJSON(t, s, self, "task_review", fields); err != nil {
				t.Fatal(err)
			}
			current = todoNow(s, todo.ID)
			ask, ok := s.askCopy(todo.ID)
			if current.DoneAt != nil || current.Supervision.State != reviewUserCheck || !ok || !ask.AcceptedAt.IsZero() {
				t.Fatalf("expected open owner verification: state=%s ask=%v open=%v", current.Supervision.State, ok, current.DoneAt == nil)
			}
			if _, ok := s.todoAsks(ctx)[todo.ID]; !ok {
				t.Fatal("owner verification is missing from the app projection")
			}
			if result, err := s.acceptTry(ctx, todo.ID, ask.MessageID); err != nil || !result.taken || todoNow(s, todo.ID).DoneAt == nil {
				t.Fatalf("owner Pass did not close the task: %+v, %v", result, err)
			}
		})
	}
}
