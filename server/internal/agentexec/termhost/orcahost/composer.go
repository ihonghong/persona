package orcahost

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"net/url"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/orcart"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/taskworkspace/local/managedworkspace"
)

func composerError(ctx context.Context, key string, args ...i18n.Args) error {
	return errors.New(i18n.T(i18n.From(ctx), "worktree-composer."+key, args...))
}

type Composer func(context.Context, string, string) (*Host, Worktree, []Worktree, func(), error)

// composer wire params, one struct per Orca method. The tags keep the historical JSON keys exactly.
type worktreePSParams struct {
	Limit           int `json:"limit"`
	AfterSnapshotID any `json:"afterSnapshotId"`
}

type repoShowParams struct {
	Repo       string `json:"repo"`
	RepoHostID string `json:"repoHostId"`
}

type repoParams struct {
	Repo string `json:"repo"`
}

type workItemParams struct {
	Repo   string `json:"repo"`
	Number int    `json:"number"`
	Type   string `json:"type,omitempty"`
}

type listWorkItemsParams struct {
	Repo  string `json:"repo"`
	Query string `json:"query"`
	Limit int    `json:"limit"`
}

type saveSparsePresetParams struct {
	Repo        string   `json:"repo"`
	Name        string   `json:"name"`
	Directories []string `json:"directories"`
}

type resolvePrBaseParams struct {
	Repo              string `json:"repo"`
	PRNumber          int    `json:"prNumber"`
	HeadRefName       string `json:"headRefName"`
	BaseRefName       string `json:"baseRefName"`
	IsCrossRepository bool   `json:"isCrossRepository"`
}

// sparseCheckoutParams is the sparseCheckout object of worktree.create.
type sparseCheckoutParams struct {
	Directories []string `json:"directories"`
	PresetID    string   `json:"presetId"`
}

// worktreeCreateParams is worktree.create's params: the optional keys are omitted exactly where the historical map
// never set them (nameWasGenerated is explicitly deleted once a review source is chosen).
type worktreeCreateParams struct {
	Repo                  string                `json:"repo"`
	RepoHostID            string                `json:"repoHostId"`
	Name                  string                `json:"name"`
	BaseBranch            string                `json:"baseBranch"`
	Activate              bool                  `json:"activate"`
	SetupDecision         string                `json:"setupDecision"`
	NameWasGenerated      bool                  `json:"nameWasGenerated,omitempty"`
	BranchNameOverride    string                `json:"branchNameOverride,omitempty"`
	BranchIntent          string                `json:"branchIntent,omitempty"`
	NoParent              bool                  `json:"noParent,omitempty"`
	ParentWorktree        string                `json:"parentWorktree,omitempty"`
	MatchFolderWorkspaces bool                  `json:"matchFolderWorkspaces,omitempty"`
	Comment               string                `json:"comment,omitempty"`
	SparseCheckout        *sparseCheckoutParams `json:"sparseCheckout,omitempty"`
	DisplayName           string                `json:"displayName,omitempty"`
	DisplayNameKind       string                `json:"displayNameKind,omitempty"`
	LinkedIssue           int                   `json:"linkedIssue,omitempty"`
	LinkedPR              int                   `json:"linkedPR,omitempty"`
	CompareBaseRef        string                `json:"compareBaseRef,omitempty"`
	PushTarget            json.RawMessage       `json:"pushTarget,omitempty"`
}

// workItemListReply is Sources' {"items":[...]} answer for a numbered work item.
type workItemListReply struct {
	Items []worktreeSource `json:"items"`
}

func (o *Host) ComposerWorkspace(ctx context.Context, id string) (Worktree, []Worktree, error) {
	trees, err := composerCatalog(ctx, o)
	if err != nil {
		return orcart.Worktree{}, nil, RuntimeError(err)
	}
	var selected *orcart.Worktree
	for _, w := range trees {
		if w.WorktreeID == id && localWorkspace(w) {
			if selected != nil {
				return orcart.Worktree{}, nil, composerError(ctx, "workspace_ambiguous")
			}
			copy := w
			selected = &copy
		}
	}
	if selected != nil {
		classified, e := classifyComposerWorkspace(ctx, o, *selected)
		return classified, trees, e
	}
	return orcart.Worktree{}, nil, composerError(ctx, "workspace_missing")
}

