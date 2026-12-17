//go:build orcaiso

package orcaisotest

import (
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
)

// The tests refuse to write to any Orca but the temporary one: metadata outside the temporary root (a user's profile),
// a socket outside it, none at all, or a process that is not of the temporary HOME. No server is needed for this one.
func TestOrcaIsolatedRefusesAnotherProfile(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("the isolation checks read /proc")
	}
	root, profile := t.TempDir(), t.TempDir()
	o := &Runtime{Root: root, Home: filepath.Join(root, "home")}
	write := func(path, body string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	unix := func(socket string) string {
		return `{"runtimeId":"r1","transports":[{"kind":"unix","endpoint":"` + socket + `"}]}`
	}
	elsewhere := filepath.Join(profile, ".config", "orca", "orca-runtime.json") // a profile that is not the test's
	write(elsewhere, unix(filepath.Join(profile, "o.sock")))
	inside := filepath.Join(o.Home, ".local", "share", "Orca", "orca-runtime.json")
	for _, tc := range []struct{ name, meta, body string }{
		{"metadata of another profile", elsewhere, ""},
		{"a socket outside the temporary root", inside, unix(filepath.Join(profile, "o.sock"))},
		{"no local socket", inside, `{"runtimeId":"r1","transports":[{"kind":"websocket","endpoint":"ws://127.0.0.1:1"}]}`},
		{"a process of another HOME", inside, `{"pid":` + strconv.Itoa(os.Getpid()) + `,"transports":[{"kind":"unix","endpoint":"` +
			filepath.Join(root, "o.sock") + `"}]}`},
	} {
		if tc.body != "" {
			write(tc.meta, tc.body)
		}
		o.meta = tc.meta
		if _, err := o.checkMeta(); err == nil || !strings.HasPrefix(err.Error(), "refusing") {
			t.Errorf("%s: checkMeta = %v, want a refusal", tc.name, err)
		}
	}
	write(inside, unix(filepath.Join(root, "o.sock")))
	o.meta = inside
	if id, err := o.checkMeta(); err != nil || id != "r1" {
		t.Errorf("the temporary runtime's metadata: %q, %v", id, err)
	}
}
