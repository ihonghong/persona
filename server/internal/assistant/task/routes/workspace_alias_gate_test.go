package routes

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/modruntime"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/modapi"
)

// workspaceAliasModule is the registration-only task-workspace manifest the Wave 0 alias gate admits. It registers
// no routes of its own; the test binds the gated handler as a core route so modruntime puts a kernel in context.
type workspaceAliasModule struct{}

func (workspaceAliasModule) Info() modapi.Info {
	return modapi.Info{ID: assistantwire.TaskWorkspaceModule, API: modapi.API,
		Origin: modapi.OriginBuiltin, Default: modapi.DefaultOn}
}

func (workspaceAliasModule) Register(modapi.Host) error { return nil }

// serveWorkspaceAliasGate drives c.workspaceAliasGate through a real modruntime snapshot, which is the only
// supported way to place a module kernel on the request context. loaded=false switches task-workspace off.
func serveWorkspaceAliasGate(t *testing.T, managerID string, loaded bool, method, target string) (int, bool) {
	t.Helper()
	c := New(newHost(t), managerID)
	reached := false
	gate := c.workspaceAliasGate(func(http.ResponseWriter, *http.Request) {
		reached = true
	})
	rt := &modruntime.Runtime{}
	rt.Bind("/workspace-alias-gate", gate, false)
	var off []string
	if !loaded {
		off = []string{assistantwire.TaskWorkspaceModule}
	}
	rt.Load([]modapi.Module{workspaceAliasModule{}}, off, modapi.Ports{}, nil,
		func(_ string, h http.HandlerFunc) http.HandlerFunc { return h }, func(string, ...any) {})

	req := httptest.NewRequest(method, "/workspace-alias-gate", nil)
	req.Header.Set(assistantwire.RoleHeader, "full")
	if target != "" {
		req.Header.Set(assistantwire.ManagerHeader, target)
	}
	rec := httptest.NewRecorder()
	rt.ServeHTTP(rec, req)
	return rec.Code, reached
}

func TestWorkspaceAliasGateUsesTheServiceManagerIdentity(t *testing.T) {
	const named = "workspace-manager"
	for _, tc := range []struct {
		name      string
		manager   string
		loaded    bool
		method    string
		target    string
		wantCode  int
		wantReach bool
	}{
		{name: "default manager with matching target", manager: assistantwire.AssistantID, loaded: true,
			method: http.MethodPost, target: assistantwire.AssistantID, wantCode: http.StatusOK, wantReach: true},
		{name: "empty service id resolves to the default manager", manager: "", loaded: true,
			method: http.MethodPost, target: assistantwire.AssistantID, wantCode: http.StatusOK, wantReach: true},
		{name: "named non-default manager with matching target", manager: named, loaded: true,
			method: http.MethodPost, target: named, wantCode: http.StatusOK, wantReach: true},
		{name: "named manager rejected for the default target", manager: named, loaded: true,
			method: http.MethodPost, target: assistantwire.AssistantID, wantCode: http.StatusForbidden},
		{name: "read without an explicit target is allowed", manager: named, loaded: true,
			method: http.MethodGet, target: "", wantCode: http.StatusOK, wantReach: true},
		{name: "module switched off answers 404", manager: assistantwire.AssistantID, loaded: false,
			method: http.MethodPost, target: assistantwire.AssistantID, wantCode: http.StatusNotFound},
	} {
		t.Run(tc.name, func(t *testing.T) {
			code, reached := serveWorkspaceAliasGate(t, tc.manager, tc.loaded, tc.method, tc.target)
			if code != tc.wantCode {
				t.Fatalf("status = %d, want %d", code, tc.wantCode)
			}
			if reached != tc.wantReach {
				t.Fatalf("handler reached = %t, want %t", reached, tc.wantReach)
			}
		})
	}
}

// Without a captured kernel the gate fails closed as the module-off case does.
func TestWorkspaceAliasGateWithoutKernelAnswers404(t *testing.T) {
	c := New(newHost(t), assistantwire.AssistantID)
	reached := false
	gate := c.workspaceAliasGate(func(http.ResponseWriter, *http.Request) { reached = true })
	req := httptest.NewRequest(http.MethodGet, "/workspace-alias-gate", nil)
	rec := httptest.NewRecorder()
	gate(rec, req)
	if rec.Code != http.StatusNotFound || reached {
		t.Fatalf("code=%d reached=%t, want 404 and no handler", rec.Code, reached)
	}
}
