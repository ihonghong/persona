package node

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/agentexec/termhost/orcahost"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	localws "github.com/nwverse/persona/server/internal/taskworkspace/local"
)

// Preview records are deliberately ephemeral: a node restart invalidates confirmation, never authorizes a retry.
// A dispatched token is retained for read-only reconciliation and cannot dispatch a second removal.
var composerDeletions = struct {
	sync.Mutex
	previews map[string]*composerDeletion
}{previews: map[string]*composerDeletion{}}

type composerDeletion struct {
	node       *Node
	workspace  orcahost.Worktree
	herdr      *herdrWorkspaceDeletion
	runtime    *runtimeWorkspaceDeletion // an engine runtime's worktree (runtimeworkspaces_manage.go)
	pathInfo   os.FileInfo
	gitInfo    os.FileInfo
	dirtyState string
	created    time.Time
	dispatched bool
	requester  string // device identity supplied by the authenticated hub on a Herdr preview
	revoked    bool   // an undispatched token surrendered by that device
}

type workspaceDeletionInput struct {
	Preview       bool   `json:"preview"`
	Reconcile     bool   `json:"reconcile"`
	RevokePreview bool   `json:"revoke_preview"`
	Requester     string `json:"preview_device"`
	Token         string `json:"preview_token"`
	Force         bool   `json:"force"`
	DeleteBranch  bool   `json:"delete_branch"`
	CloseOnly     bool   `json:"close_only"`
}

