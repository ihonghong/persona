package workspace

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistant/todo/journey"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
)

// traceRequest asks route pattern of the views for to-do id, as a device of role ("" for a full device).
func traceRequest(t *testing.T, base *platformtest.FakeBase, pattern, id, role string) *httptest.ResponseRecorder {
	t.Helper()
	fn := base.Route(pattern)
	if fn == nil {
		t.Fatalf("no route %q among %v", pattern, base.Patterns())
	}
	method, path, _ := strings.Cut(pattern, " ")
	r := httptest.NewRequest(method, strings.ReplaceAll(path, "{id}", id), nil)
	r.SetPathValue("id", id)
	if role != "" {
		r.Header.Set(assistantwire.RoleHeader, role)
	}
	w := httptest.NewRecorder()
	fn(w, r)
	return w
}

const tracePattern = "GET /api/v1/todos/{id}/trace"

func TestCausalTraceRouteAnswersTheToDosEvents(t *testing.T) {
	base := platformtest.NewBase(t)
	h := newHost(base)
	h.tasks["t1"] = newTask("t1", "Ship the report")
	created := time.Date(2026, 12, 2, 10, 0, 0, 0, time.UTC)
	h.blockers = map[string][]db.TodoBlockerRow{"t1": {{ID: "b1", TodoID: "t1", Kind: "pr", TargetRef: "https://example.com/pr/1", State: "active", CreatedAt: created}}}
	New(h).CausalTraceRoutes()

	w := traceRequest(t, base, tracePattern, "t1", "")
	if w.Code != http.StatusOK {
		t.Fatalf("status %d: %s", w.Code, w.Body)
	}
	var resp assistantwire.TodoCausalTraceResponse
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if resp.TodoID != "t1" || resp.Title != "Ship the report" || resp.Count != len(resp.Events) || resp.Count == 0 {
		t.Fatalf("trace %+v", resp)
	}
	var kinds []string
	for _, e := range resp.Events {
		kinds = append(kinds, string(e.Kind))
	}
	if !slices.Contains(kinds, "created") || !slices.Contains(kinds, "blocker_added") {
		t.Fatalf("events %v: want the creation and the blocker", kinds)
	}
	if got := h.askedOf(); slices.Contains(got, "ask t1") || slices.Contains(got, "neighbors t1") {
		t.Fatalf("the trace read the journey's graph: %v", got)
	}
}

func TestTraceRoutesRefuseWhatTheyMayNotShow(t *testing.T) {
	for _, pattern := range []string{tracePattern, assistantwire.RouteTodoJourney} {
		base := platformtest.NewBase(t)
		h := newHost(base)
		h.tasks["t1"] = newTask("t1", "Private")
		h.hidden = map[string]bool{"t1": true}
		c := New(h)
		c.CausalTraceRoutes()
		c.JourneyRoutes()

		if w := traceRequest(t, base, pattern, "t9", ""); w.Code != http.StatusNotFound || !strings.Contains(w.Body.String(), "todo_not_found") {
			t.Errorf("%s, unknown to-do: %d %s", pattern, w.Code, w.Body)
		}
		if w := traceRequest(t, base, pattern, "t1", "extension"); w.Code != http.StatusNotFound || !strings.Contains(w.Body.String(), "todo_not_found") {
			t.Errorf("%s, a to-do the extension may not see: %d %s", pattern, w.Code, w.Body)
		}
		if w := traceRequest(t, base, pattern, "t1", ""); w.Code != http.StatusOK {
			t.Errorf("%s, a full device: %d %s", pattern, w.Code, w.Body)
		}
		if got := len(h.hiddenAsked); got != 1 {
			t.Errorf("%s: asked what the extension may see %d times, want only for the extension's request", pattern, got)
		}

		h.loadErr = errBookDown
		if w := traceRequest(t, base, pattern, "t1", ""); w.Code != http.StatusServiceUnavailable || !strings.Contains(w.Body.String(), errBookDown.Error()) {
			t.Errorf("%s, the book cannot load: %d %s", pattern, w.Code, w.Body)
		}
	}
}

func TestJourneyRouteServesTheVisualAndTheJourneyOnTheViewsClock(t *testing.T) {
	base := platformtest.NewBase(t)
	h := newHost(base)
	h.tasks["t1"] = newTask("t1", "Ship the report")
	New(h).JourneyRoutes()
	if got := base.Patterns(); !slices.Equal(got, []string{
		assistantwire.RouteTodoVisual, assistantwire.RouteTodoJourney,
		assistantwire.RouteTaskVisual, assistantwire.RouteTaskJourney,
	}) {
		t.Fatalf("routes %v", got)
	}
	w := traceRequest(t, base, assistantwire.RouteTodoJourney, "t1", "")
	if w.Code != http.StatusOK {
		t.Fatalf("status %d: %s", w.Code, w.Body)
	}
	if got := h.askedOf(); !slices.Contains(got, "ask t1") || !slices.Contains(got, "neighbors t1") {
		t.Fatalf("the journey did not read its graph: %v", got)
	}
}

