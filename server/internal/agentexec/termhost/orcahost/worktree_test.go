package orcahost

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/nwverse/persona/server/internal/orcart"
	"github.com/nwverse/persona/server/internal/taskworkspace/local/managedworkspace"
)

// Only Orca's own shape counts: "::workspace:" after the returned path but without a UUID after it is no
// directory-level workspace, and neither is a workspace marker after some other path.
func TestOrcaDirectoryWorkspaceIDShape(t *testing.T) {
	const id = "eec1dd91-0000-4000-8000-000000000001"
	for _, c := range []struct {
		id, path string
		want     bool
	}{
		{"repo1::/r/proj::workspace:" + id, "/r/proj", true},
		{"repo1::/r/a::workspace:b/proj", "/r/a::workspace:b/proj", false},
		{"repo1::/r/proj::workspace:not-a-uuid", "/r/proj", false},
		{"repo1::/r/other::workspace:" + id, "/r/proj", false},
		{"::/r/proj::workspace:" + id, "/r/proj", false},
	} {
		if got := orcaDirectoryWorkspace(&orcart.CreatedWorktree{ID: c.id, Path: c.path}, "/src"); got != c.want {
			t.Errorf("orcaDirectoryWorkspace(%q, %q) = %v, want %v", c.id, c.path, got, c.want)
		}
	}
}

// Git for Windows lists worktrees as C:/…; the checkout a branch is on is answered in the host's native form, the one
// the node's own paths have (#32967). Elsewhere that is the path as Git listed it.
func TestBranchCheckedOutAtAnswersNativePath(t *testing.T) {
	main := t.TempDir()
	at := filepath.Join(main, "retained")
	listing := "worktree " + filepath.ToSlash(main) + "\nHEAD 1111111\nbranch refs/heads/main\n\n" +
		"worktree " + filepath.ToSlash(at) + "\nHEAD 2222222\nbranch refs/heads/fix/reuse\n"
	git := func(context.Context, string, ...string) (string, error) { return listing, nil }
	for branch, want := range map[string]string{"fix/reuse": at, "main": main, "other": ""} {
		if got, err := managedworkspace.BranchCheckedOutAt(t.Context(), main, branch, git); err != nil || got != want {
			t.Errorf("managedworkspace.BranchCheckedOutAt(%q) = %q, %v; want %q", branch, got, err, want)
		}
	}
}
