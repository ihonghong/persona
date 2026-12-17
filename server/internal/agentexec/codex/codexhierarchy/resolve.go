package codexhierarchy

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// GitRunner runs a git command in dir and returns its stdout.
type GitRunner func(ctx context.Context, dir string, args ...string) (string, error)

// RealPath resolves a path to its canonical real path.
type RealPath func(p string) string

// RepositoryMarker reports whether cwd or an ancestor has a .git entry.
// Unreadable or non-directory paths return false rather than spawning a probe.
func RepositoryMarker(cwd string) bool {
	for {
		_, err := os.Stat(filepath.Join(cwd, ".git"))
		if err == nil {
			return true
		}
		if errors.Is(err, os.ErrPermission) {
			return false
		}
		if !os.IsNotExist(err) {
			if st, serr := os.Stat(cwd); serr != nil || !st.IsDir() {
				return false
			}
			return true
		}
		parent := filepath.Dir(cwd)
		if parent == cwd {
			return false
		}
		cwd = parent
	}
}

// ResolveRoot returns the real cwd and the repository root. It probes git's
// shared metadata first (so a worktree/submodule resolves correctly) and falls
// back to the .git directory's parent or the cwd.
func ResolveRoot(clean string, realPath RealPath, git GitRunner) (string, string) {
	cwd := realPath(clean)
	root := cwd
	if RepositoryMarker(cwd) {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		if common, err := git(ctx, cwd, "rev-parse", "--git-common-dir"); err == nil {
			common = strings.TrimSpace(common)
			if !filepath.IsAbs(common) {
				common = filepath.Join(cwd, common)
			}
			common = realPath(filepath.Clean(common))
			if filepath.Base(common) == ".git" {
				root = filepath.Dir(common)
			} else if top, err := git(ctx, cwd, "rev-parse", "--show-toplevel"); err == nil {
				root = realPath(strings.TrimSpace(top))
			}
		}
	}
	return cwd, root
}