// Safety decisions require a full, non-delta catalog; never infer absence or children from a truncated list.
func composerCatalog(ctx context.Context, o *Host) ([]orcart.Worktree, error) {
	var res struct {
		Worktrees []orcart.Worktree `json:"worktrees"`
		Total     int               `json:"totalCount"`
		Truncated bool              `json:"truncated"`
		Unchanged bool              `json:"unchanged"`
	}
	if err := o.c.Call(ctx, orcart.ListTimeout, "worktree.ps", worktreePSParams{Limit: 100000, AfterSnapshotID: nil}, &res); err != nil {
		return nil, err
	}
	if res.Truncated || res.Unchanged || res.Total > len(res.Worktrees) {
		return nil, composerError(ctx, "catalog_incomplete")
	}
	return res.Worktrees, nil
}

// Folder-project children still use the historical "git" catalog kind. Read their registered project kind
// instead of guessing from a missing branch or from whether their directory happens to contain a repository.
func classifyComposerWorkspace(ctx context.Context, o *Host, w orcart.Worktree) (orcart.Worktree, error) {
	if FolderWorkspace(w) || w.Branch != "" {
		return w, nil
	}
	selector, err := orcaRepoSelector(ctx, w)
	if err != nil {
		return w, err
	}
	var info struct {
		Repo struct {
			Kind string `json:"kind"`
		} `json:"repo"`
	}
	if err = o.c.Call(ctx, orcart.CallTimeout, "repo.show", repoShowParams{Repo: selector, RepoHostID: "local"}, &info); err != nil {
		return w, RuntimeError(err)
	}
	if info.Repo.Kind == "folder" {
		w.WorkspaceKind = "folder"
	}
	return w, nil
}

func FolderWorkspace(w orcart.Worktree) bool {
	return w.WorkspaceKind == "folder" || w.WorkspaceKind == "folder-workspace"
}

func composerCapabilities(ctx context.Context, o *Host) ([]string, error) {
	st, err := o.c.Probe(ctx)
	if err != nil {
		return nil, RuntimeError(err)
	}
	// V2's request capability proves that explicit branch intent survives directory-name collisions.
	if !slices.Contains(st.Capabilities, "worktree.open-existing-branch.v2-request.v1") {
		return nil, composerError(ctx, "update_composer")
	}
	caps := []string{"create", "source.github", "sparse_presets"}
	if slices.Contains(st.Capabilities, "worktree.create.exact-name.v1") {
		caps = append(caps, "branch_override")
	}
	if slices.Contains(st.Capabilities, "worktree.set.folder-parent.v1") {
		caps = append(caps, "folder_parent")
	}
	return caps, nil
}

func orcaRepoSelector(ctx context.Context, w orcart.Worktree) (string, error) {
	id := w.RepoID
	if id == "" {
		id, _, _ = strings.Cut(w.WorktreeID, "::")
	}
	if id == "" {
		return "", composerError(ctx, "project_missing")
	}
	return "id:" + id, nil
}

