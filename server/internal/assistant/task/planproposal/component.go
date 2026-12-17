package planproposal

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistant/placement"
	"github.com/nwverse/persona/server/internal/assistant/requestrole"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/lazyre"
	"github.com/nwverse/persona/server/internal/taskworkspace"
	"github.com/nwverse/persona/server/internal/wireids"
	"github.com/nwverse/persona/server/internal/workspacenaming"
)

const (
	roleExtension = "extension"

	maxProposalBodyBytes = 256 << 10
	maxBackendBodyBytes  = 1 << 20
	maxExpectMinutes     = 24 * 60

	// Default per-extension sliding window for task-plan proposals, matching extmgr's assistant.event window.
	defaultRateLimit  = 20
	defaultRateWindow = 10 * time.Minute
)

var idempotencyKeyPattern = lazyre.New(`^[A-Za-z0-9][A-Za-z0-9._:-]{0,127}$`)

// OriginPrefix marks every TaskPlan proposed by an extension in plan metadata and briefs.
const OriginPrefix = "extension:"

// proposalFailure carries a structured HTTP refusal from Host back to the route handler without exporting a record type.
type proposalFailure struct {
	status  int
	code    string
	message string
}

func (f *proposalFailure) Error() string { return f.message }

// NewFailure builds a typed HTTP refusal error handled by Component's routes.
func NewFailure(status int, code, message string) error {
	return &proposalFailure{status: status, code: code, message: message}
}

type rateLimiter struct {
	mu     sync.Mutex
	now    func() time.Time
	limit  int
	window time.Duration
	calls  map[string][]time.Time
}

func (l *rateLimiter) take(extID string) time.Duration {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := time.Now()
	if l.now != nil {
		now = l.now()
	}
	limit, window := l.limit, l.window
	if limit <= 0 {
		limit = defaultRateLimit
	}
	if window <= 0 {
		window = defaultRateWindow
	}
	kept := l.calls[extID][:0]
	for _, at := range l.calls[extID] {
		if now.Sub(at) < window {
			kept = append(kept, at)
		}
	}
	if len(kept) >= limit {
		l.calls[extID] = kept
		return kept[0].Add(window).Sub(now)
	}
	if l.calls == nil {
		l.calls = map[string][]time.Time{}
	}
	l.calls[extID] = append(kept, now)
	return 0
}

// Component serves scoped, fail-closed task-plan proposal routes on a Host.
type Component struct {
	host    Host
	limiter rateLimiter
}

// New constructs a Component with default per-extension rate limiting (20 proposals per 10 minutes).
func New(h Host) *Component {
	return &Component{host: h, limiter: rateLimiter{limit: defaultRateLimit, window: defaultRateWindow}}
}

// NewWithLimiter constructs a Component with an injected clock and rate-limit bounds for deterministic testing.
func NewWithLimiter(h Host, now func() time.Time, limit int, window time.Duration) *Component {
	return &Component{host: h, limiter: rateLimiter{now: now, limit: limit, window: window}}
}

// Routes registers the scoped, fail-closed task-plan proposal endpoints on the Host. The Wave 0 S2 /tasks twins use
// the same handlers and the same narrow Handle port; the handler's extension checks and the tasks.plan scope decide
// visibility, exactly as on the legacy routes.
func (c *Component) Routes() {
	c.host.Handle(assistantwire.RouteTodoTaskPlans, c.handlePropose)
	c.host.Handle(assistantwire.RouteTodoTaskPlan, c.handleGetProposed)
	c.host.Handle(assistantwire.RouteTaskPlans, c.handlePropose)
	c.host.Handle(assistantwire.RouteTaskPlan, c.handleGetProposed)
}

