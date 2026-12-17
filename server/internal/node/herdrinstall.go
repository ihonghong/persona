package node

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nwverse/persona/server/internal/agentexec/termhost"
)

// A machine with no herdr at all (a new computer joined as a service, #2847) had the Agents list's "Start" answer only
// "herdr is not installed", and someone had to log in and install it. The node installs it itself now: herdr's own
// release binary for this OS and CPU, of one pinned version (the one the other computers run, not "latest"),
// checked against the sha256 written here, into ~/.local/bin (no sudo; the node's PATH has it), then starts it as
// before (docs/integrations/engines.md "When herdr is not installed").
//
// Only when the user asked: the "Start" button always may; the node's own starts (at node start, before a start or
// resume) only when hub.json machines[].herdr_autoinstall is true. A download can take minutes on a slow link: it
// goes on in the background, "Start" waits herdrInstallWait for it and else says it is installing; once installed the
// node starts herdr itself, so the Agents list's row goes away on its next read.

// herdrRelease is the herdr the node installs: its version, where each target's binary is and its sha256 (taken
// from the release's assets; GitHub lists the same digests). Tests replace it.
var herdrRelease = struct {
	Version string
	URL     func(version, target string) string
	SHA256  map[string]string // target (linux-x86_64, macos-aarch64, …) → hex sha256
}{
	Version: "0.8.0",
	URL: func(version, target string) string {
		return "https://github.com/herdrdev/herdr/releases/download/v" + version + "/herdr-" + target
	},
	SHA256: map[string]string{
		"linux-x86_64":  "b872ea7e40fa2cb17e857ac9b62b1bf26db7b403c622f5d2f3f5b35f6e9acd28",
		"linux-aarch64": "f647ac66468d9efbc642fe534fb284468f0aea60641606fc008dfc0d82a3ca87",
		"macos-x86_64":  "77cb5afd6c8fcaaaf3bc28e474ec01c209331ad08094e20d7f8aa9b0bb78d649",
		"macos-aarch64": "d53a9f93fccfdfcc55632927bf51002f5add0aa7990bcdf508ffbd84ac658178",
	},
}

// herdrInstallWait is how long "Start" waits for an install before saying it goes on (the hub gives the call 40 s,
// starting the server takes up to herdrReadyWait more); herdrInstallTimeout bounds one install.
var herdrInstallWait, herdrInstallTimeout = 15 * time.Second, 15 * time.Minute

// herdrInstallDir is where it goes; tests replace it.
var herdrInstallDir = func() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, ".local", "bin"), nil
}

// errHerdrInstalling: "Start" waited and the download still runs; the node starts herdr when it is done.
var errHerdrInstalling = errors.New("正在安装 herdr " + herdrRelease.Version + "（从 GitHub 下载），装好后会自动启动，稍等一会儿再看")

// herdrInstaller is the node's state of installing herdr: one install at a time, the ones asking meanwhile wait for
// it.
type herdrInstaller struct {
	auto atomic.Bool // hub.json machines[].herdr_autoinstall: the node's own starts may install too
	mu   sync.Mutex
	done chan struct{}  // the install running, nil when none
	err  error          // the last one's
	bg   sync.WaitGroup // the background installs, start included (tests wait for them)
}

// setHerdrAutoinstall is the hub's word (node.configure herdr_autoinstall).
func (n *Node) setHerdrAutoinstall(on bool) { n.hinstall.auto.Store(on) }

// herdrInstalling says whether an install runs now and why the last one failed ("" when it did not): herdr.server.status.
func (n *Node) herdrInstalling() (bool, string) {
	n.hinstall.mu.Lock()
	defer n.hinstall.mu.Unlock()
	msg := ""
	if n.hinstall.err != nil {
		msg = n.hinstall.err.Error()
	}
	return n.hinstall.done != nil, msg
}

// startOrInstallHerdr is startHerdr, and when herdr is not installed and install says it may, installs it and
// starts it then.
func (n *Node) startOrInstallHerdr(ctx context.Context, h *herdrHost, why string, install bool) error {
	err := n.startHerdr(ctx, h, why)
	if !install || !errors.Is(err, errHerdrNotInstalled) {
		return err
	}
	if err := n.installHerdrFor(ctx, h); err != nil {
		return err
	}
	return n.startHerdr(ctx, h, why)
}

// installHerdrFor installs herdr unless it is there (then nil at once), waiting at most herdrInstallWait:
// errHerdrInstalling when it still runs then, the install's error when it failed. The install itself goes on
// with the node (not the asking call) and starts herdr's server for h when it is done.
func (n *Node) installHerdrFor(ctx context.Context, h *herdrHost) error {
	if findHerdr(ctx, h.Client().Bin) != "" {
		return nil
	}
	n.hinstall.mu.Lock()
	done := n.hinstall.done
	if done == nil {
		done = make(chan struct{})
		n.hinstall.done, n.hinstall.err = done, nil
		n.hinstall.bg.Add(1)
		go func() {
			defer n.hinstall.bg.Done()
			n.runHerdrInstall(h, done)
		}()
	}
	n.hinstall.mu.Unlock()
	wait := time.NewTimer(herdrInstallWait)
	defer wait.Stop()
	select {
	case <-done:
		n.hinstall.mu.Lock()
		defer n.hinstall.mu.Unlock()
		return n.hinstall.err
	case <-wait.C:
		return errHerdrInstalling
	case <-ctx.Done():
		return ctx.Err()
	}
}

// runHerdrInstall is the background install: download, check, install, then start the server (for an asker that
// stopped waiting).
func (n *Node) runHerdrInstall(h *herdrHost, done chan struct{}) {
	ctx, cancel := context.WithTimeout(context.Background(), herdrInstallTimeout)
	defer cancel()
	start := time.Now()
	n.logf("herdr: not installed, installing herdr %s", herdrRelease.Version)
	path, err := installHerdr(ctx)
	if err == nil && findHerdr(ctx, h.Client().Bin) == "" {
		err = fmt.Errorf("装好了 %s，可这台电脑上的 Persona 还是找不到 herdr 命令", path)
	}
	if err != nil {
		n.logf("herdr: install failed: %v", err)
	} else {
		n.logf("herdr: installed %s to %s in %s", herdrRelease.Version, path, time.Since(start).Round(time.Second))
	}
	n.hinstall.mu.Lock()
	n.hinstall.err, n.hinstall.done = err, nil
	n.hinstall.mu.Unlock()
	close(done)
	if err == nil {
		if err := n.startHerdr(ctx, h, "herdr was just installed"); err != nil {
			n.logf("herdr: installed but not started: %v", err)
		}
	}
}

// The pinned herdr download/checksum/install mechanics live in the execution
// domain (agentexec/termhost). These wrappers supply the node-owned release
// configuration and test seams; the stateful installer above stays here.
func herdrTarget(goos, goarch string) (string, bool) { return termhost.HerdrTarget(goos, goarch) }

func installHerdr(ctx context.Context) (string, error) {
	return termhost.InstallHerdr(ctx, herdrRelease.Version, herdrRelease.SHA256, herdrRelease.URL,
		herdrInstallDir, herdrInstallTimeout)
}
