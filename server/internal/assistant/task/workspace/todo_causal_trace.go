package workspace

import (
	"context"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistant/freshness"
	"github.com/nwverse/persona/server/internal/assistant/requestrole"
	"github.com/nwverse/persona/server/internal/assistant/todo/journey"
	todoruntime "github.com/nwverse/persona/server/internal/assistant/todo/runtime"
	todovisual "github.com/nwverse/persona/server/internal/assistant/todo/visual"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/wireids"
)

type todoDecisionLister interface {
	ListTodoDecisions(ctx context.Context, todoID string, all bool) ([]db.TodoDecisionRow, error)
}

// TraceTask is the to-do a causal trace or journey reads, as the to-do book had it when the read found it (the root's
// journeyTodo answers it).
type TraceTask interface {
	ID() string
	Title() string
	// DTO is the to-do as the manager sends it, which journey decodes.
	DTO() any
}

// CausalTraceRoutes keeps the legacy endpoint as a thin delegate of todo/journey's event synthesizer.
func (c *Component) CausalTraceRoutes() {
	c.host.Handle("GET /api/v1/todos/{id}/trace", func(w http.ResponseWriter, r *http.Request) {
		todo, ok := c.todoTraceRead(w, r)
		if !ok {
			return
		}
		resp, err := c.buildTodoCausalTrace(r.Context(), todo)
		if err != nil {
			apierr.Write(w, http.StatusInternalServerError, err)
			return
		}
		apierr.WriteJSON(w, resp)
	})
}

// JourneyRoutes registers the on-demand read projection through the same todo scope middleware as /trace. It also
// binds the Wave 0 /tasks twins (#34278 S1) to the same handlers; these are full-credentials-only and the Task Kernel
// is graduated on, so the core host registration is equivalent to the gated task entry for every admitted caller.
func (c *Component) JourneyRoutes() {
	c.host.Handle(assistantwire.RouteTodoVisual, c.VisualHandler())
	c.host.Handle(assistantwire.RouteTodoJourney, c.JourneyHandler())
	c.host.Handle(assistantwire.RouteTaskVisual, c.VisualHandler())
	c.host.Handle(assistantwire.RouteTaskJourney, c.JourneyHandler())
}

// VisualHandler is the adaptive visual write handler shared by the legacy /todos/{id}/visual route and its
// /tasks/{id}/visual twin, so both entries run one implementation.
func (c *Component) VisualHandler() http.HandlerFunc {
	return todovisual.HTTPHandler(c.host.Store, c.host.TodoViewNow)
}

// JourneyHandler is the journey projection handler shared by the legacy /todos/{id}/journey route and its
// /tasks/{id}/journey twin.
func (c *Component) JourneyHandler() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		todo, ok := c.todoTraceRead(w, r)
		if !ok {
			return
		}
		resp, err := c.buildTodoJourney(r.Context(), todo, requestrole.Full(r), r.Header.Get(assistantwire.RoleHeader) == roleExtension)
		if err != nil {
			apierr.Write(w, http.StatusInternalServerError, err)
			return
		}
		apierr.WriteJSON(w, resp)
	}
}

func (c *Component) todoTraceRead(w http.ResponseWriter, r *http.Request) (TraceTask, bool) {
	ctx := r.Context()
	if err := c.host.EnsureTodosLoaded(ctx); err != nil {
		apierr.Write(w, http.StatusServiceUnavailable, c.host.TodosUnavailable())
		return nil, false
	}
	id := strings.TrimSpace(r.PathValue("id"))
	todo, ok := c.host.TaskNow(id)
	if !ok {
		apierr.WriteCode(w, http.StatusNotFound, "todo_not_found", i18n.Err("assistant-todos.not_found"))
		return nil, false
	}
	if r.Header.Get(assistantwire.RoleHeader) == roleExtension && c.host.TodosHidden(ctx, []string{id}, nil)[id] {
		apierr.WriteCode(w, http.StatusNotFound, "todo_not_found", i18n.Err("assistant-todos.not_found"))
		return nil, false
	}
	return todo, true
}

func (c *Component) buildTodoCausalTrace(ctx context.Context, todo TraceTask) (assistantwire.TodoCausalTraceResponse, error) {
	in, err := c.JourneyInput(ctx, todo, false, false)
	if err != nil {
		return assistantwire.TodoCausalTraceResponse{}, err
	}
	events := journey.BuildTrace(in)
	return assistantwire.TodoCausalTraceResponse{TodoID: wireids.TodoID(todo.ID()), Title: todo.Title(), Events: events, Count: len(events)}, nil
}