// HandleOwnerBackendStart serves POST /api/v1/todos/{id}/backend-workspace/start for full-role owners.
func (c *Component) HandleOwnerBackendStart(w http.ResponseWriter, r *http.Request) {
	if !requestrole.Full(r) {
		apierr.Write(w, http.StatusForbidden, errors.New("only the owner can start a workspace task"))
		return
	}
	var in struct {
		StartID     string `json:"start_id"`
		OperationID string `json:"operation_id"`
		Host        string `json:"host,omitempty"`
		Launcher    string `json:"launcher,omitempty"`
		Prompt      string `json:"prompt,omitempty"`
	}
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxBackendBodyBytes))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&in); err != nil {
		apierr.WriteCode(w, http.StatusBadRequest, "invalid_input", err)
		return
	}
	if err := dec.Decode(&struct{}{}); !errors.Is(err, io.EOF) {
		apierr.WriteCode(w, http.StatusBadRequest, "invalid_input", errors.New("request body must hold one JSON object"))
		return
	}
	id := strings.TrimSpace(r.PathValue("id"))
	if !workspacenaming.ValidOperationID(in.StartID) || !workspacenaming.ValidOperationID(in.OperationID) {
		c.host.WriteBackendWorkspaceError(w, taskworkspace.Failure("invalid_input", "plan", in.OperationID, "", ""))
		return
	}
	plan, err := c.host.StartOwnerBackendPlan(r.Context(), id, in.StartID, in.OperationID, in.Host, in.Launcher, in.Prompt)
	if err != nil {
		c.host.WriteBackendWorkspaceError(w, err)
		return
	}
	apierr.WriteJSON(w, map[string]any{"plan": plan})
}

func checkProposalCaller(w http.ResponseWriter, r *http.Request) (fromExtension bool, extID, origin string, ok bool) {
	role := strings.TrimSpace(r.Header.Get(assistantwire.RoleHeader))
	extID = strings.TrimSpace(r.Header.Get(assistantwire.ExtensionHeader))
	if role == roleExtension {
		if extID == "" {
			apierr.WriteCode(w, http.StatusForbidden, "forbidden", errors.New("the extension of this request is unknown"))
			return false, "", "", false
		}
		return true, extID, OriginPrefix + extID, true
	}
	if !requestrole.Full(r) || extID != "" {
		apierr.WriteCode(w, http.StatusForbidden, "forbidden", errors.New("caller role cannot access task plan proposals"))
		return false, "", "", false
	}
	return false, "", "", true
}

func (c *Component) handlePropose(w http.ResponseWriter, r *http.Request) {
	fromExt, extID, origin, ok := checkProposalCaller(w, r)
	if !ok {
		return
	}
	if fromExt {
		if wait := c.limiter.take(extID); wait > 0 {
			secs := max(1, int(math.Ceil(wait.Seconds())))
			w.Header().Set("Retry-After", strconv.Itoa(secs))
			apierr.WriteBody(w, http.StatusTooManyRequests, map[string]any{
				"error":       fmt.Sprintf("too many task plan proposals; try again in %d seconds", secs),
				"code":        assistantwire.CodeRateLimited,
				"retry_after": wait.Seconds(),
			})
			return
		}
	}
	todoID := strings.TrimSpace(r.PathValue("id"))
	if todoID == "" {
		apierr.WriteCode(w, http.StatusBadRequest, "invalid_input", errors.New("todo id is required"))
		return
	}
	var in assistantwire.TaskPlanProposalRequest
	if err := decodeStrictJSON(w, r.Body, &in); err != nil {
		apierr.WriteCode(w, http.StatusBadRequest, "invalid_input", err)
		return
	}
	exec, err := validateProposal(todoID, fromExt, extID, origin, in)
	if err != nil {
		writeProposalErr(w, err)
		return
	}
	ctx := r.Context()
	if prior, found, err := c.host.LoadPlanForProposal(ctx, string(exec.PlanID), c.host.RequestLang(r)); err != nil {
		writeProposalErr(w, err)
		return
	} else if found {
		if err := c.checkReplay(ctx, prior, exec); err != nil {
			writeProposalErr(w, err)
			return
		}
		apierr.WriteJSON(w, map[string]any{"plan": prior.Plan, "replayed": true})
		return
	}
	res, err := c.host.ProposeTaskPlan(ctx, exec)
	if err != nil {
		writeProposalErr(w, err)
		return
	}
	out := map[string]any{"plan": res.Plan}
	if res.Replayed {
		out["replayed"] = true
	}
	apierr.WriteJSON(w, out)
}

func (c *Component) checkReplay(ctx context.Context, prior assistantwire.ProposedPlanView, req assistantwire.TaskPlanProposalExec) error {
	if prior.TodoID != req.TodoID || prior.Digest != req.Digest || prior.Origin != req.Origin {
		return NewFailure(http.StatusConflict, "idempotency_conflict", "idempotency_key was already used with a different task plan proposal")
	}
	if req.FromExtension && c.host.ConversationHiddenFromExtension(ctx, prior.Conversation) {
		return NewFailure(http.StatusNotFound, "todo_not_found", "todo not found")
	}
	return nil
}

