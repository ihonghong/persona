package assistant

import (
	"context"
	"errors"
	"net/http"
	"reflect"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/wireids"
)

// A read-only, task-bound fallback for artifacts absent from the criterion ledger.
// Final words stay separate from evidence and never change acceptance or PR state.
type todoDeliverables = assistantwire.TodoDeliverables

func registeredDeliverables(t Todo) []assistantwire.CriterionArtifact {
	out := []assistantwire.CriterionArtifact{}
	add := func(arts []assistantwire.CriterionArtifact) {
		for _, a := range arts {
			if !slices.ContainsFunc(out, func(b assistantwire.CriterionArtifact) bool {
				return a.Kind == b.Kind && a.MachineID == b.MachineID && a.Path == b.Path && a.URL == b.URL && a.Build == b.Build && (a.Kind != assistantwire.CriterionArtifactKindDeploy || a.HeadOid == b.HeadOid)
			}) {
				out = append(out, a)
			}
		}
	}
	if t.Supervision != nil {
		for _, c := range t.Supervision.Criteria {
			add(criterionView(t, c).Artifacts)
		}
		if n := len(t.Supervision.Reviews); n > 0 {
			for _, c := range t.Supervision.Reviews[n-1].Checks {
				add(artifactViews(t, c.Artifacts, &t.Supervision.Reviews[n-1].At))
			}
		}
	}
	return out
}

func (s *Service) taskDeliverables(ctx context.Context, t Todo, now time.Time) todoDeliverables {
	out := todoDeliverables{Artifacts: registeredDeliverables(t)}
	hasFile, hasImage := false, false
	for _, a := range out.Artifacts {
		hasFile = hasFile || a.Kind == assistantwire.CriterionArtifactKindFile
		hasImage = hasImage || a.Kind == assistantwire.CriterionArtifactKindImage
	}
	if hasFile && hasImage {
		return out
	}
	start := t.CreatedAt
	if t.ReopenedAt != nil {
		start = *t.ReopenedAt
	}
	end := now
	if t.DoneAt != nil {
		end = *t.DoneAt
	}
	if t.Supervision != nil && t.Supervision.State == reviewUserCheck {
		// The latest accepted user_check review closes the round the owner is asked to inspect.
		// A reused session can receive unrelated requests while that card waits; the newest turn
		// after this point belongs to the later work, not to this task's acceptance products.
		for i := len(t.Supervision.Reviews) - 1; i >= 0; i-- {
			r := t.Supervision.Reviews[i]
			if r.Verdict == reviewAccepted && r.UserCheck && !r.At.IsZero() {
				if r.At.Before(end) {
					end = r.At
				}
				break
			}
		}
	}
	// A persisted done report is already task-scoped and stays useful when its node
	// is offline. Attribute file paths only when exactly one recorded binding covers it.
	if p := t.Supervision; p != nil && p.Progress != nil && p.Progress.Kind == "done" {
		report := p.Progress
		var bound []TodoAgent
		for _, a := range t.Agents {
			if a.DismissedAt == nil && !report.At.Before(start) && !report.At.After(end) && !report.At.Before(a.LinkedAt) && (a.ReleasedAt == nil || !report.At.After(*a.ReleasedAt)) {
				bound = append(bound, a)
			}
		}
		if len(bound) == 1 {
			text := report.Detail
			if text == "" {
				text = report.Text
			}
			if text != "" {
				a := bound[0]
				out.Sources = []assistantwire.TodoClosingProducts{{Text: text, MachineID: wireids.MachineID(a.MachineID), SessionID: wireids.SessionID(a.SessionID), Cwd: a.Cwd}}
				return out
			}
		}
	}
	agents := slices.Clone(t.Agents)
	slices.SortStableFunc(agents, func(a, b TodoAgent) int { return b.LinkedAt.Compare(a.LinkedAt) })
	for _, a := range agents {
		if a.DismissedAt != nil || a.ReleasedAt != nil || a.StartError != "" {
			continue
		}
		items, ok := s.lastTurnItems(ctx, a.MachineID, a.SessionID)
		if !ok {
			continue
		}
		_, side := taskTurnSource(t, items)
		if side != "" || !sourceTurnInRound(items, start, end) {
			continue
		}
		words, pending := sourceReplyItems(items)
		if pending || len(words) == 0 || words[len(words)-1].TS.Before(a.LinkedAt) {
			continue
		}
		if text := readSourceReply(ctx, busTranscript{s: s, machine: a.MachineID, session: a.SessionID}, words); text != "" {
			out.Sources = append(out.Sources, assistantwire.TodoClosingProducts{Text: text, MachineID: wireids.MachineID(a.MachineID), SessionID: wireids.SessionID(a.SessionID), Cwd: a.Cwd})
		}
	}
	return out
}

func (s *Service) todoDeliverableRoutes() {
	s.handleTodoAndTask("GET /api/v1/todos/{id}/deliverables", assistantwire.RouteTaskDeliverables, func(w http.ResponseWriter, r *http.Request) {
		// Unlike the ordinary scoped summary, final transcript words require the owner's full device role.
		if !fullRole(r) {
			apierr.Write(w, http.StatusForbidden, errors.New("full device role required"))
			return
		}
		t, ok, err := s.todo(r.Context(), r.PathValue("id"))
		if err != nil {
			apierr.Write(w, http.StatusServiceUnavailable, errTodosUnavailable)
			return
		}
		if !ok {
			apierr.Write(w, http.StatusNotFound, errors.New("to-do not found"))
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
		defer cancel()
		products := s.taskDeliverables(ctx, t, time.Now().UTC())
		current, exists := s.todoNow(t.ID)
		if !exists || !current.UpdatedAt.Equal(t.UpdatedAt) || !reflect.DeepEqual(current.Agents, t.Agents) || !reflect.DeepEqual(current.ReopenedAt, t.ReopenedAt) {
			apierr.Write(w, http.StatusConflict, errors.New("task changed while reading products"))
			return
		}
		apierr.WriteJSON(w, products)
	})
}
