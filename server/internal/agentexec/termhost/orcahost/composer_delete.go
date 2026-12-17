package orcahost

import (
	"context"
	"errors"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/orcart"
	"github.com/nwverse/persona/server/internal/proto"
)

func SameWorkspace(a, b orcart.Worktree) bool {
	return a.WorktreeID == b.WorktreeID && a.InstanceID == b.InstanceID && a.RepoID == b.RepoID &&
		localWorkspace(a) && localWorkspace(b) && a.Path == b.Path && a.Branch == b.Branch &&
		a.WorkspaceKind == b.WorkspaceKind && a.ParentWorktreeID == b.ParentWorktreeID
}

func (o *Host) CheckDeletion(ctx context.Context, w Worktree, trees []Worktree) error {
	id := w.WorktreeID
	st, err := o.c.Probe(ctx)
	if err != nil {
		return RuntimeError(err)
	}
	if !slices.Contains(st.Capabilities, RemoveBranchPolicy) ||
		!slices.Contains(st.Capabilities, "worktree.archive-failure-blocking.v1") ||
		FolderWorkspace(w) && !slices.Contains(st.Capabilities, "folder-workspace.unique-id-mutation.v1") {
		return composerError(ctx, "update_delete")
	}
	if w.InstanceID == "" || w.HostID != "local" || w.Removing {
		return composerError(ctx, "identity_unavailable")
	}
	if w.IsMain == nil || *w.IsMain {
		return composerError(ctx, "main_workspace")
	}
	if len(w.ChildWorktreeIDs) > 0 {
		return composerError(ctx, "children")
	}
	for _, child := range trees {
		parentKey := "worktree:" + id
		if strings.HasPrefix(id, "folder:") {
			parentKey = id
		}
		if localWorkspace(child) && (child.ParentWorktreeID == id || child.WorkspaceLineage != nil && child.WorkspaceLineage.ParentWorkspaceKey == parentKey) {
			return composerError(ctx, "children")
		}
	}
	return nil
}

func (o *Host) ReconcileDeletion(ctx context.Context, w Worktree) proto.WorktreeDeleteResult {
	res := proto.WorktreeDeleteResult{WorkspaceID: proto.PaneWorkspaceID(w.WorktreeID), State: proto.WorktreeDeleteResultStateUnknown}
	trees, err := composerCatalog(ctx, o)
	if err != nil {
		return res
	}
	for _, current := range trees {
		if current.WorktreeID != w.WorktreeID || !localWorkspace(current) {
			continue
		}
		current, err = classifyComposerWorkspace(ctx, o, current)
		if err != nil {
			return res
		}
		if !SameWorkspace(w, current) {
			return res
		}
		res.State = proto.WorktreeDeleteResultStatePresent
		if current.Removing {
			res.State = proto.WorktreeDeleteResultStateRemoving
		}
		return res
	}
	if !FolderWorkspace(w) {
		if _, err := os.Lstat(w.Path); !os.IsNotExist(err) {
			return res
		}
	}
	res.Removed, res.State = true, proto.WorktreeDeleteResultStateRemoved
	return res
}

type removal struct {
	Unknown       bool `json:"-"`
	Removed       bool `json:"removed"`
	Removing      bool `json:"removing"`
	BranchDeleted bool `json:"branchDeleted"`
}

// worktreeRmParams are worktree.rm's params for a Persona-owned worktree removal.
type worktreeRmParams struct {
	Worktree                 string `json:"worktree"`
	HostID                   string `json:"hostId"`
	DeleteBranch             bool   `json:"deleteBranch"`
	Force                    bool   `json:"force"`
	RunHooks                 bool   `json:"runHooks"`
	WaitForBackgroundRemoval bool   `json:"waitForBackgroundRemoval"`
}

// folderDeleteParams are folderWorkspace.delete's params.
type folderDeleteParams struct {
	FolderWorkspaceID string `json:"folderWorkspaceId"`
	RequireUniqueID   bool   `json:"requireUniqueId"`
}

func (o *Host) DeleteWorkspace(ctx context.Context, id string, folder, deleteBranch, force bool, clearSeeded func() bool) (removal, error) {
	var result removal
	var err error
	if folder {
		err = o.c.Call(ctx, 2*time.Minute, "folderWorkspace.delete", folderDeleteParams{
			FolderWorkspaceID: strings.TrimPrefix(id, "folder:"), RequireUniqueID: true}, &result)
	} else {
		callRM := func() error {
			return o.c.Call(ctx, 2*time.Minute, "worktree.rm", worktreeRmParams{Worktree: "id:" + id, HostID: "local",
				DeleteBranch: deleteBranch, Force: force, RunHooks: true, WaitForBackgroundRemoval: true}, &result)
		}
		err = callRM()
		if err != nil {
			var rpcErr *orcart.Error
			if errors.As(err, &rpcErr) && rpcErr.Code != "runtime_timeout" && clearSeeded() {
				err = callRM()
			}
		}
	}
	if err != nil {
		// A transport error after dispatch cannot establish whether the runtime mutated anything.
		var rpcErr *orcart.Error
		if errors.As(err, &rpcErr) && rpcErr.Code != "runtime_timeout" {
			return result, RuntimeError(err)
		}
		return removal{Unknown: true}, nil
	}
	return result, nil
}