func (c *Component) handleGetProposed(w http.ResponseWriter, r *http.Request) {
	fromExt, extID, _, ok := checkProposalCaller(w, r)
	if !ok {
		return
	}
	todoID := strings.TrimSpace(r.PathValue("id"))
	planID := strings.TrimSpace(r.PathValue("plan_id"))
	if todoID == "" || planID == "" {
		apierr.WriteCode(w, http.StatusBadRequest, "invalid_input", errors.New("todo id and plan id are required"))
		return
	}
	ctx := r.Context()
	view, found, err := c.host.LoadPlanForProposal(ctx, planID, c.host.RequestLang(r))
	if err != nil {
		writeProposalErr(w, err)
		return
	}
	if !found || string(view.TodoID) != todoID {
		writeProposalErr(w, NewFailure(http.StatusNotFound, "plan_not_found", "plan not found"))
		return
	}
	if fromExt && (view.Origin != OriginPrefix+extID || c.host.ConversationHiddenFromExtension(ctx, view.Conversation)) {
		writeProposalErr(w, NewFailure(http.StatusNotFound, "plan_not_found", "plan not found"))
		return
	}
	apierr.WriteJSON(w, map[string]any{"plan": view.Plan})
}

func decodeStrictJSON(w http.ResponseWriter, body io.ReadCloser, out any) error {
	dec := json.NewDecoder(http.MaxBytesReader(w, body, maxProposalBodyBytes))
	dec.DisallowUnknownFields()
	if err := dec.Decode(out); err != nil {
		return err
	}
	if err := dec.Decode(&struct{}{}); !errors.Is(err, io.EOF) {
		return errors.New("request body must hold one JSON object")
	}
	return nil
}

