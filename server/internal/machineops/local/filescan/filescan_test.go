package filescan_test

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/nwverse/persona/server/internal/machineops/local/filescan"
)

func writeFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestWalkListsFilesBreadthFirstAndSkipsDirs(t *testing.T) {
	root := t.TempDir()
	writeFile(t, filepath.Join(root, "a.txt"), "a")
	writeFile(t, filepath.Join(root, "sub", "b.txt"), "b")
	writeFile(t, filepath.Join(root, "node_modules", "pkg", "index.js"), "x")
	writeFile(t, filepath.Join(root, ".git", "HEAD"), "ref")

	s := filescan.NewScanner("", nil)
	res := s.WalkFiles(context.Background(), root, filescan.MaxFiles)
	if res.Source() != "walk" || res.Truncated() {
		t.Fatalf("unexpected result %+v", res)
	}
	if slices.Contains(res.Files(), "node_modules/pkg/index.js") || slices.Contains(res.Files(), ".git/HEAD") {
		t.Fatalf("skipped dirs were entered: %v", res.Files())
	}
	if !slices.Contains(res.Files(), "a.txt") || !slices.Contains(res.Files(), filepath.ToSlash(filepath.Join("sub", "b.txt"))) {
		t.Fatalf("missing expected files: %v", res.Files())
	}
}

func TestWalkAppliesGuardAndHomeLibrarySkip(t *testing.T) {
	home := t.TempDir()
	root := home
	writeFile(t, filepath.Join(root, "notes.txt"), "n")
	writeFile(t, filepath.Join(root, "Library", "Preferences", "p"), "p")
	writeFile(t, filepath.Join(root, "secret", "key.pem"), "k")

	s := filescan.NewScanner(home, func(p string) error {
		if filepath.Base(p) == "key.pem" {
			return os.ErrPermission
		}
		return nil
	})
	res := s.WalkFiles(context.Background(), root, filescan.MaxFiles)
	if slices.Contains(res.Files(), "Library/Preferences/p") {
		t.Fatalf("~/Library should be skipped at top level: %v", res.Files())
	}
	if slices.Contains(res.Files(), "secret/key.pem") {
		t.Fatalf("guard refused file was listed: %v", res.Files())
	}
	if !slices.Contains(res.Files(), "notes.txt") {
		t.Fatalf("ordinary file missing: %v", res.Files())
	}
}

func TestWalkCapsAndTruncates(t *testing.T) {
	root := t.TempDir()
	for i := 0; i < 10; i++ {
		writeFile(t, filepath.Join(root, "f"+string(rune('a'+i))+".txt"), "x")
	}
	s := filescan.NewScanner("", nil)
	res := s.WalkFiles(context.Background(), root, 3)
	if len(res.Files()) != 3 || !res.Truncated() {
		t.Fatalf("cap result files=%d truncated=%v", len(res.Files()), res.Truncated())
	}
}

func TestGitFilesNonRepoReturnsNil(t *testing.T) {
	root := t.TempDir()
	writeFile(t, filepath.Join(root, "a.txt"), "a")
	if res := filescan.NewScanner("", nil).GitFiles(context.Background(), root, filescan.MaxFiles); res != nil {
		t.Fatalf("non-repo should yield nil git result, got %+v", res)
	}
}
