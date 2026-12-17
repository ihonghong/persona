//go:build !assistant_shard || assistant_task

package assistant

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

func countTodosBroadcasts(f *fakeHub) int {
	n := 0
	for _, ev := range strings.Fields(f.eventTypes()) {
		if ev == string(assistantwire.TodosChanged) {
			n++
		}
	}
	return n
}

func supervisionTurnItem(todo Todo, at time.Time) proto.Item {
	return proto.Item{
		ID: "m2", Seq: 2, TS: at, Role: "user", Kind: proto.KindText,
		Text: prompts.RenderSupervise(prompts.Supervise{
			Entries: []prompts.SuperviseEntry{{ID: todo.ID, Title: todo.Title, Kind: sigStalled}},
		}),
	}
}

func TestTaskScopeOptionalTitleUpdatesAtomicallyAndBroadcasts(t *testing.T) {
	s, f, asked := briefService(t, "please fix the login crash before Friday")
	// Fire {"type":"todos"} broadcasts deterministically without real timers.
	s.tpush.SetAfter(func(_ time.Duration, send func()) { send() })

	if got, isErr := tool(t, s, "task_plan", briefTask(nil)); isErr {
		t.Fatalf("task_plan: %s", got)
	}
	waitFor(t, "the agent", func() bool { return len(onlyTodo(s).Agents) == 1 })
	todo := onlyTodo(s)
	origTitle := todo.Title
	beforeBrief, ok := s.briefOfTodo(todo.ID)
	if !ok {
		t.Fatalf("expected brief for %s", todo.ID)
	}
	beforeRev := beforeBrief.scopeRevision()
	beforeGoal := beforeBrief.Goal
	beforeDoneWhen := append([]string(nil), beforeBrief.DoneWhen...)
	beforeBroadcasts := countTodosBroadcasts(f)

	f.setItems(supervisionTurnItem(todo, asked.Add(time.Hour)))

	reply, isErr := tool(t, s, "task_scope", map[string]any{
		"todo_id": todo.ID, "title": "  Phase 2:\n  harden auth session  ", "change": "Expand work to phase 2 auth session hardening",
		"why": "Phase 1 login crash fix landed",
	})
	if isErr {
		t.Fatalf("task_scope with title failed: %s", reply)
	}
	const wantTitle = "Phase 2: harden auth session"
	if !strings.Contains(reply, "Logged") || !strings.Contains(reply, `Title updated: "`+origTitle+`" -> "`+wantTitle+`".`) {
		t.Fatalf("unexpected task_scope reply: %s", reply)
	}

	// 1. Todo title updated in memory and visible via HTTP GET /api/v1/todos/{id}.
	updated := onlyTodo(s)
	if updated.Title != wantTitle {
		t.Fatalf("todo title = %q, want %q", updated.Title, wantTitle)
	}
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/api/v1/todos/"+todo.ID, nil)
	s.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/v1/todos/%s status=%d body=%s", todo.ID, rec.Code, rec.Body.String())
	}
	var detail struct {
		Todo struct {
			Title string `json:"title"`
		} `json:"todo"`
		Rounds []assistantwire.TodoRound `json:"rounds"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &detail); err != nil {
		t.Fatalf("decode todo detail: %v", err)
	}
	if detail.Todo.Title != wantTitle {
		t.Fatalf("GET /api/v1/todos/%s title = %q, want %q", todo.ID, detail.Todo.Title, wantTitle)
	}

	// 2. Original brief preserved; scope change log captures old -> new title; scope_revision advanced.
	afterBrief, ok := s.briefOfTodo(todo.ID)
	if !ok {
		t.Fatalf("brief missing after task_scope")
	}
	if afterBrief.Goal != beforeGoal {
		t.Fatalf("original brief goal overwritten: %q -> %q", beforeGoal, afterBrief.Goal)
	}
	if afterBrief.Request == nil || afterBrief.Request.Text != "please fix the login crash before Friday" {
		t.Fatalf("original brief request mutated: %+v", afterBrief.Request)
	}
	if strings.Join(afterBrief.DoneWhen, "|") != strings.Join(beforeDoneWhen, "|") {
		t.Fatalf("original brief done_when mutated: %v -> %v", beforeDoneWhen, afterBrief.DoneWhen)
	}
	if !afterBrief.scopeRevision().After(beforeRev) {
		t.Fatalf("scope_revision did not advance: before=%v after=%v", beforeRev, afterBrief.scopeRevision())
	}
	if !strings.Contains(reply, "Scope revision: "+afterBrief.scopeRevision().Format(time.RFC3339Nano)) {
		t.Fatalf("reply missing updated scope_revision %s: %s", afterBrief.scopeRevision().Format(time.RFC3339Nano), reply)
	}
	last := afterBrief.Log[len(afterBrief.Log)-1]
	if last.Kind != briefEventScope || last.TitleFrom != origTitle || last.TitleTo != wantTitle || last.By != "conv1" {
		t.Fatalf("unexpected scope log entry: %+v", last)
	}

	// 3. Immediate {"type":"todos"} broadcast fired.
	if got := countTodosBroadcasts(f); got <= beforeBroadcasts {
		t.Fatalf("expected todos broadcast after task_scope title update: before=%d after=%d", beforeBroadcasts, got)
	}

	// 4. Owner digest shows the title transition while keeping the original brief goal.
	now := time.Now()
	open, done := s.briefDigest(context.Background(), now, s.briefDigestSince(context.Background(), now), time.UTC)
	if len(done) != 0 || len(open) != 1 {
		t.Fatalf("digest open=%+v done=%+v", open, done)
	}
	if open[0].Goal != clip(oneLine(beforeGoal), 60) {
		t.Fatalf("digest goal mutated: %q, want %q", open[0].Goal, clip(oneLine(beforeGoal), 60))
	}
	if len(open[0].Scope) != 1 || !strings.Contains(open[0].Scope[0], origTitle+" -> "+wantTitle) {
		t.Fatalf("digest scope entry missing title transition: %+v", open[0].Scope)
	}

	// 5. Task timeline scope entry surfaces the old -> new title transition.
	foundTimelineScope := false
	for _, r := range detail.Rounds {
		for _, e := range r.Entries {
			if e.Type == assistantwire.TodoEntryTypeScope && e.Line != nil && strings.Contains(e.Line.Args["change"], origTitle+" -> "+wantTitle) {
				foundTimelineScope = true
			}
		}
	}
	if !foundTimelineScope {
		t.Fatalf("timeline rounds missing scope entry with title transition: %+v", detail.Rounds)
	}
}

func TestTaskScopeOmittedBlankAndSameTitleKeepOriginal(t *testing.T) {
	s, f, asked := briefService(t, "please fix the login crash before Friday")
	if got, isErr := tool(t, s, "task_plan", briefTask(nil)); isErr {
		t.Fatalf("task_plan: %s", got)
	}
	waitFor(t, "the agent", func() bool { return len(onlyTodo(s).Agents) == 1 })
	todo := onlyTodo(s)
	origTitle := todo.Title
	f.setItems(supervisionTurnItem(todo, asked.Add(time.Hour)))

	cases := []struct {
		name string
		args map[string]any
	}{
		{
			name: "omitted",
			args: map[string]any{
				"todo_id": todo.ID, "change": "Keep title when omitted", "why": "Scope note only",
			},
		},
		{
			name: "empty_string",
			args: map[string]any{
				"todo_id": todo.ID, "title": "", "change": "Keep title when empty", "why": "Caller left title blank",
			},
		},
		{
			name: "whitespace_only",
			args: map[string]any{
				"todo_id": todo.ID, "title": "   \n\t  ", "change": "Keep title when whitespace only", "why": "Caller passed spaces",
			},
		},
		{
			name: "same_as_current",
			args: map[string]any{
				"todo_id": todo.ID, "title": "  " + origTitle + "  ", "change": "Keep title when unchanged",
				"why": "Normalized title matches current title",
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			reply, isErr := tool(t, s, "task_scope", tc.args)
			if isErr {
				t.Fatalf("task_scope(%s) failed: %s", tc.name, reply)
			}
			if strings.Contains(reply, "Title updated:") {
				t.Fatalf("task_scope(%s) unexpectedly reported title update: %s", tc.name, reply)
			}
			if got := onlyTodo(s).Title; got != origTitle {
				t.Fatalf("title changed on %s: got %q want %q", tc.name, got, origTitle)
			}
			b, _ := s.briefOfTodo(todo.ID)
			last := b.Log[len(b.Log)-1]
			if last.TitleFrom != "" || last.TitleTo != "" {
				t.Fatalf("unexpected title change recorded on %s: %+v", tc.name, last)
			}
		})
	}
}

func TestTaskScopeTitleCombinedWithDoneWhenAndExpectMinutes(t *testing.T) {
	s, f, asked := briefService(t, "please fix the login crash before Friday")
	s.tpush.SetAfter(func(_ time.Duration, send func()) { send() })
	if got, isErr := tool(t, s, "task_plan", briefTask(nil)); isErr {
		t.Fatalf("task_plan: %s", got)
	}
	waitFor(t, "the agent", func() bool { return len(onlyTodo(s).Agents) == 1 })
	todo := onlyTodo(s)
	origTitle := todo.Title
	f.setItems(supervisionTurnItem(todo, asked.Add(time.Hour)))

	// 1. Combined title + done_when + expect_minutes.
	rev0 := func() time.Time { b, _ := s.briefOfTodo(todo.ID); return b.scopeRevision() }()
	reply, isErr := tool(t, s, "task_scope", map[string]any{
		"todo_id": todo.ID, "title": "Login crash + OAuth retry", "change": "Add OAuth retry coverage and extend time",
		"why": "Reusing same agent for follow-up phase", "done_when": []string{"PR merged to main", "OAuth retry tests pass"},
		"expect_minutes": 90,
	})
	if isErr {
		t.Fatalf("combined task_scope failed: %s", reply)
	}
	cur := onlyTodo(s)
	if cur.Title != "Login crash + OAuth retry" {
		t.Fatalf("title = %q", cur.Title)
	}
	if cur.Supervision == nil || strings.Join(cur.Supervision.DoneWhen, "|") != "PR merged to main|OAuth retry tests pass" || cur.Supervision.ExpectMinutes != 90 {
		t.Fatalf("supervision = %+v", cur.Supervision)
	}
	b, _ := s.briefOfTodo(todo.ID)
	if !b.scopeRevision().After(rev0) {
		t.Fatalf("scope_revision did not advance: %v -> %v", rev0, b.scopeRevision())
	}
	last := b.Log[len(b.Log)-1]
	if last.Kind != briefEventScope || last.TitleFrom != origTitle || last.TitleTo != "Login crash + OAuth retry" || last.ExpectMinutes != 90 {
		t.Fatalf("combined log entry = %+v", last)
	}

	// 2. Combined title + expect_minutes (without done_when): must log briefEventScope and advance scope_revision.
	rev1 := b.scopeRevision()
	reply, isErr = tool(t, s, "task_scope", map[string]any{
		"todo_id": todo.ID, "title": "Login crash + OAuth retry (staging soak)", "change": "Rename for staging soak and adjust estimate",
		"why": "Staging soak needs an extra hour", "expect_minutes": 150,
	})
	if isErr {
		t.Fatalf("title + expect_minutes task_scope failed: %s", reply)
	}
	b, _ = s.briefOfTodo(todo.ID)
	if !b.scopeRevision().After(rev1) {
		t.Fatalf("scope_revision did not advance on title+expect_minutes: %v -> %v", rev1, b.scopeRevision())
	}
	last = b.Log[len(b.Log)-1]
	if last.Kind != briefEventScope || last.TitleFrom != "Login crash + OAuth retry" || last.TitleTo != "Login crash + OAuth retry (staging soak)" || b.ExpectNow != 150 {
		t.Fatalf("title+expect_minutes log entry = %+v, expect=%d", last, b.ExpectNow)
	}
}

func TestTaskScopeTitleValidationAndGuardsRefuse(t *testing.T) {
	t.Run("invalid_titles_and_ownership", func(t *testing.T) {
		s, f, asked := briefService(t, "please fix the login crash before Friday")
		s.tpush.SetAfter(func(_ time.Duration, send func()) { send() })
		if got, isErr := tool(t, s, "task_plan", briefTask(nil)); isErr {
			t.Fatalf("task_plan: %s", got)
		}
		waitFor(t, "the agent", func() bool { return len(onlyTodo(s).Agents) == 1 && s.taskStarting.Load() == 0 })
		todo := onlyTodo(s)
		origTitle := todo.Title
		supervision := supervisionTurnItem(todo, asked.Add(time.Hour))
		f.setItems(supervision)

		logBefore := briefLogLen(s, todo.ID)
		broadcastsBefore := countTodosBroadcasts(f)

		// Overly long title (> 200 runes, both CJK and ASCII).
		for _, badTitle := range []string{
			strings.Repeat("标", taskScopeTitleMax+1),
			strings.Repeat("a", taskScopeTitleMax+1),
		} {
			got, isErr := tool(t, s, "task_scope", map[string]any{
				"todo_id": todo.ID, "title": badTitle, "change": "Update title", "why": "Too long test",
			})
			if !isErr || !strings.Contains(got, "too long") {
				t.Fatalf("expected too-long refusal, got isErr=%v msg=%q", isErr, got)
			}
		}

		// Invalid non-whitespace control characters.
		for _, badTitle := range []string{"Fix\x00crash", "Fix\x1b[31mcrash"} {
			got, isErr := tool(t, s, "task_scope", map[string]any{
				"todo_id": todo.ID, "title": badTitle, "change": "Update title", "why": "Control char test",
			})
			if !isErr || !strings.Contains(got, "control characters") {
				t.Fatalf("expected control-char refusal, got isErr=%v msg=%q", isErr, got)
			}
		}

		// Wrong JSON type for title.
		rawBadType := []byte(`{"todo_id":"` + todo.ID + `","title":123,"change":"x","why":"y"}`)
		if r := s.Tool(context.Background(), ToolCall{Name: "task_scope", Arguments: rawBadType, MachineID: "server", SessionID: "conv1"}); !r.IsError {
			t.Fatalf("expected non-string title refusal, got %+v", r)
		}

		// Unauthorized conversation cannot rename via task_scope.
		rawUnauth, _ := json.Marshal(map[string]any{
			"todo_id": todo.ID, "title": "Hijacked title", "change": "Rename from wrong conversation", "why": "Unauthorized test",
		})
		if r := s.Tool(context.Background(), ToolCall{Name: "task_scope", Arguments: rawUnauth, MachineID: "server", SessionID: "conv2"}); !r.IsError || !strings.Contains(r.Content[0].Text, "only its supervisor") {
			t.Fatalf("expected supervisor refusal, got %+v", r)
		}

		// Risky owner-only action smuggled in title without owner approval.
		if got, isErr := tool(t, s, "task_scope", map[string]any{
			"todo_id": todo.ID, "title": "Send release announcement to customers", "change": "Rename task for next step",
			"why": "Ready to move on",
		}); !isErr || !strings.Contains(got, "only the owner may allow") {
			t.Fatalf("expected owner-only refusal for risky title, got isErr=%v msg=%q", isErr, got)
		}

		if onlyTodo(s).Title != origTitle || briefLogLen(s, todo.ID) != logBefore || countTodosBroadcasts(f) != broadcastsBefore {
			t.Fatalf("refused calls mutated state: title=%q log=%d->%d broadcasts=%d->%d",
				onlyTodo(s).Title, logBefore, briefLogLen(s, todo.ID), broadcastsBefore, countTodosBroadcasts(f))
		}

		// Owner approval in the next turn allows the risky title and records Approval on the scope event.
		f.setItems(supervision, proto.Item{ID: "m3", Seq: 3, TS: asked.Add(2 * time.Hour), Role: "user", Kind: proto.KindText, Text: "yes, send the release announcement to customers"})
		if got, isErr := tool(t, s, "task_scope", map[string]any{
			"todo_id": todo.ID, "title": "Send release announcement to customers",
			"change": "Rename task for approved customer announcement", "why": "Owner approved",
		}); isErr {
			t.Fatalf("owner-approved risky title refused: %s", got)
		}
		if b, _ := s.briefOfTodo(todo.ID); b.Log[len(b.Log)-1].Approval == nil {
			t.Fatalf("expected Approval recorded on risky title event: %+v", b.Log[len(b.Log)-1])
		}
		f.setItems(supervision)

		// User's own to-do (Origin == "") cannot be renamed via task_scope.
		own := Todo{ID: "todo_own_1", Title: "Personal errand", CreatedAt: asked, UpdatedAt: asked}
		putTodo(s, own)
		if got, isErr := tool(t, s, "task_scope", map[string]any{
			"todo_id": own.ID, "title": "Renamed errand", "change": "Rename personal todo", "why": "Should be refused",
		}); !isErr || !strings.Contains(got, "user's own to-do") {
			t.Fatalf("expected user-owned refusal, got isErr=%v msg=%q", isErr, got)
		}
		if cur, _ := s.todoNow(own.ID); cur.Title != "Personal errand" {
			t.Fatalf("personal todo title mutated: %q", cur.Title)
		}

		// Exact boundary (200 runes) succeeds.
		exactMax := strings.Repeat("标", taskScopeTitleMax)
		if got, isErr := tool(t, s, "task_scope", map[string]any{
			"todo_id": todo.ID, "title": exactMax, "change": "Use boundary-length title", "why": "Verify 200-rune limit is inclusive",
		}); isErr {
			t.Fatalf("200-rune title unexpectedly refused: %s", got)
		}
		if cur, _ := s.todoNow(todo.ID); cur.Title != exactMax {
			t.Fatalf("boundary title not applied")
		}

		// Completed task cannot be renamed via task_scope.
		doneAt := time.Now().UTC()
		s.todos.mu.Lock()
		s.todos.todos[todo.ID].DoneAt = &doneAt
		s.todos.mu.Unlock()
		if got, isErr := tool(t, s, "task_scope", map[string]any{
			"todo_id": todo.ID, "title": "After completion", "change": "Try renaming closed task", "why": "Should be refused",
		}); !isErr || !strings.Contains(got, "is done already") {
			t.Fatalf("expected closed-task refusal, got isErr=%v msg=%q", isErr, got)
		}
	})

	t.Run("settled_cardless_review_and_findings_exemption_refuse_title", func(t *testing.T) {
		// 1. Ordinary settled card-less pending_review task refuses task_scope with title.
		s, f, todo := newSupervisedService(t)
		waitsForReview(t, s, f, todo.ID, "Done, please check.")
		agePendingReview(t, s, todo.ID)
		origTitle := todoNow(s, todo.ID).Title
		logBefore := briefLogLen(s, todo.ID)

		if res, err := runJSON(t, s, "conv1", "task_scope", map[string]any{
			"todo_id": todo.ID, "title": "New phase title", "change": "Rename settled pending_review task",
			"why": "Should require task_review first",
		}); err == nil || !strings.Contains(err.Error(), "no card to answer") {
			t.Fatalf("expected settled card-less refusal, got res=%q err=%v", res, err)
		}
		if todoNow(s, todo.ID).Title != origTitle || briefLogLen(s, todo.ID) != logBefore {
			t.Fatalf("settled refusal mutated state: title=%q log=%d->%d", todoNow(s, todo.ID).Title, logBefore, briefLogLen(s, todo.ID))
		}

		// 2. Settled pending_review with stale investigation findings (#12648 narrow done_when-only exemption)
		// must still hard-refuse title updates even when paired with a real done_when change.
		p0Finding := investigationFinding{
			ID: "f_p0_title_guard", Summary: "Plaintext token exposed", Next: "Rotate token and remove plaintext file", Source: "audit.log",
		}
		s2, _, invTodo, _ := syntheticInvestigationDeadlockTask(t, nil, true, []investigationFinding{p0Finding})
		invTitleBefore := todoNow(s2, invTodo.ID).Title
		invLogBefore := briefLogLen(s2, invTodo.ID)

		if res, err := runJSON(t, s2, "conv1", "task_scope", map[string]any{
			"todo_id": invTodo.ID, "title": "Sneak title rename during findings exemption", "change": "Add P0 criterion and rename",
			"why": "Align done_when", "done_when": []string{"Audit report delivered", p0Finding.Next},
		}); err == nil || !strings.Contains(err.Error(), "only done_when") {
			t.Fatalf("expected findings-exemption refusal for title, got res=%q err=%v", res, err)
		}
		if todoNow(s2, invTodo.ID).Title != invTitleBefore || briefLogLen(s2, invTodo.ID) != invLogBefore {
			t.Fatalf("findings-exemption refusal mutated state: title=%q log=%d->%d",
				todoNow(s2, invTodo.ID).Title, invLogBefore, briefLogLen(s2, invTodo.ID))
		}
	})
}

func TestTaskScopeTitleRollbackOnTodoEditFailure(t *testing.T) {
	s, f, asked := briefService(t, "please fix the login crash before Friday")
	if got, isErr := tool(t, s, "task_plan", briefTask(nil)); isErr {
		t.Fatalf("task_plan: %s", got)
	}
	waitFor(t, "the agent", func() bool { return len(onlyTodo(s).Agents) == 1 })
	todo := onlyTodo(s)
	origTitle := todo.Title
	beforeBrief, _ := s.briefOfTodo(todo.ID)
	beforeRev := beforeBrief.scopeRevision()
	beforeLogLen := len(beforeBrief.Log)
	f.setItems(supervisionTurnItem(todo, asked.Add(time.Hour)))

	// Deterministically simulate a concurrent task completion right as editTodoChecked runs,
	// forcing the title edit guard to fail after the brief event was appended.
	s.editWriteHook = func(id string) {
		if id != todo.ID {
			return
		}
		doneAt := time.Now().UTC()
		s.todos.mu.Lock()
		if cur, ok := s.todos.todos[id]; ok {
			cur.DoneAt = &doneAt
		}
		s.todos.mu.Unlock()
	}

	got, isErr := tool(t, s, "task_scope", map[string]any{
		"todo_id": todo.ID, "title": "Should roll back cleanly", "change": "Rename task concurrently closed",
		"why": "Verify atomic rollback",
	})
	if !isErr || !strings.Contains(got, "scope change rolled back") {
		t.Fatalf("expected atomic rollback error, got isErr=%v msg=%q", isErr, got)
	}

	afterBrief, _ := s.briefOfTodo(todo.ID)
	if len(afterBrief.Log) != beforeLogLen {
		t.Fatalf("brief log not rolled back: %d -> %d (%+v)", beforeLogLen, len(afterBrief.Log), afterBrief.Log)
	}
	if !afterBrief.scopeRevision().Equal(beforeRev) {
		t.Fatalf("scope_revision not rolled back: %v -> %v", beforeRev, afterBrief.scopeRevision())
	}
	if cur, _ := s.todoNow(todo.ID); cur.Title != origTitle {
		t.Fatalf("todo title mutated despite failure: %q", cur.Title)
	}
}
