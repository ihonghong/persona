package settings

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/ownconfig"
	"github.com/nwverse/persona/server/internal/assistantwire"
)

// A built-in manager elsewhere (assistant.external) takes the hub's hello-era sections over from the handshake's
// answer into its manager.json, and goes by them; what it keeps of the hello has no copy of them left.
func TestSetHelloTakesTheHubsSectionsOver(t *testing.T) {
	file := filepath.Join(t.TempDir(), "manager.json")
	b := SourceFiles{}
	h, _ := b.Merge(assistantwire.Hello{LegacyConfig: []byte(`{"assistant":{"owner":"Example"},"kb":{"enabled":false}}`)}, file, 1440, t.Logf)
	if h.Owner != "Example" || h.KB == nil || !h.KB.Off || h.LegacyConfig != nil {
		t.Fatalf("hello %+v", h)
	}
	if c, err := ownconfig.Read(file, 1440); err != nil || c.Assistant == nil || c.Assistant.Owner == nil || *c.Assistant.Owner != "Example" {
		t.Fatalf("manager.json %+v %v", c, err)
	}
}

// The hub's sections that could not be taken over (manager.json's directory a link to nothing) are still gone by, as
// the hello used to carry them: not the bare defaults (the knowledge base on).
func TestSetHelloUsesTheHubsSectionsItCouldNotTake(t *testing.T) {
	dir := t.TempDir()
	if err := os.Symlink(filepath.Join(dir, "not-mounted"), filepath.Join(dir, "gone")); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(dir, "gone", "manager.json")
	b := SourceFiles{}
	h, _ := b.Merge(assistantwire.Hello{LegacyConfig: []byte(`{"assistant":{"owner":"Example"},"kb":{"enabled":false}}`)}, file, 1440, t.Logf)
	if h.Owner != "Example" || h.KB == nil || !h.KB.Off {
		t.Fatalf("hello %+v", h)
	}
	// manager.updated does not carry them again: they are still gone by until they are taken over.
	if h, _ := b.Merge(assistantwire.Hello{}, file, 1440, t.Logf); h.Owner != "Example" || h.KB == nil || !h.KB.Off {
		t.Fatalf("after manager.updated %+v", h)
	}
	// Once the directory is there, the next hello takes them over, and they are manager.json's from then on.
	if err := os.Remove(filepath.Join(dir, "gone")); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(dir, "gone"), 0o700); err != nil {
		t.Fatal(err)
	}
	if h, _ := b.Merge(assistantwire.Hello{}, file, 1440, t.Logf); h.Owner != "Example" || !h.KB.Off || b.legacy != nil {
		t.Fatalf("taken over %+v (pending %s)", h, b.legacy)
	}
	if c, err := ownconfig.Read(file, 1440); err != nil || c.KB == nil {
		t.Fatalf("manager.json %+v %v", c, err)
	}
}
