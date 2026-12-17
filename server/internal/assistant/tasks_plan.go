package assistant

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/agentprompt"
	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistant/agentwait"
	"github.com/nwverse/persona/server/internal/assistant/capability/capabilityadapt"
	"github.com/nwverse/persona/server/internal/assistant/cardpolicy"
	"github.com/nwverse/persona/server/internal/assistant/dispatchcap"
	"github.com/nwverse/persona/server/internal/assistant/dispatchguard"
	"github.com/nwverse/persona/server/internal/assistant/launch/launchadapt"
	"github.com/nwverse/persona/server/internal/assistant/managedworkspace"
	"github.com/nwverse/persona/server/internal/assistant/models"
	placementrank "github.com/nwverse/persona/server/internal/assistant/placement"
	"github.com/nwverse/persona/server/internal/assistant/privacy"
	"github.com/nwverse/persona/server/internal/assistant/schedule"
	"github.com/nwverse/persona/server/internal/assistant/sharedelegation"
	"github.com/nwverse/persona/server/internal/assistant/task/planproposal"
	"github.com/nwverse/persona/server/internal/assistant/task/taskapp"
	"github.com/nwverse/persona/server/internal/assistant/tododir"
	"github.com/nwverse/persona/server/internal/assistant/toolscope"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

// queuedPlanReceipt describes a task whose start was not initiated. Exact blocker IDs are resolved to titles from the
// current to-do book; an unknown/deleted ID stays visible instead of being dropped.
func (s *Service) queuedPlanReceipt(t PlanTask) string {
	reason, labels := s.queuedPlanDetails(t)
	return dispatchguard.QueuedReceipt(t.Title, reason, labels)
}

// ---- the assistant's task_plan tool ----

// planTaskIn is a task as task_plan's arguments have it. Its todo_id is the todo to run on (PlanTask.ReuseTodo); the
// plan's own todo_id, the todo a started task became, is the hub's to set, and the shallower field wins in JSON.
type planTaskIn struct {
	ReadScopes json.RawMessage `json:"read_scopes"`
	PlanTask
	taskContractInput
	TodoID        string   `json:"todo_id"`
	WritePrefixes []string `json:"write_prefixes,omitempty"`
	ForceParallel bool     `json:"force_parallel,omitempty"`
	ChangedFiles  []string `json:"changed_files,omitempty"`
}

// toolTaskPlanFrom is task_plan from the conversation sessionID running on machine (where its attachments are).
func (s *Service) toolTaskPlanFrom(ctx context.Context, machine, sessionID string, args json.RawMessage) (string, error) {
	return s.taskPlanFrom(ctx, machine, sessionID, args, nil)
}

// rolePolicyLookup caches one plan's role lookup, so several tasks naming the same role read the catalog once.
type rolePolicyLookup struct {
	name  string
	tier  models.ModelTier
	found bool
}

// enforceReadonlyRole applies a read-only collaboration role's contract while the plan is made: a task that names a
// write capability or permission mode is refused before a card exists, and one that names neither is locked to the
// read-only capability. The same contract is enforced again at the start (models.resolveLaunch), so a catalog change
// between the card and Start cannot widen it. A catalog read failure here is not made a plan failure: the start's
// resolution reports it.
func (s *Service) enforceReadonlyRole(ctx context.Context, t *PlanTask, cache map[string]rolePolicyLookup) error {
	tier := strings.TrimSpace(t.Tier)
	if tier == "" && !s.collaborationRolesEnabled(ctx) {
		return nil
	}
	lookup, cached := cache[tier]
	if !cached {
		name, roleTier, found, err := s.models().RolePolicy(ctx, tier)
		if err != nil {
			return nil
		}
		lookup = rolePolicyLookup{name: name, tier: roleTier, found: found}
		cache[tier] = lookup
	}
	if !lookup.found || !lookup.tier.Readonly {
		return nil
	}
	if !t.Readonly {
		if request := models.WriteIntent(t.Capability, t.Permission, ""); request != "" {
			return i18n.Err("assistant-model_profiles.err_role_readonly_write", i18n.Args{
				"tier": i18n.Verbatim(lookup.name), "request": i18n.Verbatim(request),
			})
		}
	}
	t.Tier = tier
	t.Readonly = true
	t.Capability = "readonly"
	t.Permission = "plan"
	planned := "plan"
	t.CallerPermission = &planned
	return nil
}

