package local

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestWorktreeNodeCacheToggleOffIsNoOp(t *testing.T) {
	repo := initTestGitRepoWithNodeWeb(t)
	wt := filepath.Join(t.TempDir(), "wt-off")
	runGitTest(t, repo, "worktree", "add", "-b", "feat/node-off", wt)

	n := testService(&Service{}) // buildCache defaults to false
	n.CopyLocalFiles(t.Context(), repo, wt)
	if _, err := os.Stat(filepath.Join(wt, "web", "node_modules")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected no web/node_modules when toggle is off, got err=%v", err)
	}
}

func TestWorktreeNodeCacheCowStripsMutableAndPrecedence(t *testing.T) {
	_ = fakeClone(t)
	repo := initTestGitRepoWithNodeWeb(t)

	n := testService(&Service{})
	n.state.buildCache.Store(true)

	wt1 := filepath.Join(t.TempDir(), "wt-node-cow")
	runGitTest(t, repo, "worktree", "add", "-b", "feat/node-cow", wt1)
	n.CopyLocalFiles(t.Context(), repo, wt1)

	if _, err := os.Stat(filepath.Join(wt1, "web", "node_modules", targetCacheMarker)); err != nil {
		t.Fatalf("expected marker in seeded CoW node_modules: %v", err)
	}
	if _, err := os.Stat(filepath.Join(wt1, "web", "node_modules", "vitest", "index.js")); err != nil {
		t.Fatalf("expected package file in seeded node_modules: %v", err)
	}
	if _, err := os.Stat(filepath.Join(wt1, "web", "node_modules", ".vite")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected mutable .vite stripped in seeded node_modules, got err=%v", err)
	}

	// Verify explicit .worktreeclone keeps precedence over warm node cache.
	if err := os.WriteFile(filepath.Join(repo, ".worktreeclone"), []byte("web/node_modules\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, "web", "node_modules", "from-worktreeclone"), []byte("yes\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	wt2 := filepath.Join(t.TempDir(), "wt-node-clone-wins")
	runGitTest(t, repo, "worktree", "add", "-b", "feat/node-clone-wins", wt2)
	n.CopyLocalFiles(t.Context(), repo, wt2)
	if _, err := os.Stat(filepath.Join(wt2, "web", "node_modules", "from-worktreeclone")); err != nil {
		t.Fatalf("expected .worktreeclone web/node_modules to win: %v", err)
	}
	if _, err := os.Stat(filepath.Join(wt2, "web", "node_modules", targetCacheMarker)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected warm node cache not to overwrite .worktreeclone, got err=%v", err)
	}
}

func TestWorktreeNodeCacheExt4HardlinkRoSymlinkSafetyAndRollback(t *testing.T) {
	origClone := cloneEntry
	cloneEntry = func(context.Context, string, string, string) error { return errCloneUnsupported }
	defer func() { cloneEntry = origClone }()

	base := t.TempDir()
	repo := initTestGitRepoWithNodeWebIn(t, base)
	srcPkgFile := filepath.Join(repo, "web", "node_modules", "vitest", "index.js")

	n := testService(&Service{home: base})
	n.state.buildCache.Store(true)
	checkoutsDir := n.CheckoutsDir(nil, "repo")
	if err := os.MkdirAll(checkoutsDir, 0o755); err != nil {
		t.Fatal(err)
	}

	// Cold miss from live repo: copies into a private frozen cache (keeping main writable) and hardlinks wt1 from cache.
	wt1 := filepath.Join(checkoutsDir, "wt-node-1")
	runGitTest(t, repo, "worktree", "add", "-b", "feat/node-1", wt1)
	n.CopyLocalFiles(t.Context(), repo, wt1)

	commonDir, _, err := ResolveWorktreeGitInfo(t.Context(), repo)
	if err != nil {
		t.Fatal(err)
	}
	cacheRoot := filepath.Join(commonDir, TargetCacheDirName)
	cacheKey := nodeModulesCacheKey(repo, "web")
	cacheFile := filepath.Join(cacheRoot, cacheKey, "node_modules", "vitest", "index.js")
	wt1File := filepath.Join(wt1, "web", "node_modules", "vitest", "index.js")

	srcInfo, err := os.Stat(srcPkgFile)
	if err != nil {
		t.Fatal(err)
	}
	ci, err := os.Stat(cacheFile)
	if err != nil {
		t.Fatal(err)
	}
	wi, err := os.Stat(wt1File)
	if err != nil {
		t.Fatal(err)
	}
	if os.SameFile(srcInfo, ci) || os.SameFile(srcInfo, wi) {
		t.Fatal("expected live repo node_modules file NOT to share inode with cache (live permissions stay intact)")
	}
	if srcInfo.Mode()&0o200 == 0 {
		t.Fatalf("expected live repo node_modules file to remain writable, got %o", srcInfo.Mode())
	}
	if !os.SameFile(ci, wi) {
		t.Fatal("expected wt1 node_modules file to hardlink shared cache inode")
	}
	srcLock, err := os.Stat(filepath.Join(repo, "web", "node_modules", ".package-lock.json"))
	if err != nil || srcLock.Mode()&0o200 == 0 || os.SameFile(srcLock, ci) {
		t.Fatalf("expected live repo .package-lock.json to stay writable, got %v err=%v", srcLock, err)
	}
	srcVite, err := os.Stat(filepath.Join(repo, "web", "node_modules", ".vite", "deps.json"))
	if err != nil || srcVite.Mode()&0o200 == 0 {
		t.Fatalf("expected live repo .vite cache untouched and writable, got %v err=%v", srcVite, err)
	}
	if freezeSharedCacheFiles {
		if wi.Mode()&0o222 != 0 {
			t.Fatalf("expected read-only mode on hardlinked node_modules file, got %o", wi.Mode())
		}
	} else if wi.Mode()&0o200 == 0 {
		t.Fatalf("expected writable-unlinkable mode on Windows NTFS hardlinked file, got %o", wi.Mode())
	}
	binInfo, err := os.Stat(filepath.Join(wt1, "web", "node_modules", "vitest", "vitest.mjs"))
	if err != nil {
		t.Fatalf("expected bin script present: %v", err)
	}
	if freezeSharedCacheFiles && (binInfo.Mode()&0o222 != 0 || binInfo.Mode()&0o100 == 0) {
		t.Fatalf("expected bin script read-only + executable, got %v", binInfo)
	}
	lockInfo, err := os.Stat(filepath.Join(wt1, "web", "node_modules", ".package-lock.json"))
	if err != nil || lockInfo.Mode()&0o200 == 0 {
		t.Fatalf("expected .package-lock.json copied writable, got %v err=%v", lockInfo, err)
	}
	dirInfo, err := os.Stat(filepath.Join(wt1, "web", "node_modules", "vitest"))
	if err != nil || dirInfo.Mode().Perm()&0o200 == 0 {
		t.Fatalf("expected node_modules dirs writable 0755, got %v err=%v", dirInfo, err)
	}
	// Safe relative symlink inside .bin is preserved when the source repo supports symlinks; escaping symlink is dropped.
	if srcLinkInfo, lerr := os.Lstat(filepath.Join(repo, "web", "node_modules", ".bin", "vitest")); lerr == nil && srcLinkInfo.Mode()&os.ModeSymlink != 0 {
		safeTarget, err := os.Readlink(filepath.Join(wt1, "web", "node_modules", ".bin", "vitest"))
		if err != nil || safeTarget != "../vitest/vitest.mjs" {
			t.Fatalf("expected safe relative .bin symlink preserved, got %q err=%v", safeTarget, err)
		}
	}
	if _, err := os.Lstat(filepath.Join(wt1, "web", "node_modules", ".bin", "escape")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected escaping symlink stripped from node_modules, got err=%v", err)
	}
	if _, err := os.Stat(filepath.Join(wt1, "web", "node_modules", ".vite")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected mutable .vite omitted on ext4 seed, got err=%v", err)
	}

	// Second worktree hits warm cache directly and shares exact same inode.
	wt2 := filepath.Join(checkoutsDir, "wt-node-2")
	runGitTest(t, repo, "worktree", "add", "-b", "feat/node-2", wt2)
	n.CopyLocalFiles(t.Context(), repo, wt2)
	wi2, err := os.Stat(filepath.Join(wt2, "web", "node_modules", "vitest", "index.js"))
	if err != nil || !os.SameFile(ci, wi2) {
		t.Fatalf("expected wt2 to hardlink shared cache inode, err=%v", err)
	}

	// Verify node-* eviction bounds to maxWarmTargetCaches (1) independently from cargo-*.
	for i, name := range []string{"node-old1", "node-old2"} {
		d := filepath.Join(cacheRoot, name, "node_modules")
		_ = os.MkdirAll(d, 0o755)
		ts := time.Now().UTC().Add(time.Duration(i-10) * time.Minute)
		metaPath := filepath.Join(cacheRoot, name, targetCacheMetaFile)
		_ = writeTargetCacheMeta(metaPath, targetCacheMeta{Mode: targetCacheModeExt4, UpdatedAt: ts})
		_ = os.Chtimes(metaPath, ts, ts)
	}
	pruneWarmCachesByPrefix(cacheRoot, nodeCachePrefix, maxWarmTargetCaches)
	ents, _ := os.ReadDir(cacheRoot)
	nodeCount := 0
	for _, e := range ents {
		if e.IsDir() && strings.HasPrefix(e.Name(), nodeCachePrefix) {
			nodeCount++
		}
	}
	if nodeCount != maxWarmTargetCaches {
		t.Fatalf("expected %d node-* cache entries after prune, got %d", maxWarmTargetCaches, nodeCount)
	}

	// Lock a subdir inside seeded wt2/web/node_modules, toggle Lab off, and verify worktreeRemove cleans cleanly.
	lockedDir := filepath.Join(wt2, "web", "node_modules", "vitest", "locked")
	_ = os.MkdirAll(lockedDir, 0o755)
	_ = os.WriteFile(filepath.Join(lockedDir, "RO.js"), []byte("x"), 0o444)
	_ = os.Chmod(lockedDir, 0o555)
	n.state.buildCache.Store(false)
	if _, err := removeTestTree(t, n, wt2, false, false); err != nil {
		t.Fatalf("expected lossless rollback removal on seeded node_modules worktree: %v", err)
	}
	afterSrc, err := os.Stat(srcPkgFile)
	if err != nil || afterSrc.Mode()&0o200 == 0 {
		t.Fatalf("expected main node_modules file writable after rollback, got %v err=%v", afterSrc, err)
	}
	afterCache, err := os.Stat(cacheFile)
	if err != nil {
		t.Fatalf("expected shared cache file to remain after rollback: %v", err)
	}
	if freezeSharedCacheFiles && afterCache.Mode()&0o222 != 0 {
		t.Fatalf("expected shared cache inode to remain read-only after rollback, got %o", afterCache.Mode())
	}
}

func initTestGitRepoWithNodeWeb(t *testing.T) string {
	t.Helper()
	return initTestGitRepoWithNodeWebIn(t, t.TempDir())
}

func initTestGitRepoWithNodeWebIn(t *testing.T, base string) string {
	t.Helper()
	repo := filepath.Join(base, "repo")
	nm := filepath.Join(repo, "web", "node_modules")
	for _, d := range []string{
		filepath.Join(nm, "vitest"),
		filepath.Join(nm, ".bin"),
		filepath.Join(nm, ".vite"),
	} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	_ = os.WriteFile(filepath.Join(repo, ".gitignore"), []byte("web/node_modules/\n"), 0o644)
	_ = os.WriteFile(filepath.Join(repo, "web", "package.json"), []byte(`{"name":"persona-web","version":"0.1.0"}`), 0o644)
	_ = os.WriteFile(filepath.Join(repo, "web", "package-lock.json"), []byte(`{"name":"persona-web","lockfileVersion":3}`), 0o644)
	_ = os.WriteFile(filepath.Join(nm, ".package-lock.json"), []byte(`{"lockfileVersion":3}`), 0o644)
	_ = os.WriteFile(filepath.Join(nm, "vitest", "index.js"), []byte("export const v = 1;\n"), 0o644)
	_ = os.WriteFile(filepath.Join(nm, "vitest", "vitest.mjs"), []byte("#!/usr/bin/env node\n"), 0o755)
	_ = os.WriteFile(filepath.Join(nm, ".vite", "deps.json"), []byte("{}"), 0o644)
	_ = os.Symlink("../vitest/vitest.mjs", filepath.Join(nm, ".bin", "vitest"))
	_ = os.Symlink("../../../outside-secret", filepath.Join(nm, ".bin", "escape"))
	runGitTest(t, repo, "init", "-b", "main")
	runGitTest(t, repo, "config", "user.email", "test@example.com")
	runGitTest(t, repo, "config", "user.name", "Test")
	runGitTest(t, repo, "add", ".")
	runGitTest(t, repo, "commit", "-m", "initial web repo")
	return repo
}
