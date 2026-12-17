package assistantwire

import (
	"github.com/nwverse/persona/server/internal/repositorywire"
)

// RepositoryPlan identifies one repository in a prepared workspace. It is the wire-safe projection of the naming
// package's plan.
type RepositoryPlan struct {
	RepoID       string                      `json:"repo_id"`
	RequestedRef repositorywire.RequestedRef `json:"requested_ref"`
	RelativePath string                      `json:"relative_path"`
	AbsolutePath string                      `json:"absolute_path"`
	TaskBranch   string                      `json:"task_branch"`
}

// BackendLaunchRepository is one repository resolved for a backend workspace launch.
type BackendLaunchRepository struct {
	RepositoryPlan
	ResolvedRef    string `json:"resolved_ref,omitempty"`
	ResolvedCommit string `json:"resolved_commit,omitempty"`
}

// TaskWorkspaceResolved is the server-computed checkout or directory. WorkspaceID belongs to the engine.
type TaskWorkspaceResolved struct {
	BackendWorkspaceID string                         `json:"backend_workspace_id,omitempty"`
	OperationID        string                         `json:"operation_id,omitempty"`
	Repositories       []BackendLaunchRepository      `json:"repositories,omitempty"`
	Machine            string                         `json:"machine"`
	Path               string                         `json:"path"`
	SpaceDir           string                         `json:"space_dir,omitempty"`
	TargetDir          string                         `json:"target_dir,omitempty"`
	Branch             string                         `json:"branch,omitempty"`
	WorkspaceID        string                         `json:"workspace_id,omitempty"`
	Origin             repositorywire.WorkspaceOrigin `json:"origin,omitempty"`
	Created            bool                           `json:"created,omitempty"`
	Reused             bool                           `json:"reused,omitempty"`
	Shared             bool                           `json:"shared,omitempty"`
}
