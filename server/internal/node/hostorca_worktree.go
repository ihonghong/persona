package node

import (
	"context"
	"time"

	"github.com/nwverse/persona/server/internal/agentexec/termhost/orcahost"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/taskworkspace/local/managedworkspace"
)

func (orcaLocal) RealPath(path string) string { return realPath(path) }
func (orcaLocal) Git(ctx context.Context, dir string, args ...string) (string, error) {
	return git(ctx, dir, args...)
}
func (orcaLocal) AddWorktree(ctx context.Context, dir string, args ...string) (string, error) {
	return gitTimed(ctx, dir, 2*time.Minute, args...)
}
func (orcaLocal) WorktreeError(ctx context.Context, key string, args ...i18n.Args) error {
	return composerError(ctx, key, args...)
}

func orcaParent(id, parent string) string       { return orcahost.Parent(id, parent) }
func orcaSpaceLabel(branch, path string) string { return orcahost.SpaceLabel(branch, path) }
func findGitRoot(path string) (string, error)   { return orcahost.FindGitRoot(path) }
func isInsideOrEqual(sub, base string) bool     { return orcahost.IsInsideOrEqual(sub, base) }

func branchCheckedOutAt(ctx context.Context, dir, branch string) (string, error) {
	return managedworkspace.BranchCheckedOutAt(ctx, dir, branch, git)
}
