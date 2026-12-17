package assistant

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistant/dispatchguard"
	"github.com/nwverse/persona/server/internal/assistant/sessionauth"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/compat"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

// A dispatch guard limits only the conversations its targets name. It is off by default: no stored policy, an
// explicitly disabled one and an expired one leave both the tool list and every start path as they were. An enabled
// policy that cannot be read or validated fails closed for dispatch tools, with one fixed refusal that carries none
// of the policy, target, tool input or underlying error.
const (
	dispatchGuardSetting     = "assistant.dispatch_guard"
	dispatchGuardRefusalText = "Dispatch is refused by the configured guard."
	dispatchGuardRoute       = "/api/v1/assistant/dispatch-guard"
)

var dispatchGuardToolNames = append([]string(nil), assistantwire.DispatchGuardTools...)
var dispatchGuardNow = time.Now

// DispatchGuardTarget and DispatchGuard are the API contract's policy shapes.
type DispatchGuardTarget = assistantwire.DispatchGuardTarget
type DispatchGuard = assistantwire.DispatchGuard

type dispatchGuardBook struct {
	mu    sync.Mutex
	set   bool
	value DispatchGuard
}

func (s *Service) loadDispatchGuard(ctx context.Context) (DispatchGuard, bool, error) {
	if st := s.store(); st != nil {
		var g DispatchGuard
		ok, err := st.Setting(ctx, dispatchGuardSetting, &g)
		return g, ok, err
	}
	book := &s.guard
	book.mu.Lock()
	defer book.mu.Unlock()
	return dispatchguard.CloneDispatchGuard(book.value), book.set, nil
}

func (s *Service) saveDispatchGuard(ctx context.Context, g DispatchGuard) error {
	g = dispatchguard.CloneDispatchGuard(g)
	if g.Targets == nil {
		g.Targets = []DispatchGuardTarget{}
	}
	if st := s.store(); st != nil {
		return st.PutSetting(ctx, dispatchGuardSetting, g)
	}
	book := &s.guard
	book.mu.Lock()
	book.value, book.set = g, true
	book.mu.Unlock()
	return nil
}

// guardDenied is the one decision shared by the visible tool list and call admission. A read or validation failure
// denies every dispatch tool; unrelated tools and non-target conversations with a valid policy are left alone.
func (s *Service) guardDenied(ctx context.Context, machine, session string) map[string]bool {
	g, ok, err := s.loadDispatchGuard(ctx)
	if err != nil {
		s.logf("assistant: dispatch guard unavailable; dispatch tools fail closed")
		return dispatchguard.AllDispatchGuardTools()
	}
	if !ok {
		return nil
	}
	denied, valid := dispatchguard.DeniedDispatchGuard(g, machine, session, dispatchGuardNow().UTC())
	if !valid {
		s.logf("assistant: invalid enabled dispatch guard; dispatch tools fail closed")
	}
	return denied
}

// guardRefusal is the model-entry admission check. It runs before the called tool parses its arguments and never
// includes the tool name, arguments, target or policy in its error.
func (s *Service) guardRefusal(ctx context.Context, machine, session, tool string) error {
	if !slices.Contains(dispatchGuardToolNames, tool) {
		return nil
	}
	if s.guardDenied(ctx, machine, session)[tool] {
		return errors.New(i18n.T(s.lang(ctx), "assistant-dispatch_guard.refused"))
	}
	return nil
}

// guardTools narrows an actual tool list with the same decision as guardRefusal, and lists page only to a conversation
// that may write dashboards (views/pages_tool.go, whose calls check again). Empty targets (the registry's whole list)
// are unchanged.
func (s *Service) guardTools(ctx context.Context, machine, session string, tools []proto.Tool) ([]proto.Tool, error) {
	if machine == "" && session == "" {
		return tools, nil
	}
	tools, err := s.viewsComp().PageToolListedChecked(ctx, machine, session, tools)
	if err != nil {
		return nil, err
	}
	denied := s.guardDeniedForDiscovery(ctx, machine, session)
	if len(denied) == 0 {
		return tools, nil
	}
	out := make([]proto.Tool, 0, len(tools))
	for _, tool := range tools {
		if !denied[tool.Name] {
			out = append(out, tool)
		}
	}
	return out, nil
}

// ToolsFor is the assistant's own tool list for one conversation.
func (s *Service) ToolsFor(ctx context.Context, machine, session string) []proto.Tool {
	visibility := s.toolVisibilityDecision(ctx, machine, session, true)
	if visibility.Mode == assistantwire.ToolVisibilityFailClosed {
		return []proto.Tool{}
	}
	tools := append(s.Tools(ctx), s.healthTools(ctx, machine, session)...)
	if _, guest, err := s.guestOf(ctx, machine, session); err == nil && !guest {
		replies, _ := s.channelReplyTools(ctx, machine, session)
		tools = append(tools, replies...)
	}
	tools = append(tools, s.externalSourceTools(ctx, machine, session)...)
	tools = append(tools, s.externalWatchTools(ctx, machine, session)...)
	tools = append(tools, s.ownerConversationTools(ctx, machine, session)...)
	tools = append(tools, s.inboxReconcileTools(ctx, machine, session)...)
	guarded, err := s.guardTools(ctx, machine, session, tools)
	if err != nil {
		return []proto.Tool{}
	}
	return visibility.Filter(append(guarded, s.spaceTools(ctx, machine, session)...), compat.MCPToolIdentity)
}