// taskPlanFrom is task_plan from sessionID: a conversation (scope nil), or the agent of the task leader's task in scope,
// which plans workers beneath that task only and starts them at once (task_leader.go).
func (s *Service) taskPlanFrom(ctx context.Context, machine, sessionID string, args json.RawMessage, scope *leaderScope) (result string, returnErr error) {
	var schedulerWarnings []string
	ctx = context.WithValue(ctx, placementWarningsContextKey{}, &schedulerWarnings)
	defer func() {
		if returnErr == nil && len(schedulerWarnings) > 0 {
			raw, _ := json.Marshal(map[string]any{"warnings": schedulerWarnings})
			result += "\n" + string(raw)
		}
		if returnErr != nil && scope == nil {
			s.noteRoundOverlap(ctx, machine, sessionID, returnErr)
		}
	}()
	wait, err := agentwait.WaitDuration(args)
	if err != nil {
		return "", err
	}
	var a struct{ Tasks []PlanTask }
	var previewParents bool
	var contracts []taskContract
	lead := "" // optional initial leader assignment; omission keeps the planning lead or main
	if scope != nil {
		tasks, err := scope.workerTasks(args)
		if err != nil {
			return "", err
		}
		a.Tasks = tasks
	} else {
		var in struct {
			ReadScopes     json.RawMessage `json:"read_scopes"`
			Tasks          []planTaskIn    `json:"tasks"`
			Supervisor     string          `json:"supervisor"`
			PreviewParents bool            `json:"preview_parents"`
		}
		if err := json.Unmarshal(args, &in); err != nil {
			return "", fmt.Errorf("tasks: %v", err)
		}
		previewParents = in.PreviewParents
		var err error
		if lead, err = s.planSupervisor(ctx, sessionID, in.Supervisor); err != nil {
			return "", err
		}
		for i, t := range in.Tasks {
			contract, err := t.validatedContract()
			if err != nil {
				return "", fmt.Errorf("task %d: %w", i+1, err)
			}
			contracts = append(contracts, contract)
			t.PlanTask.ReuseTodo = strings.TrimSpace(t.TodoID)
			t.PlanTask.Parent = "" // the hub's, set only for a task leader's workers
			t.PlanTask.Supervisor = lead
			t.PlanTask.readSelector = toolscope.Select(in.ReadScopes, t.ReadScopes)
			t.PlanTask.WriteScope = nil
			if len(t.WritePrefixes) > 0 || len(t.ChangedFiles) > 0 {
				t.PlanTask.WriteScope = &planWriteScope{WritePrefixes: t.WritePrefixes, ChangedFiles: t.ChangedFiles, ForceParallel: t.ForceParallel}
			}
			a.Tasks = append(a.Tasks, t.PlanTask)
		}
	}
	if len(a.Tasks) == 0 {
		return "", fmt.Errorf("tasks is empty")
	}
	if len(a.Tasks) > 8 {
		return "", fmt.Errorf("at most 8 tasks in one plan")
	}
	if scope != nil {
		if err := s.checkLeaderRoom(ctx, scope, len(a.Tasks)); err != nil {
			return "", err
		}
	}
	if err := s.ensureTodosLoaded(ctx); err != nil {
		return "", fmt.Errorf("todos are unavailable: %v", err)
	}
	caller := sessionID
	if scope != nil {
		caller = scope.agent.SessionID
	}
	for i := range a.Tasks {
		task := &a.Tasks[i]
		task.DelegatedReadScopes, err = readAccess(s).Grant(ctx, s.canonical(machine), caller, scope == nil, task.readSelector)
		task.readSelector = nil
		if err != nil {
			return "", fmt.Errorf("task %d: %w", i+1, err)
		}
	}
	if previewParents {
		return s.previewPlanParents(ctx, machine, sessionID, a.Tasks)
	}
	modelLed := s.modelLedOrchestration(ctx)
	// Inspect the original fields before goal clipping or any workspace/brief side effects.
	policyWarnings, err := s.checkPlanRepositoryDuplicatesForPolicy(ctx, a.Tasks, modelLed)
	if err != nil {
		return "", err
	}
	var origin *briefRecord
	for i := range a.Tasks {
		task := &a.Tasks[i]
		if task.Continues == "" && task.ReuseTodo == "" {
			if origin == nil {
				value := s.briefOrigin(ctx, machine, sessionID)
				origin = &value
			}
			if err := s.checkDispatchReuse(ctx, sessionID, *task, origin.Request); err != nil {
				return "", err
			}
		}
	}
	reused := map[string]bool{}
	modes := map[string]string{} // each computer's Claude Code default mode, read once for this plan
	rolePolicies := map[string]rolePolicyLookup{}
	dispatchSession := sessionID
	if scope != nil && scope.task.Origin != "" {
		dispatchSession = scope.task.Origin
	}
	quotaPreviews := make([]string, len(a.Tasks))
	requestedTerminalCleanup := false
	for i := range a.Tasks {
		t := &a.Tasks[i]
		t.WaitInputID = ""
		t.BackendStartDigest, t.Origin, t.ProposalDigest = "", "", ""
		t.WorkspaceError = nil
		requestedPermission := strings.TrimSpace(t.Permission)
		asked := requestedPermission // the caller's own, before read-only replaces it
		if t.Readonly && (requestedPermission != "plan" || t.Continues == "" && t.ReuseTodo == "") {
			asked = ""
		}
		callerPermission := asked
		t.CallerPermission = &callerPermission
		if err := s.enforceReadonlyRole(ctx, t, rolePolicies); err != nil {
			return "", fmt.Errorf("task %d: %w", i+1, err)
		}
		t.Continues, t.ContinuesWhy = strings.TrimSpace(t.Continues), clip(oneLine(t.ContinuesWhy), 300)
		t.LauncherDefaultModel = false // the hub's: a tool call cannot import another start's native-default choice
		t.StartPermission = ""
		t.RetryFromAgent, t.RetryFromAllowAll = "", false // a new plan cannot import another retry's provenance
		t.normalizeReadonlyPermission(readonlyModeOf(s.settings(ctx)))
		t.TodoID, t.TodoWriteSeq, t.StartOpID, t.Error, t.ErrorCode, t.ErrorArgs, t.RetryWith, t.Prerequisites = "", 0, "", "", "", nil, nil, nil
		t.CoveredBy, t.Skipped = nil, false
		t.HandoffID, t.HandoffOperationID, t.handoffLauncherSwitch = "", "", false
		t.WorkspaceResolved, t.ReservedTodoID, t.WorkspaceInferred = nil, "", false
		t.OwnerStarted, t.OwnerRequestedVerified, t.OwnerDelivery, t.LaunchClaimID, t.StandingHoldPlanID, t.StandingConfirmedScopes = false, false, false, "", "", nil // the hub's: only the owner's Start / verified turn sets them
		t.MemoryTopic = nil                                                                                                                                            // the hub's: the plan's own confirmation decision sets it (below)
		t.ConfirmOutbound = nil
		t.RequestGate, t.Queue = "", nil
		requestedTerminalCleanup = requestedTerminalCleanup || t.CloseTabOnAccept || t.TerminalCleanup != "" || t.TerminalTarget != (taskTerminalTarget{}) || t.TerminalAuthorized
		t.CloseTabOnAccept, t.TerminalTarget, t.TerminalCleanup = false, taskTerminalTarget{}, ""
		t.TerminalAuthorized = false
		// The hub's too: the scheduled round this plan comes from is the hub's to tell (scheduledRoundOf, #8045).
		t.Schedule, t.ScheduleTitle, t.ScheduleBasis = "", "", ""
		// Reroute is hub-owned: drop any reroute a model passes in task_plan args, so healthyPlace seeds it only from a
		// real health detour and its first-detour guard keeps the true original machine (#2271).
		t.Reroute, t.Placement = nil, nil
		t.Dispatch = nil // the hub's: written by the start that resolves the tier
		t.Resolved = nil // the hub's: written by launch.Resolve
		t.Title, t.Prompt, t.Cwd = strings.TrimSpace(t.Title), strings.TrimSpace(t.Prompt), strings.TrimSpace(t.Cwd)
		t.Machine = placementrank.NormalizeAutoMachine(t.Machine)
		if err := validatePlacementForceReason(t); err != nil {
			return "", fmt.Errorf("task %d: %w", i+1, err)
		}
		t.Model = strings.TrimSpace(t.Model)
		t.Speed = strings.TrimSpace(t.Speed)
		t.Permission = strings.TrimSpace(t.Permission)
		if t.AgyMode != nil {
			v := strings.TrimSpace(*t.AgyMode)
			if !agentprompt.ValidAgyMode(v) {
				return "", fmt.Errorf("task %d: agy_mode %q must be empty, %q, %q or %q", i+1, *t.AgyMode, agentprompt.AgyModeBoost, agentprompt.AgyModeGoal, agentprompt.AgyModeTeamwork)
			}
			if v != "" {
				var extra []string
				if scope == nil {
					extra = append(extra, sessionID)
				} else {
					extra = append(extra, scope.task.Origin)
					if scope.task.Supervision != nil {
						extra = append(extra, scope.task.Supervision.Supervisor)
					}
				}
				if origin, guest := s.taskOriginAndGuestFor(ctx, t, extra...); guest || origin == OriginInbox {
					return "", fmt.Errorf("task %d: agy_mode is not allowed in %s conversations", i+1, agyRestrictionLabel(origin, guest))
				}
			}
			t.AgyMode = &v
		}
		if t.Pool = strings.TrimSpace(t.Pool); t.Pool != "" {
			if err := s.applyTaskPool(ctx, t); err != nil {
				return "", fmt.Errorf("task %d: %w", i+1, err)
			}
			// The pool's mode counts as the one asked for: a continuation that switches provider does not
			// replace it with its predecessor's (below).
			asked = *t.CallerPermission
		}
		if err := s.normalizePlacementConstraints(ctx, t); err != nil {
			return "", fmt.Errorf("task %d: %w", i+1, err)
		}
		if err := t.normalizeMachinePolicy(); err != nil {
			return "", fmt.Errorf("task %d: %w", i+1, err)
		}
		if err := s.normalizeDispatchWorkspace(ctx, machine, dispatchSession, t); err != nil {
			return "", fmt.Errorf("task %d: %w", i+1, err)
		}
		if t.Host = strings.TrimSpace(t.Host); models.CheckStartHostName(t.Host) != nil {
			return "", fmt.Errorf("task %d: %w", i+1, models.CheckStartHostName(t.Host))
		}
		if t.OwnerStep = strings.TrimSpace(t.OwnerStep); !validOwnerStep(t.OwnerStep) {
			return "", fmt.Errorf("task %d: owner_step must be empty, %q, %q or %q", i+1, ownerStepMoney, ownerStepOutward, ownerStepIrreversible)
		}
		aud, err := todoAudience(t.Audience)
		if err != nil {
			return "", fmt.Errorf("task %d: %w", i+1, err)
		}
		t.Audience = aud
		t.DirectionID = strings.TrimSpace(t.DirectionID)
		if err := s.checkTodoDirectionLabel(ctx, t.DirectionID); err != nil {
			return "", fmt.Errorf("task %d: %w", i+1, err)
		}
		if len(t.BlockedByPR) > 0 {
			normPRs, err := parseBlockedByPRURLs(t.BlockedByPR)
			if err != nil {
				return "", fmt.Errorf("task %d: %w", i+1, err)
			}
			t.BlockedByPR = normPRs
		}
		if modelLed && scope == nil && strings.TrimSpace(t.Role) == "" {
			t.Role = "worker"
		}
		if err := t.checkRole(scope != nil); err != nil {
			return "", fmt.Errorf("task %d: %w", i+1, err)
		}
		if t.Machine == "" && (t.backendWorkspace() || t.containerWorkspace()) {
			return "", fmt.Errorf("task %d: workspace.backend and workspace.container require an explicit machine", i+1)
		}
		if t.ExpectMinutes < 0 {
			return "", fmt.Errorf("task %d: expect_minutes must be zero or a positive number of minutes", i+1)
		}
		t.DoneWhen, t.ExpectMinutes = cleanDoneWhen(t.DoneWhen), min(t.ExpectMinutes, 24*60)
		if t.Due, err = normalizePlanDue(t.Due, time.Now(), s.location(ctx)); err != nil {
			return "", fmt.Errorf("task %d: %w", i+1, err)
		}
		t.DueSource = "" // the hub's (plan_due.go)
		if t.Due != "" {
			t.DueSource = dueExplicit
		}
		if t.Title == "" || t.Prompt == "" || t.Cwd == "" && !t.backendWorkspace() && !s.canInferContainerWorkspace(ctx, *t) && !t.scratchWorkspace() && !t.spaceWorkspace() {
			return "", fmt.Errorf("task %d: title, prompt and cwd are required", i+1)
		}
		t.Brief = nil // the hub's (planBriefs below), never the tool call's
		t.Goal, t.OutOfBounds = clip(oneLine(t.Goal), 300), cleanDoneWhen(t.OutOfBounds)
		t.StartedWhy = clip(oneLine(t.StartedWhy), 300)
		t.EstimateSource, t.EstimateEvidence = "", nil
		t.EstimateCalibration = true // hub-owned provenance of this tool's dispatch
		if t.Continues == "" || t.ExpectMinutes > 0 {
			t.ExpectMinutes, t.EstimateSource = automaticEstimate(t.ExpectMinutes, "")
		}
		if advisory, err := briefRequiredForPolicy(t, modelLed); err != nil && !(s.briefsOptional && t.Continues == "") {
			return "", fmt.Errorf("task %d (%s): %w", i+1, t.Title, err)
		} else if advisory != "" {
			policyWarnings = append(policyWarnings, advisory)
		}
		if scope == nil {
			if err := s.takeOver(ctx, sessionID, t, true); err != nil {
				return "", fmt.Errorf("task %d: %w", i+1, err)
			}
		}
		t.InboxOptOut = false
		t.InboxHandoff = ""
		t.InboxMatch, t.InboxMatchText, t.InboxNotice, t.InboxCandidates = "", "", "", nil
		if err := s.planInboxSource(ctx, machine, sessionID, t); err != nil {
			return "", fmt.Errorf("task %d: %w", i+1, err)
		}
		if err := t.ModelAliases.Validate(); err != nil {
			return "", fmt.Errorf("task %d: %w", i+1, err)
		}
		if scope == nil { // a task leader has none to give and keeps its task's project
			atts, err := cleanAttachments(t.Attachments)
			if err == nil {
				atts, err = s.checkAttachments(ctx, machine, sessionID, atts)
			}
			if err != nil {
				return "", fmt.Errorf("task %d: %w", i+1, err)
			}
			t.Attachments, t.Mentioned, t.AttachFrom = atts, s.mentionedAttachments(ctx, machine, sessionID, t.Prompt+"\n\n"+t.Context, atts), ""
			t.Project = s.inheritedProject(ctx, sessionID, t.Project) // #31854
			if t.Project, err = s.todoProject(ctx, t.Project); err != nil {
				return "", fmt.Errorf("task %d: %w", i+1, err)
			}
		}
		if len(t.Attachments)+len(t.Mentioned) > 0 {
			t.AttachFrom = machine
		}
		if t.Machine == "" {
			if s.autoTaskUsesAssistantWorkspace(ctx, t) {
				return "", fmt.Errorf("task %d: %w", i+1, i18n.Err("rpc-errors.agent_assistant_workspace"))
			}
			if err := s.checkPlanDirectory(ctx, *t); err != nil {
				return "", fmt.Errorf("task %d: %w", i+1, err)
			}
			draftIn := assistantwire.LaunchDraftInput{
				Pool: t.Pool, Workdir: t.Cwd, Host: t.Host, Preset: t.Tier,
				Runtime: t.Runtime, Channel: t.Channel, Launcher: t.Launcher,
				Model: t.Model, Effort: t.Effort, Speed: t.Speed,
				Capability: t.Capability, LegacyPermissionMode: t.Permission,
				ReadonlyWork: t.Readonly, Todo: t.TodoID,
			}
			if err := s.models().PreflightTaskDraft(ctx, models.LaunchResolveReq{Draft: draftIn, Lang: s.lang(ctx), Space: s.taskDispatchSpace(ctx, t.Supervisor)}); err != nil {
				return "", fmt.Errorf("task %d: %w", i+1, err)
			}
			if t.Continues != "" {
				if prevTodo, ok := s.todoNow(t.Continues); ok {
					if err := s.checkContinuationBlockers(ctx, prevTodo, t.Machine, t.Permission, t.Readonly, false, t.ReadonlyOwnerApproved); err != nil {
						return "", fmt.Errorf("task %d: %w", i+1, err)
					}
				}
			}
			if t.ReservedTodoID == "" {
				t.ReservedTodoID = firstNonEmpty(t.ReuseTodo, t.TodoID, "todo_"+randomHex(8))
			}
			continue
		}
		if !s.placeTask(ctx, t) {
			return "", fmt.Errorf("task %d: unknown machine %q (machines: %s)", i+1, t.Machine, s.machineIDs(ctx))
		}
		fitMachine, fitOK := s.machineByName(ctx, t.Machine)
		if fitOK && assistantWorkspace(fitMachine, t.Cwd) {
			return "", fmt.Errorf("task %d: %w", i+1, i18n.Err("rpc-errors.agent_assistant_workspace"))
		}
		if err := s.preflightPlacementMachineVerdict(ctx, t, t.Machine, true); err != nil {
			return "", fmt.Errorf("task %d: %w", i+1, err)
		}
		if strings.TrimSpace(t.Launcher) == "" {
			t.defaulted = true
		}
		preview, targetPtr := *t, (*Device)(nil)
		if fitOK {
			targetPtr = &fitMachine
		}
		resolved, pick, fit, params, err := s.resolvePlanTask(ctx, &preview, launchadapt.DraftFromTaskPlan, nil, targetPtr)
		if err != nil {
			return "", fmt.Errorf("task %d: %w", i+1, err)
		}
		if pick != nil && pick.QuotaNote != "" {
			quotaPreviews[i] = pick.QuotaNote
		}
		preview.Launcher = cmp.Or(resolved.LegacyLauncher, resolved.Runtime)
		if preview.Machine != t.Machine || s.previewHealthPlacement(ctx, &preview) {
			t.Placement = preview.Placement
		}
		t.Machine, t.Cwd, t.Why, t.Reroute = preview.Machine, preview.Cwd, preview.Why, preview.Reroute
		if t.Machine != fitMachine.ID {
			fitMachine, fitOK = s.machineByName(ctx, t.Machine)
		}
		if fitOK && assistantWorkspace(fitMachine, t.Cwd) {
			return "", fmt.Errorf("task %d: %w", i+1, i18n.Err("rpc-errors.agent_assistant_workspace"))
		}
		if err := s.checkPlanDirectory(ctx, *t); err != nil {
			// When a pool placed this task on a machine lacking the local directory, clone the linked repository if possible.
			if t.Pool != "" && (t.Workspace == nil || t.Workspace.Mode == workspaceNone) && s.taskCanCloneOnMachine(ctx, *t, t.Machine) {
				t.Workspace = &TaskWorkspace{Mode: workspaceNew}
			} else {
				return "", fmt.Errorf("task %d: %w", i+1, err)
			}
		}
		takesModes, own := true, t.launchPick()
		if t.Machine != string(resolved.Machine) {
			targetPtr = nil
			if fitOK {
				targetPtr = &fitMachine
			}
			if resolved, _, fit, params, err = s.resolvePlanTask(ctx, t, launchadapt.DraftFromTaskPlan, nil, targetPtr); err != nil {
				return "", fmt.Errorf("task %d: %w", i+1, err)
			}
		} else {
			t.Resolved = preview.Resolved
		}
		// The Antigravity companion runs nothing but agy: a task that names it for another kind of launcher is refused
		// here, before any task is created, as agent_start refuses it, not when the task starts (#30253).
		if err := models.CheckHostLauncher(params, fit); err != nil {
			return "", fmt.Errorf("task %d: %w", i+1, err)
		}
		t.noteWhy(models.FormatLaunchNotices(resolved, s.lang(ctx)))
		if resolved.SwappedLauncher() {
			t.Launcher, t.Model, t.Effort = cmp.Or(resolved.LegacyLauncher, resolved.Runtime), resolved.EffectiveModel(), resolved.Effort
		}
		resolvedLauncher, configuredMode := cmp.Or(resolved.LegacyLauncher, resolved.Runtime), resolved.ConfiguredLegacyMode()
		// Evaluate continuation blockers and provider-switch handoff guards after healthyPlace and fitPlanTask have
		// resolved the actual landing machine, launcher and model (#12980, #26447).
		if t.Continues != "" {
			if prevTodo, ok := s.todoNow(t.Continues); ok {
				targetAgent := ""
				if fitOK {
					targetAgent = fit.Agent
				}
				sw := s.continuationSwitchKind(ctx, prevTodo, t.Machine, resolvedLauncher, targetAgent, resolved.EffectiveModel(), cmp.Or(resolved.Preset, t.Tier))
				providerSwitch := sw.any()
				if providerSwitch {
					if pred, ok := s.todoPredecessor(ctx, prevTodo); ok {
						srcPerm := cmp.Or(pred.permission(), "default")
						// A plan predecessor is always the read-only ceiling, even in prompt mode where
						// normalizeReadonlyPermission already replaced an explicit input with default.
						// A bypass predecessor keeps bypass only when no explicit mode was named and the
						// target runs allow-all; every other read-only source stays narrowed.
						inherit := asked == ""
						if t.Readonly {
							inherit = srcPerm == "plan" ||
								requestedPermission == "" && srcPerm == "bypassPermissions" && fitOK && fit.AllowAll()
						}
						if inherit {
							if !t.Readonly && s.continuationExecuteApproved(ctx, prevTodo, pred) {
								srcPerm = "default"
							}
							t.Permission = srcPerm
							cp := t.Permission
							t.CallerPermission = &cp
							t.Resolved = nil
						}
					}
					if dispatchcap.ReadonlyIntent(t.Readonly, t.Permission, t.Capability) {
						t.Readonly = true
					}
					if t.Permission != "" || t.Readonly {
						t.preservePermission = true
					}
				}
				if t.ReadonlyScopeChange {
					t.ReadonlyOwnerApproved = s.freshReadonlyContinuation(ctx, machine, sessionID, prevTodo, t)
				}
				if err := s.checkContinuationBlockers(ctx, prevTodo, t.Machine, t.Permission, t.Readonly, providerSwitch, t.ReadonlyOwnerApproved); err != nil {
					return "", fmt.Errorf("task %d: %w", i+1, err)
				}
				if t.Readonly && fitOK && t.Resolved == nil {
					if _, _, _, _, err := s.resolvePlanTask(ctx, t, launchadapt.DraftFromTaskPlan, nil, &fitMachine); err != nil {
						return "", fmt.Errorf("task %d: %w", i+1, err)
					}
				}
				if providerSwitch {
					t.HandoffOperationID = "op_" + randomHex(12)
					t.handoffLauncherSwitch = sw.launcherChanged
				}
			}
		}
		if mode := dispatchcap.TaskWorkspaceMode(t.Capability, resolved, t.CallerPermission, t.Readonly); mode != "" && !t.preservePermission {
			t.Permission, t.preservePermission = mode, true
		}
		if fitOK {
			if !t.preservePermission && !dispatchcap.ExplicitCallerPermission(t.CallerPermission) {
				t.Permission = dispatchcap.TaskDefault(fit, t.Readonly, t.Permission, configuredMode, func() bool {
					return s.planCallerCapabilityCeiling(ctx, machine, sessionID) >= dispatchcap.PlanCeilingRank("full")
				})
			}
			// Check the caller's choices before saving a plan for a launcher with limited start options.
			if takesModes = models.StartTakesModes(fit.Agent); !takesModes {
				if err := models.StartModesRefused(cmp.Or(t.Launcher, resolvedLauncher), fit.Agent, asked, own.Effort); err != nil {
					return "", fmt.Errorf("task %d: %w", i+1, err)
				}
				if asked != "" { // a work agent's, not refused: the card shows none, as none will run
					t.Permission = ""
				}
			}
			if !models.StartTakesEffort(fit.Agent) {
				t.Effort = ""
			}
		}
		// Unset: settled on the computer it lands on, so the card shows what will run (tasks_permission.go). An agent
		// that takes no mode gets none: a read-only task keeps its plan, which only says it is read-only.
		if t.Permission == "" && takesModes {
			t.Permission = s.taskPermission(ctx, t.Machine, modes)
		}
		if err := s.resolveTaskWorkspace(ctx, t); err != nil {
			return "", fmt.Errorf("task %d: %w", i+1, err)
		}
		if fitOK && (t.Workspace == nil || t.Workspace.Mode == workspaceNone || t.Workspace.Mode == workspaceExisting) {
			targetDir := t.Cwd
			if t.WorkspaceResolved != nil && t.WorkspaceResolved.Path != "" {
				targetDir = t.WorkspaceResolved.Path
			}
			if warn := managedworkspace.BaseDirDispatchWarning(s.settings(ctx).WorkspaceRules, fitMachine.Home, fitMachine.HomeReal, targetDir, t.Title); warn != "" {
				policyWarnings = append(policyWarnings, warn)
			}
		}
		s.resolveTaskRepo(ctx, t) // the kind planStartsAtOnce looks up
	}
	for i, t := range a.Tasks {
		if t.ReuseTodo == "" {
			continue
		}
		if reused[t.ReuseTodo] {
			return "", fmt.Errorf("task %d: todo_id %s is already the todo of another task in this plan", i+1, t.ReuseTodo)
		}
		reused[t.ReuseTodo] = true
		if t.Continues == "" {
			if _, err := s.reusableTodo(ctx, sessionID, t.ReuseTodo, false); err != nil {
				return "", fmt.Errorf("task %d: %v", i+1, err)
			}
		}
	}
	if scope == nil {
		for i := range a.Tasks {
			if err := s.planPieces(&a.Tasks[i]); err != nil {
				return "", fmt.Errorf("task %d: %w", i+1, err)
			}
			a.Tasks[i].RequestGate = s.planRequestGate(a.Tasks[i])
		}
	}
	if err := s.planBriefsFromOrigin(ctx, machine, sessionID, a.Tasks, origin, contracts...); err != nil {
		return "", err
	}
	for i := range a.Tasks {
		if err := s.matchPlannedInbox(ctx, machine, sessionID, &a.Tasks[i]); err != nil {
			return "", fmt.Errorf("task %d: %w", i+1, err)
		}
	}
	turnProv := schedule.TurnUnknown
	if scope == nil {
		turnProv = s.schedule().TurnProvenance(ctx, machine, sessionID)
		ctx = schedule.WithTurnProvenance(ctx, machine, sessionID, turnProv)
	}
	hasWritable := slices.ContainsFunc(a.Tasks, func(t PlanTask) bool { return !t.Readonly && !s.pureReadOnlyRolePipeline(ctx, t) })
	if scope == nil && slices.ContainsFunc(a.Tasks, func(t PlanTask) bool { return t.UserRequested }) {
		// Separate owner-facing result delivery from dispatch authority before clearing unverified requests.
		for i := range a.Tasks {
			if a.Tasks[i].UserRequested && (a.Tasks[i].Readonly || turnProv != schedule.TurnScheduled) {
				a.Tasks[i].OwnerDelivery = true
			}
		}
		switch {
		case turnProv == schedule.TurnUnknown:
			for i := range a.Tasks {
				a.Tasks[i].UserRequested = false
			}
		case turnProv == schedule.TurnInteractive && s.verifiedOwnerRequestTurn(ctx, machine, sessionID):
			for i := range a.Tasks {
				a.Tasks[i].OwnerRequestedVerified = a.Tasks[i].UserRequested
			}
		default:
			var currentReq *BriefRequest
			var loadedCurrent bool
			for i := range a.Tasks {
				t := &a.Tasks[i]
				verified := t.UserRequested && t.Brief != nil && s.handedWords(sessionID, t.Brief.Request)
				if !verified && t.UserRequested && t.Continues != "" {
					if !loadedCurrent {
						origin := s.briefOrigin(ctx, machine, sessionID)
						currentReq, loadedCurrent = origin.Request, true
					}
					verified = s.handedWords(sessionID, currentReq)
				}
				t.UserRequested, t.OwnerRequestedVerified = verified, verified
			}
		}
	}
	orchestrates := scope == nil && s.planSupervisorOrchestrates(ctx, machine, sessionID, a.Tasks)
	var policy TrackPolicy
	var space string
	if scope == nil {
		policy, space = s.applyPlanPrivacy(ctx, machine, sessionID, a.Tasks)
	}
	var round schedule.Task
	var inRound bool
	if scope == nil && !policy.ConfirmOutbound {
		if round, inRound = s.schedule().ScheduledRoundOf(ctx, machine, sessionID); inRound && round.GrantEligible() && s.schedule().ClaudeConversation(ctx, machine, sessionID) {
			for i := range a.Tasks { // the card offers to let this schedule start these by itself
				a.Tasks[i].Schedule, a.Tasks[i].ScheduleTitle, a.Tasks[i].ScheduleBasis = round.ID, round.LabelIn(s.lang(ctx)), round.RunGrantBasis
			}
		}
	}
	if wait > 0 && len(a.Tasks) == 1 && scope == nil {
		a.Tasks[0].WaitInputID = "wait_" + randomHex(16)
	}
	for i := range a.Tasks {
		if a.Tasks[i].ReuseTodo == "" {
			s.applyTaskDispatchDefaults(ctx, sessionID, cmp.Or(a.Tasks[i].Supervisor, sessionID), &a.Tasks[i], nil)
		}
	}
	var reuseSpace *string
	if scope == nil {
		callerSpace := s.agentCallerSpace(ctx, machine, sessionID)
		reuseSpace = &callerSpace
	}
	dups := s.planDuplicates(ctx, a.Tasks, reuseSpace) // before the plan's own todos exist
	reuse := reuseHintText("task_plan", s.planReuseHints(ctx, sessionID, a.Tasks))
	conflictHints := s.planWriteScopeConflicts(ctx, a.Tasks)
	if len(policyWarnings) > 0 {
		conflictHints += "\n" + strings.Join(policyWarnings, "\n")
	}
	now := time.Now().UTC()
	p := &TaskPlan{ID: "plan_" + randomHex(6), Conversation: sessionID, Tasks: a.Tasks, State: planOpen,
		CreatedAt: now, UpdatedAt: now}
	var granted func() func(PlanTask) bool
	if inRound {
		granted = func() func(PlanTask) bool { return s.scheduleGrantCover(ctx, round, machine, sessionID) }
	}
	standingRevoked, _ := standingRevocationBlocksAutoStart(ctx, s, p.Tasks)
	if scope != nil && standingRevoked {
		return "", errors.New("standing authorization was revoked for a target directory; ask the owner to confirm this work in the main conversation")
	}
	step := planOwnerStep(p.Tasks)
	hardGate := policy.ConfirmOutbound || step != "" || standingRevoked || requestedTerminalCleanup ||
		(scope == nil && hasWritable && turnProv == schedule.TurnUnknown) ||
		slices.ContainsFunc(p.Tasks, func(task PlanTask) bool {
			return task.RequestGate != "" || task.continuationNeedsOwner(orchestrates)
		})
	readonlyChange := slices.ContainsFunc(p.Tasks, func(t PlanTask) bool { return t.ReadonlyScopeChange })
	needsOwner := hardGate || readonlyChange
	var autoStartReasons []string
	if scope == nil && !needsOwner && !orchestrates {
		autoStartReasons = s.planAutoStartReasons(ctx, p.Tasks, granted)
	}
	automatic := scope == nil && !needsOwner && (orchestrates || autoStartReasons != nil)
	auditedFleet := false
	var pending *TaskPlan
	if scope == nil && !standingRevoked && !requestedTerminalCleanup {
		pending = s.pendingPlanForRelease(ctx, p)
	}
	if scope == nil && !automatic && !standingRevoked && !requestedTerminalCleanup {
		fresh := orchestrates && !slices.ContainsFunc(p.Tasks, func(t PlanTask) bool { return t.ReadonlyScopeChange && !t.ReadonlyOwnerApproved })
		eligible := !hardGate && (!hasWritable || turnProv == schedule.TurnInteractive) && (!readonlyChange || fresh) && s.planFleetAutonomyAllowed(ctx, machine, sessionID, space, p.Tasks)
		auditPlan := p
		if pending != nil {
			cp := *p
			cp.ID = pending.ID
			auditPlan = &cp
		}
		if (!readonlyChange || eligible) && s.tryAutonomousTaskPlan(ctx, machine, sessionID, policy.ConfirmOutbound, step, auditPlan, eligible) {
			automatic, auditedFleet = true, eligible
			if readonlyChange {
				ctx = taskapp.WithAuditedStart(ctx, machine)
			}
		}
	}
	var replacement *TaskPlan
	if automatic && pending != nil {
		p.ID, p.CreatedAt, p.UpdatedAt = pending.ID, pending.CreatedAt, pending.UpdatedAt
		replacement = p
	}
	if replacement == nil {
		if err := s.savePlan(ctx, p); err != nil {
			return "", err
		}
	}
	showPlan := func(ctx context.Context, plan *TaskPlan) { s.appendPlanFeed(ctx, sessionID, plan, now) }
	if scope != nil { // no card: a leader's workers start at once, subject to the same standing-revocation gate
		started, err := s.startPlanWithReleaseOptions(ctx, p.ID, nil, false, &automaticPlanRelease{checkStanding: true}, planStartOptions{})
		if err != nil {
			return "", err
		}
		var b strings.Builder
		fmt.Fprintf(&b, "Queued %d worker(s) beneath your task %s for dispatch:\n", len(started.Tasks), scope.task.ID)
		for _, t := range started.Tasks {
			if t.Error != "" {
				fmt.Fprintf(&b, "- %s on %s: dispatch failed: %s\n", t.Title, t.Machine, t.Error)
			} else if t.Queue != nil {
				b.WriteString(s.queuedPlanReceipt(t))
				fmt.Fprintf(&b, " → todo %s on %s\n", t.TodoID, t.Machine)
			} else {
				fmt.Fprintf(&b, "- %s → todo %s on %s (dispatching)\n", t.Title, t.TodoID, t.Machine)
			}
		}
		b.WriteString("This is not confirmation that any agent started: you are told when one fails to start. A worker that has " +
			"report_to_supervisor reports to you in a message, and they cannot hand work on.")
		b.WriteString(s.planReceiptNotes(ctx, started.Tasks, dups, conflictHints))
		b.WriteString(quotaPreviewNotes(s.lang(ctx), started.Tasks, quotaPreviews))
		return b.String() + s.planReceiptLinks(ctx, started.Tasks), nil
	}
	var shareTurn *sharedelegation.VerifiedTurn
	if scope == nil && !inRound {
		if turn, ok := s.verifiedShareTurn(ctx, machine, sessionID); ok {
			shareTurn = &turn
		}
	}
	waitCard := func() (string, error) {
		if shareTurn != nil {
			s.recordTaskPlanShareOrigin(ctx, p.ID, shareTurn.Issuer(), shareTurn.OwnerSubject())
		}
		showPlan(ctx, p)
		s.broadcastEvent(ctx, assistantwire.TaskPlanEvent[*TaskPlan]{Type: assistantwire.TaskPlanChanged, Plan: s.planWithSpace(ctx, s.planWithSuggestion(ctx, p, s.lang(ctx)))})
		s.scheduleOpenPlanSuspectedRefresh(p.Conversation)
		var b strings.Builder
		fmt.Fprintf(&b, "Plan %s needs the user's Start on its card; nothing has started through this call.\n", p.ID)
		for _, t := range p.Tasks {
			fmt.Fprintf(&b, "- %s: waiting for the user to tap Start\n", t.Title)
			if t.ReadonlyScopeChange {
				b.WriteString(i18n.T(s.lang(ctx), "assistant-tasks.readonly_scope_wait_hint", i18n.Args{"todo": t.TodoID}))
				b.WriteByte('\n')
			}
		}
		b.WriteString("After the user taps Start, check the task cards or context snapshot for the outcome.")
		b.WriteString(s.planReceiptNotes(ctx, p.Tasks, reuse+dups, conflictHints))
		b.WriteString(quotaPreviewNotes(s.lang(ctx), p.Tasks, quotaPreviews))
		if _, talking := s.ownersPresent(time.Now())[sessionID]; talking {
			return b.String(), nil
		}
		if step == "" {
			return b.String(), nil
		}
		titles := make([]string, 0, len(p.Tasks))
		for _, t := range p.Tasks {
			titles = append(titles, t.Title)
		}
		l := s.lang(ctx)
		title := i18n.T(l, "assistant-tasks.plan_waiting", i18n.Args{"n": len(p.Tasks)})
		if len(titles) == 1 {
			title = i18n.T(l, "assistant-tasks.plan_waiting_single")
		}
		here := s.settings(ctx).MachineID
		machineName := "Persona"
		if m, ok := s.device(ctx, here); ok {
			machineName = m.Name
		}
		body := strings.Join(titles, i18n.T(l, "assistant-tasks.list_sep"))
		if policy.Redact {
			title, body = s.redactedNotice(ctx, l, space)
		}
		s.push(withCard(ctx, planCardSource(step)), Notification{CardID: p.ID, Subtitle: machineName, DeviceID: here, SessionID: sessionID, Title: title, Body: body})
		if lead != "" || s.supervisionRoleOf(ctx, sessionID).IsLeader() {
			s.lreports.plansDue.Store(true)
			s.directionsSoon()
		}
		return b.String(), nil
	}
	if !automatic {
		return waitCard()
	}
	var startOpts planStartOptions
	if shareTurn != nil {
		req := shareTurn.Request()
		startOpts.shareDelegation = &req
	}
	started, err := s.startPlanWithReleaseOptions(ctx, p.ID, nil, false, &automaticPlanRelease{replacement: replacement, checkStanding: true}, startOpts)
	if errors.Is(err, errStandingRequiresCard) {
		if existing, lerr := s.loadPlan(ctx, p.ID); lerr == nil && existing.State == planOpen {
			p = existing
			return waitCard()
		}
		if replacement != nil {
			p.ID, p.State, p.CreatedAt, p.UpdatedAt = "plan_"+randomHex(6), planOpen, now, now
			if serr := s.savePlan(ctx, p); serr != nil {
				return "", serr
			}
		}
		return waitCard()
	}
	if replacement == nil {
		if err == nil {
			showPlan(ctx, started)
		} else {
			// The tool's cancellation must not prevent publishing the durable outcome.
			recordCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), taskFailTimeout)
			s.recordAutomaticStartFailure(recordCtx, p, nil, err)
			if current, loadErr := s.loadPlan(recordCtx, p.ID); loadErr == nil && current.State == planStarted {
				showPlan(recordCtx, current)
			}
			cancel()
		}
	}
	if err != nil {
		return "", err
	}
	var b strings.Builder
	supervisor := ""
	fmt.Fprintf(&b, "Queued %d task(s) for dispatch without asking (plan %s):\n", len(started.Tasks), started.ID)
	seat, _ := s.activeSupervisor(ctx, sessionID)
	for i, t := range started.Tasks {
		reason := "delegated by the direction lead"
		if orchestrates && !seat.IsDirection() {
			reason = "released by you as their supervisor"
		} else if !orchestrates && i < len(autoStartReasons) {
			reason = autoStartReasons[i]
		} else if auditedFleet {
			reason = cardpolicy.FleetAutonomyPlanReason
		} else if !orchestrates {
			reason = "autonomous policy"
		}
		if t.Error != "" {
			fmt.Fprintf(&b, "- %s: automatic dispatch failed (%s) on %s: %s\n", t.Title, reason, t.Machine, t.Error)
		} else if t.Queue != nil {
			b.WriteString(s.queuedPlanReceipt(t))
			fmt.Fprintf(&b, " Automatic release: %s; todo %s on %s.%s\n", reason, t.TodoID, t.Machine, dispatchcap.EchoTask(t.Resolved, t.Permission))
			if todo, ok := s.todoNow(t.TodoID); ok && todo.Supervision != nil {
				supervisor = todo.Supervision.Supervisor
			}
		} else {
			fmt.Fprintf(&b, "- %s: automatic start initiated (%s) → todo %s on %s (dispatching)%s\n", t.Title, reason, t.TodoID, t.Machine, dispatchcap.EchoTask(t.Resolved, t.Permission))
			if todo, ok := s.todoNow(t.TodoID); ok && todo.Supervision != nil {
				supervisor = todo.Supervision.Supervisor
			}
		}
	}
	b.WriteString("This is not confirmation that any agent started. Startup can still fail; the task cards and context snapshot show the outcome.")
	switch {
	case supervisor == "":
	case supervisor == sessionID:
		b.WriteString(" You supervise them: a supervision message comes when one needs you (review it with task_review).")
	case supervisor == s.settings(ctx).Main:
		b.WriteString(" The main conversation supervises them (its supervision messages and task_review); this conversation " +
			"gets a one-line notice with the task's link when each one ends.")
	default:
		fmt.Fprintf(&b, " Leader conversation %s supervises them: their supervision messages go there, and it reviews them with task_review.", supervisor)
	}
	b.WriteString(s.planReceiptNotes(ctx, started.Tasks, reuse+dups, conflictHints))
	links := s.planReceiptLinks(ctx, started.Tasks)
	if wait > 0 && len(started.Tasks) == 1 && scope == nil && started.Tasks[0].Error == "" && started.Tasks[0].Queue == nil {
		t := started.Tasks[0]
		receipt := s.waitAgentReply(ctx, b.String()+links, t.WaitInputID, wait, func(ctx context.Context) (string, string, error) {
			todo, ok, err := s.todo(ctx, t.TodoID)
			if !ok || err != nil {
				return "", "", nil
			}
			if todo.StartError != "" {
				return "", "", errors.New(todo.StartError)
			}
			if len(todo.Agents) > 0 {
				a := todo.Agents[len(todo.Agents)-1]
				return a.MachineID, a.SessionID, nil
			}
			return "", "", nil
		})
		if settled, err := s.loadPlan(ctx, started.ID); err == nil && len(settled.Tasks) == 1 && settled.Tasks[0].Dispatch != nil {
			return receipt + taskPlanRoutingNotes(settled.Tasks), nil
		}
		return receipt + quotaPreviewNotes(s.lang(ctx), started.Tasks, quotaPreviews), nil
	}
	return b.String() + quotaPreviewNotes(s.lang(ctx), started.Tasks, quotaPreviews) + links, nil
}

