package node

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"

	"github.com/nwverse/persona/server/internal/agentexec/termhost/herdr/classic"
	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/proto"
	localws "github.com/nwverse/persona/server/internal/taskworkspace/local"
)

// repoOfWorkspace finds the repository of a workspace the host lists, and the host that makes its worktrees. Without
// a workspace, cwd names the repository. Its deepest holding space is used only when its matched directory is inside
// that repository; an ancestor space can belong to a different repository. It returns the workspace it used.
func (n *Node) repoOfWorkspace(ctx context.Context, kind, workspace, cwd string) (host.Host, string, localws.Repo, error) {
	var repo localws.Repo
	if workspace == "" && cwd == "" {
		return nil, "", repo, errors.New("workspace_id is required")
	}
	if kind = spaceHostKind(kind); kind == "" {
		kind = n.defaultKind()
	}
	if _, runtime := engineRuntimes[kind]; runtime && n.hosts.Get(kind) == nil {
		return nil, "", repo, localws.WorktreeUnsupported(kind) // Paseo, Cindy: a runtime, not a terminal host with workspaces
	}
	h, err := n.hostOfKind(kind)
	if err != nil {
		return nil, "", repo, err
	}
	if !localws.CanWorktree(h) {
		return nil, "", repo, localws.WorktreeUnsupported(h.Kind())
	}
	if workspace == "" {
		dir := proto.ExpandHome(cwd, n.home)
		space, err := spaceHoldingDirectory(ctx, h, dir)
		if err != nil && !errors.Is(err, errNoHoldingSpace) {
			return nil, "", repo, err
		}
		// The requested Git directory is authoritative, even when no terminal space holds it.
		// Only a matched directory within that repository may supply a workspace ID.
		dir, err = n.gitDir(dir)
		if err != nil {
			return nil, "", repo, err
		}
		repo, err = localws.RepoAt(ctx, dir)
		if err == nil && space.Workspace != "" && within(space.Cwd, realPath(repo.Root())) {
			workspace = space.Workspace
		}
		return h, workspace, repo, err
	}
	dir, err := n.gitDirOf(ctx, "", workspace, kind)
	if err != nil {
		return nil, "", repo, err
	}
	dir, err = n.gitDir(dir)
	if err != nil {
		return nil, "", repo, composerError(ctx, "workspace_dir_unknown")
	}
	if repo, err = localws.RepoAt(ctx, dir); err != nil {
		return nil, "", repo, err
	}
	return h, workspace, repo, nil
}

// spaceDirectory is the moved classic.SpaceDirectory projection; the alias
// keeps the node worktree code and its field names working.
type spaceDirectory = classic.SpaceDirectory

var errNoHoldingSpace = errors.New("no workspace holds this directory")

// spaceHoldingDirectory retains the directory that matched, including herdr's workspace source metadata.
func spaceHoldingDirectory(ctx context.Context, h host.Host, dir string) (spaceDirectory, error) {
	var dirs []spaceDirectory
	if source, ok := h.(interface {
		DirectorySpaces(context.Context) ([]spaceDirectory, error)
	}); ok {
		var err error
		dirs, err = source.DirectorySpaces(ctx)
		if err != nil {
			return spaceDirectory{}, err
		}
	} else {
		// A full layout fills workspace directories from agreeing panes; herdr's workspace.list can omit them.
		// Keep Spaces as the fallback when the snapshot is unavailable or has no spaces.
		var spaces []host.Space
		layout, snapshotErr := h.Snapshot(ctx)
		if snapshotErr == nil && layout != nil && len(layout.Spaces) > 0 {
			spaces = layout.Spaces
		} else if l, ok := h.(host.Launcher); ok {
			var err error
			spaces, err = l.Spaces(ctx)
			if err != nil {
				return spaceDirectory{}, err
			}
		} else {
			return spaceDirectory{}, unsupported(h)
		}
		for _, s := range spaces {
			dirs = append(dirs, spaceDirectory{Workspace: s.ID, Cwd: s.Cwd})
		}
	}
	d := realPath(filepath.Clean(dir))
	best, depth := spaceDirectory{}, -1
	// A foreground process may cd elsewhere: use those directories only if no stable directory matches.
	for _, fallback := range []bool{false, true} {
		for _, s := range dirs {
			if s.Fallback != fallback || s.Cwd == "" {
				continue
			}
			if c := realPath(filepath.Clean(s.Cwd)); within(d, c) && len(c) > depth {
				best, depth = s, len(c)
				best.Cwd = c
			}
		}
		if best.Workspace != "" {
			break
		}
	}
	if best.Workspace == "" {
		return spaceDirectory{}, fmt.Errorf("%s 不在这台电脑的任何工作区里: %w", dir, errNoHoldingSpace)
	}
	return best, nil
}

