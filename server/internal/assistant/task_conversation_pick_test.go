//go:build !assistant_shard || assistant_models

package assistant

import (
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/schedule"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

func TestTaskConversationSeedsItsModelPick(t *testing.T) {
	t.Run("pinned", func(t *testing.T) { checkTaskConversationPick(t, true) })
	t.Run("inherited", func(t *testing.T) { checkTaskConversationPick(t, false) })
}

// Only an explicit binding seeds a pick. Check the actual send, stored pick, projection and manual reply together.
func checkTaskConversationPick(t *testing.T, pinned bool) {
	t.Helper()
	s, f := pickFixture(t)
	ctx := t.Context()
	task := schedule.Task{ID: "fu_watch", Title: "watch", MachineID: "server"}
	ex := schedule.TaskExecution{MachineID: "server", Launcher: "gw"}
	if pinned {
		ex.Model, ex.Effort = "m1", "high"
		setModel(t, s, "task."+task.ID, ModelBinding{Provider: "launcher.gw", Model: ex.Model, Effort: ex.Effort})
	}
	sess, err := s.startTaskConversation(ctx, task, "run", ex, "")
	if err != nil || sess.SessionID == "" {
		t.Fatalf("startTaskConversation: session %q, err %v", sess.SessionID, err)
	}
	stored, ok, err := s.models().ReadModelPick(ctx, "server", sess.SessionID)
	if err != nil || ok != pinned || (sess.ModelPick != nil) != pinned {
		t.Fatalf("pinned=%t: stored=%t projected=%+v err=%v", pinned, ok, sess.ModelPick, err)
	}
	if pinned && (stored.Launcher != ex.Launcher || stored.Model != ex.Model || stored.Effort != ex.Effort || *stored.ProtoPick() != *sess.ModelPick) {
		t.Fatalf("stored=%+v projected=%+v", stored, sess.ModelPick)
	}
	start := f.lastSend(t)
	f.setSessions("server", proto.Session{SessionID: sess.SessionID, Assistant: true, Launcher: ex.Launcher, Model: ex.Model, Effort: ex.Effort})
	reply, err := send(t, s, sess.SessionID, map[string]any{})
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range []map[string]any{start, reply} {
		if p["launcher"] != ex.Launcher || pinned && (p["model"] != ex.Model || p["effort"] != ex.Effort) {
			t.Fatalf("unexpected binding: %v", p)
		}
	}
}

// An existing pick is never overwritten by seeding (a reconciled start or an owner's choice).
func TestTaskConversationSeedDoesNotOverwritePick(t *testing.T) {
	s, f := pickFixture(t)
	ctx := t.Context()
	task := schedule.Task{ID: "fu_keep", Title: "keep", MachineID: "server"}
	ex := schedule.TaskExecution{MachineID: "server", Launcher: "gw", Model: "m1", Effort: "high"}
	sess, err := s.startTaskConversation(ctx, task, "run", ex, "")
	if err != nil {
		t.Fatalf("startTaskConversation: %v", err)
	}
	f.setSessions("server", proto.Session{SessionID: sess.SessionID, Assistant: true, Launcher: "gw", Model: "m1"})
	if r := putPick(t, s, sess.SessionID, `{"launcher":"gw","model":"opus"}`); r.Code != 200 { // native claude would leave gw's profile
		t.Fatalf("PUT owner pick: %d %s", r.Code, r.Body.String())
	}
	// A second seed attempt (e.g. a re-adopted start) must leave the owner's pick alone.
	setModel(t, s, "task."+task.ID, ModelBinding{Provider: "launcher.gw", Model: "m1"})
	s.seedTaskConversationPick(ctx, sess, task, ex)
	stored, ok, err := s.models().ReadModelPick(ctx, "server", sess.SessionID)
	if err != nil || !ok || stored.Launcher != "gw" || stored.Model != "opus" {
		t.Fatalf("owner pick after seeding: %+v ok=%t err=%v", stored, ok, err)
	}
}

// Conversations created before pick seeding keep their task's model on both attempts.
func TestTaskConversationFollowupKeepsSourceModel(t *testing.T) {
	for _, target := range []string{"claude", "cx"} {
		t.Run(target, func(t *testing.T) {
			s, f := pickFixture(t)
			f.setSessions("server", proto.Session{SessionID: "chat", Assistant: true, Launcher: "claude", Model: "opus", Effort: "high"})
			setModel(t, s, "task.parent", ModelBinding{Provider: "launcher.claude", Model: "opus", Effort: "high"})
			setTasks(s, schedule.Task{ID: "parent", RunMachineID: "server", RunSessionID: "chat", RunLauncher: "claude"},
				schedule.Task{ID: "next", MachineID: "server", SessionID: "chat", Repeat: schedule.RepeatOnce, Prompt: "continue",
					PermissionMode: "plan", Enabled: true, At: time.Now().Add(-time.Minute)})
			setModel(t, s, "assistant", ModelBinding{Provider: "launcher." + target, Model: "other", Effort: "medium"})
			s.runRetry = 15 * time.Millisecond
			f.failAssistant = rpc.ErrNotSent
			var attempts atomic.Int32
			f.onAssistantSend = func(_ *fakeHub, p map[string]any) {
				attempts.Add(1)
				if p["session_id"] != "chat" || p["launcher"] != "claude" || p["model"] != "opus" || p["effort"] != "high" || p["permission_mode"] != "plan" {
					t.Errorf("follow-up changed its source binding or permissions: %v", p)
				}
			}
			s.schedule().RunDue(t.Context(), time.Now())
			if runs := waitRuns(t, s, 2); attempts.Load() != 2 || !runs[1].Retried {
				t.Fatalf("want one send and one retry, got %d attempts, runs %+v", attempts.Load(), runs)
			}
		})
	}
}