func (s *Service) applyPlanPrivacy(ctx context.Context, machine, sessionID string, tasks []PlanTask) (TrackPolicy, string) {
	var out strings.Builder
	for _, t := range tasks {
		out.WriteString(t.Title + "\n")
	}
	for _, t := range tasks {
		out.WriteString(t.Prompt + "\n" + t.Context + "\n\n")
	}
	space, _ := s.selfSpace(ctx, sessionID)
	boundary := privacy.BoundaryOutside()
	if s.custodyBoundaryInside(ctx, machine, sessionID, "", "", true) {
		boundary = privacy.BoundaryInside()
	}
	verdict, u := s.privacyDecide(ctx, out.String(), sessionID, space, boundary)
	policy := policyOf(u)
	policy.ConfirmOutbound = verdict.RequiresOwnerConfirmation()
	if policy.ConfirmOutbound && u.Known {
		for i := range tasks {
			tasks[i].MemoryTopic = slices.Clone(u.Categories)
		}
	}
	confirmOutbound := policy.ConfirmOutbound
	for i := range tasks {
		tasks[i].ConfirmOutbound = &confirmOutbound
	}
	return policy, space
}

func (s *Service) appendPlanFeed(ctx context.Context, sessionID string, plan *TaskPlan, now time.Time) {
	stored := *s.planWithSpace(ctx, plan)
	stored.Start = nil
	if _, err := s.appendFeedAt(ctx, sessionID, feedPlan, plan.ID, map[string]any{"plan": &stored}, now); err != nil {
		s.logf("task plan %s: feed: %v", plan.ID, err)
	}
}

