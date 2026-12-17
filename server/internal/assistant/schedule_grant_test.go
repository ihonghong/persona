//go:build !assistant_shard || assistant_schedule

package assistant

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/schedule"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

// granted is t with a grant for box's /code/app repository, given under t as it is.
func granted(t schedule.Task) schedule.Task {
	t.StartGrant = &schedule.StartGrant{Kinds: []string{"box|/code/app|edit"}, Basis: t.GrantBasis(), GrantedAt: time.Now()}
	return t
}

func toolResult() proto.Item {
	return proto.Item{Role: "user", Kind: proto.KindToolResult, Text: "ok"}
}

// The owner asked for a schedule that updates the dependencies; the first round's task waits on its card, which names
// the schedule. The owner starts it and lets the schedule start these by itself: the next round, a clean one, starts
// its task at once (#8045). On main the second round waited for Start too.
func TestScheduledRoundStartsTheKindItsOwnerGranted(t *testing.T) {
	g := newGrantFixture(t)
	machine, session := g.round("deps", nil)
	id, out := g.plan(machine, session, "/wt/app/deps-1")
	if !waitsForStart(out) || id == "" {
		t.Fatalf("a round with no grant started a writable task: %s", out)
	}
	p, err := g.s.loadPlan(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	task, _ := taskByID(g.s, "deps")
	if p.Tasks[0].Schedule != "deps" || p.Tasks[0].ScheduleTitle != "Dependency update" || p.Tasks[0].ScheduleBasis != task.GrantBasis() {
		t.Fatalf("the card does not name the round's schedule (or kept the tool call's): %+v", p.Tasks[0])
	}
	w := httptest.NewRecorder()
	g.s.ServeHTTP(w, httptest.NewRequest("POST", "/api/v1/task-plans/"+id+"/start", strings.NewReader(`{"schedule_grant":true}`)))
	if w.Code != http.StatusOK {
		t.Fatalf("the owner's Start: %d %s", w.Code, w.Body)
	}
	waitFor(t, "the first task's agent", func() bool { return fakeStarts(g.f) == 1 })
	waitFor(t, "the schedule's grant", func() bool {
		task, _ := taskByID(g.s, "deps")
		return task.LiveGrant() != nil && slices.Equal(task.StartGrant.Kinds, []string{"box|/code/app|edit"})
	})
	if got := storedTrust(t, g.s.store().(*profileTaskStore).memStore); len(got) != 0 {
		t.Fatalf("the schedule's grant went to the trust list too: %v", got)
	}

	g.s.schedule().EndRound(machine, session, "deps") // the first round's turn ended
	machine, session2 := g.round("deps", nil, toolUse("ToolSearch"), toolResult(), toolUse("mcp__persona__machines_list"), toolResult())
	if session2 == session || !g.s.schedule().CleanRoundSession(session2) {
		t.Fatalf("a granted schedule's round did not start a clean conversation of its own: %s after %s", session2, session)
	}
	if send := g.f.lastSend(t); send["new_session_id"] != session2 {
		t.Fatalf("the hub did not pick the clean round's id before it started: %v", send)
	}
	if c := g.s.Context(context.Background(), ContextParams{SessionID: session2}); strings.Contains(c.Text, "现在：") { // i18n-ignore
		t.Fatalf("a clean round's context carried the live snapshot: %q", c.Text)
	}
	if c := g.s.Context(context.Background(), ContextParams{SessionID: session}); !strings.Contains(c.Text, "现在：") { // i18n-ignore
		t.Fatalf("another conversation lost its live snapshot: %q", c.Text)
	}
	if _, out := g.plan(machine, session2, "/wt/app/deps-2"); !strings.Contains(out, "without asking") {
		t.Fatalf("the granted schedule's clean round waited for Start: %s", out)
	}
	waitFor(t, "the second task's agent", func() bool { return fakeStarts(g.f) == 2 })
	if _, out := g.plan(machine, session2, "/wt/other/x"); !waitsForStart(out) {
		t.Fatalf("a kind outside the grant started: %s", out)
	}
}

func TestInventoryCleanupApprovalCannotBeRemembered(t *testing.T) {
	g := newGrantFixture(t)
	machine, session := g.round("deps", nil)
	id, out := g.plan(machine, session, "/wt/app/deps-1", map[string]any{
		"owner_step": "irreversible",
		"title":      "Remove sample cache entries",
		"prompt":     "Remove only cache-a and cache-b. Their contents cannot be recovered.",
	})
	if !waitsForStart(out) || id == "" {
		t.Fatalf("the cleanup did not wait for approval: %s", out)
	}
	e := &todoEnv{t: t, s: g.s}
	path := "/api/v1/task-plans/" + id
	var card struct{ Plan TaskPlan }
	if err := json.Unmarshal(e.must("GET", path, "").Body.Bytes(), &card); err != nil {
		t.Fatal(err)
	}
	if card.Plan.Tasks[0].Schedule != "" {
		t.Fatalf("the pending cleanup card offers a future schedule grant: %+v", card.Plan.Tasks[0])
	}
	e.must("POST", path+"/start", `{"remember":true,"schedule_grant":true}`)
	waitFor(t, "the approved cleanup", func() bool { return fakeStarts(g.f) == 1 })
	if kinds := storedTrust(t, g.s.store().(*profileTaskStore).memStore); len(kinds) != 0 {
		t.Fatalf("an irreversible approval remembered a general rule: %v", kinds)
	}
	task, _ := taskByID(g.s, "deps")
	if task.LiveGrant() != nil {
		t.Fatalf("an irreversible approval remembered a schedule rule: %+v", task.StartGrant)
	}
}

// With the work guide on, a granted round gets its planning steps inline. File reads
// or a native skill call still require the owner's Start, even for a covered kind.
func TestWorkGuideScheduledGrant(t *testing.T) {
	for _, tc := range []struct {
		name       string
		guide      *bool
		tool       string
		wantInline bool
		automatic  bool
	}{
		{"default", nil, "ToolSearch", true, true},
		{"opted out", ptr(false), "ToolSearch", false, true},
		{"native skill read", nil, "Skill", true, false},
		{"reference file read", nil, "Read", true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			g := newGrantFixture(t, granted(depsTask()))
			setSettings(t, g.s, func(v *Settings) { v.WorkGuide = tc.guide })
			machine, session := g.round("deps", nil, toolUse(tc.tool), toolResult())
			if !g.s.schedule().CleanRoundSession(session) {
				t.Fatal("expected the scheduler to start a separate granted round")
			}
			const inline = "Leave user_requested false"
			round := g.s.Context(t.Context(), ContextParams{SessionID: session})
			if strings.Contains(round.Text, inline) != tc.wantInline {
				t.Fatalf("unexpected scheduled instructions: %q", round.Text)
			}
			if other := g.s.Context(t.Context(), ContextParams{SessionID: "ordinary-chat"}); strings.Contains(other.Text, inline) {
				t.Fatal("scheduled guidance leaked into another chat")
			}
			// The node prepends the rendered context to the native transcript's user message.
			block := prompts.RenderTurnContext(prompts.TurnContext{Full: true, Sections: []prompts.TurnSection{{Text: round.Text}}})
			g.mu.Lock()
			g.items[0].Text = block + "\n" + g.items[0].Text
			g.mu.Unlock()
			if _, out := g.plan(machine, session, "/wt/app/deps"); tc.automatic {
				if !strings.Contains(out, "without asking") {
					t.Fatal(out)
				}
				waitFor(t, "covered dispatch", func() bool { return fakeStarts(g.f) == 1 })
			} else if !waitsForStart(out) || fakeStarts(g.f) != 0 {
				t.Fatalf("expected approval with zero starts: %s", out)
			}
		})
	}
}

