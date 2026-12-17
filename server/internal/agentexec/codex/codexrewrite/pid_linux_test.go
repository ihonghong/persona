//go:build linux

package codexrewrite

import (
	"os"
	"path/filepath"
	"testing"
)

func TestOpenThreadIDsLinux(t *testing.T) {
	const (
		rolloutUUID = "11111111-1111-4111-8111-111111111111"
		lockUUID    = "22222222-2222-4222-8222-222222222222"
		otherUUID   = "33333333-3333-4333-8333-333333333333"
	)
	home := filepath.Join(t.TempDir(), ".codex")
	otherHome := filepath.Join(t.TempDir(), ".other-codex")
	rolloutDir := filepath.Join(home, "sessions", "2026", "12", "15")
	lockDir := filepath.Join(home, "thread-writer-locks")
	otherDir := filepath.Join(otherHome, "sessions", "2026", "12", "15")
	for _, d := range []string{rolloutDir, lockDir, otherDir} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	openTemp := func(path string) *os.File {
		t.Helper()
		f, err := os.Create(path)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = f.Close() })
		return f
	}
	openTemp(filepath.Join(rolloutDir, "rollout-2026-12-15T00-00-00-"+rolloutUUID+".jsonl"))
	openTemp(filepath.Join(lockDir, lockUUID+".lock"))
	openTemp(filepath.Join(otherDir, "rollout-2026-12-15T00-00-00-"+otherUUID+".jsonl"))

	ids, ok := OpenThreadIDs([]int{os.Getpid()}, home)
	if !ok {
		t.Fatal("OpenThreadIDs returned ok=false for current process")
	}
	if !ids[rolloutUUID] {
		t.Fatalf("missing open rollout thread %s in %v", rolloutUUID, ids)
	}
	if !ids[lockUUID] {
		t.Fatalf("missing open writer lock thread %s in %v", lockUUID, ids)
	}
	if ids[otherUUID] {
		t.Fatalf("unexpected thread %s from another home in %v", otherUUID, ids)
	}
}
