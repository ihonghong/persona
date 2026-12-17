package fileinfo_test

import (
	"io/fs"
	"os"
	"path/filepath"
	"testing"

	"github.com/nwverse/persona/server/internal/machineops/local/fileinfo"
)

func TestUnixMode(t *testing.T) {
	cases := []struct {
		mode fs.FileMode
		want int
	}{
		{0o755, 0o755},
		{os.ModeSetuid | 0o755, 0o4755},
		{os.ModeSetgid | 0o640, 0o2640},
		{os.ModeSticky | 0o755, 0o1755},
		{os.ModeSetuid | os.ModeSetgid | os.ModeSticky | 0o777, 0o7777},
	}
	for _, tc := range cases {
		if got := fileinfo.UnixMode(tc.mode); got != tc.want {
			t.Errorf("UnixMode(%v) = %o, want %o", tc.mode, got, tc.want)
		}
	}
}

func TestCountItems(t *testing.T) {
	dir := t.TempDir()
	for i := 0; i < 3; i++ {
		if err := os.WriteFile(filepath.Join(dir, string(rune('a'+i))), nil, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	n, more := fileinfo.CountItems(dir)
	if more || n == nil || *n != 3 {
		t.Fatalf("CountItems = %v, more=%v, want 3", n, more)
	}
	if _, more := fileinfo.CountItems(filepath.Join(dir, "missing")); more {
		t.Fatal("missing dir should report no count")
	}
}

func TestUserAndGroupNameFallback(t *testing.T) {
	// These must always return a non-empty display string (the numeric id at worst).
	if name := fileinfo.UserName(os.Getuid()); name == "" {
		t.Error("UserName returned empty")
	}
	if name := fileinfo.GroupName(os.Getgid()); name == "" {
		t.Error("GroupName returned empty")
	}
}