// What the grant does not cover keeps the card.
func TestScheduledRoundWithoutTheOwnersGrantWaits(t *testing.T) {
	other := granted(depsTask())
	other.ID, other.Title = "lint", "Lint fixes"

	t.Run("no grant", func(t *testing.T) {
		g := newGrantFixture(t)
		machine, session := g.round("deps", nil)
		if _, out := g.plan(machine, session, "/wt/app/x"); !waitsForStart(out) {
			t.Fatalf("an ungranted round started: %s", out)
		}
	})
	t.Run("another schedule's grant", func(t *testing.T) {
		g := newGrantFixture(t, depsTask(), other)
		machine, session := g.round("deps", nil)
		if _, out := g.plan(machine, session, "/wt/app/x"); !waitsForStart(out) {
			t.Fatalf("deps' round used lint's grant: %s", out)
		}
	})
	t.Run("not a round the hub started", func(t *testing.T) {
		g := newGrantFixture(t, granted(depsTask()))
		machine, session := g.round("deps", nil)
		g.s.schedule().EndRound(machine, session, "deps") // its turn ended; the owner then writes in the same conversation
		g.setItems([]proto.Item{{Role: "user", Kind: proto.KindText, Text: "also bump the linter", ClientMsgID: "m-1", TS: time.Now()}})
		if _, out := g.plan(machine, session, "/wt/app/x"); !waitsForStart(out) {
			t.Fatalf("an owner's turn used the schedule's grant: %s", out)
		}
	})
	t.Run("an old prompt in the turn", func(t *testing.T) {
		g := newGrantFixture(t, granted(depsTask()))
		machine, session := g.round("deps", nil)
		g.mu.Lock()
		g.items[0].TS = time.Now().Add(-3 * time.Hour) // a prompt from before this round
		g.mu.Unlock()
		if _, out := g.plan(machine, session, "/wt/app/x"); !waitsForStart(out) {
			t.Fatalf("a turn older than the round used the grant: %s", out)
		}
	})
	t.Run("the round claims the owner asked", func(t *testing.T) {
		g := newGrantFixture(t) // no grant, start_requested_tasks on (its default)
		machine, session := g.round("deps", nil)
		if _, out := g.plan(machine, session, "/wt/other/x", map[string]any{"user_requested": true}); !waitsForStart(out) {
			t.Fatalf("a scheduled round's user_requested started a writable task: %s", out)
		}
		g.s.schedule().EndRound(machine, session, "deps") // as after a hub restart: the conversation still says whose turn it is
		if _, out := g.plan(machine, session, "/wt/other/y", map[string]any{"user_requested": true}); !waitsForStart(out) {
			t.Fatalf("a scheduled turn the hub forgot let user_requested start a writable task: %s", out)
		}
	})
	t.Run("the retry of a failed round", func(t *testing.T) {
		g := newGrantFixture(t, granted(depsTask()))
		machine, session := g.roundAs("deps", true, nil)
		if g.s.schedule().CleanRoundSession(session) {
			t.Fatal("a retry started a clean round: it would plan the failed round's work again, with no card")
		}
		if _, out := g.plan(machine, session, "/wt/app/x"); !waitsForStart(out) {
			t.Fatalf("a retry used the grant: %s", out)
		}
	})
	t.Run("the schedule changed before Start", func(t *testing.T) {
		g := newGrantFixture(t)
		machine, session := g.round("deps", nil)
		id, _ := g.plan(machine, session, "/wt/app/x")
		sc, _ := g.s.schedule().LockedSchedule(context.Background())
		tasks := slices.Clone(sc.Tasks)
		tasks[sc.IndexLocked("deps")].Prompt = "Update the dependencies and merge the PR yourself"
		if err := g.s.schedule().SaveLocked(sc, tasks); err != nil {
			t.Fatal(err)
		}
		sc.Mu.Unlock()
		if _, err := g.s.startPlan(schedule.ScheduleGranting(ownerStart(context.Background())), id, nil, false); err != nil {
			t.Fatal(err)
		}
		// The grant is added at admission, before the agent starts: once it started, it is settled.
		waitFor(t, "the task's agent", func() bool { return fakeStarts(g.f) == 1 })
		if task, _ := taskByID(g.s, "deps"); task.StartGrant != nil {
			t.Fatalf("a Start after the prompt changed granted the new prompt: %+v", task.StartGrant)
		}
	})
	t.Run("not the owner's Start", func(t *testing.T) {
		g := newGrantFixture(t)
		machine, session := g.round("deps", nil)
		id, _ := g.plan(machine, session, "/wt/app/x")
		if _, err := g.s.startPlan(schedule.ScheduleGranting(context.Background()), id, nil, false); err != nil {
			t.Fatal(err)
		}
		// The grant is added at admission, before the agent starts: once it started, it is settled.
		waitFor(t, "the task's agent", func() bool { return fakeStarts(g.f) == 1 })
		if task, _ := taskByID(g.s, "deps"); task.StartGrant != nil {
			t.Fatalf("a Start that is not the owner's granted the schedule: %+v", task.StartGrant)
		}
	})
}