func (s *Service) planReceiptNotes(ctx context.Context, tasks []PlanTask, startHints, conflicts string) string {
	return startHints + s.inboxPlanNotes(ctx, tasks) + conflicts + taskPlanEstimateNotes(tasks) +
		taskPlanDueNotes(tasks, s.location(ctx)) + taskPlanRoutingNotes(tasks)
}

func (s *Service) planReceiptLinks(ctx context.Context, tasks []PlanTask) string {
	web := s.webBase(ctx)
	if web == "" {
		return ""
	}
	var links []string
	for _, task := range tasks {
		if todo, ok := s.todoNow(task.TodoID); ok {
			if link := tododir.ReceiptMarkdownLink(todo.Title, todoLink(web, todo.ID)); link != "" {
				links = append(links, link)
			}
		}
	}
	return tododir.PlanReceiptLinks(links)
}

// A supervisor can release a revised brief for the same work that was waiting for the owner or failed automatic
// admission. Keep that plan's card and use the newly authorized prompt.
func (s *Service) pendingPlanForRelease(ctx context.Context, release *TaskPlan) *TaskPlan {
	if len(release.Tasks) == 0 || slices.ContainsFunc(release.Tasks, func(t PlanTask) bool { return !canReusePendingCard(t) }) {
		return nil
	}
	plans, err := s.automaticReleasePlans(ctx, release.Conversation)
	if err != nil {
		return nil
	}
	var pending *TaskPlan
	for _, plan := range plans {
		// A batch waiting for the owner's Start keeps its own controls.
		singleOpen := plan.State == planOpen && len(plan.Tasks) == 1
		if (!singleOpen && !failedAutomaticRelease(plan)) || !slices.EqualFunc(plan.Tasks, release.Tasks, samePendingWork) {
			continue
		}
		if pending != nil {
			return nil
		}
		pending = plan
	}
	return pending
}

