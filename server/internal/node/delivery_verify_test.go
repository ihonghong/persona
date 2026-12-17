//go:build !windows

package node

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/repositorywire"
	"github.com/nwverse/persona/server/internal/testkit/fakeexe"
)

const testDeliverySHA = "0123456789abcdef0123456789abcdef01234567"

func TestNormalizeAndMatchDeliveryRepository(t *testing.T) {
	for raw, want := range map[string]string{
		"Example/Project":                     "example/project",
		"github.com/example/project":          "github.com/example/project",
		"https://github.com/example/project/": "github.com/example/project",
		"git.example.com:8443/team/app":       "git.example.com:8443/team/app",
		"https://git.example.com:8443/t/a/":   "git.example.com:8443/t/a",
		"git.example.com:0/team/app":          "",
		"git.example.com:bad/team/app":        "",
		"example/team:8443":                   "",
		"example/../secret":                   "",
		"example/project?x=1":                 "",
		"not-a-repository":                    "",
	} {
		if got := normalizeDeliveryRepository(raw); got != want {
			t.Fatalf("normalize %q = %q, want %q", raw, got, want)
		}
	}
	reg := &deliveryVerifierRegistry{verifiers: []deliveryVerifier{
		{repository: "example/project"},
		{repository: "git.example.com/team/other"},
		{repository: "git.example.com:8443/team/port"},
		{repository: "github.com/team/app"},
	}}
	if got := reg.match("github.com/example/project", ""); got == nil || got.repository != "example/project" {
		t.Fatalf("host-qualified request did not match path verifier: %+v", got)
	}
	if got := reg.match("team/other", "https://git.example.com/team/other"); got == nil || got.repository != "git.example.com/team/other" {
		t.Fatalf("URL request did not match host-qualified verifier: %+v", got)
	}
	if got := reg.match("team/port", "https://git.example.com:8443/team/port"); got == nil || got.repository != "git.example.com:8443/team/port" {
		t.Fatalf("port-qualified URL did not match port verifier: %+v", got)
	}
	if got := reg.match("team/port", "https://git.example.com/team/port"); got != nil {
		t.Fatalf("different port matched port-qualified verifier: %+v", got)
	}
	if got := reg.match("team/app", "https://evil.example/team/app"); got != nil {
		t.Fatalf("foreign host matched a host-qualified verifier: %+v", got)
	}
	if got := reg.match("team/other", ""); got != nil {
		t.Fatalf("host-blind request matched a host-qualified verifier: %+v", got)
	}
	if got := reg.match("example/unrelated", ""); got != nil {
		t.Fatalf("unrelated repository matched: %+v", got)
	}
	var nilReg *deliveryVerifierRegistry
	if got := nilReg.match("example/project", ""); got != nil {
		t.Fatal("nil registry matched a repository")
	}
}

func TestDeliveryGateRequiresFullSHAAndConfiguration(t *testing.T) {
	n := &Node{}
	if _, err := n.deliveryGateStatus(context.Background(), repositorywire.DeliveryEvidenceParams{
		Repository: "example/project", Commit: "abc123",
	}); err == nil || !strings.Contains(err.Error(), "40-character") {
		t.Fatalf("short SHA error = %v", err)
	}
	_, err := n.deliveryGateStatus(context.Background(), repositorywire.DeliveryEvidenceParams{
		Repository: "example/project", Commit: repositorywire.CommitOID(testDeliverySHA),
	})
	if err == nil || !strings.Contains(err.Error(), "no delivery gate verifier") {
		t.Fatalf("unconfigured gate error = %v", err)
	}
}

