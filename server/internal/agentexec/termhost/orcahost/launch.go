package orcahost

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"unicode"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/localpath"
	"github.com/nwverse/persona/server/internal/orcart"
	"github.com/nwverse/persona/server/internal/proto"
)

type orcaLaunch struct {
	terminal orcart.Terminal
	cwd      string
	// adopted: a terminal the node did not open but was told to start in (AdoptPane); Run types into it only after
	// Orca reads it with just its shell in front.
	adopted bool
}

// Orca owns the project's worktrees: opening a space means opening a new terminal in the registered directory,
// without making another git worktree or changing an existing terminal.
func (h *Host) CreateSpace(ctx context.Context, cwd, label string) (*host.Created, error) {
	return h.createTerminal(ctx, "", cwd, label, orcaOpen{})
}

func (h *Host) CreateSlot(ctx context.Context, space, cwd, label string) (*host.Created, error) {
	return h.createTerminal(ctx, space, cwd, label, orcaOpen{})
}

// CreateSpaceEnv is CreateSpace whose shell starts with env added (host.EnvLauncher: terminal.create's env; an Orca
// that refuses the field opens the terminal without it, orcart.WithEnv).
func (h *Host) CreateSpaceEnv(ctx context.Context, cwd, label string, env []string) (*host.Created, error) {
	return h.createTerminal(ctx, "", cwd, label, orcaOpen{env: env})
}

// CreateSlotEnv is CreateSlot whose shell starts with env added (host.EnvLauncher), as CreateSpaceEnv.
func (h *Host) CreateSlotEnv(ctx context.Context, space, cwd, label string, env []string) (*host.Created, error) {
	return h.createTerminal(ctx, space, cwd, label, orcaOpen{env: env})
}

// OpenShell opens a terminal for the user's own shell (New Terminal, Open Terminal Here: shellOpener) in space, or in
// the worktree that holds cwd when space is "", with the shell in cwd. terminal.create does not take the directory
// for a create like this one (its cwd is not honoured, Orca 1.4.277), so a folder deeper than the worktree's, or
// outside every worktree, is reached with terminal.create's command (`cd <folder>`, which Orca types into that new
// shell once it is ready): it is part of the request that makes the terminal, so it never reaches any other shell.
// The terminal gets no launch grant: Run never types into the user's shell.
func (h *Host) OpenShell(ctx context.Context, space, cwd, label string) (*host.Created, error) {
	return h.createTerminal(ctx, space, cwd, label, orcaOpen{shell: true})
}

// orcaOpen is how createTerminal opens a terminal: a start's with env added to its shell's environment and a launch
// grant for its one start line (Run); the user's own shell (OpenShell) put in its folder, with no grant.
type orcaOpen struct {
	env   []string
	shell bool
}

func (h *Host) createTerminal(ctx context.Context, space, cwd, label string, how orcaOpen) (*host.Created, error) {
	// Run types `cd -- <cwd>` into the shell's line editor, which acts on a control character even inside the quotes
	// (a tab completes and closes the quoted word, a line break runs the line), and OpenShell has Orca type
	// `cd <cwd>`: such a directory gets no terminal.
	if strings.ContainsFunc(cwd, unicode.IsControl) {
		return nil, host.Mark(h.local.Refusal(proto.CodeDirectoryUntypable, i18n.T(i18n.Default, "rpc-errors.directory_untypable"), nil), host.ErrNotDelivered)
	}
	trees, _, _, err := h.c.Worktrees(ctx, "")
	if err != nil && Unreachable(err) {
		return nil, host.Mark(h.local.Missing(err), host.ErrNotDelivered) // Orca's words for a start (orcaengine.go)
	}
	if err != nil {
		return nil, RuntimeError(err)
	}

	wt, err := h.resolveWorktree(ctx, trees, space, cwd)
	if err != nil {
		return nil, err
	}

	shell, typed := h.launchShell(ctx)
	if h.onWindows() && (shell == "" || typed != "pwsh") {
		return nil, host.Mark(fmt.Errorf("Orca must support selecting PowerShell 7 (pwsh.exe) for Windows terminals"), host.ErrNotDelivered)
	}
	var opts []orcart.CreateOption
	if env := orcaEnv(how.env); env != nil {
		opts = append(opts, orcart.WithEnv(env))
	}
	if line := h.cdLine(cwd, wt.Path); how.shell && line != "" {
		opts = append(opts, orcart.WithCommand(line))
	}
	t, err := h.c.CreateTerminal(ctx, "id:"+wt.WorktreeID, label, h.local.NewID(), shell, opts...)
	if err != nil {
		return nil, RuntimeError(err)
	}

	h.mu.Lock()
	if !how.shell {
		if h.launches == nil {
			h.launches = map[string]orcaLaunch{}
		}
		h.launches[t.PaneKey()] = orcaLaunch{terminal: *t, cwd: cwd}
	}
	h.track(*t)
	h.mu.Unlock()

	return &host.Created{
		SpaceID: t.WorktreeID,
		SlotID:  t.TabID,
		Pane:    host.PaneRef{Kind: host.Orca, ID: t.PaneKey()},
		Shell:   typed,
	}, nil
}

