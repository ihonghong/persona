package managedworkspace

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/compat"
)

func TestAgentDirectoryStateAliases(t *testing.T) {
	home := t.TempDir()
	state := filepath.Join(home, compat.StateDir)
	space := filepath.Join(state, "tracks", "example-space")
	if err := os.MkdirAll(space, 0700); err != nil {
		t.Fatal(err)
	}
	alias := filepath.Join(home, ".persona")
	if err := os.Symlink(state, alias); err != nil {
		t.Fatal(err)
	}
	project := filepath.Join(home, "alias")
	if err := os.Symlink(space, project); err != nil {
		t.Fatal(err)
	}
	for _, root := range []string{space, filepath.Join(alias, "tracks", "example-space"), project} {
		for suffix, blocked := range map[string]bool{"": true, "notes/new": true, "work": false, "work/new": false, "work-copy": true} {
			path := filepath.Join(root, suffix)
			real, _, got := CheckAgentDirectory(path, alias, state)
			if got != blocked {
				t.Errorf("%s resolved to %s, want blocked=%v", path, real, blocked)
			}
		}
	}
}

func TestAgentDirectoryMissingSuffix(t *testing.T) {
	state := filepath.Join(t.TempDir(), ".persona")
	work := filepath.Join(state, "tracks", "space-a", "work")
	if err := os.MkdirAll(work, 0700); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(work, "dangling")
	if err := os.Symlink(filepath.Join("..", "notes", "future"), link); err != nil {
		t.Fatal(err)
	}
	sep := string(filepath.Separator)
	for _, path := range []string{link, link + sep, link + sep + "sub", work + sep + "missing" + sep + ".." + sep + "notes"} {
		if _, err := resolveAgentDirectory(path); err == nil {
			t.Errorf("resolved unsafe suffix %q", path)
		}
		if _, _, blocked := CheckAgentDirectory(path, state, state); !blocked {
			t.Errorf("allowed %q", path)
		}
	}
	if _, _, blocked := CheckAgentDirectory(work+sep+".."+sep+"notes", state, state); !blocked {
		t.Fatal("allowed traversal outside work")
	}
	if _, _, blocked := CheckAgentDirectory(filepath.Join(work, "new", "sub"), state, state); blocked {
		t.Fatal("ordinary missing suffix was refused")
	}
}

func TestAgentDirectorySpaceBoundaries(t *testing.T) {
	state := filepath.Join(t.TempDir(), "custom-state")
	for _, rel := range []string{"tracks/space-a", "tracks/space-ab", "tracks-m-ab12/space-a"} {
		for child, wantBlocked := range map[string]bool{"": true, "notes/new": true, "work": false, "WoRk/sub": false, "work-old": true, "runners": true} {
			path := filepath.Join(state, rel, child)
			if _, _, blocked := CheckAgentDirectory(path, state, state); blocked != wantBlocked {
				t.Errorf("%s blocked=%v, want %v", path, blocked, wantBlocked)
			}
		}
	}
	// The health space's runs live below its own directory (charts, reports, wherever a shell went since), so only
	// the health directory itself is refused (#33582); a track space keeps the work-only rule above.
	for _, rel := range []string{"health", "health-m-ab12"} {
		for child, wantBlocked := range map[string]bool{"": true, "notes/new": false, "work": false, "work-old": false, "runners": false} {
			path := filepath.Join(state, rel, child)
			if _, _, blocked := CheckAgentDirectory(path, state, state); blocked != wantBlocked {
				t.Errorf("%s blocked=%v, want %v", path, blocked, wantBlocked)
			}
		}
	}
}

func TestAgentDirectoryLinkedRoot(t *testing.T) {
	root := t.TempDir()
	alias := filepath.Join(t.TempDir(), "assistant-m-ab")
	if err := os.Symlink(root, alias); err != nil {
		t.Fatal(err)
	}
	if !ProtectedAlias(filepath.Join(strings.ToUpper(root), "missing", "child"), alias, filepath.Base(alias)) || !ProtectedAlias(filepath.Join(root, "nested", "child"), alias, filepath.Base(alias)) || ProtectedAlias(root+"-other", alias, filepath.Base(alias)) {
		t.Fatal("incorrect assistant subtree boundary")
	}
}
