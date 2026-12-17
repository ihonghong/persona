package machinefile_test

import (
	"bytes"
	"errors"
	"path/filepath"
	"runtime"
	"slices"
	"testing"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/machineops/local/machinefile"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

func assertBoundaryCode(t *testing.T, name string, err error) {
	t.Helper()
	if err == nil {
		t.Fatalf("%s: expected boundary refusal, got nil", name)
	}
	var re *rpc.Error
	if !errors.As(err, &re) || re.Code != proto.CodeMachineFileBoundary {
		t.Fatalf("%s: got %v, want rpc.Error code %q", name, err, proto.CodeMachineFileBoundary)
	}
}

func TestValidateRawPathForOS(t *testing.T) {
	for _, bad := range []string{"", "   ", "a\x00b", "a\nb", "a\x7fb"} {
		if _, err := machinefile.ValidateRawPathForOS(bad, false); err == nil {
			t.Fatalf("expected refusal for %q", bad)
		}
	}

	badWindows := []string{
		`\\?\C:\Users\alice\.claude`,
		`\\.\C:\Users\alice\.claude`,
		`\??\C:\Users\alice\.claude`,
		`\??`,
		`\\?`,
		`//?/C:/Users/alice/.claude`,
		`\\127.0.0.1\C$\Users\alice\.claude`,
		`//localhost/C$/Users/alice/.ssh/config`,
		`C:foo\bar`,
		`a:stream`,
		`C:`,
		`C:\Users\alice\.persona.\managers`,
		`C:\Users\alice\.claude `,
		`C:\Users\alice\.claude\.credentials.json.`,
		`C:\Users\alice\.claude\.credentials.json::$DATA`,
		`C:\Users\alice\CLAUDE~1.`,
		`C:\Users\alice\CON`,
		`C:\Users\alice\NUL.json`,
	}
	for _, p := range badWindows {
		_, err := machinefile.ValidateRawPathForOS(p, true)
		assertBoundaryCode(t, "windows unsafe raw path "+p, err)
	}

	for _, good := range []string{
		`C:\Users\alice\work\readme.md`,
		`C:\`,
		`/home/alice/work/readme.md`,
		`~/work/readme.md`,
	} {
		if _, err := machinefile.ValidateRawPathForOS(good, true); err != nil {
			t.Fatalf("valid path %q rejected: %v", good, err)
		}
	}

	// The Windows dot/space trailing rule is not enforced on POSIX.
	if _, err := machinefile.ValidateRawPathForOS(`/home/alice/name.`, false); err != nil {
		t.Fatalf("posix trailing dot should be allowed: %v", err)
	}
}

func TestValidateEntryNameForOS(t *testing.T) {
	for _, bad := range []string{"", "   ", ".", "..", "a/b", `a\b`, "a\x00b"} {
		if _, err := machinefile.ValidateEntryNameForOS(bad, false); err == nil {
			t.Fatalf("expected refusal for entry name %q", bad)
		}
	}
	badWindows := []string{
		".credentials.json::$DATA", ".persona.", ".claude ", "secret.key:stream",
		"CON", "NUL.txt", "COM1", "LPT9", "aux", "PrN",
	}
	for _, name := range badWindows {
		_, err := machinefile.ValidateEntryNameForOS(name, true)
		assertBoundaryCode(t, "windows unsafe entry name "+name, err)
	}
	for _, good := range []string{"readme.md", "notes", "a.b.c", "COM10"} {
		if _, err := machinefile.ValidateEntryNameForOS(good, true); err != nil {
			t.Fatalf("valid entry name %q rejected: %v", good, err)
		}
	}
}

func TestIsWindowsReservedName(t *testing.T) {
	reserved := []string{"CON", "con", "PRN.txt", "AUX.log", "NUL", "COM1", "com9", "LPT1", "lpt9"}
	for _, name := range reserved {
		if !machinefile.IsWindowsReservedName(name) {
			t.Errorf("expected %q reserved", name)
		}
	}
	ordinary := []string{"COM10", "LPT10", "CONSOLE", "README.md", "com", "lp"}
	for _, name := range ordinary {
		if machinefile.IsWindowsReservedName(name) {
			t.Errorf("did not expect %q reserved", name)
		}
	}
}

func TestWithinCanonicalRoot(t *testing.T) {
	// These are pure path-string fixtures, but filepath.IsAbs rejects the drive-less
	// "/home/..." form on Windows; root the same tree on a drive there.
	home := "/home/alice"
	if runtime.GOOS == "windows" {
		home = `C:\home\alice`
	}
	root := filepath.Clean(filepath.Join(home, "workspace"))
	if !machinefile.WithinCanonicalRoot(root, root) {
		t.Fatal("root itself must be within root")
	}
	if !machinefile.WithinCanonicalRoot(filepath.Join(root, "sub", "f"), root) {
		t.Fatal("child must be within root")
	}
	if machinefile.WithinCanonicalRoot(filepath.Join(home, "workspace2", "secret"), root) {
		t.Fatal("prefix-colliding sibling must be outside")
	}
	if machinefile.WithinCanonicalRoot(filepath.Join(home, "outside"), root) {
		t.Fatal("sibling must be outside")
	}
	if machinefile.WithinCanonicalRoot("relative/child", root) {
		t.Fatal("relative target must be outside")
	}
}

func TestClassifySensitivePath(t *testing.T) {
	cases := []struct {
		path   string
		reason string
	}{
		{"/home/a/.persona/hub.json", "hub_config"},
		{"/home/a/.persona/hub.json.token.bak", "hub_config"},
		{"/home/a/link.json", "hub_config"},
		{"/proj/.env", "env"},
		{"/proj/.env.production", "env"},
		{"/proj/.env.example", ""},
		{"/proj/.env.sample", ""},
		{"/home/a/.ssh/id_ed25519", "private_key"},
		{"/home/a/id_rsa", "private_key"},
		{"/home/a/server.pem", "private_key"},
		{"/home/a/keystore.p12", "private_key"},
		{"/home/a/.gnupg/private-keys-v1.d/x.key", "private_key"},
		{"/home/a/.netrc", "credentials"},
		{"/home/a/.git-credentials", "credentials"},
		{"/home/a/.aws/credentials", "credentials"},
		{"/home/a/.kube/config", "credentials"},
		{"/home/a/.docker/config.json", "credentials"},
		{"/home/a/secrets.yaml", "credentials"},
		{"/home/a/notes.txt", ""},
		{"/home/a/.envrc", ""}, // only .env prefix with a recognized suffix; .envrc is not .env.*
	}
	for _, tc := range cases {
		got, reason := machinefile.ClassifySensitivePath(tc.path)
		if tc.reason == "" {
			if got {
				t.Errorf("ClassifySensitivePath(%q) = (%v,%q), want not sensitive", tc.path, got, reason)
			}
			continue
		}
		if !got || reason != tc.reason {
			t.Errorf("ClassifySensitivePath(%q) = (%v,%q), want (true,%q)", tc.path, got, reason, tc.reason)
		}
	}
}

func TestIsBinaryExtensionAndContent(t *testing.T) {
	if !machinefile.IsBinaryExtension("photo.PNG") {
		t.Error("PNG should be a binary extension hint")
	}
	if machinefile.IsBinaryExtension("notes.md") {
		t.Error("markdown should not be a binary extension hint")
	}

	bin, mime := machinefile.IsBinaryPreviewContent("x.png", []byte{0x89, 'P', 'N', 'G', 0, 0}, false, false)
	if !bin {
		t.Error("NUL-containing content must be binary")
	}
	_ = mime

	if bin, _ := machinefile.IsBinaryPreviewContent("notes.txt", []byte("hello world\n"), false, false); bin {
		t.Error("plain text must not be binary")
	}

	// High density of control bytes is binary.
	ctrl := bytes.Repeat([]byte{0x01}, 100)
	if bin, _ := machinefile.IsBinaryPreviewContent("ctrl.bin", ctrl, false, false); !bin {
		t.Error("control-byte-dense content must be binary")
	}

	// Partial UTF-8 trimming at the edges.
	partial := []byte{'h', 'i', 0xe4, 0xb8} // ends mid-rune
	if got := machinefile.TrimTrailingPartialRune(partial); !utf8.Valid(got) {
		t.Errorf("trailing trim must yield valid UTF-8, got %v", got)
	}
	if got := machinefile.TrimLeadingPartialRune([]byte{0x80, 'x'}); len(got) != 1 || got[0] != 'x' {
		t.Errorf("leading trim = %v, want [x]", got)
	}
}

func TestValidateUTF8Text(t *testing.T) {
	if err := machinefile.ValidateUTF8Text("a.txt", []byte("hello")); err != nil {
		t.Fatalf("plain text rejected: %v", err)
	}
	if err := machinefile.ValidateUTF8Text("a.txt", []byte{0, 1}); err == nil {
		t.Fatal("NUL content must be rejected")
	}
	big := make([]byte, proto.MachineFileEditMaxBytes+1)
	if err := machinefile.ValidateUTF8Text("a.txt", big); err == nil {
		t.Fatal("oversized payload must be rejected")
	} else {
		var re *rpc.Error
		if !errors.As(err, &re) || re.Code != proto.CodeTooLarge {
			t.Fatalf("oversized error = %v, want CodeTooLarge", err)
		}
	}
}

func TestDataSecretAncestor(t *testing.T) {
	// The empty relative path is the data directory itself.
	if !machinefile.DataSecretAncestor("") {
		t.Error("empty rel is the data dir itself")
	}
	// managers/ and managers/<id> are protected wholesale.
	if !machinefile.DataSecretAncestor("managers") {
		t.Error("managers is protected")
	}
	if !machinefile.DataSecretAncestor("managers/m1") {
		t.Error("managers/<id> is protected")
	}
	// A strict ancestor of a registered secret directory is protected (extensions is above extensions/data).
	if !machinefile.DataSecretAncestor("extensions") {
		t.Error("extensions is an ancestor of extensions/data")
	}
	// The secret directory itself is not an *ancestor* of itself; the caller's off-limits guard handles the leaf.
	if machinefile.DataSecretAncestor("tls") {
		t.Error("tls itself is not an ancestor of tls")
	}
	if machinefile.DataSecretAncestor("extensions/data") {
		t.Error("extensions/data itself is not its own ancestor")
	}
	if machinefile.DataSecretAncestor("managers/m1/files/note.txt") {
		t.Error("a deep file under a manager is not an ancestor of a registered secret dir")
	}
}

func TestSHA256HexBytes(t *testing.T) {
	got := machinefile.SHA256HexBytes([]byte("abc"))
	want := "ba7816bf8f01cfea414140de5dae2223b00361a396177a9cb410ff61f20015ad"
	if got != want {
		t.Fatalf("sha256 = %s, want %s", got, want)
	}
}

func TestDriveRootsFromUTF16(t *testing.T) {
	raw := []uint16{'c', ':', '\\', 0, 'D', ':', '/', 0, 'C', ':', 0, 0}
	got := machinefile.DriveRootsFromUTF16(raw)
	want := []string{`C:\`, `D:\`}
	if !slices.Equal(got, want) {
		t.Fatalf("drive roots = %v, want %v", got, want)
	}
	if got := machinefile.DriveRootsFromUTF16([]uint16{0}); got != nil {
		t.Fatalf("empty list = %v", got)
	}
}
