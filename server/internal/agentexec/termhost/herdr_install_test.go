package termhost_test

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/agentexec/termhost"
)

func TestHerdrTarget(t *testing.T) {
	for _, c := range []struct{ goos, goarch, want string }{
		{"linux", "amd64", "linux-x86_64"},
		{"linux", "arm64", "linux-aarch64"},
		{"darwin", "amd64", "macos-x86_64"},
		{"darwin", "arm64", "macos-aarch64"},
		{"windows", "amd64", ""},
	} {
		got, ok := termhost.HerdrTarget(c.goos, c.goarch)
		if c.want == "" {
			if ok {
				t.Errorf("HerdrTarget(%s,%s) = %q, want none", c.goos, c.goarch, got)
			}
			continue
		}
		if !ok || got != c.want {
			t.Errorf("HerdrTarget(%s,%s) = %q,%v want %s", c.goos, c.goarch, got, ok, c.want)
		}
	}
}

func TestInstallHerdrVerifiesChecksumAndMode(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("install mode/rename semantics are POSIX")
	}
	body := []byte("#!/bin/sh\necho herdr\n")
	sum := sha256.Sum256(body)
	wantSum := hex.EncodeToString(sum[:])

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write(body)
	}))
	defer srv.Close()

	dir := t.TempDir()
	target, ok := termhost.HerdrTarget(runtime.GOOS, runtime.GOARCH)
	if !ok {
		t.Skip("no herdr target for this platform")
	}
	path, err := termhost.InstallHerdr(
		context.Background(), "0.8.0",
		map[string]string{target: wantSum},
		func(version, target string) string { return srv.URL + "/v" + version + "/herdr-" + target },
		func() (string, error) { return dir, nil },
		time.Minute,
	)
	if err != nil {
		t.Fatalf("InstallHerdr: %v", err)
	}
	if filepath.Join(dir, "herdr") != path {
		t.Fatalf("path = %q, want %s", path, filepath.Join(dir, "herdr"))
	}
	got, err := os.ReadFile(path)
	if err != nil || string(got) != string(body) {
		t.Fatalf("installed body mismatch: %q, %v", got, err)
	}
	if info, err := os.Stat(path); err != nil || info.Mode().Perm() != 0o755 {
		t.Fatalf("mode = %v, %v", info.Mode().Perm(), err)
	}
	if matches, _ := filepath.Glob(filepath.Join(dir, ".herdr-install-*")); len(matches) != 0 {
		t.Fatalf("temporary downloads left behind: %v", matches)
	}
}

func TestInstallHerdrRejectsBadChecksum(t *testing.T) {
	body := []byte("different")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write(body) }))
	defer srv.Close()
	dir := t.TempDir()
	target, ok := termhost.HerdrTarget(runtime.GOOS, runtime.GOARCH)
	if !ok {
		t.Skip("no herdr target")
	}
	_, err := termhost.InstallHerdr(context.Background(), "0.8.0",
		map[string]string{target: "0000000000000000000000000000000000000000000000000000000000000000"},
		func(string, string) string { return srv.URL },
		func() (string, error) { return dir, nil }, time.Minute)
	if err == nil {
		t.Fatal("expected a checksum failure")
	}
	if _, statErr := os.Stat(filepath.Join(dir, "herdr")); !os.IsNotExist(statErr) {
		t.Fatalf("binary must not be installed after checksum failure, stat err=%v", statErr)
	}
}