func TestJourneyInputReadsTheGraphOnlyWhenAsked(t *testing.T) {
	base := platformtest.NewBase(t)
	asked := time.Date(2026, 12, 3, 8, 0, 0, 0, time.UTC)
	st := &traceStore{
		MemStore:  &platformtest.MemStore{},
		recovery:  db.TodoRecoveryState{TodoID: "t1", MachineID: "mac", SessionID: "s-1", RecoveryAttempts: 2},
		decisions: []db.TodoDecisionRow{{ID: "d1", TodoID: "t1", Question: "Which?", Choice: "A", Source: "owner"}},
		row:       &db.TodoRow{ID: "t1", Title: "Ship the report", LifecycleState: "observed", ReviewCount: 3},
	}
	base.SetStore(st)
	h := newHost(base)
	h.tasks["t1"] = newTask("t1", "Ship the report")
	h.tasks["t2"] = newTask("t2", "Its step")
	h.neighbors = map[string][]string{"t1": {"t2"}}
	h.waitingSince = map[string]time.Time{"t1": asked}
	h.queue = map[string][]journey.QueueItem{"t1": {{PlanID: "p1", TaskIndex: 1, TodoID: "t1", Queue: &journey.Queue{Key: "repo"}}}}
	c := New(h)

	in, err := c.JourneyInput(t.Context(), h.tasks["t1"], false, false)
	if err != nil {
		t.Fatal(err)
	}
	if in.Todo.ID != "t1" || in.Todo.Title != "Ship the report" || len(in.Queue) != 1 || in.Queue[0].PlanID != "p1" {
		t.Fatalf("input %+v", in)
	}
	if in.Recovery == nil || in.Recovery.RecoveryAttempts != 2 || len(in.Decisions) != 1 || in.Decisions[0].Choice != "A" {
		t.Fatalf("recovery %+v, decisions %+v", in.Recovery, in.Decisions)
	}
	if in.AskWaiting || in.Neighbors != nil || in.Todo.LifecycleState != "" {
		t.Fatalf("read the graph without being asked: %+v", in)
	}
	if got := h.askedOf(); slices.ContainsFunc(got, func(s string) bool {
		return strings.HasPrefix(s, "ask ") || strings.HasPrefix(s, "neighbors ") || strings.HasPrefix(s, "runs ")
	}) {
		t.Fatalf("asked %v", got)
	}
	if slices.Contains(st.reads, "row t1") {
		t.Fatalf("read the row without being asked: %v", st.reads)
	}

	in, err = c.JourneyInput(t.Context(), h.tasks["t1"], true, false)
	if err != nil {
		t.Fatal(err)
	}
	if !in.AskWaiting || !in.AskAskedAt.Equal(asked) {
		t.Fatalf("ask %v since %v", in.AskWaiting, in.AskAskedAt)
	}
	if in.Todo.LifecycleState != "observed" || in.Todo.ReviewCount != 3 || in.Todo.ContentHash == "" {
		t.Fatalf("lifecycle %+v", in.Todo)
	}
	if len(in.Neighbors) != 1 || in.Neighbors[0].ID != "t2" || in.Neighbors[0].Title != "Its step" {
		t.Fatalf("neighbors %+v", in.Neighbors)
	}
}

func TestJourneyInputHidesNeighborsOnlyFromAnExtension(t *testing.T) {
	base := platformtest.NewBase(t)
	h := newHost(base)
	for _, id := range []string{"t1", "t2", "t3"} {
		h.tasks[id] = newTask(id, "Task "+id)
	}
	h.neighbors = map[string][]string{"t1": {"t2", "t3"}}
	h.hidden = map[string]bool{"t2": true}
	c := New(h)

	in, err := c.JourneyInput(t.Context(), h.tasks["t1"], true, true)
	if err != nil {
		t.Fatal(err)
	}
	if len(in.Neighbors) != 1 || in.Neighbors[0].ID != "t3" {
		t.Fatalf("an extension's neighbors %+v", in.Neighbors)
	}
	if len(h.hiddenAsked) != 1 || !slices.Equal(h.hiddenAsked[0], []string{"t2", "t3"}) {
		t.Fatalf("asked what the extension may see of %v", h.hiddenAsked)
	}

	in, err = c.JourneyInput(t.Context(), h.tasks["t1"], true, false)
	if err != nil {
		t.Fatal(err)
	}
	if len(in.Neighbors) != 2 || len(h.hiddenAsked) != 1 {
		t.Fatalf("a full device's neighbors %+v (asked %v)", in.Neighbors, h.hiddenAsked)
	}
}

func TestJourneyInputSkipsBlockersItCannotReadAndStopsOnAToDoItCannotDecode(t *testing.T) {
	base := platformtest.NewBase(t)
	h := newHost(base)
	h.tasks["t1"] = newTask("t1", "Ship the report")
	h.blockers = map[string][]db.TodoBlockerRow{"t1": {{ID: "b1"}}}
	h.blockersErr = errBookDown
	c := New(h)
	in, err := c.JourneyInput(t.Context(), h.tasks["t1"], false, false)
	if err != nil || in.Blockers != nil {
		t.Fatalf("blockers %+v, err %v: a failed read leaves them out", in.Blockers, err)
	}

	bad := fakeTask{id: "t8", title: "Bad", dto: map[string]any{"id": make(chan int)}}
	if _, err := c.JourneyInput(t.Context(), bad, false, false); err == nil {
		t.Fatal("decoded a to-do journey cannot read")
	}
	h.tasks["t8"] = bad
	h.neighbors = map[string][]string{"t1": {"t8"}}
	if _, err := c.JourneyInput(t.Context(), h.tasks["t1"], true, false); err == nil {
		t.Fatal("decoded a neighbor journey cannot read")
	}
}