// worktreePrepare is what the dialog starts from: the repository, the branch the workspace is on, and the directory
// checkouts of this repository go under.
func (n *Node) worktreePrepare(ctx context.Context, kind, workspace, cwd string) (proto.WorktreePrepare, error) {
	if rt, runtime, err := n.worktreeRuntime(ctx, kind); runtime { // an engine runtime makes them (runtimeworkspaces.go)
		if err != nil {
			return proto.WorktreePrepare{}, err
		}
		return n.runtimeWorktreePrepare(ctx, rt, workspace, cwd)
	}
	h, _, repo, err := n.repoOfWorkspace(ctx, kind, workspace, cwd)
	if err != nil {
		return proto.WorktreePrepare{}, err
	}
	if err = localws.RequireCommit(ctx, repo); err != nil {
		return proto.WorktreePrepare{}, err
	}
	return proto.WorktreePrepare{Root: repo.Root(), RepoName: repo.Name(), Branch: repo.Branch(), Path: n.localWorkspace().CheckoutsDir(h, repo.Name()),
		ChooseParent: h.Kind() == host.Orca, AutomaticName: true}, nil
}

func (n *Node) worktreePrepareBranch(ctx context.Context, in worktreePrepareParams) (proto.WorktreePrepare, error) {
	prep, err := n.worktreePrepare(ctx, in.Kind, in.WorkspaceID, in.Cwd)
	if err != nil || in.Branch == "" {
		return prep, err
	}
	return n.localWorkspace().PrepareBranch(ctx, prep, in.Branch, in.AllowUntracked)
}
func (n *Node) worktreeCreate(ctx context.Context, kind, workspace, cwd, branch, path, parentWorkspace string, openWorkspace *bool) (proto.WorktreeCreateResult, error) {
	var res proto.WorktreeCreateResult
	branch = strings.TrimSpace(branch)
	if rt, runtime, err := n.worktreeRuntime(ctx, kind); runtime { // an engine runtime makes them (runtimeworkspaces.go)
		if err != nil {
			return res, err
		}
		if openWorkspace != nil && !*openWorkspace {
			return res, errors.New("open_workspace=false is supported only on classic herdr or Orca")
		}
		return n.runtimeWorktreeCreate(ctx, rt, workspace, cwd, branch, path, parentWorkspace)
	}
	h, workspace, repo, err := n.repoOfWorkspace(ctx, kind, workspace, cwd)
	if err != nil {
		return res, err
	}
	return n.localWorkspace().WorktreeCreate(ctx, h, workspace, repo, branch, path, parentWorkspace, openWorkspace)
}
func (n *Node) worktreeCreateAutomatic(ctx context.Context, kind, workspace, cwd, parent string) (proto.WorktreeCreateResult, error) {
	var res proto.WorktreeCreateResult
	if rt, runtime, err := n.worktreeRuntime(ctx, kind); runtime { // the runtime names them (runtimeworkspaces.go)
		if err != nil {
			return res, err
		}
		return n.runtimeWorktreeCreateAutomatic(ctx, rt, workspace, cwd, parent)
	}
	h, workspace, repo, err := n.repoOfWorkspace(ctx, kind, workspace, cwd)
	if err != nil {
		return res, err
	}
	return n.localWorkspace().WorktreeCreateAutomatic(ctx, h, workspace, repo, parent)
}