func TestDeliveryCommitRequiresValidClaimAndCheckout(t *testing.T) {
	n := &Node{}
	if _, err := n.deliveryCommitExists(context.Background(), repositorywire.DeliveryEvidenceParams{
		Commit: "xyz", Cwd: "/tmp/checkout",
	}); err == nil {
		t.Fatal("invalid SHA was accepted")
	}
	if _, err := n.deliveryCommitExists(context.Background(), repositorywire.DeliveryEvidenceParams{
		Commit: repositorywire.CommitOID(testDeliverySHA),
	}); err == nil || !strings.Contains(err.Error(), "checkout") {
		t.Fatalf("missing checkout error = %v", err)
	}
}

func TestGitMissingObjectClassification(t *testing.T) {
	for _, message := range []string{"fatal: Not a valid object name abc", "fatal: could not get object info", "bad object"} {
		if !gitMissingObject(&testGitError{message}) {
			t.Fatalf("%q was not classified as a missing object", message)
		}
	}
	if gitMissingObject(&testGitError{"fatal: unable to read tree"}) {
		t.Fatal("a Git read failure was classified as a missing commit")
	}
}

type testGitError struct{ message string }

func (e *testGitError) Error() string { return e.message }

func TestDeliveryVerifierRunSuccessFailureAndTimeout(t *testing.T) {
	dir := t.TempDir()
	success := writeDeliveryScript(t, dir, "success", "#!/bin/sh\ncat >/dev/null\nprintf '%s' '{\"state\":\"passed\",\"summary\":\"ok\",\"output\":\"exit=0\",\"url\":\"https://ci.example/run\"}'\n")
	v := &deliveryVerifier{command: []string{success}, timeout: 5 * time.Second}
	result, err := v.run(context.Background(), dir, "example/project", testDeliverySHA)
	if err != nil || result.State != repositorywire.DeliveryGatePassed || result.Output != "exit=0" {
		t.Fatalf("successful run = %+v, %v", result, err)
	}
	failure := writeDeliveryScript(t, dir, "failure", "#!/bin/sh\nexit 7\n")
	v = &deliveryVerifier{command: []string{failure}, timeout: 5 * time.Second}
	if _, err := v.run(context.Background(), dir, "example/project", testDeliverySHA); err == nil {
		t.Fatal("nonzero verifier exit was treated as an observation")
	}
	slow := writeDeliveryScript(t, dir, "slow", "#!/bin/sh\nsleep 5\n")
	v = &deliveryVerifier{command: []string{slow}, timeout: time.Second}
	if _, err := v.run(context.Background(), dir, "example/project", testDeliverySHA); err == nil || !strings.Contains(err.Error(), "timed out") {
		t.Fatalf("timeout error = %v", err)
	}
}

func TestDeliveryVerifierRejectsSymlinkRedirectionAndOverflow(t *testing.T) {
	dir := t.TempDir()
	target := writeDeliveryScript(t, dir, "target", "#!/bin/sh\nprintf '%s' '{\"state\":\"passed\"}'\n")
	link := filepath.Join(dir, "linked-verifier")
	if err := os.Symlink(target, link); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	v := &deliveryVerifier{command: []string{link}, timeout: 5 * time.Second}
	if _, err := v.run(context.Background(), dir, "example/project", testDeliverySHA); err == nil || !strings.Contains(err.Error(), "unavailable") {
		t.Fatalf("symlink redirection error = %v", err)
	}
	overflow := writeDeliveryScript(t, dir, "overflow", "#!/bin/sh\ndd if=/dev/zero bs=70000 count=1 2>/dev/null | tr '\\000' x\n")
	v = &deliveryVerifier{command: []string{overflow}, timeout: 5 * time.Second}
	if _, err := v.run(context.Background(), dir, "example/project", testDeliverySHA); err == nil || !strings.Contains(err.Error(), "too much output") {
		t.Fatalf("overflow error = %v", err)
	}
}