func strictGuardJSON(data []byte, out any) error {
	return dispatchguard.StrictDispatchGuardJSON(data, out)
}

func normalizeDispatchGuard(data []byte) (DispatchGuard, error) {
	return dispatchguard.NormalizeDispatchGuard(data)
}

// guardDecisionCapture keeps one effective decision shared by filtering and the revision returned for that list.
// A later admission check uses a new capture, while the response always uses the capture sampled by guardTools.
type guardDecisionCapture struct {
	denied  map[string]bool
	sampled bool

	pageIdentitySampled bool
	pageRoutine         string
	pageRoutinePage     string
	pageRoutineOK       bool
	pageIdentityErr     error
	pageGrantSampled    bool
	pageGrantErr        error
}

type guardDecisionKey struct{}

func (s *Service) guardDeniedForDiscovery(ctx context.Context, machine, session string) map[string]bool {
	if capture, ok := ctx.Value(guardDecisionKey{}).(*guardDecisionCapture); ok {
		if !capture.sampled {
			capture.denied = s.guardDenied(ctx, machine, session)
			capture.sampled = true
		}
		return capture.denied
	}
	return s.guardDenied(ctx, machine, session)
}

func (s *Service) guardDiscoveryCursorChecked(ctx context.Context, machine, session string, assistant bool, base string, decision assistantwire.ToolVisibilityDecision) (string, error) {
	if !assistant {
		return assistantwire.MCPVisibilityCursor(base, decision), nil
	}
	if space := s.agentCallerSpace(ctx, machine, session); space != "" {
		base += ":space=" + space
	}
	routine, routinePage, isRoutine, err := s.pageRoutineOf(ctx, machine, session)
	if err != nil {
		return "", err
	}
	if isRoutine {
		_, _, _, _, grantErr := s.pageRoutineGrant(ctx, machine, session, routine, routinePage, "", "", true)
		base += ":page-routine=" + sessionauth.PageRoutineCursorFingerprint(routine, routinePage, grantErr)
	} else if _, err := s.viewsComp().PageCallerOf(ctx, machine, session, true); err == nil {
		base += ":page" // the conversation writes dashboards (views/pages_tool.go); one that comes to, or stops, lists again
	}
	if s.externalSourceToolCaller(ctx, machine, session) {
		base += ":external-sources"
	}
	if s.homeTerminalListed(ctx, machine, session) {
		base += ":home-terminal" // a conversation's start noted it is not the owner's (an aside's): it lists again
	}
	denied := s.guardDeniedForDiscovery(ctx, machine, session)
	if len(denied) == 0 {
		return assistantwire.MCPVisibilityCursor(base, decision), nil
	}
	names := make([]string, 0, len(denied))
	for name := range denied {
		names = append(names, name)
	}
	slices.Sort(names)
	return assistantwire.MCPVisibilityCursor(base+":guard="+strings.Join(names, ","), decision), nil
}

func (s *Service) dispatchGuardRoutes() {
	s.handle("GET "+dispatchGuardRoute, func(w http.ResponseWriter, r *http.Request) {
		role := r.Header.Get(RoleHeader)
		if !fullRole(r) && role != roleExtension {
			apierr.Write(w, http.StatusForbidden, i18n.Err("assistant-dispatch_guard.read_only_get"))
			return
		}
		g, _, err := s.loadDispatchGuard(r.Context())
		if err != nil {
			apierr.Write(w, http.StatusInternalServerError, i18n.Err("assistant-dispatch_guard.read_failed"))
			return
		}
		if g.Targets == nil {
			g.Targets = []DispatchGuardTarget{}
		}
		apierr.WriteJSON(w, map[string]any{"dispatch_guard": g})
	})
	s.handle("PUT "+dispatchGuardRoute, func(w http.ResponseWriter, r *http.Request) {
		role := r.Header.Get(RoleHeader)
		full, extension := fullRole(r), role == roleExtension
		if !full && !extension {
			apierr.Write(w, http.StatusForbidden, i18n.Err("assistant-dispatch_guard.read_only_write"))
			return
		}
		body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 1<<20))
		if err != nil {
			apierr.Write(w, http.StatusBadRequest, err)
			return
		}
		var in struct {
			Guard json.RawMessage `json:"dispatch_guard"`
		}
		if err := strictGuardJSON(body, &in); err != nil {
			apierr.Write(w, http.StatusBadRequest, err)
			return
		}
		if len(in.Guard) == 0 || bytes.Equal(bytes.TrimSpace(in.Guard), []byte("null")) {
			apierr.Write(w, http.StatusBadRequest, i18n.Err("assistant-dispatch_guard.required"))
			return
		}
		guard, err := normalizeDispatchGuard(in.Guard)
		if err != nil {
			apierr.Write(w, http.StatusBadRequest, err)
			return
		}
		if err := dispatchguard.ValidateDispatchGuard(guard, full, dispatchGuardNow().UTC()); err != nil {
			apierr.Write(w, http.StatusBadRequest, i18n.Err("assistant-dispatch_guard.invalid_policy"))
			return
		}
		if err := s.saveDispatchGuard(r.Context(), guard); err != nil {
			apierr.Write(w, http.StatusInternalServerError, i18n.Err("assistant-dispatch_guard.save_failed"))
			return
		}
		s.mcpChanges.Notify() // existing sessions must not keep a list made before this policy change
		if guard.Targets == nil {
			guard.Targets = []DispatchGuardTarget{}
		}
		apierr.WriteJSON(w, map[string]any{"dispatch_guard": guard})
	})
}
