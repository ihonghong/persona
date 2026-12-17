package orcahost

import (
	"context"
	"crypto/rand"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/orcart"
	"github.com/nwverse/persona/server/internal/taskworkspace/local/managedworkspace"
)

// "New worktree…" on Orca (docs/integrations/terminal.md): Orca makes the checkout itself (worktree.create), so the new worktree is
// one of Orca's, listed under the workspace it came from, in Orca's sidebar and in Persona's workspaces alike.

var _ host.Worktreer = (*Host)(nil)

// CanWorktree: every Orca this node speaks to has worktree.create (its CLI's `orca worktree create` is that call).
func (h *Host) CanWorktree() bool { return true }

// WorktreesDir is Orca's default workspace directory: Orca puts a repository's worktrees in <dir>/<repo>/<name>. The
// runtime does not report the setting; when it was changed, Orca still uses its own and the result says where.
func (h *Host) WorktreesDir(home string) string { return filepath.Join(home, "orca", "workspaces") }

// WorktreeTerminalWait is how long CreateWorktree looks for the terminal Orca opens in a new worktree.
var WorktreeTerminalWait = 5 * time.Second

// CreateWorktree asks Orca for a worktree of space's repository on branch, named for path's last element: branch is
// checked out when it exists locally, else made from the space's HEAD (its branch, or the commit when detached), the
// herdr way. Orca does not fail where git would: a branch checked out elsewhere, or a folder that is taken (an empty
// one too), gets a "-2" branch and folder instead (Orca 1.4.250). So both are refused here before Orca is asked, and
// an answer on another branch (taken meanwhile, or a folder setting of Orca's own that is taken) is an error. A
// repository Orca holds as a folder project gets no Git worktree from Orca, only a directory-level workspace in the
// existing checkout (#13363): Persona makes that worktree with Git and has Orca take it in (folderProjectWorktree).
func (h *Host) CreateWorktree(ctx context.Context, space, branch, path string) (*host.Created, error) {
	return h.CreateWorktreeUnder(ctx, space, branch, path, space)
}

// CreateWorktreeUnder keeps the Git source separate from the sidebar parent, which can belong to another project.
func (h *Host) CreateWorktreeUnder(ctx context.Context, space, branch, path, parent string) (*host.Created, error) {
	return h.createWorktree(ctx, space, branch, path, parent, false)
}

// These seeds belong to Orca's generated creature-name pool. Orca applies its retired-name registry, branch prefix
// and collision retries; omitting branchNameOverride keeps the branch eligible for its first-work rename.
var GeneratedNames = [...]string{"nautilus", "seahorse", "starfish", "coral", "narwhal", "jellyfish", "octopus", "manta",
	"dolphin", "manatee", "cuttlefish", "anemone", "urchin", "triton", "nudibranch", "coelacanth"}

func (h *Host) CreateGeneratedWorktree(ctx context.Context, space, parent string) (*host.Created, error) {
	return h.createWorktree(ctx, space, "", "", parent, true)
}