func failedAutomaticRelease(plan *TaskPlan) bool {
	return plan.State == planStarted && len(plan.Tasks) > 0 && !slices.ContainsFunc(plan.Tasks, func(t PlanTask) bool {
		return !t.automaticStartFailed || t.TodoID != "" || t.Skipped || t.CoveredBy != nil
	})
}

func canReusePendingCard(t PlanTask) bool {
	return t.Brief != nil && t.Brief.Request != nil && t.Brief.Request.Conversation != "" && t.Brief.Request.MessageID != "" &&
		t.TodoID == "" && t.ReuseTodo == "" && t.Continues == "" && t.Parent == "" && t.InboxItem == "" && t.Schedule == "" &&
		t.OwnerStep == "" && t.RequestGate == "" && len(t.MemoryTopic) == 0 && (t.ConfirmOutbound == nil || !*t.ConfirmOutbound)
}

func samePendingWork(pending, release PlanTask) bool {
	retry := pending.automaticStartFailed
	exclusions := distinctReasonMap(release)
	if _, excluded := exclusions[pending.ReservedTodoID]; !canReusePendingCard(pending) || excluded {
		return false
	}
	a, b := pending.Brief, release.Brief
	if retry {
		// Rewriting the explanation for an existing overlap or changing an exclusion can be part of retrying.
		// A plan that was waiting for the owner still requires the original scope and the stricter distinct-work guard.
		for _, old := range pending.DistinctFrom {
			if _, retained := exclusions[old.TodoID]; !retained {
				return false
			}
		}
	} else if len(pending.DistinctFrom) != 0 || !slices.Equal(a.OutOfBounds, b.OutOfBounds) {
		return false
	}
	return a.Request.Conversation == b.Request.Conversation && a.Request.MessageID == b.Request.MessageID && a.Request.Text == b.Request.Text &&
		pending.Title == release.Title && a.Goal == b.Goal && slices.Equal(a.DoneWhen, b.DoneWhen) &&
		a.WorkModeNow == b.WorkModeNow && a.CompletionModeNow == b.CompletionModeNow &&
		pending.Machine == release.Machine && pending.Cwd == release.Cwd && pending.Readonly == release.Readonly &&
		pending.Permission == release.Permission && pending.Project == release.Project && pending.DirectionID == release.DirectionID &&
		pending.Supervisor == release.Supervisor && pending.Role == release.Role && pending.PartOf == release.PartOf &&
		pending.Launcher == release.Launcher && pending.Model == release.Model && pending.Tier == release.Tier &&
		pending.Effort == release.Effort && pending.Speed == release.Speed && reflect.DeepEqual(pending.Ultracode, release.Ultracode) &&
		reflect.DeepEqual(pending.DelegatedReadScopes, release.DelegatedReadScopes) && reflect.DeepEqual(pending.AgyMode, release.AgyMode) &&
		slices.Equal(pending.After, release.After) && reflect.DeepEqual(pending.BlockedByPR, release.BlockedByPR) &&
		reflect.DeepEqual(pending.Workspace, release.Workspace)
}