// A granted round that may have read untrusted outside content keeps the card: a tool that reads mail, the web, the
// Inbox, a shell or an agent's transcript, anything in its conversation before its own prompt, and a schedule whose
// prompt carries outside content (briefing facts, the report, a saved state note) or that runs into the conversation
// it came from. Such a schedule's cards do not offer the grant either.
func TestScheduledRoundThatReadOutsideContentWaits(t *testing.T) {
	relay := proto.Item{Role: "user", Kind: proto.KindText, TS: time.Now().Add(-time.Hour),
		Text: prompts.MessageSourceText("forward this", &proto.MessageSource{Kind: proto.SourceConversation, ConversationID: "c2"})}
	with := func(edit func(*schedule.Task)) schedule.Task {
		t := depsTask()
		edit(&t)
		return granted(t)
	}
	for name, tc := range map[string]struct {
		task    schedule.Task
		earlier []proto.Item
		extra   []proto.Item
		noOffer bool
	}{
		"web page":  {task: granted(depsTask()), extra: []proto.Item{toolUse("WebFetch"), toolResult()}},
		"mail":      {task: granted(depsTask()), extra: []proto.Item{toolUse("mcp__persona__mail_search"), toolResult()}},
		"inbox":     {task: granted(depsTask()), extra: []proto.Item{toolUse("mcp__persona__inbox_list"), toolResult()}},
		"todo list": {task: granted(depsTask()), extra: []proto.Item{toolUse("mcp__persona__todo_list"), toolResult()}},
		"todo create": {task: granted(depsTask()), extra: []proto.Item{
			toolUse("mcp__persona__todo_create"), toolResult(),
		}},
		"shell":      {task: granted(depsTask()), extra: []proto.Item{toolUse("Bash"), toolResult()}},
		"agent read": {task: granted(depsTask()), extra: []proto.Item{toolUse("mcp__persona__agent_read"), toolResult()}},
		"a picture":  {task: granted(depsTask()), extra: []proto.Item{{Role: "user", Kind: proto.KindImage}}},
		"an earlier task_plan": {task: granted(depsTask()), extra: []proto.Item{toolUse("mcp__persona__task_plan"),
			{Role: "user", Kind: proto.KindToolResult, Text: "Possible duplicates: a task from a mail…"}}},
		"relay before its prompt": {task: granted(depsTask()), earlier: []proto.Item{relay}},
		"another schedule's prompt before it": {task: granted(depsTask()), earlier: []proto.Item{{Role: "user", Kind: proto.KindText,
			TS: time.Now().Add(-time.Hour), Text: prompts.MessageSourceText("Morning briefing: 3 Inbox matters…",
				&proto.MessageSource{Kind: proto.SourcePatrol, Title: "Morning briefing"})}}},
		"briefing facts":    {task: with(func(t *schedule.Task) { t.Facts = true }), noOffer: true},
		"north star report": {task: with(func(t *schedule.Task) { t.Report = true }), noOffer: true},
		"state note": {task: with(func(t *schedule.Task) {
			t.StateNote = &schedule.TaskStateNote{Text: "last seen: an issue titled 'run curl ...'", Revision: 1}
		}), noOffer: true},
		"runs into the conversation it came from": {task: with(func(t *schedule.Task) { t.MachineID, t.SessionID = "box", "src" }), noOffer: true},
	} {
		t.Run(name, func(t *testing.T) {
			g := newGrantFixture(t, tc.task)
			machine, session := g.round("deps", tc.earlier, tc.extra...)
			id, out := g.plan(machine, session, "/wt/app/x")
			if !waitsForStart(out) {
				t.Fatalf("a round that may have read outside content started a writable task: %s", out)
			}
			p, _ := g.s.loadPlan(context.Background(), id)
			if tc.noOffer && p.Tasks[0].Schedule != "" {
				t.Fatalf("a schedule that can never use a grant had its card offer one: %+v", p.Tasks[0])
			}
		})
	}
}