func (h *Host) createWorktree(ctx context.Context, space, branch, path, parent string, automatic bool) (*host.Created, error) {
	trees, _, _, err := h.c.Worktrees(ctx, "")
	if err != nil {
		return nil, RuntimeError(err)
	}
	var src *orcart.Worktree
	for i := range trees {
		if w := &trees[i]; w.WorktreeID == space && (w.HostID == "" || w.HostID == "local") {
			src = w
			break
		}
	}
	if src == nil {
		return nil, h.local.WorktreeError(ctx, "workspace_missing")
	}
	parentFound := false
	for _, w := range trees {
		if w.WorktreeID == parent && (w.HostID == "" || w.HostID == "local") {
			parentFound = true
			break
		}
	}
	if !parentFound {
		return nil, h.local.WorktreeError(ctx, "parent_missing")
	}
	repoID, _, ok := strings.Cut(space, "::") // Orca's worktree ids are <repo id>::<path>
	if !ok || repoID == "" {
		return nil, h.local.WorktreeError(ctx, "project_missing")
	}
	if !automatic {
		if at, err := managedworkspace.BranchCheckedOutAt(ctx, src.Path, branch, h.local.Git); err != nil {
			return nil, h.local.WorktreeError(ctx, "worktree_list_unreadable", i18n.Args{"reason": err.Error()})
		} else if at != "" {
			return nil, h.local.WorktreeError(ctx, "branch_taken", i18n.Args{"branch": branch, "path": at})
		}
		if _, err := os.Lstat(path); err == nil {
			return nil, h.local.WorktreeError(ctx, "orca_path_exists")
		}
	}
	req := orcart.WorktreeCreate{Repo: "id:" + repoID, Name: filepath.Base(path), Branch: branch, Parent: "id:" + parent}
	if automatic {
		var seed [1]byte
		if _, err := rand.Read(seed[:]); err != nil {
			return nil, err
		}
		req.Name, req.Generated = GeneratedNames[int(seed[0])%len(GeneratedNames)], true
	}
	_, branchErr := h.local.Git(ctx, src.Path, "show-ref", "--verify", "--quiet", "refs/heads/"+branch)
	if automatic || branchErr != nil {
		base, err := h.local.Git(ctx, src.Path, "branch", "--show-current")
		if base = strings.TrimSpace(base); err != nil || base == "" {
			if base, err = h.local.Git(ctx, src.Path, "rev-parse", "HEAD"); err != nil {
				return nil, h.local.WorktreeError(ctx, "head_unreadable", i18n.Args{"reason": err.Error()})
			}
		}
		req.Base = strings.TrimSpace(base)
	}
	if !automatic && h.folderProject(ctx, repoID) {
		// Orca's worktree.create would make a directory-level workspace in the checkout, with no worktree and no
		// branch (#13363): Persona makes the worktree with Git instead, and Orca only takes it in.
		return h.folderProjectWorktree(ctx, src, branch, req.Base, path, parent)
	}
	wt, err := h.c.CreateWorktree(ctx, req)
	if err != nil {
		return nil, RuntimeError(err)
	}
	if orcaDirectoryWorkspace(wt, src.Path) {
		// No worktree at all: Orca answered with a directory-level workspace in an existing checkout, without git
		// worktree add or a branch, which is what it does for a folder project (#13363) whose kind repo.show did not
		// tell. A named branch is made with Git all the same; Orca's generated name and branch prefix are its own, so an
		// automatic create says what Orca did instead. The Agent never starts in the source checkout.
		if !automatic {
			return h.folderProjectWorktree(ctx, src, branch, req.Base, path, parent)
		}
		return nil, h.local.WorktreeError(ctx, "orca_directory_workspace", i18n.Args{"path": wt.Path})
	}
	got := strings.TrimPrefix(wt.Branch, "refs/heads/")
	if automatic && got == "" {
		return nil, h.local.WorktreeError(ctx, "orca_branch_missing")
	}
	if !automatic && got != branch {
		// A real worktree on another branch, made all the same (nothing is deleted): the user sees what Orca did
		// instead. A directory-level workspace, with no branch, is told apart above.
		return nil, h.local.WorktreeError(ctx, "orca_branch_changed", i18n.Args{"branch": branch, "got": got, "path": wt.Path})
	}
	c := &host.Created{SpaceID: wt.ID, Path: wt.Path, Branch: got}
	if t := h.terminalIn(ctx, wt.ID); t != nil {
		h.mu.Lock()
		h.track(*t) // found by its handle if Orca re-keys it (#5547)
		h.mu.Unlock()
		c.SlotID, c.Pane = t.TabID, host.PaneRef{Kind: host.Orca, ID: t.PaneKey()}
	}
	return c, nil
}

// folderProject: Orca holds the project whose id is repoID as a folder project (repo.show's kind), whose worktree.create
// makes a directory-level workspace in the checkout, never a Git worktree (Orca 1.4.277 and 1.4.284, #13363). Orca
// keeps that kind: a later repo.add of the same folder as a Git repository answers with the folder project. false
// when Orca does not say (an Orca without repo.show, or one that cannot be asked): worktree.create then answers, and
// orcaDirectoryWorkspace tells a directory-level workspace apart.
func (h *Host) folderProject(ctx context.Context, repoID string) bool {
	_, folder, err := h.c.RepoShow(ctx, repoID)
	return err == nil && folder
}

