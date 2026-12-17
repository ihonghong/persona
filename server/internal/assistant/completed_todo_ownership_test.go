package assistant

import (
	"context"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/fleetlive"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/domainkit/opt"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestCompletedTodoOwnershipDoesNotBecomeActiveWork(t *testing.T) {
	e := newTodoEnv(t, nil)
	now, older := time.Now(), time.Now().Add(-8*24*time.Hour)
	putTodo(e.s, Todo{ID: "old", Title: "Earlier task", DoneAt: &older,
		Agents: []TodoAgent{{MachineID: "box", SessionID: "history"}}})
	putTodo(e.s, Todo{ID: "done", Title: "Completed task", DoneAt: &now, Origin: "conv1", Quiet: true,
		Agents: []TodoAgent{
			{MachineID: "box", SessionID: "history", ReleasedAt: &now},
			{MachineID: "box", SessionID: "dismissed", DismissedAt: &now},
			{MachineID: "box", SessionID: "reused"},
		}})
	putTodo(e.s, Todo{ID: "open", Title: "Current task",
		Agents: []TodoAgent{{MachineID: "box", SessionID: "reused"}}})
	putTodo(e.s, Todo{ID: "cancelled", Title: "Cancelled task", DoneAt: &now, DoneBy: db.DoneByCancelled,
		Agents: []TodoAgent{{MachineID: "box", SessionID: "cancelled-history"}}})
	report := e.s.todoReport(context.Background())
	if len(report.Links) != 1 || report.Links[0].TodoID != "open" {
		t.Fatalf("completed work entered active links: %+v", report.Links)
	}
	if len(report.Completed) != 2 ||
		report.Completed[0].TodoID != "cancelled" || report.Completed[0].SessionID != "cancelled-history" ||
		!report.Completed[0].Cancelled || report.Completed[0].Task ||
		report.Completed[1].TodoID != "done" || report.Completed[1].SessionID != "history" ||
		report.Completed[1].Cancelled || report.Completed[1].Task {
		t.Fatalf("completed ownership: %+v", report.Completed)
	}
	if _, ok := e.s.openTodoOfAgent("box", "history"); ok {
		t.Fatal("display-only ownership became supervised work")
	}
	if len(report.Quiet) != 1 || report.Quiet[0].SessionID != "history" {
		t.Fatalf("the existing quiet grace period changed: %+v", report.Quiet)
	}
}

func TestCompletedTodoOwnershipDecoratesAndClearsWithoutTaskSignals(t *testing.T) {
	ft := newFleetTestNoStore(t)
	ft.d.setSessions("mac", []proto.Session{{SessionID: "history"}, {SessionID: "active"}})
	report := &TodoReport{
		Links: []TodoLink{{MachineID: "mac", SessionID: "active", TodoID: "current", Title: "Current task", Task: true}},
		Completed: []TodoLink{
			{MachineID: "mac", SessionID: "history", TodoID: "done", Title: "Completed task"},
			{MachineID: "mac", SessionID: "active", TodoID: "old", Title: "Older task"},
		},
	}
	before := len(ft.toldOf(assistantwire.EventFleetSessions))
	ft.s.fleetTakeSnapshot(Snapshot{Todos: report})
	closed, active := listed(t, ft.s, "mac", "history"), listed(t, ft.s, "mac", "active")
	if closed.Todo != nil || closed.CompletedTodo() == nil || closed.CompletedTodo().ID != "done" || closed.Quiet {
		t.Fatalf("completed ownership changed active/quiet state: %+v", closed)
	}
	if active.Todo == nil || active.Todo.ID != "current" || active.CompletedTodo() != nil {
		t.Fatalf("history displaced current work: %+v", active)
	}
	if got := ft.s.withTask(proto.Interaction{MachineID: "mac", SessionID: "history"}).TaskTitle; got != "" {
		t.Fatalf("completed ownership named a supervised task: %q", got)
	}
	ft.s.fleetTakeSnapshot(Snapshot{Todos: &TodoReport{}})
	if got := listed(t, ft.s, "mac", "history"); got.CompletedTodo() != nil {
		t.Fatalf("a withdrawn association remained on the session: %+v", got.CompletedTodo())
	}
	if len(ft.toldOf(assistantwire.EventFleetSessions)) < before+2 {
		t.Fatal("changing completed ownership did not refresh the session list")
	}
}

// TestAgentsListNeedsYouSupersessionWiring guards the root wiring of the
// fleetstate supersession rule through the real Service: the visible cards, the
// decorated row and the agents_needs_you count must agree. It is the committed
// counterpart of the independent acceptance counterexamples.
func TestAgentsListNeedsYouSupersessionWiring(t *testing.T) {
	now := time.Now().UTC()
	oldCard := now.Add(-time.Hour)
	freshCard := now.Add(-time.Minute)
	closedAt := now.Add(-2 * time.Hour)

	type setup struct {
		id       string
		status   string
		updated  time.Time
		cardAt   time.Time
		cardKind string
		todo     Todo
	}
	cases := []struct {
		name string
		set  setup
		want bool // true: the wait stays; false: it is superseded
	}{
		{"closed", setup{"s", proto.StatusDone, oldCard, oldCard, proto.IxPermission,
			Todo{ID: "t", DoneAt: &now, Agents: []TodoAgent{{MachineID: "mac", SessionID: "s"}}}}, false},
		{"cancelled", setup{"s", proto.StatusDone, oldCard, oldCard, proto.IxQuestion,
			Todo{ID: "t", DoneAt: &now, DoneBy: db.DoneByCancelled, Agents: []TodoAgent{{MachineID: "mac", SessionID: "s"}}}}, false},
		{"reassigned", setup{"old", proto.StatusDone, oldCard, oldCard, proto.IxPermission,
			Todo{ID: "t", Agents: []TodoAgent{{MachineID: "mac", SessionID: "old", ReleasedAt: &now}, {MachineID: "mac", SessionID: "new"}}}}, false},
		{"still working", setup{"s", proto.StatusWorking, freshCard, freshCard, proto.IxPermission,
			Todo{ID: "t", Agents: []TodoAgent{{MachineID: "mac", SessionID: "s"}}}}, true},
		{"fresh wait after close", setup{"s", proto.StatusWorking, freshCard, freshCard, proto.IxPermission,
			Todo{ID: "t", DoneAt: &closedAt, Agents: []TodoAgent{{MachineID: "mac", SessionID: "s", LinkedAt: closedAt.Add(-time.Hour)}}}}, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ft := newFleetTestNoStore(t)
			s := tc.set
			ft.d.setSessions("mac", []proto.Session{{SessionID: s.id, Cwd: "/home/u/project", Status: s.status, UpdatedAt: s.updated}})
			putPending(ft.s, &pending{told: true, ix: proto.Interaction{ID: "ix-" + s.id, MachineID: "mac", SessionID: s.id,
				Kind: s.cardKind, ToolName: "Bash", Summary: "npm test", CreatedAt: s.cardAt}})
			putTodo(ft.s, s.todo)

			cards, _ := ft.s.visiblePendingCards()
			cardVisible := false
			for _, ix := range cards {
				if ix.SessionID == s.id {
					cardVisible = true
				}
			}
			row := listed(t, ft.s, "mac", s.id)

			var round fleetlive.FleetRound
			agents, ixs, told := ft.s.fleetLive().FleetInputsForRound(nil, nil)
			_, view := round.LinkAndCounts(i18n.Default, agents, ixs, told, nil, opt.None[assistantwire.TodoCounts]())
			n := 0
			if view.Counts.AgentsNeedsYou != nil {
				n = view.Counts.AgentsNeedsYou.N
			}

			if tc.want {
				if !cardVisible || row.PendingInteractions < 1 || row.State != proto.StateNeedsYou || n < 1 {
					t.Fatalf("live wait hidden: card=%v pending=%d state=%q count=%d", cardVisible, row.PendingInteractions, row.State, n)
				}
				return
			}
			if cardVisible || row.PendingInteractions != 0 || row.State == proto.StateNeedsYou || n != 0 {
				t.Fatalf("stale wait stayed: card=%v pending=%d state=%q count=%d", cardVisible, row.PendingInteractions, row.State, n)
			}
		})
	}
}
