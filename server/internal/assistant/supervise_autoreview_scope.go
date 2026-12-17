package assistant

import (
	"cmp"
	"context"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/codereview"
	"github.com/nwverse/persona/server/internal/assistant/spacework"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

// These reasons go to the supervisor's prompt.
const (
	whyReviewParked     = "任务已停泊，交主管验收"            // i18n-ignore: supervisor prompt
	whyReviewReadonly   = "当前任务为只读"                // i18n-ignore: supervisor prompt
	whyReviewResearch   = "当前任务为调研模式（research）"    // i18n-ignore: supervisor prompt
	whyReviewCoordinate = "当前任务为协调模式（coordinate）"  // i18n-ignore: supervisor prompt
	whyReviewLoop       = "任务 Agent 有活跃的 /loop"    // i18n-ignore: supervisor prompt
	whyReviewUnknown    = "无法核实任务绑定的 Agent 和工作树"   // i18n-ignore: supervisor prompt
	whyReviewMain       = "任务在仓库的主工作区，无法归属未提交改动"   // i18n-ignore: supervisor prompt
	whyReviewNoOwner    = "该工作树没有可核实的任务独占归属"       // i18n-ignore: supervisor prompt
	whyReviewShared     = "其他活跃会话或未结束任务也使用此工作树"    // i18n-ignore: supervisor prompt
	whyReviewMoved      = "本轮评审绑定的 Worker 或工作树已变更" // i18n-ignore: supervisor prompt
	whyReviewDisabled   = "自动代码审查已关闭"              // i18n-ignore: supervisor prompt
	whyReviewSkip       = "已跳过自动代码审查："             // i18n-ignore: supervisor prompt
)

// autoReviewTarget finds the worker and directory whose changes the task can account for.
// Inspect every current worker for a loop and the target node's whole inventory
// for other sessions. A verified directory alone says nothing about ownership.
func (s *Service) autoReviewTarget(ctx context.Context, t Todo) (proto.Session, string, string) {
	c, dir, _, why := s.autoReviewTargetWithList(ctx, t)
	return c, dir, why
}

func (s *Service) autoReviewTargetWithList(ctx context.Context, t Todo) (proto.Session, string, []proto.Session, string) {
	if t.Supervision.state(t) == reviewParked {
		return proto.Session{}, "", nil, whyReviewParked
	}
	p, i, err := s.currentPlanAssignment(ctx, t)
	if err != nil || p.State != planStarted {
		return proto.Session{}, "", nil, whyReviewNoOwner
	}
	task := p.Tasks[i]
	if task.Readonly {
		return proto.Session{}, "", nil, whyReviewReadonly
	}
	brief, _ := s.committedBriefOfTodo(t.ID)
	switch brief.WorkModeNow {
	case assistantwire.WorkModeResearch:
		return proto.Session{}, "", nil, whyReviewResearch
	case assistantwire.WorkModeCoordinate:
		return proto.Session{}, "", nil, whyReviewCoordinate
	}
	lists := machineSessions{}
	agents := s.taskAgentsIn(ctx, t, lists)
	gone := supersededAgents(t, agents)
	for _, c := range currentTaskAgents(agents, gone) {
		if c.Loop != nil {
			return proto.Session{}, "", nil, whyReviewLoop
		}
	}
	if !taskAgentsSettledCurrent(t, agents, gone) {
		return proto.Session{}, "", nil, whyReviewUnknown
	}
	c := pickTaskAgent(currentTaskAgents(agents, gone))
	if c.MachineID == "" || c.SessionID == "" {
		return proto.Session{}, "", nil, whyReviewUnknown
	}
	key := s.taskDirKey(ctx, c.MachineID)
	workerDir := cmp.Or(c.WorkspaceCwd, c.Cwd)
	if !proto.NodeAbs(c.Worktree) && !proto.NodeAbs(c.RepoRoot) {
		return s.autoReviewNonGitTarget(ctx, t, task, c, workerDir, key, lists)
	}
	root := key(c.Worktree)
	if !proto.NodeAbs(c.RepoRoot) || !proto.NodeAbs(c.Worktree) || !spacework.PathWithin(key(workerDir), root) {
		return proto.Session{}, "", nil, whyReviewUnknown
	}
	// RepoRoot can come from the runtime's project grouping. Ask Git on the
	// node to distinguish a linked tree from the repository's main checkout.
	if why, err := codereview.VerifyRepoWorktreeStatus(ctx, s.codeReviewHost(), c.MachineID, c.Worktree, root, "", false, key, whyReviewUnknown, whyReviewMain, 12*time.Second); err != nil || why != "" {
		return proto.Session{}, "", nil, cmp.Or(why, whyReviewUnknown)
	}
	w := task.WorkspaceResolved
	machine := s.effectiveBoardMachine(c.MachineID)
	if w == nil || task.Workspace == nil || w.Shared || !proto.NodeAbs(w.Path) || s.effectiveBoardMachine(w.Machine) != machine {
		return proto.Session{}, "", nil, whyReviewNoOwner
	}
	bound := key(w.Path)
	// The node can report the same root through the session's original cwd alias.
	matches := bound == root || bound == key(c.Cwd) && key(c.WorkspaceCwd) == root
	prepared := task.Workspace.Mode == workspaceNew && (w.Created || w.Reused) && matches
	if task.usesPreparedWorkspace() {
		prepared = prepared || slices.ContainsFunc(w.Repositories, func(repo BackendLaunchRepository) bool {
			return key(repo.AbsolutePath) == root && repo.ResolvedCommit != ""
		})
	}
	if !prepared {
		s.tasks.mu.Lock()
		claim := s.tasks.workspaceClaims[machine+"\x00"+bound]
		s.tasks.mu.Unlock()
		if !matches || task.Workspace.Mode != workspaceExisting || task.WorkspaceInferred || claim != t.ID {
			return proto.Session{}, "", nil, whyReviewNoOwner
		}
	}
	list, ok := lists[c.MachineID]
	if !ok || list.err != nil {
		return proto.Session{}, "", nil, whyReviewUnknown
	}
	if s.reviewDirOccupied(ctx, t.ID, c, c.Worktree, bound, list.list) {
		return proto.Session{}, "", nil, whyReviewShared
	}
	return c, c.Worktree, list.list, ""
}

// autoReviewNonGitTarget admits a worker running inside an exclusive non-git parent directory
// (such as a multi-repository container workspace, a parent project folder containing repository
// checkouts, or a non-code task directory) so runAutoReview can resolve bound/child repositories
// or gracefully skip pure non-code work without failing as "not a Git repository".
func (s *Service) autoReviewNonGitTarget(ctx context.Context, t Todo, task PlanTask, c proto.Session, workerDir string, key func(string) string, lists machineSessions) (proto.Session, string, []proto.Session, string) {
	if !proto.NodeAbs(workerDir) {
		return proto.Session{}, "", nil, whyReviewUnknown
	}
	dir := proto.NodeClean(workerDir)
	w := task.WorkspaceResolved
	machine := s.effectiveBoardMachine(c.MachineID)
	if w == nil || task.Workspace == nil || w.Shared || !proto.NodeAbs(w.Path) || s.effectiveBoardMachine(w.Machine) != machine {
		return proto.Session{}, "", nil, whyReviewNoOwner
	}
	bound := key(w.Path)
	if !spacework.PathWithin(key(dir), bound) {
		return proto.Session{}, "", nil, whyReviewNoOwner
	}
	// Confirm on the node that dir is genuinely outside any Git repository, so a session
	// missing Git metadata in a real repository checkout cannot bypass the linked-worktree guard.
	if why := codereview.VerifyOutsideGitRepo(ctx, s.codeReviewHost(), c.MachineID, dir, whyReviewUnknown, whyReviewMain, 12*time.Second); why != "" {
		return proto.Session{}, "", nil, why
	}
	prepared := task.usesPreparedWorkspace() && (w.OperationID != "" || w.BackendWorkspaceID != "" || w.Created || w.Reused) ||
		(task.Workspace.Mode == workspaceScratch || task.Workspace.Mode == workspaceNew) && (w.Created || w.Reused)
	if !prepared {
		s.tasks.mu.Lock()
		claim := s.tasks.workspaceClaims[machine+"\x00"+bound]
		s.tasks.mu.Unlock()
		if task.Workspace.Mode != workspaceExisting || task.WorkspaceInferred || claim != t.ID {
			return proto.Session{}, "", nil, whyReviewNoOwner
		}
	}
	list, ok := lists[c.MachineID]
	if !ok || list.err != nil {
		return proto.Session{}, "", nil, whyReviewUnknown
	}
	if s.reviewDirOccupied(ctx, t.ID, c, dir, bound, list.list) {
		return proto.Session{}, "", nil, whyReviewShared
	}
	return c, dir, list.list, ""
}

// Check the machine's current sessions and task bindings against the physical
// tree or directory. A peer's known Git root distinguishes nested independent worktrees too.
func (s *Service) reviewDirOccupied(ctx context.Context, todoID string, worker proto.Session, targetDir, bound string, list []proto.Session) bool {
	usesPath, usesTree, occupied := codereview.MatchReviewDirOccupancy(worker, targetDir, bound, list, s.taskDirKey(ctx, worker.MachineID))
	if usesPath == nil {
		return false
	}
	if occupied {
		return true
	}
	machine := s.effectiveBoardMachine(worker.MachineID)
	s.tasks.mu.Lock()
	for claim, owner := range s.tasks.workspaceClaims {
		if dir, ok := strings.CutPrefix(claim, machine+"\x00"); ok && owner != todoID && usesPath(dir) {
			s.tasks.mu.Unlock()
			return true
		}
	}
	s.tasks.mu.Unlock()
	for _, other := range s.todosWhere(ctx, "*", func(t *Todo) bool { return t.ID != todoID && t.DoneAt == nil }) {
		for _, link := range other.Agents {
			if !link.active() || s.effectiveBoardMachine(link.MachineID) != machine {
				continue
			}
			if row, ok := findListedSession(list, link.SessionID); ok {
				if usesTree(row) {
					return true
				}
			} else if usesPath(link.Cwd) {
				return true
			}
		}
	}
	return false
}

// A run stays tied to its reviewed worker and source tree across a restart.
func (s *Service) autoReviewSource(ctx context.Context, t Todo, run AutoReview) (proto.Session, []proto.Session, string) {
	target := s.autoReviewConfigTarget(ctx)
	if runAllowed, _, _ := codereview.EvaluatePolicy(s.todoDirectionPolicy(ctx, t), target.Configured); !runAllowed {
		return proto.Session{}, nil, whyReviewDisabled
	}
	c, dir, list, why := s.autoReviewTargetWithList(ctx, t)
	if why != "" {
		return c, list, why
	}
	key := s.taskDirKey(ctx, c.MachineID)
	if c.SessionID != run.workerSessionID || c.MachineID != run.MachineID || key(dir) != key(run.Cwd) {
		return c, list, whyReviewMoved
	}
	if run.RepoRoot != "" && key(run.RepoRoot) != key(run.Cwd) {
		if s.reviewDirOccupied(ctx, t.ID, c, run.RepoRoot, "", list) {
			return c, list, whyReviewShared
		}
		parentReal, err := s.resolveReviewParentRealPath(ctx, run.MachineID, run.Cwd)
		if err != nil {
			return c, list, whyReviewUnknown
		}
		bound := s.isBoundReviewRepo(ctx, t, run, run.RepoRoot, parentReal, key)
		if !bound {
			rk := key(run.RepoRoot)
			inLogical := spacework.PathWithin(rk, key(run.Cwd)) && rk != key(run.Cwd)
			inReal := parentReal != "" && spacework.PathWithin(rk, key(parentReal)) && rk != key(parentReal)
			if !inLogical && !inReal {
				return c, list, whyReviewMoved
			}
		}
		expectedReal := ""
		if mapped := codereview.MapPathToRealParent(run.RepoRoot, run.Cwd, parentReal, key); mapped != "" {
			expectedReal = key(mapped)
		}
		wtWhy, err := s.verifyReviewRepoWorktree(ctx, run.MachineID, run.RepoRoot, key(run.RepoRoot), expectedReal, !bound, key)
		if err != nil {
			return c, list, whyReviewUnknown
		}
		if wtWhy != "" {
			return c, list, wtWhy
		}
	}
	return c, list, ""
}