func (resolve Composer) Prepare(ctx context.Context, kind, id string) (proto.WorktreePrepare, error) {
	o, w, _, _, err := resolve(ctx, kind, id)
	if err != nil {
		return proto.WorktreePrepare{}, err
	}
	if FolderWorkspace(w) {
		return proto.WorktreePrepare{}, composerError(ctx, "git_source_required")
	}
	caps, err := composerCapabilities(ctx, o)
	if err != nil {
		return proto.WorktreePrepare{}, err
	}
	repo, err := o.local.ComposerRepo(ctx, w.Path)
	if err != nil {
		return proto.WorktreePrepare{}, err
	}
	selector, err := orcaRepoSelector(ctx, w)
	if err != nil {
		return proto.WorktreePrepare{}, err
	}
	var info struct {
		Repo struct {
			DisplayName string `json:"displayName"`
			BaseRef     string `json:"worktreeBaseRef"`
		} `json:"repo"`
	}
	if err = o.c.Call(ctx, orcart.CallTimeout, "repo.show", repoShowParams{Repo: selector, RepoHostID: "local"}, &info); err != nil {
		return proto.WorktreePrepare{}, RuntimeError(err)
	}
	var presets struct {
		Presets []proto.WorktreePreset `json:"presets"`
	}
	if err = o.c.Call(ctx, orcart.CallTimeout, "repo.sparsePresets", repoParams{Repo: selector}, &presets); err != nil {
		return proto.WorktreePrepare{}, RuntimeError(err)
	}
	refs, err := o.local.Git(ctx, repo.Root, "for-each-ref", "--format=%(refname:short)", "refs/heads", "refs/remotes", "refs/tags")
	if err != nil {
		return proto.WorktreePrepare{}, err
	}
	choices := []string{}
	for _, ref := range strings.Split(strings.TrimSpace(refs), "\n") {
		if ref != "" && !strings.HasSuffix(ref, "/HEAD") {
			choices = append(choices, ref)
		}
	}
	if presets.Presets == nil {
		presets.Presets = []proto.WorktreePreset{}
	}
	base := info.Repo.BaseRef
	if base == "" {
		// Match Orca's repository default rather than implicitly stacking on the parent's current branch.
		if head, e := o.local.Git(ctx, repo.Root, "symbolic-ref", "--short", "refs/remotes/origin/HEAD"); e == nil {
			base = strings.TrimSpace(head)
		}
		if base == "" {
			for _, candidate := range []string{"origin/main", "origin/master", "main", "master", repo.Branch} {
				if slices.Contains(choices, candidate) {
					base = candidate
					break
				}
			}
		}
	}
	project := info.Repo.DisplayName
	if project == "" {
		project = repo.RepoName
	}
	return proto.WorktreePrepare{Root: repo.Root, RepoName: repo.RepoName, Branch: repo.Branch,
		ChooseParent: true, AutomaticName: true,
		Composer: &proto.WorktreeComposer{Capabilities: caps, Project: project, BaseRef: base, Refs: choices, Presets: presets.Presets}}, nil
}

type worktreeComposeRequest struct {
	Name      string `json:"name"`
	Branch    string `json:"branch_override"`
	Base      string `json:"base_ref"`
	Parent    string `json:"parent_workspace_id"`
	NoParent  bool   `json:"no_parent"`
	Note      string `json:"note"`
	Preset    string `json:"sparse_preset_id"`
	Source    string `json:"source_id"`
	SourceURL string `json:"source_url"`
}

