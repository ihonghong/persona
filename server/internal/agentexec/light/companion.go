package light

// Shared local mechanics for the lightweight external companion adapters (Kiro, OpenCode, Paseo): home/pid-file
// reading, executable and Electron detection, the output-line heuristics that extract a bridge's exit reason, log
// line draining and version notes. The RuntimeHost supervision loops and the runtime-package store stay in the node
// because they join the runtime registry and the embedded package writer.

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/lazyre"
	"github.com/nwverse/persona/server/internal/proto"
)

// Home returns the current user's home directory ("" when the OS cannot tell).
func Home() string {
	h, _ := os.UserHomeDir()
	return h
}

// PaseoHome is the Paseo home: PASEO_HOME, else ~/.paseo (as Paseo's own CLI).
func PaseoHome() string {
	if h := strings.TrimSpace(os.Getenv("PASEO_HOME")); h != "" {
		return proto.ExpandHome(h, Home())
	}
	return filepath.Join(Home(), ".paseo")
}

// PidFile is what a running Paseo daemon writes in its home: its process and the address it listens on.
type pidFile struct {
	PID    int    `json:"pid"`
	Listen string `json:"listen"`
}

// ReadPid reads home's paseo.pid (false when Paseo is not running there).
func ReadPid(home string) (PidFile, bool) {
	var p PidFile
	b, err := os.ReadFile(filepath.Join(home, "paseo.pid"))
	if err != nil || json.Unmarshal(b, &p) != nil {
		return PidFile{}, false
	}
	return p, true
}

// Reachable reports whether the Paseo daemon of home answers at the address its paseo.pid gives (a TCP or unix
// connection opens). Only there, as Paseo's own CLI: a default port may be another home's daemon.
func Reachable(ctx context.Context, home string) bool {
	p, ok := ReadPid(home)
	if !ok || p.Listen == "" {
		return false
	}
	listen := p.Listen
	network, addr := "tcp", listen
	if rest, ok := strings.CutPrefix(listen, "unix:"); ok {
		network, addr = "unix", strings.TrimPrefix(rest, "//")
	} else if host, port, err := net.SplitHostPort(listen); err == nil {
		if host == "0.0.0.0" || host == "" {
			host = "127.0.0.1"
		} else if host == "::" {
			host = "::1"
		}
		addr = net.JoinHostPort(host, port)
	}
	d := net.Dialer{Timeout: time.Second}
	c, err := d.DialContext(ctx, network, addr)
	if err != nil {
		return false
	}
	_ = c.Close()
	return true
}

// IsExecutableFile reports whether p is a non-directory file the current user may execute (all platforms on Windows,
// where the permission bits are not meaningful).
func IsExecutableFile(p string) bool {
	st, err := os.Stat(p)
	return err == nil && !st.IsDir() && (st.Mode().Perm()&0o111 != 0 || runtime.GOOS == "windows")
}

// IsNodeBinary reports whether the file is a node (by name), not an app binary that runs as node only with
// ELECTRON_RUN_AS_NODE.
func IsNodeBinary(path string) bool {
	b := strings.ToLower(filepath.Base(path))
	return b == "node" || b == "node.exe" || strings.HasPrefix(b, "node-") || strings.HasPrefix(b, "nodejs")
}

// DirExists reports whether p is an existing directory.
func DirExists(p string) bool {
	st, err := os.Stat(p)
	return err == nil && st.IsDir()
}

// IsElectronApp reports whether the file is an Electron app's binary, which runs as Node.js with
// ELECTRON_RUN_AS_NODE, told by what every Electron app ships: on a Mac, Electron's framework in the app bundle the
// file is in (the app's own binary or one of its helpers inside it), elsewhere the app's resources/app.asar (or
// resources/app) beside it.
func IsElectronApp(path string) bool {
	dir := filepath.Dir(path)
	if st, err := os.Stat(filepath.Join(dir, "resources", "app.asar")); err == nil && !st.IsDir() {
		return true
	}
	if DirExists(filepath.Join(dir, "resources", "app")) {
		return true
	}
	for d := dir; ; d = filepath.Dir(d) {
		if filepath.Base(d) == "Contents" && strings.HasSuffix(filepath.Dir(d), ".app") &&
			DirExists(filepath.Join(d, "Frameworks", "Electron Framework.framework")) {
			return true
		}
		if filepath.Dir(d) == d {
			return false
		}
	}
}

// AppPaths are where Paseo's desktop app keeps its binary on a Mac (the system's Applications folder, then the
// user's); nothing elsewhere. The app runs its daemon on that binary as Node.js.
func AppPaths(goos, home string) []string {
	if goos != "darwin" {
		return nil
	}
	const bin = "Paseo.app/Contents/MacOS/Paseo"
	return []string{filepath.Join("/Applications", bin), filepath.Join(home, "Applications", bin)}
}

