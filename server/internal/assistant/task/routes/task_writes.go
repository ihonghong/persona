package routes

import (
	"encoding/json"
	"errors"
	"net/http"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistant/modruntime"
	"github.com/nwverse/persona/server/internal/assistant/requestrole"
	"github.com/nwverse/persona/server/internal/assistant/settings"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
)

// HandleTodoAndTask installs both public entries for one command. The handlers
// share validation, side effects and persistence, with the response at the edge.
func (c *Component) HandleTodoAndTask(todo, task string, fn http.HandlerFunc) {
	c.host.Handle(todo, fn)
	c.HandleTask(task, fn)
}

// HandleWave0S2 is the narrow handle callback for components that register a set of routes through
// func(string, http.HandlerFunc) (managedworkspace, reconcile): it installs pattern on its legacy /todos path exactly
// as the root's handle does, and when Wave 0 S2 maps the pattern to a /tasks twin it installs the same handler there
// through HandleTask (the Task visibility and kernel wrappers). Unmapped patterns keep one legacy registration.
func (c *Component) HandleWave0S2(pattern string, fn http.HandlerFunc) {
	c.handleWave0(assistantwire.Wave0S2TaskTwin, pattern, fn)
}

// HandleWave0S1 is the Wave 0 S1 counterpart: it maps the fourteen S1 legacy patterns to their /tasks twins. It lets
// root registration sites stay equal-line replacements without importing assistantwire for the new constants (#34278).
func (c *Component) HandleWave0S1(pattern string, fn http.HandlerFunc) {
	c.handleWave0(assistantwire.Wave0S1TaskTwin, pattern, fn)
}

// HandleWave0Thread registers fn at the legacy /todos thread pattern and, when the Wave 0 C-class thread map names
// it, at the /tasks/{id}/thread twin. The root thread registration stays an equal-line replacement (#34278).
func (c *Component) HandleWave0Thread(pattern string, fn http.HandlerFunc) {
	c.handleWave0(assistantwire.Wave0ThreadTaskTwin, pattern, fn)
}

// HandleWave0 consults both Wave 0 twin maps. The shared reconcile registrar emits S2 condition routes and S1
// reconcile action routes, so one callback covers both batches.
func (c *Component) HandleWave0(pattern string, fn http.HandlerFunc) {
	c.host.Handle(pattern, fn)
	if task, ok := assistantwire.Wave0S2TaskTwin[pattern]; ok {
		c.HandleTask(task, fn)
		return
	}
	if task, ok := assistantwire.Wave0S1TaskTwin[pattern]; ok {
		c.HandleTask(task, fn)
	}
}

func (c *Component) handleWave0(twins map[string]string, pattern string, fn http.HandlerFunc) {
	c.host.Handle(pattern, fn)
	if task, ok := twins[pattern]; ok {
		c.HandleTask(task, fn)
	}
}

// HandleWorkspaceWave0 registers fn at its legacy /todos pattern and, when the Wave 0 S3 map names it, at the
// canonical task-workspace module path. Both entries share one handler; the module alias is full-credentials only and
// is gated like a real module route: 404 while task-workspace is off or built out, 403 for a non-owner role. Keeping
// the map and callback here lets root registration sites stay equal-line replacements (#34278).
func (c *Component) HandleWorkspaceWave0(pattern string, fn http.HandlerFunc) {
	c.host.Handle(pattern, fn)
	modulePattern, ok := assistantwire.Wave0WorkspaceTwin[pattern]
	if !ok {
		return
	}
	c.host.Handle(modulePattern, c.workspaceAliasGate(fn))
}

// workspaceAliasGate applies the module switch, owner-role and manager-target contract the task-workspace module's
// own ownerRoute/addWorkspaceRoutes enforce, so the Wave 0 aliases are indistinguishable from module routes. The
// target check uses this Service's own manager identity (the hub routes each manager's requests to its own Service
// before they reach this gate), so a named non-default manager is not compared against the default assistant id.
func (c *Component) workspaceAliasGate(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		kernel := modruntime.KernelFromContext(r.Context())
		if kernel == nil || !kernel.Loaded(assistantwire.TaskWorkspaceModule) {
			http.NotFound(w, r)
			return
		}
		if !requestrole.Full(r) {
			http.Error(w, http.StatusText(http.StatusForbidden), http.StatusForbidden)
			return
		}
		write := r.Method != http.MethodGet && r.Method != http.MethodHead
		if !settings.RequireManager(w, r, c.managerID, write) {
			return
		}
		next(w, r)
	}
}