// folderProjectWorktree is the worktree of a folder project's repository (folderProject), made the way herdr's Git
// fallback makes one (worktreeByGit), after createWorktree's checks: src's repository checks branch out at path, an
// existing local branch as it is, else a new one from base. Orca then takes the checkout in as a Git project of its
// own (repo.add, the start's own registration of a folder Orca does not hold), listed under parent in its sidebar
// (worktree.set's parentWorktree) with a comment saying why it is not one of the folder project's: Orca cannot hold a
// Git worktree in a folder project, and turning the user's project into a Git one is the user's call. Removing it
// (worktreeRemove) leaves the checkout to git and then has Orca forget that project (ProjectRootAt). A checkout Orca
// does not take in is kept and the error says where it is, as worktreeByGit's does.
func (h *Host) folderProjectWorktree(ctx context.Context, src *orcart.Worktree, branch, base, path, parent string) (*host.Created, error) {
	args := []string{"worktree", "add", "-b", branch, "--", path}
	if base != "" {
		args = append(args, base)
	}
	if _, err := h.local.Git(ctx, src.Path, "show-ref", "--verify", "--quiet", "refs/heads/"+branch); err == nil {
		args = []string{"worktree", "add", "--", path, branch}
	}
	if _, err := h.local.AddWorktree(ctx, src.Path, args...); err != nil {
		return nil, err
	}
	unlisted := func(reason string) error {
		return h.local.WorktreeError(ctx, "orca_folder_project_unlisted", i18n.Args{"path": path, "reason": reason})
	}
	if err := h.c.RepoAdd(ctx, path, "git"); err != nil {
		return nil, unlisted(RuntimeError(err).Error())
	}
	trees, _, _, err := h.c.Worktrees(ctx, "")
	if err != nil {
		return nil, unlisted(RuntimeError(err).Error())
	}
	w := h.gitWorktreeAt(trees, path)
	if w == nil {
		return nil, unlisted(i18n.T(i18n.From(ctx), "worktree-composer.workspace_missing"))
	}
	if got := strings.TrimPrefix(w.Branch, "refs/heads/"); got != branch {
		return nil, h.local.WorktreeError(ctx, "orca_branch_changed", i18n.Args{"branch": branch, "got": got, "path": w.Path})
	}
	// Best effort: an Orca that refuses either still holds the worktree, at the top of its sidebar.
	note := i18n.T(i18n.From(ctx), "worktree-composer.orca_folder_project_note", i18n.Args{"project": filepath.Base(src.Path)})
	_ = h.c.NestWorktree(ctx, w.WorktreeID, parent, note)
	return &host.Created{SpaceID: w.WorktreeID, Path: w.Path, Branch: branch}, nil
}

// orcaDirectoryWorkspace: Orca's answer to worktree.create is a directory-level workspace, not a new checkout. Orca
// answers ok with one for a folder project (folderProject), even when its folder is a Git checkout (#13363): its id is
// "<repo id>::<path>::workspace:<uuid>", its path that existing checkout's, its branch and head empty. Either sign
// is enough: the id in that shape around the path Orca returned (a real worktree's id is "<repo id>::<path>", and its
// path may hold "::workspace:" itself), or the source's own checkout back as the path (a new worktree is never there),
// spelled through a link or not.
func orcaDirectoryWorkspace(wt *orcart.CreatedWorktree, source string) bool {
	if wt.Path == "" {
		return false
	}
	marker := "::" + wt.Path + "::workspace:"
	if i := strings.LastIndex(wt.ID, marker); i > 0 && isUUID(wt.ID[i+len(marker):]) {
		return true
	}
	return source != "" && (filepath.Clean(wt.Path) == filepath.Clean(source) || sameFile(wt.Path, source))
}

// isUUID: s is a UUID's text form, 8-4-4-4-12 hex digits.
func isUUID(s string) bool {
	if len(s) != 36 {
		return false
	}
	for i, c := range s {
		if i == 8 || i == 13 || i == 18 || i == 23 {
			if c != '-' {
				return false
			}
		} else if !strings.ContainsRune("0123456789abcdefABCDEF", c) {
			return false
		}
	}
	return true
}

// terminalIn is the local terminal Orca opened in worktree, waiting up to WorktreeTerminalWait for it; nil when
// none shows up (the worktree is there all the same).
func (h *Host) terminalIn(ctx context.Context, worktree string) *orcart.Terminal {
	deadline := time.Now().Add(WorktreeTerminalWait)
	for {
		if l, err := h.c.Terminals(ctx, false); err == nil {
			for _, t := range l.Terminals {
				if t.WorktreeID == worktree && t.IsLocal() && !t.Orphaned && t.TabID != "" {
					return &t
				}
			}
		}
		if time.Now().After(deadline) || ctx.Err() != nil {
			return nil
		}
		time.Sleep(200 * time.Millisecond)
	}
}

func sameFile(a, b string) bool {
	if a == "" || b == "" {
		return false
	}
	sa, err := os.Stat(a)
	if err != nil {
		return false
	}
	sb, err := os.Stat(b)
	return err == nil && os.SameFile(sa, sb)
}
