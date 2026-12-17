//go:build orcaiso

// Package orcaisotest runs a temporary Orca runtime for opt-in integration tests.
//
//persona:layer testkit
package orcaisotest

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/orcart"
	"github.com/nwverse/persona/server/internal/osproc"
)

// Runtime is one isolated Orca server: its temporary root (HOME is root/home), the metadata the client is pinned to,
// the process the test started, Persona's client on it, and a throwaway repository Orca holds as a worktree.
type Runtime struct {
	Root, Home, meta string
	cmd              *exec.Cmd
	exited           chan struct{} // closed once the server this test started has exited
	Client           *orcart.Client
	Repo, Space      string // the repository and its worktree id
}

// Start starts the Orca server PERSONA_ORCA_ISO_SERVER names with a fresh HOME, profile and port, waits until
// it is ready, checks it is the temporary one, and registers a throwaway repository (repo.add). Without the variable,
// or off Linux, the test is skipped.
func Start(t *testing.T) *Runtime {
	t.Helper()
	server := os.Getenv("PERSONA_ORCA_ISO_SERVER")
	if server == "" {
		t.Skip("PERSONA_ORCA_ISO_SERVER is not set: the Orca server install to run in isolation")
	}
	if runtime.GOOS != "linux" {
		t.Skip("the isolation checks read /proc")
	}
	nodes, _ := filepath.Glob(filepath.Join(server, "runtimes", "node-*", "bin", "node"))
	script := filepath.Join(server, "orcad", "orcad-server.js")
	if len(nodes) != 1 {
		t.Fatalf("PERSONA_ORCA_ISO_SERVER: want one runtimes/node-*/bin/node, found %d", len(nodes))
	}
	if _, err := os.Stat(script); err != nil {
		t.Fatalf("PERSONA_ORCA_ISO_SERVER: %v", err)
	}
	// A short root: the server's unix socket lives under it and its path must fit in sun_path.
	root, err := os.MkdirTemp("", "orca-iso-")
	if err != nil {
		t.Fatal(err)
	}
	if root, err = filepath.EvalSymlinks(root); err != nil {
		t.Fatal(err)
	}
	o := &Runtime{Root: root, Home: filepath.Join(root, "home")}
	o.meta = filepath.Join(o.Home, ".local", "share", "Orca", "orca-runtime.json")
	t.Cleanup(func() { o.stop(t) })
	for _, d := range []string{filepath.Join(o.Home, ".config"), filepath.Join(o.Home, ".local", "share"), filepath.Join(o.Home, ".local", "state")} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	logFile, err := os.Create(filepath.Join(root, "serve.log"))
	if err != nil {
		t.Fatal(err)
	}
	defer logFile.Close()
	o.cmd = exec.Command(nodes[0], script, "--bind", "127.0.0.1", "--port", strconv.Itoa(freeLoopbackPort(t)), "--no-pairing", "--refuse-public")
	o.cmd.Dir = o.Home
	// An environment of its own: no ORCA_* variable of the user's Orca, no HOME or XDG directory of theirs.
	o.cmd.Env = []string{"PATH=/usr/bin:/bin", "HOME=" + o.Home, "USER=" + os.Getenv("USER"), "LANG=C.UTF-8", "SHELL=/bin/bash",
		"XDG_CONFIG_HOME=" + filepath.Join(o.Home, ".config"), "XDG_DATA_HOME=" + filepath.Join(o.Home, ".local", "share"),
		"XDG_STATE_HOME=" + filepath.Join(o.Home, ".local", "state"), "ORCA_USER_DATA_PATH=" + filepath.Join(o.Home, ".config", "orca"),
		"GIT_CONFIG_NOSYSTEM=1"}
	o.cmd.Stdout, o.cmd.Stderr = logFile, logFile
	if err := o.cmd.Start(); err != nil {
		t.Fatal(err)
	}
	o.exited = make(chan struct{})
	go func() { _ = o.cmd.Wait(); close(o.exited) }()
	ready := func() bool {
		b, _ := os.ReadFile(filepath.Join(root, "serve.log"))
		_, err := os.Stat(o.meta)
		return bytes.Contains(b, []byte("Orca server ready")) && err == nil
	}
	for deadline := time.Now().Add(90 * time.Second); !ready(); {
		if time.Now().After(deadline) {
			t.Fatal("timed out waiting for the isolated Orca server ready")
		}
		time.Sleep(20 * time.Millisecond) // sleep-ok: bounded poll for the isolated Orca server readiness
	}
	// Anything in the test process that looks Orca up by ORCA_USER_DATA_PATH (TestMain points it at nothing) finds the
	// temporary runtime.
	t.Setenv("ORCA_USER_DATA_PATH", filepath.Dir(o.meta))
	o.Client = &orcart.Client{MetaPath: o.meta, Log: t.Logf}
	o.guard(t)

	o.Repo = filepath.Join(root, "proj")
	o.Git(t, root, "init", "-q", "-b", "main", o.Repo)
	if err := os.WriteFile(filepath.Join(o.Repo, "README.md"), []byte("isolated\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	o.Git(t, o.Repo, "add", "README.md")
	o.Git(t, o.Repo, "commit", "-q", "-m", "first")
	ctx := Context(t)
	if err := o.Client.RepoAdd(ctx, o.Repo, "git"); err != nil {
		t.Fatalf("repo.add: %v", err)
	}
	trees, err := o.Client.AllWorktrees(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, w := range trees {
		resolved, _ := filepath.EvalSymlinks(filepath.Clean(w.Path))
		if (w.HostID == "" || w.HostID == "local") && resolved == o.Repo {
			o.Space = w.WorktreeID
		}
	}
	if o.Space == "" {
		t.Fatalf("repo.add made no worktree for the repository (%d worktrees)", len(trees))
	}
	return o
}

// guard refuses to go on unless the client talks to the temporary runtime (checkMeta), and the runtime that answers is
// the one the metadata names.
func (o *Runtime) guard(t *testing.T) {
	t.Helper()
	runtimeID, err := o.checkMeta()
	if err != nil {
		t.Fatal(err)
	}
	st, err := o.Client.Probe(Context(t))
	if err != nil {
		t.Fatalf("status.get: %v", err)
	}
	if id := o.Client.RuntimeID(); runtimeID != "" && id != "" && id != runtimeID {
		t.Fatalf("refusing: runtime %s answered, the metadata names %s", id, runtimeID)
	}
	t.Logf("isolated Orca %s, runtime protocol %d", st.AppVersion, st.RuntimeProtocolVersion)
}

// checkMeta is why the metadata the client is pinned to is not the temporary runtime's, nil when it is: it must be
// under the temporary root and not under the real home, every local socket it lists (what the client dials) must be
// under the temporary root, and a process it names must be the server this test started or have the temporary HOME.
// It returns the runtime id the metadata names.
func (o *Runtime) checkMeta() (string, error) {
	under := func(path, dir string) bool {
		return strings.HasPrefix(filepath.Clean(path), dir+string(filepath.Separator))
	}
	if !under(o.meta, o.Root) {
		return "", fmt.Errorf("refusing: the metadata %s is not under the temporary root", o.meta)
	}
	if real, err := os.UserHomeDir(); err == nil && real != "" && real != "/" && under(o.meta, real) {
		return "", fmt.Errorf("refusing: the metadata %s is under the real home", o.meta)
	}
	b, err := os.ReadFile(o.meta)
	if err != nil {
		return "", fmt.Errorf("refusing: %w", err)
	}
	var m struct {
		PID        int    `json:"pid"`
		RuntimeID  string `json:"runtimeId"`
		Transports []struct {
			Kind     string `json:"kind"`
			Endpoint string `json:"endpoint"`
		} `json:"transports"`
	}
	if err := json.Unmarshal(b, &m); err != nil {
		return "", fmt.Errorf("refusing: the metadata does not read: %w", err)
	}
	local := 0
	for _, tr := range m.Transports {
		if tr.Kind != "unix" {
			continue
		}
		local++
		if !under(tr.Endpoint, o.Root) {
			return "", fmt.Errorf("refusing: the metadata's socket %s is not under the temporary root", tr.Endpoint)
		}
	}
	if local == 0 {
		return "", errors.New("refusing: the metadata lists no local socket")
	}
	if m.PID != 0 && (o.cmd == nil || m.PID != o.cmd.Process.Pid) && !o.Owns(m.PID) {
		return "", fmt.Errorf("refusing: the metadata names pid %d, not a process of the temporary HOME", m.PID)
	}
	return m.RuntimeID, nil
}

// Owns reports whether process pid runs with the temporary HOME (its /proc/<pid>/environ holds exactly HOME=<home>).
func (o *Runtime) Owns(pid int) bool {
	b, err := os.ReadFile(filepath.Join("/proc", strconv.Itoa(pid), "environ"))
	if err != nil {
		return false
	}
	return slices.Contains(strings.Split(string(b), "\x00"), "HOME="+o.Home)
}

// processes are the PIDs of every process with the temporary HOME, this test's own process aside.
func (o *Runtime) processes() []int {
	entries, _ := os.ReadDir("/proc")
	var out []int
	for _, e := range entries {
		if pid, err := strconv.Atoi(e.Name()); err == nil && pid != os.Getpid() && o.Owns(pid) {
			out = append(out, pid)
		}
	}
	return out
}

// stop ends the server this test started and every process with its temporary HOME (the terminal daemon, the shells,
// what ran in them), each by PID after checking its environment again, never by name; it fails the test when one is
// left. Then it removes the temporary root.
func (o *Runtime) stop(t *testing.T) {
	t.Helper()
	running := func() bool {
		if o.exited == nil {
			return false
		}
		select {
		case <-o.exited:
			return false
		default:
			return true
		}
	}
	for _, sig := range []syscall.Signal{syscall.SIGTERM, syscall.SIGKILL} {
		pids := o.processes()
		if running() && !slices.Contains(pids, o.cmd.Process.Pid) {
			pids = append(pids, o.cmd.Process.Pid) // the server itself, by the PID it was started with
		}
		if len(pids) == 0 {
			break
		}
		for _, pid := range pids {
			if running() && pid == o.cmd.Process.Pid || o.Owns(pid) {
				_ = syscall.Kill(pid, sig)
			}
		}
		for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline) && (running() || len(o.processes()) > 0); {
			time.Sleep(100 * time.Millisecond) // sleep-ok: polls for the processes to exit, bounded by the deadline
		}
	}
	if left := o.processes(); len(left) > 0 || running() {
		t.Errorf("processes of the temporary HOME still running: %v (the server: %v)", left, running())
	}
	if t.Failed() {
		if b, err := os.ReadFile(filepath.Join(o.Root, "serve.log")); err == nil {
			lines := strings.Split(strings.TrimRight(string(b), "\n"), "\n")
			t.Logf("the server's log, its end:\n%s", strings.Join(lines[max(0, len(lines)-40):], "\n"))
		}
	}
	_ = os.RemoveAll(o.Root)
}

func freeLoopbackPort(t *testing.T) int {
	t.Helper()
	l, err := osproc.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	return l.Addr().(*net.TCPAddr).Port
}

func Context(t *testing.T) context.Context {
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	t.Cleanup(cancel)
	return ctx
}

// Git runs git in dir with only the temporary HOME's configuration and a placeholder identity.
func (o *Runtime) Git(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = []string{"PATH=/usr/bin:/bin", "HOME=" + o.Home, "GIT_CONFIG_NOSYSTEM=1", "GIT_AUTHOR_NAME=Persona Test",
		"GIT_AUTHOR_EMAIL=test@example.com", "GIT_COMMITTER_NAME=Persona Test", "GIT_COMMITTER_EMAIL=test@example.com"}
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return string(out)
}
