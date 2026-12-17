package codexdaemon

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/osproc"
	"github.com/nwverse/persona/server/internal/rpc"
)

// RestartInterval bounds how often one home's daemon may be restarted by healing.
const RestartInterval = time.Minute

// SocketGoneCode is the refusal code for a live daemon whose control socket vanished.
const SocketGoneCode = "codex_daemon_socket_gone"

// SocketGoneMessage is the fixed, actionable refusal for a vanished control socket.
const SocketGoneMessage = "这台电脑上 Codex 的共享 app-server 还在运行，但它的控制 socket（/tmp/codex-daemon-*）已经不在了（多半是 /tmp 被清理过），新开的 Codex 都连不上它。" +
	"在这台电脑上运行 `codex app-server daemon restart` 后再试（会断开挂在它上面的 Codex 会话，会话记录还在，可以恢复）。"

// StableDir returns the first absolute existing directory among dirs, or "". The
// daemon inherits a working directory that survives worktree cleanup.
func StableDir(dirs []string, exists func(string) bool) string {
	for _, dir := range dirs {
		if filepath.IsAbs(dir) && exists(dir) {
			return dir
		}
	}
	return ""
}

// RestartEnv builds the daemon restart environment from the process environment:
// every CODEX_HOME entry is dropped and the chosen home appended last.
func RestartEnv(environ []string, home string) []string {
	out := make([]string, 0, len(environ)+1)
	for _, entry := range environ {
		if !strings.HasPrefix(entry, "CODEX_HOME=") {
			out = append(out, entry)
		}
	}
	return append(out, "CODEX_HOME="+home)
}

// pidRecord is one daemon.pid / app-server.pid JSON row.
type pidRecord struct {
	PID int32 `json:"pid"`
}

// HasLiveDaemonPID reports whether a daemon PID file names a live process of
// this user. Codex writes daemon.pid for a daemon-owned install and
// app-server.pid for standalone installs; the check only informs the hint, since
// Codex verifies process identity for lifecycle operations.
func HasLiveDaemonPID(home string) bool {
	state := filepath.Join(home, "app-server-daemon")
	for _, name := range []string{"daemon.pid", "app-server.pid"} {
		b, err := os.ReadFile(filepath.Join(state, name))
		if err != nil {
			continue
		}
		var record pidRecord
		if json.Unmarshal(b, &record) == nil && osproc.AliveMine(int(record.PID)) {
			return true
		}
	}
	return false
}

// ResolveSocket maps a control alias to the real daemon socket target. The node
// supplies its hardened codexSocketPath (symlink and directory-ownership checks).
type ResolveSocket func(path string) (string, error)

// SocketGone reports a missing control socket target while a daemon PID file
// names a live process of this user. The returned coded error names the fix.
// Without a daemon, a dangling alias or an unrelated socket it returns nil.
func SocketGone(home string, resolve ResolveSocket) error {
	if home == "" {
		return nil
	}
	alias := filepath.Join(home, "app-server-control", "app-server-control.sock")
	st, err := os.Lstat(alias)
	if err != nil || st.Mode()&os.ModeSymlink == 0 {
		return nil // no alias: no 0.163 daemon here, or a plain socket whose absence codex reports itself
	}
	if _, err := resolve(alias); !errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if !HasLiveDaemonPID(home) {
		return nil // no daemon running: codex starts one and makes the socket again
	}
	return &rpc.Error{Code: SocketGoneCode, Message: SocketGoneMessage, Data: json.RawMessage(`{"delivered":"none"}`)}
}
