package assistant

import (
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/apierr"
	taskview "github.com/nwverse/persona/server/internal/assistant/task/projection"
	"github.com/nwverse/persona/server/internal/assistant/task/routes"
	"github.com/nwverse/persona/server/internal/assistant/todolist"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
)

type taskReadProjection struct {
	summary      assistantwire.TaskSummary
	view         assistantwire.TodoSummary
	wait         *assistantwire.TodoWait
	nextChangeAt time.Time
	listed       bool
}

func (s *Service) taskReadRoutes() {
	routes.Register(s.handle, s.tasksKernelEnabled, s.readTaskList, s.readTaskRevision, s.readTaskDetail, s.readTaskTimeline, s.todoImageHandler(writeTaskNotFound))
}

func (s *Service) tasksKernelEnabled(context.Context) bool { return true }

func (s *Service) taskManagerID() assistantwire.TaskManagerID {
	return assistantwire.TaskManagerID(cmp.Or(s.id, assistantwire.AssistantID))
}

func (s *Service) readTaskListProjection(ctx context.Context, cfg Settings) ([]listedTodo, todoProjection, error) {
	rows, err := s.collectTodoReadRows(ctx, false, false, nil, zoneOf(cfg.Timezone))
	if err != nil {
		return nil, todoProjection{}, err
	}
	s.populateTodoEffectiveDirections(rows, s.todoDirectionLabels(ctx, cfg))
	p := s.projectTodoReads(ctx, rows, s.todoViewNow(), nil, cfg, false, false)
	if p.err != nil {
		return nil, todoProjection{}, p.err
	}
	applyTodoProjection(rows, p)
	tasks := rows[:0]
	for i, row := range rows {
		if p.tasks[i].listed {
			tasks = append(tasks, row)
		}
	}
	return tasks, p, nil
}

func (s *Service) readTaskList(w http.ResponseWriter, r *http.Request) {
	page, err := assistantwire.ReadTaskPage(r.URL.Query())
	if err != nil {
		apierr.WriteCode(w, http.StatusBadRequest, assistantwire.TaskPageErrorCode(err), err)
		return
	}
	s.serveCachedTodoList(w, r, todoListQuery{taskPage: "?" + r.URL.RawQuery}, func(w http.ResponseWriter, ctx context.Context) {
		req := r.WithContext(ctx)
		if todolist.Capturing(w) {
			// Capture the full task page and its own validator. WriteResponse
			// applies the original conditional request after cache admission.
			req = r.Clone(ctx)
			req.Header.Del("If-None-Match")
		}
		s.writeTaskList(w, req, page)
	})
}

func (s *Service) writeTaskList(w http.ResponseWriter, r *http.Request, page assistantwire.TaskPage) {
	ctx := r.Context()
	cfg := s.todoListSettings(ctx)
	gen, writes := s.todoViewGen(), s.trevision.writes.Load()
	rows, p, err := s.readTaskListProjection(ctx, cfg)
	if err != nil {
		apierr.Write(w, http.StatusServiceUnavailable, errTodosUnavailable)
		return
	}
	var revision string
	ext := r.Header.Get(RoleHeader) == roleExtension
	if ext {
		var partial bool
		rows, partial, err = s.extensionRows(ctx, rows, p)
		if err != nil {
			apierr.Write(w, http.StatusServiceUnavailable, errTodosUnavailable)
			return
		}
		if partial {
			writeTodoUntold(w)
			return
		}
	} else {
		if s.todoViewsSeen(gen, p, nil) {
			s.todoViewDiffers()
		}
		revision = s.taskListRevision(cfg, p, writes)
		if revision == "" {
			rejectTodoListCache(ctx)
		} else {
			observeTodoListInput(ctx, revision, func(context.Context) string { return s.currentTaskRevision(cfg) })
		}
	}
	tasks := make([]assistantwire.TaskSummary, 0, len(rows))
	counts := assistantwire.TaskListCounts{}
	for _, row := range rows {
		summary := *row.taskSummary
		if ext {
			summary = taskview.WithoutEffectiveDirections(summary)
		}
		taskview.Count(&counts, summary.Phase)
		if page.Shows(summary.Phase, row.Title, row.Notes) {
			tasks = append(tasks, summary)
		}
	}
	tasks, next := page.Slice(tasks, false)
	routes.List(w, r, assistantwire.TaskList{Tasks: tasks, Counts: counts, NextCursor: next}, revision)
}

func (s *Service) taskRevision(cfg Settings, writes uint64, views [][32]byte, stale bool) string {
	slices.SortFunc(views, func(a, b [32]byte) int { return bytes.Compare(a[:], b[:]) })
	meta, _ := json.Marshal(struct {
		Instance string
		Writes   uint64
		Settings todoRevisionPrefs
		Stale    bool
	}{s.trevision.id(), writes, todoRevisionPrefsOf(cfg), stale})
	digest := sha256.New()
	digest.Write(meta)
	for _, row := range views {
		digest.Write(row[:])
	}
	return `W/"tr-task-v1-` + hex.EncodeToString(digest.Sum(nil)[:16]) + `"`
}

func (s *Service) currentTaskRevision(cfg Settings) string {
	b := &s.tview
	b.mu.Lock()
	writes := s.trevision.writes.Load()
	views := make([][32]byte, 0, len(b.listed))
	stale := b.listed == nil || len(b.machines) != 0 || b.rechecking
	now := b.clock()
	for _, row := range b.listed {
		if row.task == ([32]byte{}) {
			continue
		}
		views = append(views, row.task)
		if !row.taskNextChangeAt.IsZero() && !now.Before(row.taskNextChangeAt) {
			stale = true
		}
	}
	b.mu.Unlock()
	return s.taskRevision(cfg, writes, views, stale)
}

func (s *Service) taskListRevision(cfg Settings, p todoProjection, writes uint64) string {
	if writes != s.trevision.writes.Load() {
		return ""
	}
	views := make([][32]byte, 0, len(p.tasks))
	for _, task := range p.tasks {
		if task.listed {
			views = append(views, taskview.Fingerprint(task.summary))
		}
	}
	tag := s.taskRevision(cfg, writes, views, false)
	if tag == s.currentTaskRevision(cfg) && writes == s.trevision.writes.Load() {
		return tag
	}
	return ""
}

func (s *Service) readTaskRevision(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get(RoleHeader) == roleExtension {
		apierr.WriteCode(w, http.StatusConflict, assistantwire.CodeTaskRevisionUnavailable, i18n.Err("assistant-task_reads.revision_unavailable"))
		return
	}
	cfg, _ := s.settingsLastGood(r.Context())
	routes.Revision(w, r, s.currentTaskRevision(cfg))
}