func validateProposal(todoID string, fromExt bool, extID, origin string, in assistantwire.TaskPlanProposalRequest) (assistantwire.TaskPlanProposalExec, error) {
	key := strings.TrimSpace(in.IdempotencyKey)
	startID := strings.TrimSpace(string(in.StartID))
	if key != "" && startID != "" && key != startID {
		return assistantwire.TaskPlanProposalExec{}, NewFailure(http.StatusBadRequest, "invalid_input", "idempotency_key and start_id must match when both are provided")
	}
	if key == "" {
		key = startID
	}
	if !idempotencyKeyPattern.MatchString(key) {
		return assistantwire.TaskPlanProposalExec{}, NewFailure(http.StatusBadRequest, "invalid_input", "idempotency_key is required and must be 1-128 ASCII letters, digits, '.', '_', ':', or '-'")
	}
	role := strings.TrimSpace(string(in.Role))
	if role != "" && role != string(assistantwire.TaskPlanProposalRoleWorker) {
		return assistantwire.TaskPlanProposalExec{}, NewFailure(http.StatusForbidden, "invalid_role", `task plan proposals only allow role "worker"`)
	}
	if in.ExpectMinutes < 0 {
		return assistantwire.TaskPlanProposalExec{}, NewFailure(http.StatusBadRequest, "invalid_input", "expect_minutes must be zero or a positive number of minutes")
	}
	if in.WorkMode != nil && !in.WorkMode.Valid() {
		return assistantwire.TaskPlanProposalExec{}, NewFailure(http.StatusBadRequest, "invalid_input", fmt.Sprintf("work_mode %q must be execute, research or coordinate", *in.WorkMode))
	}
	if in.CompletionMode != nil && !in.CompletionMode.Valid() {
		return assistantwire.TaskPlanProposalExec{}, NewFailure(http.StatusBadRequest, "invalid_input", fmt.Sprintf("completion_mode %q must be inherit, draft, ready, landed or verified", *in.CompletionMode))
	}
	ownerStep := strings.TrimSpace(in.OwnerStep)
	switch ownerStep {
	case "", "money", "outward", "irreversible":
	default:
		return assistantwire.TaskPlanProposalExec{}, NewFailure(http.StatusBadRequest, "invalid_input", `owner_step must be empty, "money", "outward" or "irreversible"`)
	}
	machinePolicy := strings.TrimSpace(in.MachinePolicy)
	if machinePolicy != "" {
		normalized, err := placement.NormalizeMachinePolicy(machinePolicy, false)
		if err != nil {
			return assistantwire.TaskPlanProposalExec{}, NewFailure(http.StatusBadRequest, "invalid_input", err.Error())
		}
		machinePolicy = normalized
	}
	var ws *assistantwire.TaskPlanProposalWorkspace
	if in.Workspace != nil {
		mode := strings.TrimSpace(in.Workspace.Mode)
		switch mode {
		case "", "none", "existing", "new", "scratch":
		default:
			return assistantwire.TaskPlanProposalExec{}, NewFailure(http.StatusBadRequest, "invalid_input", fmt.Sprintf("workspace.mode %q is not allowed for task plan proposals", mode))
		}
		ws = &assistantwire.TaskPlanProposalWorkspace{
			Mode:     mode,
			Existing: strings.TrimSpace(in.Workspace.Existing),
			Queue:    in.Workspace.Queue,
			Branch:   strings.TrimSpace(in.Workspace.Branch),
		}
	}
	exec := assistantwire.TaskPlanProposalExec{
		TodoID:               wireids.TodoID(todoID),
		Origin:               origin,
		FromExtension:        fromExt,
		ExtensionID:          wireids.ExtensionID(extID),
		Title:                strings.TrimSpace(in.Title),
		Prompt:               strings.TrimSpace(in.Prompt),
		Context:              strings.TrimSpace(in.Context),
		Goal:                 strings.TrimSpace(in.Goal),
		DoneWhen:             cleanLines(in.DoneWhen),
		OutOfBounds:          cleanLines(in.OutOfBounds),
		ExpectMinutes:        min(in.ExpectMinutes, maxExpectMinutes),
		Cwd:                  strings.TrimSpace(in.Cwd),
		Workspace:            ws,
		Machine:              placement.NormalizeAutoMachine(in.Machine),
		MachinePolicy:        machinePolicy,
		PlacementConstraints: in.PlacementConstraints,
		Pool:                 strings.TrimSpace(in.Pool),
		Tier:                 strings.TrimSpace(in.Tier),
		Launcher:             strings.TrimSpace(in.Launcher),
		Runtime:              strings.TrimSpace(in.Runtime),
		Channel:              strings.TrimSpace(in.Channel),
		Model:                strings.TrimSpace(in.Model),
		Effort:               strings.TrimSpace(in.Effort),
		Speed:                strings.TrimSpace(in.Speed),
		Host:                 strings.TrimSpace(in.Host),
		Readonly:             in.Readonly,
		OwnerStep:            ownerStep,
	}
	if in.WorkMode != nil {
		exec.WorkMode, exec.WorkModeSet = *in.WorkMode, true
	}
	if in.CompletionMode != nil {
		exec.CompletionMode, exec.CompletionModeSet = *in.CompletionMode, true
	}
	namespace := origin
	if namespace == "" {
		namespace = "owner"
	}
	exec.PlanID = assistantwire.PlanID(DeterministicPlanID(namespace, todoID, key))
	exec.Digest = ProposalDigest(exec)
	return exec, nil
}

// DeterministicPlanID hashes the caller namespace, to-do ID, and idempotency key into a stable plan ID.
// Including the caller namespace isolates idempotency keys across extensions.
func DeterministicPlanID(namespace, todoID, key string) string {
	sum := sha256.Sum256([]byte("task-plan-proposal\x00" + namespace + "\x00" + todoID + "\x00" + key))
	return "plan_" + hex.EncodeToString(sum[:])[:32]
}

// ProposalDigest hashes the normalized proposal payload so replaying an idempotency key with different fields fails closed.
func ProposalDigest(exec assistantwire.TaskPlanProposalExec) string {
	exec.PlanID = ""
	exec.Digest = ""
	raw, _ := json.Marshal(exec)
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

func cleanLines(in []string) []string {
	if len(in) == 0 {
		return nil
	}
	out := make([]string, 0, len(in))
	for _, s := range in {
		if trimmed := strings.TrimSpace(s); trimmed != "" {
			out = append(out, trimmed)
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func writeProposalErr(w http.ResponseWriter, err error) {
	var failure *proposalFailure
	if errors.As(err, &failure) {
		apierr.WriteCode(w, failure.status, failure.code, errors.New(failure.message))
		return
	}
	apierr.Write(w, http.StatusServiceUnavailable, err)
}
