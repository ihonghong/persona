package orcahost

// A new Agent's own worktree on Orca (#6115, #17050; docs/integrations/terminal.md "A new agent in a worktree"): Orca
// makes it, as a child of the Orca worktree the Agent's folder is (worktree.create with parentWorktree), so Orca's
// sidebar lists it under that one and the Agent's start opens in it by its id; and Orca takes it away again
// (worktree.rm), so its sidebar learns it is gone and its archive hooks run. A plain `git worktree add` in Orca's
// folder was a checkout Orca did not know: the start registered it as a project of its own.

import (
	"context"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/orcart"
	"github.com/nwverse/persona/server/internal/proto"
)

// RemoveBranchPolicy is the status.get capability of an Orca whose worktree.rm keeps the branch unless told to
// delete it (deleteBranch). Without it worktree.remove leaves the checkout to git, as before.
const RemoveBranchPolicy = "worktree.remove-branch-policy.v1"

// AgentWorktreeSource is the local Orca git worktree whose checkout is repo's (its top level): a new Agent's worktree
// is made from it and under it. A main checkout Orca does not hold yet is registered first (repo.add), under the rules
// a start in it would be (resolveWorktree: not for a backend launch, not the home, the root or a temporary folder).
// nil: Orca holds no worktree there (a linked checkout it does not know, or a folder it may not register).
func (h *Host) AgentWorktreeSource(ctx context.Context, root string, linked bool) (*orcart.Worktree, error) {
	find := func() (*orcart.Worktree, error) {
		trees, _, _, err := h.c.Worktrees(ctx, "")
		if err != nil {
			return nil, RuntimeError(err)
		}
		return h.gitWorktreeAt(trees, root), nil
	}
	w, err := find()
	if err != nil || w != nil || linked || h.local.BackendLaunch(ctx) || !h.canAutoRegister(root) {
		return w, err
	}
	if err := h.c.RepoAdd(ctx, root, "git"); err != nil {
		return nil, RuntimeError(err)
	}
	return find()
}

// gitWorktreeAt is the local git worktree of trees whose folder is path (spelled through a link or not), nil for
// none: its id is Orca's "<repo id>::<path>". A folder workspace has no repository for worktree.create, a
// directory-level workspace in a checkout (orcaDirectoryWorkspace's "…::workspace:<uuid>") is not the checkout, and
// one on an SSH target is that machine's.
func (h *Host) gitWorktreeAt(trees []orcart.Worktree, path string) *orcart.Worktree {
	want := h.local.RealPath(filepath.Clean(path))
	for i := range trees {
		w := &trees[i]
		if !localWorkspace(*w) || w.WorkspaceKind == "folder" || w.WorkspaceKind == "folder-workspace" || w.Path == "" || w.Removing ||
			!strings.HasSuffix(w.WorktreeID, "::"+w.Path) {
			continue
		}
		if h.local.RealPath(filepath.Clean(w.Path)) == want {
			return w
		}
	}
	return nil
}

// AgentWorktreeAt is the Orca worktree a closed Agent's checkout at path is, when it is one Persona may take away
// through Orca: local, a linked worktree (not the project's main checkout), wherever Orca's workspace folder is. nil
// when Orca does not list it (or cannot be asked): worktreeStatus then judges by the checkouts folder alone, as before.
func (h *Host) AgentWorktreeAt(ctx context.Context, path string) *orcart.Worktree {
	trees, _, _, err := h.c.Worktrees(ctx, "")
	if err != nil {
		return nil
	}
	if w := h.gitWorktreeAt(trees, path); w != nil && w.IsMain != nil && !*w.IsMain {
		return w
	}
	return nil
}

// ProjectRootAt is the id of the Orca project whose own folder w is, when w is a linked worktree Orca holds as a Git
// project of its own: a folder project's worktree Persona made with Git (folderProjectWorktree), or a checkout a start
// registered (repo.add). Orca's worktree.rm refuses a project's own folder ("protected worktree path", Orca 1.4.277 and
// 1.4.284), so worktreeRemove leaves the checkout to git and then has Orca forget the project (repo.rm, which keeps the
// files). "" for a worktree of another project's repository, which Orca removes (orcaAgentWorktreeRemove), and when
// Orca cannot say.
func (h *Host) ProjectRootAt(ctx context.Context, w *orcart.Worktree) string {
	id := w.RepoID
	if id == "" {
		id, _, _ = strings.Cut(w.WorktreeID, "::")
	}
	if id == "" {
		return ""
	}
	root, folder, err := h.c.RepoShow(ctx, id)
	if err != nil || root == "" || folder || h.local.RealPath(filepath.Clean(root)) != h.local.RealPath(filepath.Clean(w.Path)) {
		return ""
	}
	return id
}

// RemoveAgentWorktree is worktree.remove's last step for an Orca worktree (AgentWorktreeAt), after its guards:
// worktree.rm, keeping the branch unless deleteBranch, forcing only what the user confirmed, with Orca's archive hooks.
// done false: this Orca cannot be told to keep the branch (RemoveBranchPolicy), and git removes it as before.
func (h *Host) RemoveAgentWorktree(ctx context.Context, w *orcart.Worktree, deleteBranch, force bool, refresh func()) (proto.WorktreeRemoved, bool, error) {
	var res proto.WorktreeRemoved
	st, err := h.c.Probe(ctx)
	if err != nil || st == nil || !slices.Contains(st.Capabilities, RemoveBranchPolicy) {
		return res, false, nil
	}
	if len(w.ChildWorktreeIDs) > 0 {
		return res, true, h.local.Refusal("worktree_failed", h.local.WorktreeError(ctx, "children").Error(), nil)
	}
	var result struct {
		Removed       bool `json:"removed"`
		Removing      bool `json:"removing"`
		BranchDeleted bool `json:"branchDeleted"`
	}
	err = h.c.Call(ctx, 2*time.Minute, "worktree.rm", worktreeRmParams{Worktree: "id:" + w.WorktreeID, HostID: "local",
		DeleteBranch: deleteBranch, Force: force, RunHooks: true, WaitForBackgroundRemoval: true}, &result)
	if err != nil {
		return res, true, h.local.Refusal("worktree_failed", RuntimeError(err).Error(), nil)
	}
	refresh() // the worktree leaves the workspaces
	if !result.Removed {
		return res, true, h.local.Refusal("worktree_failed", h.local.WorktreeError(ctx, "deleting").Error(), nil)
	}
	res.Removed, res.BranchDeleted = true, deleteBranch && result.BranchDeleted
	return res, true, nil
}