// BridgeDisabled reports whether the named PERSONA_BUILTIN_* kill switch disables the built-in companion.
func BridgeDisabled(envKey string) bool {
	v := strings.TrimSpace(strings.ToLower(os.Getenv(envKey)))
	return v == "0" || v == "false" || v == "no" || v == "off"
}

// nodeErrorHead is the first line of an error as Node.js prints one it was not given to handle ("SyntaxError: …",
// "Error [ERR_MODULE_NOT_FOUND]: …", "DOMException [AbortError]: …"), and as the bridge prints one ("uncaught: Error:
// …", bridge.mjs).
var nodeErrorHead = lazyre.New(`^(uncaught: )?[A-Z]?\w*(Error|Exception)( \[\w+\])?: `)

// BridgeNoise reports whether a bridge output line says nothing of why it stopped: blank, a stack frame, the source
// line and caret Node.js shows above an error, the properties it shows after one, and its version and hint below.
func BridgeNoise(line string) bool {
	t := strings.TrimSpace(line)
	return t == "" || strings.HasPrefix(t, "at ") || strings.Trim(t, "^ ") == "" || t == "{" || t == "}" ||
		strings.HasPrefix(t, "Node.js v") || strings.HasPrefix(t, "(Use `node --trace") ||
		strings.HasPrefix(line, "  ") && strings.Contains(t, ": ") && !nodeErrorHead.MatchString(t)
}

// BridgeErrorLines is what a bridge that exited said about it: the last error it printed (nodeErrorHead) with the
// rest of that error's message (up to three lines in all, the stack left out), else its last line that is not noise;
// "" when it printed nothing else. Clipped for a note.
func BridgeErrorLines(lines []string) string {
	for i := len(lines) - 1; i >= 0; i-- {
		if !nodeErrorHead.MatchString(lines[i]) {
			continue
		}
		said := []string{strings.TrimSpace(lines[i])}
		for _, l := range lines[i+1:] {
			if len(said) == 3 || BridgeNoise(l) {
				break
			}
			said = append(said, strings.TrimSpace(l))
		}
		return ClipNote(strings.Join(said, " "))
	}
	for i := len(lines) - 1; i >= 0; i-- {
		if !BridgeNoise(lines[i]) {
			return ClipNote(strings.TrimSpace(lines[i]))
		}
	}
	return ""
}

// LastBridgeLine is the last line a running bridge printed, clipped for a note ("" before it printed any).
func LastBridgeLine(lines []string) string {
	for i := len(lines) - 1; i >= 0; i-- {
		if t := strings.TrimSpace(lines[i]); t != "" {
			return ClipNote(t)
		}
	}
	return ""
}

// ClipNote cuts s to what a note under an engine shows (the apps show one line, the web the rest on hover).
func ClipNote(s string) string {
	const most = 300
	if r := []rune(s); len(r) > most {
		return string(r[:most]) + "…"
	}
	return s
}

// LogLines hands each line of r to f (long lines cut), until r ends. A line longer than the buffer is cut too and
// its rest dropped, and the lines after it still come: nothing else reads r, and a program whose log nobody reads
// is stuck on its next write once the pipe is full (#3959).
func LogLines(r io.Reader, f func(string)) {
	br := bufio.NewReaderSize(r, 64<<10)
	for {
		b, err := br.ReadSlice('\n')
		line := strings.TrimRight(string(b), "\r\n") // copied: the next read reuses b
		long := errors.Is(err, bufio.ErrBufferFull)
		for errors.Is(err, bufio.ErrBufferFull) {
			_, err = br.ReadSlice('\n')
		}
		if len(b) > 0 {
			if long || len(line) > 2000 {
				line = line[:min(len(line), 2000)] + "…"
			}
			f(line)
		}
		if err != nil {
			return
		}
	}
}

// MinPaseoVersion is the oldest Paseo Persona is tested with.
var MinPaseoVersion = [3]int{0, 15, 0}

// VersionAtLeast reports whether version v ("2.1.318", "2.1.0-beta") is min or later; false when it is not one.
func VersionAtLeast(v string, min [3]int) bool {
	parts := strings.SplitN(strings.SplitN(v, "-", 2)[0], ".", 3)
	if len(parts) != 3 {
		return false
	}
	for i, p := range parts {
		n, err := strconv.Atoi(p)
		if err != nil {
			return false
		}
		if n != min[i] {
			return n > min[i]
		}
	}
	return true
}

// PaseoVersionNote is node.info's note on a Paseo of version v: one asking to update it when v is older than
// MinPaseoVersion, "" for a newer one or a version it cannot read.
func PaseoVersionNote(v string) string {
	if !VersionAtLeast(v, [3]int{}) || VersionAtLeast(v, MinPaseoVersion) {
		return ""
	}
	least := fmt.Sprintf("%d.%d.%d", MinPaseoVersion[0], MinPaseoVersion[1], MinPaseoVersion[2])
	return i18n.T(i18n.Default, "node-engine.paseo_outdated", i18n.Args{"version": v, "minimum": least})
}
