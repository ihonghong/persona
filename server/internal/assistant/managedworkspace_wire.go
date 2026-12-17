package assistant

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"time"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistant/managedworkspace"
	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistant/repository"
	"github.com/nwverse/persona/server/internal/assistant/settings"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/taskworkspace"
	"github.com/nwverse/persona/server/internal/workspacenaming"
)

func (s *Service) managedWorkspace() managedworkspace.Component {
	return managedworkspace.New(managedWorkspaceHost{Base: s, s: s})
}

type managedWorkspaceHost struct {
	platform.Base
	s *Service
}

func (h managedWorkspaceHost) ManagerIdentity() string       { return h.s.managerIdentity() }
func (h managedWorkspaceHost) TaskStartOnWay(id string) bool { return h.s.taskStartOnWay(id) }

func (s *Service) workspaceRetentionWriter(value taskworkspace.Retention, digestTouched bool) profileSave {
	return func(ctx context.Context, w settings.ProfileEdit, profile storedSettings) error {
		saved, err := s.managedWorkspace().RetentionEdit(ctx, w.Store(), value, time.Now())
		if err != nil {
			return err
		}
		var digest *int
		if digestTouched {
			digest = profile.Value().attentionDigest
		}
		return w.PutWithDigest(ctx, map[string]any{settingsKey: profile, taskworkspace.RetentionSettingKey: saved}, digest)
	}
}

func (h managedWorkspaceHost) PrepareWithMirrors(ctx context.Context, req taskworkspace.Request, inlineMirrorSupported bool, prepare func(context.Context, taskworkspace.Request) (taskworkspace.Record, error)) (taskworkspace.Record, error) {
	return h.s.repoMirrors().PrepareWorkspace(ctx, req, inlineMirrorSupported, prepare)
}

func (h managedWorkspaceHost) NamingSettings(ctx context.Context) (workspacenaming.Rules, string, bool) {
	cfg, ok := h.s.savedSettings(ctx)
	return cfg.WorkspaceRules, cfg.Timezone, ok
}

func (h managedWorkspaceHost) TaskTitle(ctx context.Context, id string) (string, error) {
	if err := h.s.ensureTodosLoaded(ctx); err != nil {
		return "", err
	}
	todo, ok := h.s.todoNow(id)
	if !ok {
		return "", db.ErrTodoNotFound
	}
	return todo.Title, nil
}

func (h managedWorkspaceHost) TaskRepositories(ctx context.Context, id string, importLegacy bool) (repository.TaskSet, error) {
	if importLegacy {
		return h.s.readTodoRepositories(ctx, id)
	}
	return h.s.savedTodoRepositories(ctx, id)
}

func (h managedWorkspaceHost) RepositoryCatalog(ctx context.Context) (repository.Catalog, error) {
	doc, err := h.s.repositoryDocument(ctx)
	return doc.taskCatalog(), err
}

type namingRequest struct {
	MachineID       string            `json:"machine_id"`
	Layout          repository.Layout `json:"layout"`
	SelectedRepoIDs []string          `json:"selected_repo_ids"`
	WorkspaceRules  json.RawMessage   `json:"workspace_rules,omitempty"`
	OperationID     string            `json:"operation_id,omitempty"`
}

func (in namingRequest) intent() managedworkspace.NamingRequest {
	return managedworkspace.NewNamingRequest(in.OperationID, in.MachineID, in.Layout, in.SelectedRepoIDs, in.WorkspaceRules)
}

func backendWorkspaceError(w http.ResponseWriter, err error) {
	var p *taskworkspace.Problem
	if errors.As(err, &p) {
		status := 400
		switch p.Code {
		case "not_found":
			status = 404
		case "node_unavailable", "store_unavailable":
			status = 503
		case "operation_conflict", "operation_busy", "revision_conflict", "not_ready", "worktree_in_use":
			status = 409
		}
		body := apierr.LocalizedBody(status, "task_workspace_"+p.Code, i18n.Err("task-workspaces.invalid"), i18n.OfWriter(w))
		body["problem"] = p
		apierr.WriteBody(w, status, body)
		return
	}
	if errors.Is(err, db.ErrTodoCompleted) {
		backendWorkspaceError(w, taskworkspace.Failure("not_ready", "manager", "", "", ""))
		return
	}
	namingError(w, err)
}
func (s *Service) taskWorkspaceRoutes() {
	taskRoutesOf(s).HandleWave0S2("POST /api/v1/todos/{id}/backend-workspace/start", s.startOwnerBackendPlan)
	s.managedWorkspace().RegisterRoutes(taskRoutesOf(s).HandleWave0S2, namingBody, func(w http.ResponseWriter, r *http.Request) (managedworkspace.NamingRequest, bool) {
		var in namingRequest
		ok := namingBody(w, r, &in)
		return in.intent(), ok
	}, backendWorkspaceError, s.repoMirrors())
}