func (n *Node) worktreeDelete(ctx context.Context, kind, id string, raw json.RawMessage) (any, error) {
	var in workspaceDeletionInput
	if err := json.Unmarshal(raw, &in); err != nil {
		return nil, err
	}
	if in.RevokePreview && (kind != "herdr" || !in.Reconcile || in.Preview || in.Token == "" || in.Force || in.DeleteBranch || in.CloseOnly) {
		return nil, composerError(ctx, "preview_invalid")
	}
	if in.Preview && (in.Reconcile || in.Token != "" || in.Force || in.DeleteBranch) {
		return nil, composerError(ctx, "preview_invalid")
	}
	if kind == "herdr" {
		return n.herdrWorktreeDelete(ctx, id, in)
	}
	if _, _, runtime := n.runtimeEngine(kind); runtime && kind != "" { // Paseo's (runtimeworkspaces_manage.go)
		return n.runtimeWorktreeDelete(ctx, kind, id, in)
	}
	if in.CloseOnly {
		return nil, composerError(ctx, "close_unsupported")
	}
	var prior *composerDeletion
	if !in.Preview {
		composerDeletions.Lock()
		prior = composerDeletions.previews[in.Token]
		dispatched := prior != nil && prior.dispatched
		composerDeletions.Unlock()
		if prior == nil || prior.node != n || prior.herdr != nil || prior.runtime != nil || kind != "orca" || prior.workspace.WorktreeID != id || time.Since(prior.created) > 24*time.Hour {
			return nil, composerError(ctx, "preview_required")
		}
		if in.Reconcile {
			return n.reconcileComposerDeletion(ctx, prior), nil
		}
		if dispatched {
			return nil, composerError(ctx, "delete_dispatched")
		}
	}
	o, w, trees, refresh, err := n.orcaWorkspace(ctx, kind, id)
	if err != nil {
		return nil, err
	}
	if err := n.localWorkspace().GuardBackendDeletion(w.Path); err != nil {
		return nil, err
	}
	if prior != nil && !orcahost.SameWorkspace(prior.workspace, w) {
		return nil, composerError(ctx, "preview_stale")
	}
	if err := o.CheckDeletion(ctx, w, trees); err != nil {
		return nil, err
	}
	current, dirty, err := inspectComposerDeletion(ctx, w)
	if err != nil {
		return nil, err
	}
	current.node = n
	if in.Preview {
		key, err := rememberWorkspaceDeletion(current)
		if err != nil {
			return nil, err
		}
		return proto.WorktreeDeletePreview{WorkspaceID: proto.PaneWorkspaceID(id), Kind: proto.WorktreeDeletePreviewKind(kind), HostID: "local",
			InstanceID: proto.WorktreeInstanceID(w.InstanceID), Path: w.Path, Branch: strings.TrimPrefix(w.Branch, "refs/heads/"), Dirty: dirty,
			Folder: orcahost.FolderWorkspace(w), PreviewToken: key}, nil
	}
	if time.Since(prior.created) > 10*time.Minute || !os.SameFile(prior.pathInfo, current.pathInfo) ||
		prior.gitInfo != nil && (current.gitInfo == nil || !os.SameFile(prior.gitInfo, current.gitInfo)) ||
		prior.dirtyState != current.dirtyState {
		return nil, composerError(ctx, "preview_stale")
	}
	if dirty > 0 && !in.Force {
		return nil, refusal("worktree_dirty", i18n.T(i18n.From(ctx), "worktree-composer.dirty"), map[string]any{"dirty": dirty})
	}
	if orcahost.FolderWorkspace(w) && in.DeleteBranch {
		return nil, composerError(ctx, "folder_branch")
	}
	composerDeletions.Lock()
	if prior.dispatched {
		composerDeletions.Unlock()
		return nil, composerError(ctx, "delete_dispatched")
	}
	prior.dispatched = true
	composerDeletions.Unlock()

	var removedCommonDir string
	var removed, removing, branchDeleted bool
	folder := orcahost.FolderWorkspace(w) && strings.HasPrefix(id, "folder:")
	if !folder && o.ProjectRootAt(ctx, &w) != "" {
		// A project's own folder (a folder project's worktree Persona made with Git, #13363): Orca's worktree.rm
		// refuses it, so it goes the way worktree.remove takes it (git, then Orca forgets the project).
		result, rerr := n.worktreeRemove(ctx, kind, w.Path, in.DeleteBranch, in.Force)
		if rerr != nil {
			return nil, rerr
		}
		removed, branchDeleted = result.Removed, result.BranchDeleted
	} else {
		var clearSeeded func() bool
		if !folder {
			n.localWorkspace().HarvestWorktreeTargetCache(ctx, w.Path)
			removedCommonDir, _, _ = localws.ResolveWorktreeGitInfo(ctx, w.Path)
			seeded := localws.PrepareSeededWorktreeRemoval(w.Path)
			clearSeeded = func() bool { return localws.RemoveSeededPaths(seeded) }
		}
		result, err := o.DeleteWorkspace(ctx, id, folder, in.DeleteBranch, in.Force, clearSeeded)
		if err != nil {
			return nil, err
		}
		if result.Unknown {
			return proto.WorktreeDeleteResult{WorkspaceID: proto.PaneWorkspaceID(id), State: proto.WorktreeDeleteResultStateUnknown}, nil
		}
		removed, removing, branchDeleted = result.Removed, result.Removing, result.BranchDeleted
	}
	if removing || !removed {
		state := proto.WorktreeDeleteResultStateUnknown
		if removing {
			state = proto.WorktreeDeleteResultStateRemoving
		}
		// Folder unregister replies may omit removed; catalog reconciliation is authoritative for folders.
		if orcahost.FolderWorkspace(w) {
			return n.reconcileComposerDeletion(ctx, prior), nil
		}
		return proto.WorktreeDeleteResult{WorkspaceID: proto.PaneWorkspaceID(id), State: state}, nil
	}
	// Even a runtime completion acknowledgement must agree with the host-owned catalog and checkout disappearance.
	completed := n.reconcileComposerDeletion(ctx, prior)
	if completed.Removed && removedCommonDir != "" {
		n.localWorkspace().PruneOrphanWorktreeCacheByCommon(ctx, removedCommonDir)
	}
	completed.BranchDeleted = branchDeleted
	refresh()
	return completed, nil
}