// orcaEnv is env ("KEY=VALUE") as terminal.create's env object; nil for none.
func orcaEnv(env []string) map[string]string {
	var out map[string]string
	for _, kv := range env {
		if k, v, ok := strings.Cut(kv, "="); ok && k != "" {
			if out == nil {
				out = map[string]string{}
			}
			out[k] = v
		}
	}
	return out
}

// cdLine is the line that puts a new shell of the worktree at root in cwd: "" when cwd is the worktree's own
// directory (where Orca starts the shell) or not an absolute path. An absolute path needs no `--`, so the line is one
// every shell Orca may run reads (the sh family, fish, PowerShell).
func (h *Host) cdLine(cwd, root string) string {
	if !filepath.IsAbs(cwd) || LaunchPath(cwd) == LaunchPath(root) {
		return ""
	}
	return "cd " + h.local.Quote(cwd)
}

func (h *Host) onWindows() bool {
	if h.goos != "" {
		return h.goos == "windows"
	}
	return runtime.GOOS == "windows"
}

// launchShell explicitly selects verified PowerShell 7 on Windows, returning
// Orca's short shell name (orcart.PowerShell7) rather than the verified executable path.
// Runtimes without shell selection are refused before terminal creation.
func (h *Host) launchShell(ctx context.Context) (shell, typed string) {
	if !h.onWindows() {
		return "", ""
	}
	st, err := h.c.Probe(ctx)
	if err != nil || !slices.Contains(st.Capabilities, orcart.CapShellSelection) {
		return "", ""
	}
	ps, err := h.local.WindowsShell()
	if err != nil {
		return "", ""
	}
	return orcaWindowsShell(ps)
}

