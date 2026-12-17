package assistant

import (
	"context"
	"strings"

	"github.com/nwverse/persona/server/internal/assistant/spaceprofile"
	"github.com/nwverse/persona/server/internal/assistant/spaceprofile/spaceprofileadapt"
	"github.com/nwverse/persona/server/internal/assistant/spacework"
	"github.com/nwverse/persona/server/internal/compat"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/proto"
)

func (s *Service) autoTaskUsesAssistantWorkspace(ctx context.Context, t *PlanTask) bool {
	existing := ""
	if t.Workspace != nil && t.Workspace.Mode == workspaceExisting {
		existing = t.Workspace.Existing
	}
	for _, dir := range []string{t.Cwd, existing} {
		if s.agentWorkdirBlocked(ctx, Device{}, dir) {
			return true
		}
	}
	for _, d := range s.devices(ctx) {
		for _, dir := range []string{t.Cwd, existing} {
			if s.agentWorkdirBlocked(ctx, d, proto.ExpandHome(dir, d.Home)) {
				return true
			}
		}
	}
	return false
}

func workdirCatalog(m Device, tracks []trackEntry) spaceprofileadapt.Catalog {
	var cat spaceprofileadapt.Catalog
	cat.AddStateDir(".persona")
	if compat.StateDir != ".persona" {
		cat.AddStateDir(compat.StateDir)
	}
	dataDir := m.DataDir
	if dataDir == "" && identity.Getenv("PERSONA_HOME") != "" {
		dataDir = identity.HomeDir()
	}
	cat.SetDataDir(identity.NodePath(dataDir))
	for _, e := range tracks {
		cat.Add(e.contextProfile(""))
	}
	return cat
}

// agentWorkdirBlocked is the unified SpaceProfile workdir check: refuses assistant/space roots, allows <space>/work/.
func (s *Service) agentWorkdirBlocked(ctx context.Context, m Device, cwd string) bool {
	cat := workdirCatalog(m, s.tracks(ctx))
	return cat.JudgeWorkdir(identity.NodePath(cwd)).Rejected()
}

// checkSpaceTaskCwd validates an optional scheduled-task target directory. Empty cwd is the registry probe used by
// TaskSpaceAllowed; execution returns before calling it with an empty target.
func (s *Service) checkSpaceTaskCwd(ctx context.Context, machine, space, cwd string) error {
	if cwd == "" {
		if _, ok := s.spaceTrack(ctx, space); !ok {
			return i18n.Err("assistant-schedule.unknown_space")
		}
		return nil
	}
	m, _ := s.machineByName(ctx, machine)
	cwd = spacework.NormalizeCwd(cwd, m.Home)
	cat := workdirCatalog(m, s.tracks(ctx))
	_, verdict := cat.JudgeWorkdirForCaller(cwd, space)
	if !verdict.Rejected() {
		return nil
	}
	if verdict == spaceprofile.WorkdirVerdictRejectAssistant() {
		return i18n.Err("rpc-errors.agent_assistant_workspace")
	}
	return i18n.Err("assistant-tasks_workspace.space_workdir_required")
}

func assistantWorkspace(m Device, cwd string) bool {
	cat := workdirCatalog(m, nil)
	return cat.JudgeWorkdir(identity.NodePath(cwd)).Rejected()
}

// spaceSlugAt identifies the Space owning cwd, including a registered custom directory under this machine's data dir.
func (s *Service) spaceSlugAt(ctx context.Context, m Device, cwd string) string {
	cat := workdirCatalog(m, s.tracks(ctx))
	return cat.OwnerSpaceSlug(identity.NodePath(cwd)).Slug
}

// checkPlanDirectory checks the submitted directory before saving a plan. An
// offline computer can be the only candidate when the task should wait for
// it to reconnect. Automatic placement cannot verify directories there.
func (s *Service) checkPlanDirectory(ctx context.Context, t PlanTask) error {
	if t.Cwd == "" || t.Workspace != nil && t.Workspace.Mode != workspaceNone {
		return nil
	}
	var target Device
	if t.Machine != "" {
		target, _ = s.machineByName(ctx, t.Machine)
	} else {
		for _, d := range s.devices(ctx) {
			if !d.Reachable {
				continue
			}
			if _, _, err := s.machineMatchesPlacementConstraintsWith(ctx, t, d, true); err != nil {
				continue
			}
			if target.ID != "" {
				return nil // another online computer could have the directory
			}
			target = d
		}
	}
	if !target.Reachable || (strings.HasPrefix(t.Cwd, "~") && target.Home == "") {
		return nil
	}
	dir := proto.ExpandHome(t.Cwd, target.Home)
	// An inferred container uses its prepared directory instead of the submitted cwd.
	if s.taskDirectoryStatus(ctx, target.ID, dir) == "directory_missing" && !s.canInferContainerWorkspace(ctx, t) {
		return i18n.Err("assistant-tasks.placement_directory_missing", i18n.Args{
			"directory": dir, "machine": firstNonEmpty(target.Name, target.ID),
		})
	}
	return nil
}