func rememberWorkspaceDeletion(entry *composerDeletion) (string, error) {
	var token [32]byte
	if _, err := rand.Read(token[:]); err != nil {
		return "", err
	}
	key := hex.EncodeToString(token[:])
	composerDeletions.Lock()
	defer composerDeletions.Unlock()
	for k, old := range composerDeletions.previews {
		if time.Since(old.created) > 24*time.Hour {
			delete(composerDeletions.previews, k)
		}
	}
	composerDeletions.previews[key] = entry
	return key, nil
}

func (n *Node) reconcileComposerDeletion(ctx context.Context, prior *composerDeletion) proto.WorktreeDeleteResult {
	w := prior.workspace
	res := proto.WorktreeDeleteResult{WorkspaceID: proto.PaneWorkspaceID(w.WorktreeID), State: proto.WorktreeDeleteResultStateUnknown}
	h, err := n.hostOfKind("orca")
	if err != nil {
		return res
	}
	o, ok := h.(*orcaHost)
	if !ok {
		return res
	}
	return o.ReconcileDeletion(ctx, w)
}

func inspectComposerDeletion(ctx context.Context, w orcahost.Worktree) (*composerDeletion, int, error) {
	entry, dirty, err := inspectWorktreeDeletion(ctx, w.Path, orcahost.FolderWorkspace(w))
	if entry != nil {
		entry.workspace = w
	}
	return entry, dirty, err
}

func inspectWorktreeDeletion(ctx context.Context, path string, folder bool) (*composerDeletion, int, error) {
	entry := &composerDeletion{created: time.Now()}
	info, err := os.Lstat(path)
	if err != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return nil, 0, composerError(ctx, "identity_unavailable")
	}
	entry.pathInfo = info
	if folder {
		return entry, 0, nil
	}
	gitDir, err := localws.AbsGit(ctx, path, "--git-dir")
	if err != nil {
		return nil, 0, err
	}
	common, err := localws.AbsGit(ctx, path, "--git-common-dir")
	if err != nil {
		return nil, 0, err
	}
	if gitDir == common {
		return nil, 0, composerError(ctx, "main_checkout")
	}
	entry.gitInfo, err = os.Stat(gitDir)
	if err != nil {
		return nil, 0, err
	}
	status, err := git(ctx, path, "status", "--porcelain", "--untracked-files=all")
	if err != nil {
		return nil, 0, err
	}
	dirty := 0
	if strings.TrimSpace(status) != "" {
		dirty = len(strings.Split(strings.TrimSpace(status), "\n"))
	}
	diff, err := git(ctx, path, "diff", "--no-ext-diff", "--no-textconv", "--binary", "HEAD", "--")
	if err != nil {
		return nil, 0, err
	}
	untracked, err := git(ctx, path, "ls-files", "--others", "--exclude-standard", "-z")
	if err != nil {
		return nil, 0, err
	}
	head, err := git(ctx, path, "rev-parse", "HEAD")
	if err != nil {
		return nil, 0, err
	}
	sum := sha256.New()
	_, _ = fmt.Fprintf(sum, "%s\x00%s\x00%s\x00", head, status, diff)
	for _, name := range strings.Split(untracked, "\x00") {
		if name == "" {
			continue
		}
		full := filepath.Join(path, name)
		stat, err := os.Lstat(full)
		if err != nil {
			return nil, 0, err
		}
		_, _ = fmt.Fprintf(sum, "%s\x00%s\x00", name, stat.Mode())
		if stat.Mode()&os.ModeSymlink != 0 {
			target, err := os.Readlink(full)
			if err != nil {
				return nil, 0, err
			}
			_, _ = io.WriteString(sum, target)
		} else if stat.Mode().IsRegular() {
			file, err := os.Open(full)
			if err != nil {
				return nil, 0, err
			}
			_, err = io.Copy(sum, file)
			_ = file.Close()
			if err != nil {
				return nil, 0, err
			}
		} else {
			return nil, 0, composerError(ctx, "identity_unavailable")
		}
		_, _ = io.WriteString(sum, "\x00")
	}
	entry.dirtyState = hex.EncodeToString(sum.Sum(nil))
	return entry, dirty, nil
}