// Main and active supervisors can delegate to each other. Omission keeps the default assignment.
func (s *Service) planSupervisor(ctx context.Context, self, lead string) (string, error) {
	lead = strings.TrimSpace(lead)
	switch {
	case lead == "" || lead == self:
		return "", nil
	case !s.supervises(ctx, self):
		return "", errors.New("supervisor: only the main conversation or a supervisor may delegate")
	case s.isMain(ctx, lead):
		return lead, nil
	}
	if err := s.validateSupervisorLead(ctx, lead); err != nil {
		return "", fmt.Errorf("supervisor: %w", err)
	}
	return lead, nil
}

// applyPlanEdit takes what the user changed on the card; an empty field keeps the assistant's.
func applyPlanEdit(t *PlanTask, e PlanTask) error {
	res, err := placementrank.ApplyPlanMachineEdit(t.Machine, t.MachinePolicy, e.Machine, e.MachinePolicy, t.workspaceLocality(e.Workspace))
	if err != nil {
		return err
	}
	t.RolePipeline = cmp.Or(e.RolePipeline, t.RolePipeline)
	if e.ModelAliases != nil {
		t.ModelAliases = e.ModelAliases
	}
	if e.Workspace != nil {
		t.Workspace, t.WorkspaceResolved, t.WorkspaceInferred = e.Workspace, nil, false
		if e.Workspace.Mode == workspaceScratch && strings.TrimSpace(e.Cwd) == "" {
			t.Cwd = ""
		}
	}
	t.Machine, t.MachinePolicy = res.Machine(), res.MachinePolicy()
	if res.ClearReroute() {
		t.Resolved, t.Reroute, t.Placement, t.schedulerForceAudited, t.schedulerWarnings = nil, nil, nil, false, nil
	}
	if res.ClearWorkspaceResolved() {
		t.WorkspaceResolved = nil
	}
	if res.ClearedToAuto() {
		t.ForceMachine, t.ForceReason, t.Repo = false, "", ""
		if res.ClearInferredWorkspace() {
			t.Workspace, t.WorkspaceInferred = nil, false
		}
	}
	if e.ForceMachine || strings.TrimSpace(e.ForceReason) != "" {
		t.ForceMachine, t.ForceReason, t.schedulerForceAudited = e.ForceMachine, strings.TrimSpace(e.ForceReason), false
	}
	placementrank.ApplyTrimmed(&t.Title, e.Title)
	placementrank.ApplyTrimmed(&t.Prompt, e.Prompt)
	placementrank.ApplyTrimmed(&t.Cwd, e.Cwd)
	if placementrank.ApplyLaunchFields(&t.Launcher, &t.Model, &t.Tier, &t.Effort, &t.Speed, e.Launcher, e.Model, e.Tier, e.Effort, e.Speed) {
		t.Resolved = nil
	}
	if s := strings.TrimSpace(e.Permission); s != "" && s != strings.TrimSpace(t.Permission) {
		t.Permission, t.Resolved, t.CallerPermission = s, nil, &s
	}
	t.Ultracode = cmp.Or(e.Ultracode, t.Ultracode)
	if e.AgyMode != nil {
		t.AgyMode = models.CopyString(e.AgyMode)
	}
	return nil
}