func (resolve Composer) Create(ctx context.Context, kind, id string, raw json.RawMessage, maxBranch int) (proto.WorktreeCreateResult, error) {
	var res proto.WorktreeCreateResult
	var in worktreeComposeRequest
	if err := json.Unmarshal(raw, &in); err != nil {
		return res, err
	}
	var legacy struct {
		Branch string `json:"branch"`
		Path   string `json:"path"`
	}
	_ = json.Unmarshal(raw, &legacy)
	if legacy.Branch != "" || legacy.Path != "" {
		return res, composerError(ctx, "composer_conflict")
	}
	o, w, trees, refresh, err := resolve(ctx, kind, id)
	if err != nil {
		return res, err
	}
	if in.NoParent && in.Parent != "" {
		return res, composerError(ctx, "parent_conflict")
	}
	if !in.NoParent {
		if in.Parent == "" {
			in.Parent = id
		}
		if !slices.ContainsFunc(trees, func(p orcart.Worktree) bool {
			return p.WorktreeID == in.Parent && localWorkspace(p)
		}) {
			return res, composerError(ctx, "parent_missing")
		}
	}
	prepared, err := resolve.Prepare(ctx, kind, id)
	if err != nil {
		return res, err
	}
	if !in.NoParent {
		_, parent, _, _, e := resolve(ctx, kind, in.Parent)
		if e != nil {
			return res, e
		}
		if FolderWorkspace(parent) && !slices.Contains(prepared.Composer.Capabilities, "folder_parent") {
			return res, composerError(ctx, "folder_parent_unsupported")
		}
	}
	selector, _ := orcaRepoSelector(ctx, w)
	branch := strings.TrimSpace(in.Branch)
	if branch != "" {
		if !slices.Contains(prepared.Composer.Capabilities, "branch_override") {
			return res, composerError(ctx, "update_composer")
		}
		if err = o.local.CheckBranch(ctx, w.Path, branch); err != nil {
			return res, err
		}
		if at, e := managedworkspace.BranchCheckedOutAt(ctx, w.Path, branch, o.local.Git); e != nil {
			return res, e
		} else if at != "" {
			return res, composerError(ctx, "branch_taken", i18n.Args{"branch": branch, "path": at})
		}
	}
	base := strings.TrimSpace(in.Base)
	if base == "" {
		base = prepared.Composer.BaseRef
	}
	if base == "" || !slices.Contains(prepared.Composer.Refs, base) {
		return res, composerError(ctx, "base_missing")
	}
	// Reusing a free local branch means checking it out as-is. Orca's implicit reuse otherwise depends on its base
	// matching that branch's tip and may silently choose a suffixed branch when the two commits differ.
	reuseBranch := branch != "" && o.local.BranchExists(ctx, w.Path, branch)
	if reuseBranch {
		base = branch
	}
	name := strings.TrimSpace(in.Name)
	generated := name == ""
	if name == "" {
		var seed [1]byte
		if _, err = rand.Read(seed[:]); err != nil {
			return res, err
		}
		name = GeneratedNames[int(seed[0])%len(GeneratedNames)]
	}
	if len(name) > maxBranch || strings.ContainsAny(name, "/\\\r\n\x00") || name == "." || name == ".." {
		return res, composerError(ctx, "name_invalid")
	}
	p := worktreeCreateParams{Repo: selector, RepoHostID: "local", Name: name, BaseBranch: base, Activate: false, SetupDecision: "inherit"}
	if generated {
		p.NameWasGenerated = true
	}
	if branch != "" {
		p.BranchNameOverride = branch
		// Pin a selected branch independently of directory-name retries. Review sources carry their own branch intent.
		if !strings.HasPrefix(in.Source, "pr:") {
			p.BranchIntent = "create-exact"
			if reuseBranch {
				p.BranchIntent = "open-existing-v2"
			}
		}
	}
	if in.NoParent {
		p.NoParent = true
	} else {
		p.ParentWorktree = "id:" + in.Parent
		p.MatchFolderWorkspaces = true
	}
	if note := strings.TrimSpace(in.Note); note != "" {
		p.Comment = note
	}
	if in.Preset != "" {
		found := false
		for _, preset := range prepared.Composer.Presets {
			if string(preset.ID) == in.Preset {
				p.SparseCheckout = &sparseCheckoutParams{Directories: preset.Directories, PresetID: string(preset.ID)}
				found = true
				break
			}
		}
		if !found {
			return res, composerError(ctx, "preset_missing")
		}
	}
	if in.Source != "" {
		typ, number, ok := strings.Cut(in.Source, ":")
		num, e := strconv.Atoi(number)
		if !ok || e != nil || num < 1 || (typ != "pr" && typ != "issue") {
			return res, composerError(ctx, "source_invalid")
		}
		var item *worktreeSource
		if e = o.c.Call(ctx, 30*time.Second, "github.workItem", workItemParams{Repo: selector, Number: num, Type: typ}, &item); e != nil {
			return res, e
		}
		if item == nil || item.Number != num || item.Type != typ {
			return res, composerError(ctx, "source_missing")
		}
		if in.SourceURL == "" || item.URL != in.SourceURL {
			return res, composerError(ctx, "source_changed")
		}
		p.DisplayName, p.DisplayNameKind = item.Title, "user"
		p.NameWasGenerated = false // the historical map deleted nameWasGenerated here
		if strings.TrimSpace(in.Name) == "" {
			p.Name = typ + "-" + number
		}
		if typ == "pr" && reuseBranch {
			return res, composerError(ctx, "source_branch_conflict")
		}
		if typ == "issue" {
			p.LinkedIssue = num
		} else {
			p.LinkedPR = num
			var resolved struct {
				Base    string          `json:"baseBranch"`
				Compare string          `json:"compareBaseRef"`
				Branch  string          `json:"branchNameOverride"`
				Push    json.RawMessage `json:"pushTarget"`
				Error   string          `json:"error"`
			}
			if e = o.c.Call(ctx, orcart.WorktreeTimeout, "worktree.resolvePrBase", resolvePrBaseParams{Repo: selector, PRNumber: num, HeadRefName: item.Branch,
				BaseRefName: item.Base, IsCrossRepository: item.Cross}, &resolved); e != nil {
				return res, e
			}
			if resolved.Error != "" {
				return res, errors.New(resolved.Error)
			}
			if resolved.Base == "" {
				return res, composerError(ctx, "pr_unresolved")
			}
			p.BaseBranch = resolved.Base
			if resolved.Compare != "" {
				p.CompareBaseRef = resolved.Compare
			}
			if branch == "" && resolved.Branch != "" {
				p.BranchNameOverride = resolved.Branch
			}
			if len(resolved.Push) > 0 && string(resolved.Push) != "null" {
				p.PushTarget = resolved.Push
			}
		}
	}
	var result struct {
		Worktree orcart.CreatedWorktree `json:"worktree"`
	}
	if err = o.c.Call(ctx, orcart.WorktreeTimeout, "worktree.create", p, &result); err != nil {
		return res, RuntimeError(err)
	}
	if result.Worktree.ID == "" || result.Worktree.Path == "" {
		return res, composerError(ctx, "create_unconfirmed")
	}
	actualBranch := strings.TrimPrefix(result.Worktree.Branch, "refs/heads/")
	// A confirmed creation is always returned with the runtime's actual branch/path, including review suffixes.
	// Rejecting an acknowledged result would turn a harmless naming choice into a duplicate creation on retry.
	refresh()
	return proto.WorktreeCreateResult{WorkspaceID: proto.PaneWorkspaceID(result.Worktree.ID), Path: result.Worktree.Path,
		Branch: actualBranch, ParentWorkspaceID: proto.PaneWorkspaceID(in.Parent)}, nil
}

