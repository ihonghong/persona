package agyinput

import (
	"os"
	"path/filepath"
	"testing"
)

func TestAgyInputReadSteeredMatchesAndRefusesUnsafeFiles(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, SteeredFileName), []byte(`[
		{"ordinal":1,"text":"First"},
		{"ordinal":2,"text":"Steered follow-up","clientMsgId":"cmsg-2"},
		{"ordinal":0,"text":"ignored"}
	]`), 0o600); err != nil {
		t.Fatal(err)
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	if StatSteered(root) == nil {
		t.Fatal("StatSteered() missed the file")
	}
	steered := ReadSteered(root)
	if steered == nil {
		t.Fatal("ReadSteered() returned nil")
	}
	if !steered.Matches(1, "First", "") || !steered.Matches(2, "Steered follow-up", "") {
		t.Fatal("steered ordinal/text markers did not match")
	}
	if !steered.Matches(9, "other", "cmsg-2") {
		t.Fatal("steered client message id did not match")
	}
	if steered.Matches(3, "First", "") || steered.Matches(1, "Other", "") {
		t.Fatal("steered matcher accepted a different ordinal or text")
	}

	linkDir := t.TempDir()
	if err := os.Symlink(filepath.Join(dir, SteeredFileName), filepath.Join(linkDir, SteeredFileName)); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	linkRoot, err := os.OpenRoot(linkDir)
	if err != nil {
		t.Fatal(err)
	}
	defer linkRoot.Close()
	if StatSteered(linkRoot) != nil || ReadSteered(linkRoot) != nil {
		t.Fatal("steered markers followed a symlink")
	}
	if err := os.WriteFile(filepath.Join(dir, SteeredFileName), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	if ReadSteered(root) != nil {
		t.Fatal("ReadSteered() accepted malformed JSON")
	}
}