func (s *Service) toolTodoWorkspace(ctx context.Context, machine, self string, args json.RawMessage) (string, error) {
	var in struct {
		ID              string            `json:"id"`
		Action          string            `json:"action"`
		OperationID     string            `json:"operation_id,omitempty"`
		MachineID       string            `json:"machine_id,omitempty"`
		Layout          repository.Layout `json:"layout,omitempty"`
		SelectedRepoIDs []string          `json:"selected_repo_ids,omitempty"`
		Force           bool              `json:"force,omitempty"`
		DeleteBranch    bool              `json:"delete_branch,omitempty"`
	}
	if err := decodeTaskRepositoryInput(args, &in); err != nil {
		return "", err
	}
	if in.Action != "inspect" && in.Action != "prepare" && in.Action != "cancel" && in.Action != "cleanup" {
		return "", taskworkspace.Failure("invalid_input", "tool", in.OperationID, "", "")
	}
	if in.Action != "cleanup" && (in.Force || in.DeleteBranch) {
		return "", taskworkspace.Failure("invalid_input", "tool", in.OperationID, "", "")
	}
	if err := s.ensureTodosLoaded(ctx); err != nil {
		return "", err
	}
	todo, ok := s.todoNow(in.ID)
	if !ok {
		return "", db.ErrTodoNotFound
	}
	if in.OperationID == "" && (in.Action == "cancel" || in.Action == "cleanup") {
		head, err := s.managedWorkspace().TaskWorkspace(ctx, in.ID, "")
		if err != nil {
			return "", err
		}
		key := "assistant-tasks_workspace.operation_id_required"
		var operation string
		if head != nil && head.Plan.Source.Manager == s.managerIdentity() {
			key = "assistant-tasks_workspace.operation_id_head"
			operation = head.OperationID
		}
		return "", fmt.Errorf("%w: %s", taskworkspace.Failure("invalid_input", "tool", operation, "", ""),
			i18n.T(s.lang(ctx), key, i18n.Args{"operation": operation}))
	}
	if in.Action != "inspect" {
		if ok, outcome, err := s.confirmOutbound(ctx, machine, self, "todo_workspace", "", todo.Title, args); err != nil || !ok {
			return todoNotAllowed(outcome, err)
		}
		if !workspacenaming.ValidOperationID(in.OperationID) {
			return "", taskworkspace.Failure("invalid_input", "tool", in.OperationID, "", "")
		}
	}
	var result any
	var err error
	switch in.Action {
	case "inspect":
		result, err = s.managedWorkspace().Inspect(ctx, in.ID, in.OperationID)
	case "prepare":
		result, err = s.managedWorkspace().PrepareIntent(ctx, in.ID, managedworkspace.NewNamingRequest(in.OperationID, in.MachineID, in.Layout, in.SelectedRepoIDs, nil))
	case "cancel":
		result, err = s.managedWorkspace().Cancel(ctx, in.ID, in.OperationID)
	case "cleanup":
		result, err = s.managedWorkspace().Cleanup(ctx, in.ID, in.OperationID, in.Force, in.DeleteBranch)
	}
	if err != nil {
		return "", err
	}
	raw, err := json.Marshal(result)
	return string(raw), err
}