// orcaWindowsShell maps a verified PowerShell 7 executable path or name from
// Local.WindowsShell to Orca's terminal.create short shell name ("pwsh.exe").
func orcaWindowsShell(ps string) (shell, typed string) {
	ps = strings.TrimSpace(ps)
	if i := strings.LastIndexAny(ps, `/\`); i >= 0 {
		ps = ps[i+1:]
	}
	switch strings.ToLower(ps) {
	case "pwsh", "pwsh.exe":
		return orcart.PowerShell7, "pwsh"
	default:
		return "", ""
	}
}

// resolveWorktree locates the best-matching local Orca worktree for cwd.
// A non-empty space is an explicit target and must contain cwd outside a task workspace. Without one, if cwd is inside a worktree (including subdirectories),
// it chooses the deepest enclosing worktree.
// If not found in any existing worktree, it checks whether cwd can be safely registered via repo.add (if git repo).
func (h *Host) resolveWorktree(ctx context.Context, trees []orcart.Worktree, spaceHint, cwd string) (*orcart.Worktree, error) {
	path := LaunchPath(cwd)

	// 1. An explicit selection never silently falls back to a different workspace.
	if spaceHint != "" {
		for i := range trees {
			w := &trees[i]
			if w.HostID != "" && w.HostID != "local" {
				continue
			}
			if w.WorktreeID == spaceHint {
				wPath := LaunchPath(w.Path)
				// A task uses the worktree as its tab container. Run enters the worker's own checkout.
				taskSpace := h.local.TaskWorkspace(ctx)
				if IsInsideOrEqual(path, wPath) || taskSpace == spaceHint {
					return w, nil
				}
			}
		}
		// English, as it always was for a hub that does not word the code (apierr does, #17057)
		return nil, host.Mark(h.local.Refusal("orca_workspace_unavailable", i18n.T(i18n.En, "rpc-errors.orca_workspace_unavailable"), nil), host.ErrNotDelivered)
	}

	// 2. Search all local worktrees for the deepest enclosing worktree.
	var best *orcart.Worktree
	for i := range trees {
		w := &trees[i]
		if w.HostID != "" && w.HostID != "local" {
			continue
		}
		wPath := LaunchPath(w.Path)
		if IsInsideOrEqual(path, wPath) {
			if best == nil || len(wPath) > len(LaunchPath(best.Path)) {
				best = w
			}
		}
	}
	if best != nil {
		return best, nil
	}

	// 3. Not in any registered worktree: try safe auto-registration if it is a Git repo
	// and not a forbidden directory (~, /, /tmp).
	if !h.local.BackendLaunch(ctx) && h.canAutoRegister(path) {
		if gitRoot, err := FindGitRoot(path); err == nil && gitRoot != "" {
			if addErr := h.c.RepoAdd(ctx, gitRoot, "git"); addErr == nil {
				// Re-fetch worktrees after repo.add.
				newTrees, _, _, listErr := h.c.Worktrees(ctx, "")
				if listErr == nil {
					for i := range newTrees {
						w := &newTrees[i]
						if w.HostID != "" && w.HostID != "local" {
							continue
						}
						wPath := LaunchPath(w.Path)
						if IsInsideOrEqual(path, wPath) {
							if best == nil || len(wPath) > len(LaunchPath(best.Path)) {
								best = w
							}
						}
					}
					if best != nil {
						return best, nil
					}
				}
			}
		}
	}

	// 4. Fallback: if cwd is not in any worktree (e.g. user home ~ or an external directory), the terminal goes into a
	// local worktree as its container and Run cds into cwd: the one Orca's window shows, else the first. Orca's UI
	// does not adopt a terminal made in a worktree it is not showing: it becomes an orphaned background terminal under
	// a new pane key (#5547).
	var first *orcart.Worktree
	for i := range trees {
		w := &trees[i]
		if w.HostID != "" && w.HostID != "local" {
			continue
		}
		if w.Active {
			return w, nil
		}
		if first == nil {
			first = w
		}
	}
	if first != nil {
		return first, nil
	}

	return nil, host.Mark(
		h.local.Refusal("orca_not_registered", i18n.T(i18n.From(ctx), "rpc-errors.orca_not_registered"), nil),
		host.ErrNotDelivered,
	)
}

func (h *Host) canAutoRegister(path string) bool { return CanAutoRegister(path, h.local.RealPath) }

// CanAutoRegister: a start in path may add the Git repository holding it to Orca (repo.add): not the root, the
// home folder or a temporary folder.
func CanAutoRegister(path string, realPath func(string) string) bool {
	home, _ := os.UserHomeDir()
	return orcaRegisterable(realPath, path, home, os.TempDir(), "/tmp", "/private/tmp")
}

// orcaRegisterable: path is not the root, not home and in none of temps. Each is compared as spelled and with links
// resolved, on whole path elements: callers pass resolved paths, and on macOS $TMPDIR (/var/folders/…) is a link's
// spelling of /private/var/folders/… (#18539).
func orcaRegisterable(realPath func(string) string, path, home string, temps ...string) bool {
	spellings := func(p string) []string {
		clean := filepath.Clean(p)
		return []string{clean, realPath(clean)}
	}
	for _, p := range spellings(path) {
		if p == "/" || (home != "" && slices.Contains(spellings(home), p)) {
			return false
		}
		for _, temp := range temps {
			for _, t := range spellings(temp) {
				if rel, err := filepath.Rel(t, p); err == nil && rel != ".." && !filepath.IsAbs(rel) &&
					!strings.HasPrefix(rel, ".."+string(filepath.Separator)) { // in t, or t itself ("..cache" is in t)
					return false
				}
			}
		}
	}
	return true
}

func FindGitRoot(path string) (string, error) {
	curr := path
	for {
		gitDir := filepath.Join(curr, ".git")
		if _, err := os.Stat(gitDir); err == nil {
			return curr, nil
		}
		parent := filepath.Dir(curr)
		if parent == curr {
			break
		}
		curr = parent
	}
	return "", os.ErrNotExist
}

// IsInsideOrEqual returns true if sub is equal to base or is a descendant of base.
func IsInsideOrEqual(sub, base string) bool { return localpath.IsInsideOrEqual(sub, base) }

func LaunchPath(path string) string {
	if real, err := filepath.EvalSymlinks(path); err == nil {
		path = real
	}
	if abs, err := filepath.Abs(path); err == nil {
		return abs
	}
	return filepath.Clean(path)
}

// Run may write shell commands only to a pane created by this host instance, once, or to one the node adopted for a
// start (AdoptPane), once. Consuming the grant before the send prevents a timeout or duplicate call from launching
// twice. Unlike normal sends it never refreshes a stale handle: replacing that shell revokes the grant rather than
// redirecting the command to a different process. An adopted terminal is read again right before the send: only its
// shell may be in front (Orca keeps an exited agent's identity on the terminal, so that is not asked there).
func (h *Host) Run(ctx context.Context, pane host.PaneRef, command string) error {
	h.mu.Lock()
	launch, ok := h.launches[pane.ID]
	delete(h.launches, pane.ID)
	h.mu.Unlock()
	if !ok || pane.Kind != host.Orca {
		return host.Mark(fmt.Errorf("orca: shell launch is only allowed once in a newly created terminal"), host.ErrNotDelivered)
	}
	terms, err := h.c.Terminals(ctx, false)
	if err != nil {
		return orcaInputErr(err)
	}
	// By its handle, not its pane key: Orca re-keys a terminal its UI did not adopt, orphaned, with the same handle
	// and process (#5547), and a background terminal still runs what it is sent. Orphaned is accepted only so: the
	// terminal this host made, re-keyed. A handle that changed is not ours (#972).
	for _, t := range terms.Terminals {
		if t.Handle != launch.terminal.Handle {
			continue
		}
		if t.IncarnationID != launch.terminal.IncarnationID || !t.IsLocal() || !t.Writable ||
			t.AgentIdentity != "" && !launch.adopted || t.Orphaned && t.PaneKey() == launch.terminal.PaneKey() {
			break
		}
		if launch.adopted {
			if err := h.shellInFront(ctx, launch.terminal); err != nil {
				return err
			}
		}
		line := "cd -- " + h.local.Quote(launch.cwd) + " && " + command
		if h.onWindows() {
			line = h.local.DirectoryCommand(launch.cwd, command)
		}
		return orcaInputErr(h.c.Send(ctx, launch.terminal.Target(), line+"\r"))
	}
	return host.Mark(fmt.Errorf("orca: the newly created shell was replaced or is no longer writable"), host.ErrNotDelivered)
}

// AdoptPane grants one Run into a terminal the node did not open, picked for a start (Run Agent Here, a Resume in the
// shell its Agent left): the pane's terminal as Orca lists it now, its process fenced (incarnation). The start's
// command then goes in with a `cd` to cwd, as in a terminal the node opened, and only if Orca still reads the same
// process with just its shell in front. A terminal on another machine, not writable, or one Orca's UI orphaned that is
// not one this host made gets no grant.
func (h *Host) AdoptPane(ctx context.Context, pane host.PaneRef, cwd string) error {
	if pane.Kind != host.Orca {
		return host.Mark(fmt.Errorf("orca: %s is not an Orca terminal", pane), host.ErrNotDelivered)
	}
	if strings.ContainsFunc(cwd, unicode.IsControl) {
		return host.Mark(h.local.Refusal(proto.CodeDirectoryUntypable, i18n.T(i18n.Default, "rpc-errors.directory_untypable"), nil), host.ErrNotDelivered)
	}
	t, err := h.Terminal(ctx, pane.ID, true)
	if err != nil {
		return orcaInputErr(err)
	}
	if !t.IsLocal() || !t.Writable || t.IncarnationID == "" || t.Orphaned && !h.rekeyedKey(pane.ID) {
		return host.Mark(fmt.Errorf("orca: the terminal in %s cannot take a start", pane.ID), host.ErrNotDelivered)
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.launches == nil {
		h.launches = map[string]orcaLaunch{}
	}
	h.launches[pane.ID] = orcaLaunch{terminal: t, cwd: cwd, adopted: true}
	return nil
}

// Launchable: Run would still take a command in pane, a terminal this host made whose one launch is unused.
func (h *Host) Launchable(pane host.PaneRef) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	l, ok := h.launches[pane.ID]
	return ok && !l.adopted
}

func (h *Host) NameAgent(ctx context.Context, pane host.PaneRef, name string) error {
	t, err := h.Terminal(ctx, pane.ID, true)
	if err != nil {
		return RuntimeError(err)
	}
	defer h.renamedTab() // the next listing reads the tab's new name (namedTabs)
	return RuntimeError(h.onTerminal(ctx, t, true, func(target orcart.Target) error {
		return h.c.RenameTerminal(ctx, target, name)
	}))
}