type worktreeSource struct {
	Type   string `json:"type"`
	Number int    `json:"number"`
	Title  string `json:"title"`
	URL    string `json:"url"`
	Branch string `json:"branchName,omitempty"`
	Base   string `json:"baseRefName,omitempty"`
	Cross  bool   `json:"isCrossRepository,omitempty"`
}

func (resolve Composer) Sources(ctx context.Context, kind, id string, raw json.RawMessage) (any, error) {
	var in struct {
		Query string `json:"query"`
	}
	if err := json.Unmarshal(raw, &in); err != nil {
		return nil, err
	}
	o, w, _, _, err := resolve(ctx, kind, id)
	if err != nil {
		return nil, err
	}
	if _, err = composerCapabilities(ctx, o); err != nil {
		return nil, err
	}
	if FolderWorkspace(w) {
		return nil, composerError(ctx, "git_source_required")
	}
	selector, err := orcaRepoSelector(ctx, w)
	if err != nil {
		return nil, err
	}
	query := strings.TrimSpace(in.Query)
	number, typ := strings.TrimPrefix(query, "#"), ""
	urlQuery := strings.ToLower(query)
	if strings.HasPrefix(urlQuery, "https://") || strings.HasPrefix(urlQuery, "http://") {
		u, e := url.Parse(query)
		if e != nil {
			return nil, composerError(ctx, "url_invalid")
		}
		parts := strings.Split(strings.Trim(u.Path, "/"), "/")
		if (u.Scheme != "https" && u.Scheme != "http") || len(parts) != 4 || (parts[2] != "pull" && parts[2] != "issues") {
			return nil, composerError(ctx, "url_invalid")
		}
		number = parts[3]
		if parts[2] == "pull" {
			typ = "pr"
		} else {
			typ = "issue"
		}
	}
	if num, e := strconv.Atoi(number); e == nil && num > 0 {
		p := workItemParams{Repo: selector, Number: num}
		if typ != "" {
			p.Type = typ
		}
		var item *worktreeSource
		if err = o.c.Call(ctx, 30*time.Second, "github.workItem", p, &item); err != nil {
			return nil, err
		}
		if item == nil {
			return nil, composerError(ctx, "source_not_found")
		}
		if typ != "" && !strings.EqualFold(strings.TrimRight(item.URL, "/"), strings.TrimRight(query, "/")) {
			return nil, composerError(ctx, "url_project")
		}
		return workItemListReply{Items: []worktreeSource{*item}}, nil
	}
	var result json.RawMessage
	err = o.c.Call(ctx, 30*time.Second, "github.listWorkItems", listWorkItemsParams{Repo: selector, Query: query, Limit: 30}, &result)
	if err == nil {
		// The list answer is Orca's opaque envelope; keep its values as raw JSON and only inspect the errors object.
		var response map[string]json.RawMessage
		if json.Unmarshal(result, &response) == nil {
			var sourceErrors map[string]json.RawMessage
			if raw, ok := response["errors"]; ok && json.Unmarshal(raw, &sourceErrors) == nil && len(sourceErrors) > 0 {
				warning, _ := json.Marshal(i18n.T(i18n.From(ctx), "worktree-composer.github_unavailable"))
				response["warning"] = warning
				return response, nil
			}
		}
	}
	return result, err
}

