package assistant

import (
	"cmp"
	"context"
	"encoding/json"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/repository"
	"github.com/nwverse/persona/server/internal/assistant/task/taskapp"
	"github.com/nwverse/persona/server/internal/assistant/task/workspace"
	"github.com/nwverse/persona/server/internal/assistant/todolist"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/modapi"
)

type workspaceRead struct {
	rows []listedTodo
	todoProjection
	directions   map[string]string
	now          time.Time
	foldChildren bool
}

func (port briefTodoPort) readWorkspaceRows(ctx context.Context) (workspaceRead, error) {
	s := port.s
	cfg := s.todoListSettings(ctx)
	cfg.TasksKernel = labsPreference{state: labsOn}
	rows, err := s.collectTodoReadRows(ctx, true, false, nil, zoneOf(cfg.Timezone))
	if err != nil {
		return workspaceRead{}, err
	}
	now := s.todoViewNow()
	p := s.viewedWithSettings(ctx, rows, now, cfg)
	if p.err != nil {
		return workspaceRead{}, p.err
	}
	directions := s.todoDirectionLabels(ctx, cfg)
	observeTodoListInput(ctx, directions, func(ctx context.Context) map[string]string { return s.todoDirectionLabels(ctx, cfg) })
	s.observeTodoDirectionAliases(ctx, rows)
	// Resolve inherited directions with the full hierarchy before applying filters.
	s.populateTodoEffectiveDirections(rows, directions)
	for i, task := range p.tasks {
		applyWorkspaceTerminalSection(&rows[i], task.summary.Phase)
	}
	return workspaceRead{rows, p, directions, now, cfg.todosV2FoldChildrenOn()}, nil
}

func applyWorkspaceTerminalSection(row *listedTodo, phase assistantwire.CoreTaskPhase) {
	if terminal := assistantwire.TodoBoardSectionKey(phase); workspace.ClosedSection(terminal) {
		// Keep the v2 sort order for rows already in the correct terminal bucket.
		if section, _ := classifyBoardSection(*row); section != terminal {
			row.stateSection = string(terminal)
		}
	}
}

func (port briefTodoPort) WorkspaceBoard(ctx context.Context, query modapi.WorkspaceBoardQuery) (*modapi.WorkspaceBoard, error) {
	key, _ := json.Marshal(query)
	return port.s.todoListResponses.board.Read(todolist.WithRunDeadline(ctx), port.s.todoListSource(ctx), string(key), func(ctx context.Context) (*modapi.WorkspaceBoard, error) {
		return port.buildWorkspaceBoard(ctx, query)
	})
}

func (port briefTodoPort) buildWorkspaceBoard(ctx context.Context, query modapi.WorkspaceBoardQuery) (*modapi.WorkspaceBoard, error) {
	read, err := port.readWorkspaceRows(ctx)
	if err != nil {
		return nil, err
	}
	matches := taskapp.WorkspaceBoardFilter(query)
	matched := read.rows[:0]
	filtered := todoProjection{repos: read.repos}
	for i, row := range read.rows {
		if !read.tasks[i].listed || !matches(modapi.WorkspaceDirectionID(row.EffectiveDirectionID), read.repos[row.ID]) {
			continue
		}
		if query.StaleAfter != 0 {
			section, _ := classifyBoardSection(row)
			if !workspace.OpenSection(section) {
				continue
			}
			var reported time.Time
			if sv := row.Supervision; sv != nil && sv.Progress != nil &&
				cmp.Or(strings.TrimSpace(sv.Progress.Line), strings.TrimSpace(sv.Progress.Text)) != "" {
				reported = sv.Progress.At
			}
			hasResponsibleNotes := row.Responsible != nil && strings.TrimSpace(row.Notes) != ""
			progress := taskapp.WorkspaceBoardProgressAt(&read.facts[i], reported, hasResponsibleNotes)
			if !progress.Before(read.now.Add(-query.StaleAfter)) {
				if inputs, ok := todolist.InputsFromContext(ctx); ok {
					inputs.Deadline(progress.Add(query.StaleAfter).Add(time.Nanosecond))
				}
				continue
			}
		}
		row.ChildSummary = nil
		matched = append(matched, row)
		filtered.facts = append(filtered.facts, read.facts[i])
	}
	populateTodoParentTitles(matched)
	return port.s.todoBoardOf(ctx, matched, filtered, read.directions, todoBoardOptions{
		foldChildren: read.foldChildren, includeOpenChildren: query.IncludeOpenChildren,
	}), nil
}

type workspaceHistoryRow struct {
	item  modapi.WorkspaceHistoryItem
	repos []repository.TaskRepository
}

// Keep the full hierarchy and canonical projection, including superseded
// starts. Live sessions can only change placement among open sections.
type workspaceHistoryKey struct{}

func (port briefTodoPort) workspaceHistoryRows(ctx context.Context) ([]workspaceHistoryRow, error) {
	read, err := port.readWorkspaceRows(context.WithValue(ctx, workspaceHistoryKey{}, true))
	if err != nil {
		return nil, err
	}
	populateTodoParentTitles(read.rows)
	var history []workspaceHistoryRow
	for i, row := range read.rows {
		section, _ := classifyBoardSection(row)
		if !read.tasks[i].listed || !workspace.ClosedSection(section) {
			continue
		}
		history = append(history, workspaceHistoryRow{item: modapi.WorkspaceHistoryItem{
			ID: modapi.WorkspaceTaskID(row.ID), Title: assistantwire.TaskTitle(row.Title), Phase: modapi.WorkspaceHistoryPhase(section),
			UpdatedAt: cmp.Or(row.UpdatedAt.UTC(), row.CreatedAt.UTC()), DirectionID: modapi.WorkspaceDirectionID(row.EffectiveDirectionID),
			DirectionLabel: row.EffectiveDirectionName, PartOf: modapi.WorkspaceTaskID(row.PartOf), ParentTitle: row.ParentTitle,
		}, repos: read.repos[row.ID]})
	}
	return history, nil
}

func (port briefTodoPort) WorkspaceHistory(ctx context.Context, query modapi.WorkspaceHistoryQuery) (modapi.WorkspaceHistoryPage, bool, error) {
	rows, err := port.s.todoListResponses.history.Read(ctx, port.s.todoListSource(ctx), "", port.workspaceHistoryRows)
	if err != nil {
		return modapi.WorkspaceHistoryPage{}, false, err
	}
	page, more := taskapp.PageWorkspaceHistory(query, func(yield func(modapi.WorkspaceHistoryItem, []repository.TaskRepository) bool) {
		for _, row := range rows {
			if !yield(row.item, row.repos) {
				return
			}
		}
	})
	return page, more, nil
}