func agyRestrictionLabel(origin string, guest bool) string {
	return planproposal.AgyRestrictionLabel(origin, guest)
}

func (s *Service) writePlanStartErr(w http.ResponseWriter, r *http.Request, err error) {
	var multi *planOverlapConflictsError
	if errors.As(err, &multi) && len(multi.conflicts) > 0 {
		first := multi.conflicts[0]
		var conflicts any
		if list := s.planConflictsToOverlaps(r.Context(), multi.conflicts); len(list) > 0 {
			conflicts = list
		}
		var fallback string
		if id := string(first.todo); id != "" && first.todoURL == "" {
			fallback = todoLink(s.webBase(r.Context()), id)
		}
		apierr.WriteBody(w, http.StatusConflict, planproposal.OverlapErrorBody(
			s.requestLang(r), len(multi.conflicts), string(first.todo), first.todoURL, first.todoTitle, fallback, conflicts, multi.plan))
		return
	}
	var overlap dispatchOverlap
	if errors.As(err, &overlap) {
		apierr.WriteBody(w, http.StatusConflict, planproposal.OverlapErrorBody(
			s.requestLang(r), 1, overlap.todoID, "", overlap.todoTitle, todoLink(s.webBase(r.Context()), overlap.todoID), nil, nil))
		return
	}
	planErr(w, err)
}