func (resolve Composer) SavePreset(ctx context.Context, kind, id string, raw json.RawMessage) (any, error) {
	var in struct{ Name, Directories string }
	if err := json.Unmarshal(raw, &in); err != nil {
		return nil, err
	}
	o, w, _, _, err := resolve(ctx, kind, id)
	if err != nil {
		return nil, err
	}
	if _, err = composerCapabilities(ctx, o); err != nil {
		return nil, err
	}
	if FolderWorkspace(w) {
		return nil, composerError(ctx, "git_source_required")
	}
	selector, err := orcaRepoSelector(ctx, w)
	if err != nil {
		return nil, err
	}
	dirs := []string{}
	for _, dir := range strings.Split(in.Directories, "\n") {
		dir = strings.TrimSpace(dir)
		if dir == "" {
			continue
		}
		clean := filepath.ToSlash(filepath.Clean(dir))
		if strings.ContainsAny(dir, "\x00\r") || filepath.IsAbs(dir) || strings.Contains(dir, "\\") || clean == ".." || strings.HasPrefix(clean, "../") || clean == ".git" || strings.HasPrefix(clean, ".git/") {
			return nil, composerError(ctx, "preset_path")
		}
		dirs = append(dirs, clean)
	}
	if strings.TrimSpace(in.Name) == "" || len(dirs) == 0 {
		return nil, composerError(ctx, "preset_empty")
	}
	var result json.RawMessage
	err = o.c.Call(ctx, orcart.CallTimeout, "repo.saveSparsePreset", saveSparsePresetParams{Repo: selector, Name: strings.TrimSpace(in.Name), Directories: dirs}, &result)
	return result, err
}
