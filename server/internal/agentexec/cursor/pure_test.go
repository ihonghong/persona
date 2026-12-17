package cursor

import (
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

func TestNormalizeCursorACPMode(t *testing.T) {
	cases := map[string]string{
		"":                  proto.ModeDefault,
		"default":           proto.ModeDefault,
		"plan":              proto.ModePlan,
		"acceptEdits":       "acceptEdits",
		"accept-edits":      "acceptEdits",
		"bypassPermissions": proto.ModeBypass,
		"bypass":            proto.ModeBypass,
		"unknown":           "unknown",
	}
	for in, want := range cases {
		if got := normalizeCursorACPMode(in); got != want {
			t.Errorf("normalizeCursorACPMode(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestCursorACPUUIDFromID(t *testing.T) {
	if id, ok := cursorACPUUIDFromID("cursor-cli-12345678-1234-1234-1234-1234567890ab"); !ok || id != "12345678-1234-1234-1234-1234567890ab" {
		t.Fatalf("uuid = %q,%v", id, ok)
	}
	if _, ok := cursorACPUUIDFromID("cursor-cli-not-a-uuid"); ok {
		t.Fatal("expected non-uuid id to be rejected")
	}
	if _, ok := cursorACPUUIDFromID("other-12345678-1234-1234-1234-1234567890ab"); ok {
		t.Fatal("expected non-cursor id to be rejected")
	}
}

func TestPathStrictlyWithinDir(t *testing.T) {
	if !pathStrictlyWithinDir("/work/project/file.txt", "/work/project") {
		t.Error("expected file within dir")
	}
	if pathStrictlyWithinDir("/work/other/file.txt", "/work/project") {
		t.Error("expected sibling path outside dir")
	}
	if pathStrictlyWithinDir("/work/project/../secret", "/work/project") {
		t.Error("expected traversal path rejected")
	}
	if pathStrictlyWithinDir("", "/work/project") {
		t.Error("expected empty target rejected")
	}
}

func TestResolveCursorACPPath(t *testing.T) {
	got := resolveCursorACPPath("sub/../file.txt", "/work/project", "/home/u")
	if want := "/work/project/file.txt"; got != want {
		t.Fatalf("resolved = %q, want %q", got, want)
	}
	if got := resolveCursorACPPath("/etc/passwd", "/work/project", "/home/u"); got != "/etc/passwd" {
		t.Fatalf("absolute path = %q", got)
	}
	if got := resolveCursorACPPath("rel.txt", "", "/home/u"); got != "" {
		t.Fatalf("relative with empty cwd = %q, want empty", got)
	}
}

func TestACPPermissionSelectedShape(t *testing.T) {
	obj := acpPermissionSelected("opt-allow-once")
	if obj["outcome"] == nil {
		t.Fatalf("expected outcome payload, got %v", obj)
	}
}