func planErr(w http.ResponseWriter, err error) {
	var invalid planInvalid
	var placementErr *placementHTTPError
	switch {
	case errors.As(err, &placementErr):
		writePlacementErr(w, placementErr)
	case errors.As(err, &invalid):
		apierr.Write(w, http.StatusBadRequest, invalid.error)
	case errors.Is(err, errPlanNotFound):
		apierr.Write(w, http.StatusNotFound, err)
	case errors.Is(err, errPlanNotOpen):
		apierr.Write(w, http.StatusConflict, err)
	default:
		apierr.Write(w, http.StatusServiceUnavailable, err)
	}
}

func (t *PlanTask) checkRole(byLeader bool) error { return planproposal.CheckRole(t.Role, byLeader) }

// planPushOver: a plan card is decided anywhere (Start, Don't start, a withdrawal). Its push carried the plan's id as
// its card (Notification.CardID), so the card is over everywhere at once (resolveCard).
func (s *Service) planPushOver(id string) { s.resolveCard(id) }

// planSupervisorOrchestrates requires a supervision role and a ceiling covering every task.
func (s *Service) planSupervisorOrchestrates(ctx context.Context, machine, sessionID string, tasks []PlanTask) bool {
	return s.hasPlanSupervisionRole(ctx, machine, sessionID) && s.planCapabilityCovers(ctx, machine, sessionID, tasks)
}

func (s *Service) hasPlanSupervisionRole(ctx context.Context, machine, sessionID string) bool {
	if sessionID == "" {
		return false
	}
	home := cmp.Or(machine, s.directionMachine(ctx, s.settings(ctx), sessionID))
	if home != "" {
		if _, guest, err := s.guestOf(ctx, home, sessionID); err != nil || guest {
			return false // fail closed when guests cannot be ruled out
		}
	}
	if s.supervisionRoleOf(ctx, sessionID).IsLeader() {
		return true
	}
	if machine == "" && s.isMain(ctx, sessionID) || machine != "" && s.isMainOn(ctx, machine, sessionID) {
		return !s.mainPlansWait
	}
	if machine == "" && s.isBackground(ctx, sessionID) || machine != "" && s.isBackgroundCallerOn(ctx, machine, sessionID) {
		return true
	}
	if home != "" {
		if role, ok := s.workingSupervisionRole(ctx, home, sessionID); ok {
			if role.IsMain() {
				return !s.mainPlansWait
			}
			return true
		}
	}
	return false
}

func (s *Service) callerCapabilityCeiling(ctx context.Context, machine, sessionID string, assistantEntry ...bool) (string, string) {
	if sessionID == "" {
		return "full", "assistant_default"
	}
	machine = s.canonical(machine)
	if resolved, ok := s.resolvedLaunchFor(ctx, machine, sessionID); ok {
		if level := capabilityadapt.ResolvedLevel(resolved.Capability, resolved.LegacyMode).Level; level != "" {
			return level, "custody"
		}
	}
	if readonly, err := s.isReadonlyTaskSession(ctx, machine, sessionID); err != nil {
		return "readonly", "unverified"
	} else if readonly {
		return "readonly", "task_plan"
	}
	if proof := devicewire.SourcePermissionFrom(ctx); proof.Valid() && proof.Session == sessionID {
		if level := map[string]string{"bypass": "full", "prompting": "workspace"}[proof.Class]; level != "" {
			return level, "source_permission"
		}
	}
	home := machine
	if home == "" {
		home = s.directionMachine(ctx, s.settings(ctx), sessionID)
	}
	c, ok := proto.Session{}, false
	if home != "" {
		c, ok = s.nodeSession(home, sessionID)
		if !ok && !s.isMain(ctx, sessionID) {
			c, ok = s.session(ctx, home, sessionID)
		}
	}
	trusted := (len(assistantEntry) > 0 && assistantEntry[0] && !s.dispatchedAgent(ctx, machine, sessionID)) || s.isMain(ctx, sessionID) || s.supervisionRoleOf(ctx, sessionID).IsLeader() || ok && c.Assistant
	return dispatchcap.TrustedSessionCeiling(trusted, c.PermissionMode)
}

func (s *Service) planCallerCapabilityCeiling(ctx context.Context, machine, sessionID string) int {
	level, _ := s.callerCapabilityCeiling(ctx, machine, sessionID, true)
	return dispatchcap.PlanCeilingRank(level)
}

func (s *Service) planCapabilityCovers(ctx context.Context, machine, sessionID string, tasks []PlanTask) bool {
	ceiling := s.planCallerCapabilityCeiling(ctx, machine, sessionID)
	for _, t := range tasks {
		if t.Skipped {
			continue
		}
		need := dispatchcap.PlanCeilingRank(dispatchcap.RequiredTaskCeiling(t.Readonly, t.Permission, t.Capability, t.CallerPermission != nil && *t.CallerPermission == "bypassPermissions"))
		if need > ceiling {
			return false
		}
	}
	return true
}

func (s *Service) planFleetAutonomyAllowed(ctx context.Context, machine, sessionID, space string, tasks []PlanTask) bool {
	if len(tasks) == 0 || strings.TrimSpace(space) != "" || !s.trustedInternalCaller(ctx, machine, sessionID) ||
		!s.planCapabilityCovers(ctx, machine, sessionID, tasks) {
		return false
	}
	homes := s.trustHomes(ctx)
	for _, t := range tasks {
		if t.Skipped {
			continue
		}
		if !s.confirmedFleetMachine(ctx, t.Machine) {
			return false
		}
		h := homes[t.Machine]
		if !cardpolicy.ValidFleetTaskDir(t.Cwd, h.home, h.real) || !cardpolicy.ValidFleetTaskDir(taskRunDir(t), h.home, h.real) {
			return false
		}
	}
	return true
}

func quotaPreviewNotes(lang i18n.Lang, tasks []PlanTask, notes []string) string {
	var out strings.Builder
	for i, task := range tasks {
		if i < len(notes) && notes[i] != "" && task.Error == "" && task.Dispatch == nil {
			out.WriteString("\n" + task.Title + ": " + i18n.T(lang, "assistant-tasks.quota_preview", i18n.Args{"route": notes[i]}))
		}
	}
	return out.String()
}

// taskPlanRoutingNotes carries the recorded skip reasons into a synchronous task_plan receipt.
func taskPlanRoutingNotes(tasks []PlanTask) string {
	var b strings.Builder
	for _, task := range tasks {
		task.Dispatch.WriteReceiptNotes(&b, task.Title)
	}
	return b.String()
}