func namingError(w http.ResponseWriter, err error) {
	var p workspacenaming.Problem
	if errors.As(err, &p) {
		status, key := 400, "invalid"
		if p.Code == "node_unavailable" {
			status, key = 503, "node_unavailable"
		}
		body := apierr.LocalizedBody(status, "workspace_naming_"+p.Code, i18n.Err("workspace-naming."+key), i18n.OfWriter(w))
		body["field"] = p.Field
		apierr.WriteBody(w, status, body)
		return
	}
	taskRepositoriesError(w, err)
}
func namingBody(w http.ResponseWriter, r *http.Request, out any) bool {
	if !todoWriter(r) {
		namingError(w, repository.Problem("readonly"))
		return false
	}
	raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 256<<10))
	if err != nil {
		namingError(w, repository.Problem("invalid"))
		return false
	}
	// Rule patches allow null resets. The enclosing request still rejects unknown fields.
	var obj map[string]json.RawMessage
	if json.Unmarshal(raw, &obj) != nil || obj == nil {
		namingError(w, repository.Problem("invalid"))
		return false
	}
	d := json.NewDecoder(bytes.NewReader(raw))
	d.DisallowUnknownFields()
	if d.Decode(out) != nil {
		namingError(w, repository.Problem("invalid"))
		return false
	}
	return true
}

func (s *Service) workspaceNamingRoutes() {
	taskRoutesOf(s).HandleWorkspaceWave0("GET /api/v1/todos/{id}/workspace-rules", func(w http.ResponseWriter, r *http.Request) {
		st, ok := s.store().(managedworkspace.PlanStore)
		if !ok {
			namingError(w, repository.Problem("store_unavailable"))
			return
		}
		record, err := st.TodoWorkspaceRules(r.Context(), r.PathValue("id"))
		if err != nil {
			namingError(w, err)
			return
		}
		apierr.WriteJSON(w, record)
	})
	taskRoutesOf(s).HandleWorkspaceWave0("PUT /api/v1/todos/{id}/workspace-rules", func(w http.ResponseWriter, r *http.Request) {
		var in struct {
			ExpectedRevision *int64          `json:"expected_revision"`
			Rules            json.RawMessage `json:"workspace_rules"`
		}
		if !namingBody(w, r, &in) {
			return
		}
		if !repository.ValidRevision(in.ExpectedRevision) || len(in.Rules) == 0 {
			namingError(w, repository.Problem("invalid"))
			return
		}
		st, ok := s.store().(managedworkspace.PlanStore)
		if !ok {
			namingError(w, repository.Problem("store_unavailable"))
			return
		}
		record, err := st.SetTodoWorkspaceRules(r.Context(), r.PathValue("id"), *in.ExpectedRevision, in.Rules)
		if err != nil {
			namingError(w, err)
			return
		}
		apierr.WriteJSON(w, record)
	})
	for _, sample := range []bool{false, true} {
		pattern := "POST /api/v1/todos/{id}/workspace-naming/preview"
		if sample {
			pattern = "POST /api/v1/assistant/workspace-naming/preview"
		}
		taskRoutesOf(s).HandleWorkspaceWave0(pattern, func(w http.ResponseWriter, r *http.Request) {
			var in namingRequest
			if !namingBody(w, r, &in) {
				return
			}
			preview, _, err := s.managedWorkspace().PreviewNaming(r.Context(), r.PathValue("id"), in.intent(), sample)
			if err != nil {
				namingError(w, err)
				return
			}
			apierr.WriteJSON(w, preview)
		})
	}
	taskRoutesOf(s).HandleWorkspaceWave0("GET /api/v1/todos/{id}/workspace-naming/plans/{operation_id}", func(w http.ResponseWriter, r *http.Request) {
		st, ok := s.store().(managedworkspace.PlanStore)
		if !ok {
			namingError(w, repository.Problem("store_unavailable"))
			return
		}
		p, err := st.WorkspaceNamingPlan(r.Context(), r.PathValue("id"), r.PathValue("operation_id"))
		if err != nil {
			namingError(w, err)
			return
		}
		if p == nil {
			namingError(w, db.ErrTodoNotFound)
			return
		}
		apierr.WriteJSON(w, p)
	})
	taskRoutesOf(s).HandleWorkspaceWave0("POST /api/v1/todos/{id}/workspace-naming/plans", func(w http.ResponseWriter, r *http.Request) {
		var in namingRequest
		if !namingBody(w, r, &in) {
			return
		}
		preview, err := s.managedWorkspace().SaveNamingPlan(r.Context(), r.PathValue("id"), in.intent())
		if err != nil {
			namingError(w, err)
			return
		}
		if preview.Plan != nil {
			apierr.WriteJSON(w, preview.Plan)
			return
		}
		apierr.WriteJSON(w, preview)
	})
}
