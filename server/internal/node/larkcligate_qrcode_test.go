//go:build unix

package node

import (
	"os"
	"path/filepath"
	"strconv"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

// larkCLIGateDecision is what the gate makes of one command: deny, other (unparsed or unsure), confirm or allow.
func larkCLIGateDecision(cmd string) string {
	v := classifyLark(cmd, nil, "", fakeRisk)
	switch {
	case v.Deny != "":
		return "deny"
	case v.Other || v.Unsure:
		return "other"
	}
	for _, c := range v.Calls {
		if larkDecision(proto.AssistantLark{}, c) == "confirm" {
			return "confirm"
		}
	}
	return "allow"
}

// `lark-cli auth qrcode` only draws a URL as a QR code on this machine (#23263): it runs without a card when it prints
// or saves a .png in /tmp, is confirmed when it would write anywhere else, and the other auth commands stay refused.
func TestLarkCLIAuthQRCode(t *testing.T) {
	needsLarkGate(t)
	tag := "persona-qr-test-" + strconv.Itoa(os.Getpid())
	fresh := "/tmp/" + tag + ".png"
	private := "/tmp/" + tag + "-private"
	shared := "/tmp/" + tag + "-shared"
	link := "/tmp/" + tag + "-link.png"
	for _, p := range []string{fresh, private, shared, link} {
		_ = os.RemoveAll(p)
	}
	t.Cleanup(func() {
		for _, p := range []string{fresh, private, shared, link} {
			_ = os.RemoveAll(p)
		}
	})
	if err := os.Mkdir(private, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(shared, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(shared, 0o777); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(private, "target.png"), link); err != nil {
		t.Fatal(err)
	}
	const url = `'https://example.com/verify?user_code=AB-CD'`
	for _, tc := range []struct{ cmd, want string }{
		// Prints, or saves a PNG where nothing else can be overwritten.
		{`lark-cli auth qrcode ` + url + ` --ascii`, "allow"},
		{`lark-cli auth qrcode ` + url + ` --ascii=true`, "allow"},
		{`lark-cli auth qrcode ` + url + ` --output ` + fresh, "allow"},
		{`lark-cli auth qrcode ` + url + ` -o ` + fresh, "allow"},
		{`lark-cli auth qrcode ` + url + ` --output=` + fresh + ` --size 512`, "allow"},
		{`lark-cli auth qrcode --output ` + fresh + ` ` + url, "allow"},
		{`lark-cli auth qrcode ` + url + ` --output ` + private + `/qr.png`, "allow"},
		{`lark-cli auth qrcode ` + url + ` --output ` + private + `/new/qr.png`, "confirm"},
		{`lark-cli auth qrcode --help`, "allow"},
		// Anywhere else, or anything the gate does not know, is confirmed rather than refused.
		{`lark-cli auth qrcode ` + url + ` --output qr.png`, "confirm"},
		{`lark-cli auth qrcode ` + url + ` --output ~/.zshrc.png`, "confirm"},
		{`lark-cli auth qrcode ` + url + ` --output /tmp/` + tag + `.txt`, "confirm"},
		{`lark-cli auth qrcode ` + url + ` --output /tmp/../etc/qr.png`, "confirm"},
		{`lark-cli auth qrcode ` + url + ` --output /tmp//` + tag + `.png`, "confirm"},
		{`lark-cli auth qrcode ` + url + ` --output ` + shared + `/qr.png`, "confirm"},
		{`lark-cli auth qrcode ` + url + ` --output ` + link, "confirm"},
		{`lark-cli auth qrcode ` + url + ` --output ` + fresh + ` --output ~/qr.png`, "confirm"},
		{`lark-cli auth qrcode ` + url + ` --output`, "confirm"},
		{`lark-cli auth qrcode ` + url + ` --ascii=maybe`, "confirm"},
		{`lark-cli auth qrcode ` + url + ` --ascii --as user`, "confirm"},
		{`lark-cli auth qrcode ` + url + ` ` + url + ` --ascii`, "confirm"},
		{`lark-cli auth qrcode --ascii`, "confirm"},
		// Logging in, out and the rest of auth stay the user's.
		{`lark-cli auth login --domain all`, "deny"},
		{`lark-cli auth logout`, "deny"},
		{`lark-cli auth qrcodes ` + url, "deny"},
	} {
		if got := larkCLIGateDecision(tc.cmd); got != tc.want {
			t.Errorf("%s\n  got %s, want %s", tc.cmd, got, tc.want)
		}
	}
}

// On a remote runtime the file lands on another machine the node cannot check, and the operator's
// allow_local_download_paths widens where a QR code may go just as it does for a download (#23263).
func TestLarkCLIAuthQRCodeOutputPolicy(t *testing.T) {
	needsLarkGate(t)
	home := t.TempDir()
	_ = os.Chmod(home, 0o700)
	work := filepath.Join(home, "work")
	if err := os.MkdirAll(work, 0o700); err != nil {
		t.Fatal(err)
	}
	args := func(out string) []string {
		return []string{"auth", "qrcode", "https://example.com/verify", "--output", out}
	}
	relaxed := larkDownloadOpts{RelaxedPath: true, Cwd: work, Home: home}
	for _, tc := range []struct {
		name string
		out  string
		opts larkDownloadOpts
		want string
	}{
		{"remote /tmp", "/tmp/qr-remote.png", larkDownloadOpts{Remote: true}, "write"},
		{"remote ascii", "", larkDownloadOpts{Remote: true}, "read"},
		{"strict relative", "qr.png", larkDownloadOpts{Cwd: work, Home: home}, "write"},
		{"relaxed relative", "qr.png", relaxed, "read"},
		{"relaxed home", "~/work/qr.png", relaxed, "read"},
		{"relaxed not a png", "qr.sh", relaxed, "write"},
		{"relaxed dotfile", "~/.profile.png", relaxed, "write"},
		{"relaxed config", "~/.config/qr.png", relaxed, "write"},
		{"relaxed traversal", "../../qr.png", relaxed, "write"},
	} {
		a := args(tc.out)
		if tc.out == "" {
			a = []string{"auth", "qrcode", "https://example.com/verify", "--ascii"}
		}
		c, deny, ok := parseLarkCLIWithOpts(a, fakeRisk, tc.opts)
		if deny != "" || !ok {
			t.Fatalf("%s: deny %q ok %v", tc.name, deny, ok)
		}
		if c.Risk != tc.want || c.Path != "/auth/qrcode" {
			t.Errorf("%s: risk %q path %q, want %q /auth/qrcode", tc.name, c.Risk, c.Path, tc.want)
		}
	}
}