func TestDeliveryCommitExistsRealCheckoutAndPathGuard(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git is unavailable")
	}
	dir := t.TempDir()
	runTestGit(t, dir, "init", "-q")
	runTestGit(t, dir, "config", "user.email", "agent@example.com")
	runTestGit(t, dir, "config", "user.name", "Agent")
	if err := os.WriteFile(filepath.Join(dir, "tracked.txt"), []byte("change\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runTestGit(t, dir, "add", "tracked.txt")
	runTestGit(t, dir, "commit", "-qm", "initial")
	sha := strings.TrimSpace(runTestGitOutput(t, dir, "rev-parse", "HEAD"))
	n := &Node{home: t.TempDir()}
	result, err := n.deliveryCommitExists(context.Background(), repositorywire.DeliveryEvidenceParams{
		Repository: "example/project", Commit: repositorywire.CommitOID(sha), Cwd: dir,
	})
	if err != nil || !result.Exists || string(result.FullSHA) != sha || result.Origin != "" {
		t.Fatalf("existing commit = %+v, %v", result, err)
	}
	short, err := n.deliveryCommitExists(context.Background(), repositorywire.DeliveryEvidenceParams{
		Commit: repositorywire.CommitOID(sha[:10]), Cwd: dir,
	})
	if err != nil || !short.Exists || string(short.FullSHA) != sha {
		t.Fatalf("short commit = %+v, %v", short, err)
	}
	missing, err := n.deliveryCommitExists(context.Background(), repositorywire.DeliveryEvidenceParams{
		Commit: repositorywire.CommitOID(strings.Repeat("1", 40)), Cwd: dir,
	})
	if err != nil || missing.Exists {
		t.Fatalf("missing commit = %+v, %v", missing, err)
	}
	if _, err := n.deliveryCommitExists(context.Background(), repositorywire.DeliveryEvidenceParams{
		Commit: repositorywire.CommitOID(sha), Cwd: "relative-checkout",
	}); err == nil {
		t.Fatal("relative checkout path was accepted")
	}
	if err := os.MkdirAll(filepath.Join(n.home, ".ssh"), 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := n.deliveryCommitExists(context.Background(), repositorywire.DeliveryEvidenceParams{
		Commit: repositorywire.CommitOID(sha), Cwd: filepath.Join(n.home, ".ssh"),
	}); err == nil {
		t.Fatal("sensitive checkout path was accepted")
	}
	homeRepo := &Node{home: dir}
	tildeResult, err := homeRepo.deliveryCommitExists(context.Background(), repositorywire.DeliveryEvidenceParams{
		Commit: repositorywire.CommitOID(sha), Cwd: "~",
	})
	if err != nil || !tildeResult.Exists || string(tildeResult.FullSHA) != sha {
		t.Fatalf("tilde home checkout = %+v, %v", tildeResult, err)
	}
}

func TestDeliveryVerifierInputHasNoCommand(t *testing.T) {
	raw, err := marshalDeliveryVerifierInput("example/project", testDeliverySHA)
	if err != nil {
		t.Fatal(err)
	}
	text := string(raw)
	for _, want := range []string{`"version":1`, `"repository":"example/project"`, `"commit":"` + testDeliverySHA + `"`} {
		if !strings.Contains(text, want) {
			t.Fatalf("input %s missing %s", text, want)
		}
	}
	if strings.Contains(text, "command") || strings.Contains(text, "cwd") {
		t.Fatalf("verifier input carries execution authority: %s", text)
	}
}

func writeDeliveryScript(t *testing.T, dir, name, body string) string {
	t.Helper()
	if resolved, err := filepath.EvalSymlinks(dir); err == nil {
		dir = resolved
	}
	_ = os.Chmod(dir, 0o700)
	path := filepath.Join(dir, name)
	if strings.HasPrefix(body, "#!") {
		return fakeexe.Write(t, path, body) // <name>.exe on Windows (#32726)
	}
	if err := os.WriteFile(path, []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
	return path
}

func runTestGit(t *testing.T, dir string, args ...string) {
	t.Helper()
	runTestGitOutput(t, dir, args...)
}

func runTestGitOutput(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %s: %v: %s", strings.Join(args, " "), err, out)
	}
	return string(out)
}