// HandleTask installs fn at pattern behind the kernel's setting, and a task's own route behind an extension's scope
// too: a task the extension may not see answers as one that does not exist.
func (c *Component) HandleTask(pattern string, fn http.HandlerFunc) {
	if assistantwire.IsTaskItemRoute(pattern) {
		fn = c.taskScoped(fn)
	}
	c.host.Handle(pattern, WithKernel(c.host.TasksKernelEnabled, fn))
}

// TaskItemRequest says whether r came in on one task's own route (/api/v1/tasks/{id}…).
func TaskItemRequest(r *http.Request) bool {
	return assistantwire.IsTaskItemRoute(r.Pattern)
}

func (c *Component) taskScoped(next http.HandlerFunc) http.HandlerFunc {
	return c.host.ScopeTodo(next, func(w http.ResponseWriter, r *http.Request, id string, kept bool) bool {
		if !kept {
			writeTaskNotFound(w)
			return false
		}
		return c.host.ExtensionSeesTask(r.Context(), w, id)
	})
}

// PutTaskQuiet is PUT /api/v1/tasks/{id}/quiet: full credentials set or clear the task's quiet mark, and the reply is
// the task as written.
func (c *Component) PutTaskQuiet(w http.ResponseWriter, r *http.Request) {
	if !requestrole.Full(r) {
		apierr.Write(w, http.StatusForbidden, i18n.Err("http-status.forbidden"))
		return
	}
	var in struct {
		Quiet *bool `json:"quiet"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4<<10)).Decode(&in); err != nil {
		apierr.Write(w, http.StatusBadRequest, err)
		return
	}
	if in.Quiet == nil {
		apierr.Write(w, http.StatusBadRequest, errors.New("quiet is required"))
		return
	}
	ctx := r.Context()
	if err := c.host.EnsureTodosLoaded(ctx); err != nil {
		apierr.Write(w, http.StatusServiceUnavailable, c.host.TodosUnavailable())
		return
	}
	written, err := c.host.EditTask(ctx, r.PathValue("id"), db.TodoEdit{Quiet: in.Quiet})
	switch {
	case errors.Is(err, db.ErrTodoNotFound):
		writeTaskNotFound(w)
	case err != nil:
		todoErr(w, err)
	default:
		apierr.WriteJSON(w, assistantwire.TaskWriteReply{Task: written})
	}
}

// WriteTaskItemNotFound answers 404 for a task that does not exist, as a task's own route or a to-do's says it.
func WriteTaskItemNotFound(w http.ResponseWriter, r *http.Request) {
	if TaskItemRequest(r) {
		writeTaskNotFound(w)
		return
	}
	apierr.Write(w, http.StatusNotFound, errors.New("todo not found"))
}

// OwnerTaskID gates the same records as Core detail: full credentials may
// inspect and change private links and prerequisites on their own Manager.
func (c *Component) OwnerTaskID(w http.ResponseWriter, r *http.Request) (string, bool) {
	if !requestrole.Full(r) {
		apierr.Write(w, http.StatusForbidden, i18n.Err("http-status.forbidden"))
		return "", false
	}
	id := r.PathValue("id")
	found, err := c.host.TaskFound(r.Context(), id)
	if err != nil {
		apierr.Write(w, http.StatusServiceUnavailable, c.host.TodosUnavailable())
		return "", false
	}
	if !found {
		writeTaskNotFound(w)
		return "", false
	}
	return id, true
}

// Capabilities are the Core Task contracts the manager advertises to the hub.
func Capabilities() []string {
	return []string{assistantwire.CapabilityTaskContracts, assistantwire.CapabilityTaskReadRoutes,
		assistantwire.CapabilityTaskWriteRoutes, assistantwire.CapabilityTaskInbox, assistantwire.CapabilityTaskSearch}
}