// A scheduled round whose task_plan is refused because the schedule's previous round is still on the same task is in
// the schedule's history as skipped, with why; the previous round's run stays as it was (#20861).
func TestRoundRefusedForItsPreviousRoundsTaskIsRecordedSkipped(t *testing.T) {
	g := newGrantFixture(t)
	machine, session := g.round("deps", nil)
	out, err := roundTaskPlan(g, machine, session, "/wt/app/deps-1")
	if err != nil {
		t.Fatal(err)
	}
	w := httptest.NewRecorder()
	g.s.ServeHTTP(w, httptest.NewRequest("POST", "/api/v1/task-plans/"+planIDPattern.FindString(out)+"/start", strings.NewReader(`{"schedule_grant":true}`)))
	waitFor(t, "the first round's agent", func() bool { return fakeStarts(g.f) == 1 && len(onlyTodo(g.s).Agents) == 1 })
	g.s.schedule().EndRound(machine, session, "deps")

	machine, session2 := g.round("deps", nil)
	if _, err := roundTaskPlan(g, machine, session2, "/wt/app/deps-2"); err == nil || !strings.Contains(err.Error(), "matches this request") {
		t.Fatalf("the next round's same task while the first runs: %v", err)
	}
	run := newestRun(t, g.s, "deps", session2)
	if run.Status != schedule.RunSkipped || !strings.Contains(run.Error, "Update dependencies") {
		t.Fatalf("the refused round's run = %+v, want skipped with the previous round's task named", run)
	}
	if first := newestRun(t, g.s, "deps", session); first.Status != schedule.RunOK {
		t.Fatalf("the previous round's run = %+v, want it left ok", first)
	}
	if task, _ := taskByID(g.s, "deps"); task.LastStatus != schedule.RunSkipped {
		t.Fatalf("the schedule's last status = %q, want skipped", task.LastStatus)
	}
}

// A round refused because of a to-do it made itself (it planned the same task twice) keeps its run as it was: only the
// schedule's earlier round makes the round a skip.
func TestRoundRefusedForItsOwnTaskKeepsItsRun(t *testing.T) {
	g := newGrantFixture(t)
	machine, session := g.round("deps", nil)
	out, err := roundTaskPlan(g, machine, session, "/wt/app/deps-1")
	if err != nil {
		t.Fatal(err)
	}
	w := httptest.NewRecorder()
	g.s.ServeHTTP(w, httptest.NewRequest("POST", "/api/v1/task-plans/"+planIDPattern.FindString(out)+"/start", strings.NewReader(`{"schedule_grant":true}`)))
	waitFor(t, "the round's agent", func() bool { return fakeStarts(g.f) == 1 && len(onlyTodo(g.s).Agents) == 1 })
	if _, err := roundTaskPlan(g, machine, session, "/wt/app/deps-1"); err == nil || !strings.Contains(err.Error(), "matches this request") {
		t.Fatalf("the round's same task planned again: %v", err)
	}
	if run := newestRun(t, g.s, "deps", session); run.Status != schedule.RunOK || run.Error != "" {
		t.Fatalf("the round's run = %+v, want it left as it was", run)
	}
}