func (c *Component) buildTodoJourney(ctx context.Context, todo TraceTask, full, extension bool) (assistantwire.TodoJourney, error) {
	in, err := c.JourneyInput(ctx, todo, true, extension)
	if err != nil {
		return assistantwire.TodoJourney{}, err
	}
	in.Now = c.host.TodoViewNow().UTC()
	in.AdaptiveVisual, in.FreshnessSignals = todovisual.ReadAuxiliary(ctx, c.host.Store(), in.Todo, full, c.host.Logf), freshness.ReadAuxiliary(ctx, c.host.Store(), todo.ID(), full, c.host.Logf)
	return journey.Build(in), nil
}

// JourneyInput is the manager's only I/O adapter. In particular lifecycle observation is not present on Todo:
// read it explicitly from db.TodoRow rather than pretending the detail DTO carries it.
func (c *Component) JourneyInput(ctx context.Context, todo TraceTask, lifecycleAndGraph, extension bool) (journey.Input, error) {
	in, err := journey.DecodeInput(todo.DTO())
	if err != nil {
		return journey.Input{}, err
	}
	in.Todo.ID, in.Todo.Title = assistantwire.TodoJourneyID(todo.ID()), todo.Title()
	in.Queue = append(in.Queue, c.host.QueueOf(ctx, todo.ID())...)
	if rows, readErr := c.host.ListTodoBlockers(ctx, todo.ID()); readErr == nil {
		for _, row := range rows {
			in.Blockers = append(in.Blockers, journey.Blocker{ID: assistantwire.TodoJourneyID(row.ID), Kind: assistantwire.TodoJourneyBlockerKind(row.Kind), TargetRef: row.TargetRef, State: assistantwire.TodoJourneyBlockerState(row.State),
				Attempts: row.Attempts, CreatedAt: row.CreatedAt, UpdatedAt: row.UpdatedAt, ResolvedAt: timeOrZero(row.ResolvedAt)})
		}
	}
	if st, ok := c.host.Store().(interface {
		GetTodoRecoveryState(context.Context, string) (db.TodoRecoveryState, bool, error)
	}); ok {
		if row, found, readErr := st.GetTodoRecoveryState(ctx, todo.ID()); readErr == nil && found {
			in.Recovery = &journey.Recovery{MachineID: assistantwire.TodoJourneyID(row.MachineID), SessionID: assistantwire.TodoJourneyID(row.SessionID), LastActiveBootEpoch: row.LastActiveBootEpoch,
				RecoveryAttempts: row.RecoveryAttempts, LastRecoveredAt: timeOrZero(row.LastRecoveredAt), UpdatedAt: row.UpdatedAt}
		}
	}
	if st, ok := c.host.Store().(todoDecisionLister); ok && st != nil {
		if rows, readErr := st.ListTodoDecisions(ctx, todo.ID(), true); readErr == nil {
			for _, row := range rows {
				in.Decisions = append(in.Decisions, journey.Decision{ID: assistantwire.TodoJourneyID(row.ID), Question: row.Question, Choice: row.Choice, Source: row.Source, CreatedAt: row.CreatedAt})
			}
		}
	}
	if !lifecycleAndGraph {
		return in, nil
	}
	todoruntime.ObserveJourneyRuns(ctx, &in, c.host.RunSessions)
	if waiting, askedAt := c.host.AskWaiting(ctx, todo); waiting {
		in.AskWaiting, in.AskAskedAt = true, askedAt
	}
	if st, ok := c.host.Store().(interface {
		GetTodo(context.Context, string) (*db.TodoRow, error)
	}); ok {
		if row, readErr := st.GetTodo(ctx, todo.ID()); readErr == nil && row != nil {
			in.Todo.ContentHash = db.TodoMaterialHash(row)
			in.Todo.LifecycleState = assistantwire.TodoJourneyLifecycleState(row.LifecycleState)
			in.Todo.LastReviewedAt = timeOrZero(row.LastReviewedAt)
			in.Todo.ReviewCount = row.ReviewCount
			in.Todo.ReviewAt = timeOrZero(row.ReviewAt)
			in.Todo.ExpiresAt = timeOrZero(row.ExpiresAt)
			in.Todo.ReviewIntervalSec = row.ReviewIntervalSec
		}
	}
	neighbors := c.host.Neighbors(todo)
	if extension && len(neighbors) > 0 {
		ids := make([]string, len(neighbors))
		for i := range neighbors {
			ids[i] = neighbors[i].ID()
		}
		hidden := c.host.TodosHidden(ctx, ids, nil)
		neighbors = slices.DeleteFunc(neighbors, func(neighbor TraceTask) bool { return hidden[neighbor.ID()] })
	}
	for _, neighbor := range neighbors {
		decoded, decodeErr := journey.DecodeTodo(neighbor.DTO())
		if decodeErr != nil {
			return journey.Input{}, decodeErr
		}
		in.Neighbors = append(in.Neighbors, decoded)
	}
	return in, nil
}

func timeOrZero(value *time.Time) time.Time {
	if value == nil {
		return time.Time{}
	}
	return value.UTC()
}
