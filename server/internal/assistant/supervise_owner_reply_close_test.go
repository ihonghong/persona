//go:build !assistant_shard || assistant_supervise

package assistant

import (
	"slices"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

// ownerReplyCloseTask settles a real task turn through the StatusDone reply
// fallback used by non-Claude/non-Codex runtimes whose transcript has no
// turn_duration item. The task link carries the same runtime identity as the
// live row, just as writeTodoAgentLink persists it in production.
func ownerReplyCloseTask(t *testing.T, devs Devices) (*Service, *fakeHub, Todo, time.Time) {
	t.Helper()
	s, f := newQuietServiceWithOpts(t, nil, heldSuperviseTimings(), Options{Devices: devs})
	t.Cleanup(func() { todosTold(t, s) })
	todo := startOwnerDeliveryTask(t, s, PlanTask{Title: "Compare two samples", Prompt: "Check whether the samples match.", Cwd: "/code/app"})
	f.mu.Lock()
	f.judge = `{"verdict":"done","reason":"The read-only checks are complete."}`
	f.mu.Unlock()

	agent := todoNow(s, todo.ID).Agents[0]
	s.todos.mu.Lock()
	for i := range s.todos.todos[todo.ID].Agents {
		s.todos.todos[todo.ID].Agents[i].Agent = "agy"
	}
	s.todos.mu.Unlock()

	setStatus := func(status, state, text string) {
		f.mu.Lock()
		rows := slices.DeleteFunc(f.sessions[agent.MachineID], func(row proto.Session) bool { return row.SessionID == agent.SessionID })
		rows = append(rows, proto.Session{
			MachineID: agent.MachineID, SessionID: agent.SessionID, Cwd: agent.Cwd, Agent: "agy",
			Status: status, State: state, LastText: text, UpdatedAt: time.Now(),
		})
		f.sessions[agent.MachineID] = rows
		snapshot := slices.Clone(rows)
		f.mu.Unlock()
		if setter, ok := s.devs.(interface{ setSessions(string, []proto.Session) }); ok {
			setter.setSessions(agent.MachineID, snapshot)
		}
	}
	setStatus(proto.StatusWorking, proto.StateWorking, "")
	s.taskWorking(t.Context(), agent.MachineID, agent.SessionID, startRow{})
	reportCleanFindings(t, s, todo)
	now := time.Now().UTC()
	items := ownerDeliveryReply(ownerDeliveryInput(now, false), now)
	items = items[:len(items)-1] // The result reply is the only transcript close.
	ownerDeliveryHistory(f, agent.SessionID, items...)
	setStatus(proto.StatusDone, proto.StateUnread, investigationAnswer)
	s.taskTurnEnded(t.Context(), agent.MachineID, agent.SessionID)
	waitFor(t, "supervisor review", func() bool { return todoNow(s, todo.ID).Supervision.State == reviewPending })
	turn, ok := s.turnOf(t.Context(), todo.ID)
	if want := "reply:" + items[len(items)-1].ID; !ok || turn.Key != want {
		t.Fatalf("missing reply-closed Agent turn: got %+v, want key %q", turn, want)
	}
	return s, f, todo, items[len(items)-1].TS
}

// removeOwnerDeliveryClose leaves an already judged Claude/Codex/legacy turn
// with no transcript close. Its named ledger receipt is not an exact unnamed
// receipt, so the archived proof must not reinterpret the final reply as a new
// runtime-independent close.
func removeOwnerDeliveryClose(t *testing.T, s *Service, f *fakeHub, todo Todo, runtime string) {
	t.Helper()
	agent := todoNow(s, todo.ID).Agents[0]
	s.todos.mu.Lock()
	for i := range s.todos.todos[todo.ID].Agents {
		s.todos.todos[todo.ID].Agents[i].Agent = runtime
	}
	s.todos.mu.Unlock()
	f.mu.Lock()
	defer f.mu.Unlock()
	items := f.sentItems[agent.SessionID]
	if len(items) == 0 || items[len(items)-1].Kind != "turn_duration" {
		t.Fatalf("worker fixture has no explicit turn close: %+v", items)
	}
	f.sentItems[agent.SessionID] = slices.Clone(items[:len(items)-1])
	for i := range f.sessions[agent.MachineID] {
		if f.sessions[agent.MachineID][i].SessionID == agent.SessionID {
			f.sessions[agent.MachineID][i].Agent = runtime
			f.sessions[agent.MachineID][i].Launcher = ""
		}
	}
}

func TestOwnerResultArchivedReplyClose(t *testing.T) {
	t.Run("known non-Claude runtime accepts without turn duration", func(t *testing.T) {
		devs := newOwnerDeliveryDevs()
		s, f, todo, at := ownerReplyCloseTask(t, devs)
		archiveOwnerDeliveryWorker(devs, true)
		ownerDeliveryHistory(f, todo.Origin, ownerDeliveryInput(at.Add(time.Nanosecond), true))
		if err := reviewOwnerDelivery(t, s, todo, "note"); err != nil {
			t.Fatalf("the archived reply-closed result must accept: %v", err)
		}
		assertOwnerResultClosed(t, s, todo.ID, assistantwire.TodoPhaseDone)
		assertOwnerResultNotice(t, s, todo, at)
	})

	for _, runtime := range []string{"claude", "codex", ""} {
		name := runtime
		if name == "" {
			name = "unknown runtime without exact unnamed receipt"
		}
		t.Run(name+" refuses without turn duration", func(t *testing.T) {
			devs := newOwnerDeliveryDevs()
			s, f, todo, at := ownerDeliveryTaskWithDevs(t, nil, devs)
			removeOwnerDeliveryClose(t, s, f, todo, runtime)
			archiveOwnerDeliveryWorker(devs, true)
			ownerDeliveryHistory(f, todo.Origin, ownerDeliveryInput(at.Add(time.Nanosecond), true))
			assertOwnerResultRefused(t, s, todo.ID, reviewOwnerDelivery(t, s, todo, "note"))
		})
	}
}

func TestOwnerResultReplyCloseCompactionTail(t *testing.T) {
	for _, archived := range []bool{false, true} {
		name := "listed"
		if archived {
			name = "archived"
		}
		t.Run(name+" reply close followed only by compaction accepts", func(t *testing.T) {
			var devs *fleetDevs
			var optDevs Devices
			if archived {
				devs = newOwnerDeliveryDevs()
				optDevs = devs
			}
			s, f, todo, at := ownerReplyCloseTask(t, optDevs)
			installCompactTailPoison(t, s, f, todo, at, compactMetaTail(at)...)
			if archived {
				archiveOwnerDeliveryWorker(devs, true)
			}
			ownerDeliveryHistory(f, todo.Origin, ownerDeliveryInput(at.Add(time.Nanosecond), true))
			if err := reviewOwnerDelivery(t, s, todo, "note"); err != nil {
				t.Fatalf("a compaction-only reply tail must not block the proven result: %v", err)
			}
			assertOwnerResultClosed(t, s, todo.ID, assistantwire.TodoPhaseDone)
			assertOwnerResultNotice(t, s, todo, at)
		})
	}

	for _, tc := range []struct {
		name string
		item proto.Item
	}{
		{name: "new prompt", item: proto.Item{ID: "resume-prompt#0", Seq: 8, Role: "user", Kind: proto.KindText, Text: "Check another sample."}},
		{name: "new assistant activity", item: proto.Item{ID: "resume-reply#0", Seq: 8, Role: "assistant", Kind: proto.KindText, Text: "Continuing the investigation."}},
		{name: "new tool activity", item: proto.Item{ID: "resume-tool#0", Seq: 8, Role: "assistant", Kind: proto.KindToolUse, ToolUseID: "resume-tool", ToolName: "Read"}},
	} {
		t.Run(tc.name+" after compaction refuses", func(t *testing.T) {
			s, f, todo, at := ownerReplyCloseTask(t, nil)
			activity := tc.item
			activity.TS = at.Add(2 * time.Minute)
			tail := append(compactMetaTail(at), activity)
			installCompactTailPoison(t, s, f, todo, at, tail...)
			ownerDeliveryHistory(f, todo.Origin, ownerDeliveryInput(at.Add(time.Nanosecond), true))
			assertOwnerResultRefused(t, s, todo.ID, reviewOwnerDelivery(t, s, todo, "note"))
		})
	}
}
