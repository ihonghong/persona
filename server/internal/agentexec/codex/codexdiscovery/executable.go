package codexdiscovery

import (
	"bytes"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/nwverse/persona/server/internal/lazyre"
)

// ProfileKey matches a line that selects a Codex profile (`profile = "…"`, quoted or not), in any table.
var ProfileKey = lazyre.New(`(?m)^[ \t]*"?profile"?[ \t]*=`)

// IsCodexExecutablePath reports whether path is an absolute Codex binary name: an exact
// "codex" or a prefixed "codex-*"/"codex_*".
func IsCodexExecutablePath(path string) bool {
	if !filepath.IsAbs(path) {
		return false
	}
	name := ProgName(path)
	return name == "codex" || strings.HasPrefix(name, "codex-") || strings.HasPrefix(name, "codex_")
}

// ScriptInArgv returns an absolute Codex script an interpreter wrapper (sh/node/bun/…)
// invokes, or "" when argv is not such a wrapper or the script is not a Codex entrypoint.
func ScriptInArgv(argv []string) string {
	if len(argv) < 2 {
		return ""
	}
	switch ProgName(argv[0]) {
	case "sh", "bash", "zsh", "dash", "ash", "ksh", "node", "bun":
	default:
		return ""
	}
	var script string
	for _, arg := range argv[1:] {
		if arg == "--" {
			continue
		}
		if strings.HasPrefix(arg, "-") {
			if arg == "-c" || arg == "-e" || arg == "--eval" || arg == "-p" || arg == "--print" {
				return ""
			}
			continue
		}
		script = arg
		break
	}
	if !filepath.IsAbs(script) {
		return ""
	}
	if !IsCodexExecutablePath(script) && !strings.EqualFold(filepath.Base(script), "codex.js") {
		return ""
	}
	st, err := os.Stat(script)
	if err != nil || !st.Mode().IsRegular() {
		return ""
	}
	return script
}

// ExecPathReader reads the executable path of one process id.
type ExecPathReader func(pid int) string

// ArgvReader reads the argv of one process id.
type ArgvReader func(pid int) ([]string, error)

// ExecutableOfPIDs picks the running Codex executable from a pane's foreground PIDs: an
// exact "codex" binary first, then a prefixed binary ("codex-*", "codex_*"), else an
// interpreter wrapper whose script is codex (or codex.js). Unrelated programs (shells,
// editors, child tools) are skipped so `--version` is never run on an arbitrary process.
func ExecutableOfPIDs(pids []int, readExec ExecPathReader, readArgv ArgvReader) (int, string) {
	type readable struct {
		pid int
		exe string
	}
	var prefixed readable
	var seen []readable
	for _, pid := range pids {
		if pid <= 0 {
			continue
		}
		exe := readExec(pid)
		if exe == "" {
			continue
		}
		if filepath.IsAbs(exe) && ProgName(exe) == "codex" {
			return pid, exe
		}
		if prefixed.exe == "" && IsCodexExecutablePath(exe) {
			prefixed = readable{pid: pid, exe: exe}
		}
		seen = append(seen, readable{pid: pid, exe: exe})
	}
	if prefixed.exe != "" {
		return prefixed.pid, prefixed.exe
	}
	for _, p := range seen {
		args, err := readArgv(p.pid)
		if err != nil {
			continue
		}
		if script := ScriptInArgv(args); script != "" {
			return p.pid, script
		}
	}
	return 0, ""
}

// IsNativeExecutable reports whether path is a regular file holding a Mach-O or ELF program.
func IsNativeExecutable(path string) bool {
	f, err := os.Open(path)
	if err != nil {
		return false
	}
	defer f.Close()
	if st, err := f.Stat(); err != nil || !st.Mode().IsRegular() {
		return false
	}
	var magic [4]byte
	if _, err := io.ReadFull(f, magic[:]); err != nil {
		return false
	}
	switch string(magic[:]) {
	case "\x7fELF",
		"\xfe\xed\xfa\xce", "\xce\xfa\xed\xfe", "\xfe\xed\xfa\xcf", "\xcf\xfa\xed\xfe", // Mach-O, 32 and 64 bit
		"\xca\xfe\xba\xbe", "\xca\xfe\xba\xbf": // universal
		return true
	}
	return false
}

// IsCLIExecutable reports whether path is the Codex CLI itself, a native executable, or one
// of the official launchers that only exec it: npm's bin/codex.js, or the /bin/sh shim a
// desktop app bundles in codex-cli/bin, which execs ../CodexCLI.app/Contents/MacOS/codex.
// Leaving that shim out would take every start through it off the shared app-server (#4860).
// Any other script may set its own CODEX_HOME or profile (#10432).
func IsCLIExecutable(path string) bool {
	real, err := filepath.EvalSymlinks(path)
	if err != nil {
		return false
	}
	if IsNativeExecutable(real) {
		return true
	}
	if strings.HasSuffix(filepath.ToSlash(real), "/node_modules/@openai/codex/bin/codex.js") {
		return true
	}
	bin := filepath.Dir(real)
	if filepath.Base(real) != "codex" || filepath.Base(bin) != "bin" || filepath.Base(filepath.Dir(bin)) != "codex-cli" {
		return false
	}
	st, err := os.Stat(real)
	if err != nil || st.Size() > 4096 {
		return false
	}
	b, err := os.ReadFile(real)
	return err == nil && bytes.HasPrefix(b, []byte("#!/bin/sh\n")) &&
		bytes.Contains(b, []byte("/../CodexCLI.app/Contents/MacOS/codex\" \"$@\"")) &&
		!bytes.Contains(b, []byte("CODEX_HOME")) && !bytes.Contains(b, []byte("profile")) &&
		IsNativeExecutable(filepath.Join(filepath.Dir(bin), "CodexCLI.app", "Contents", "MacOS", "codex"))
}

// RootMarker reports whether dir has Codex's default project marker: a .git directory
// holding HEAD, or a .git file (a linked worktree or a submodule).
func RootMarker(dir string) bool {
	git := filepath.Join(dir, ".git")
	st, err := os.Stat(git)
	if err != nil {
		return false
	}
	if !st.IsDir() {
		return true
	}
	_, err = os.Stat(filepath.Join(git, "HEAD"))
	return err == nil
}

// sameDir reports whether two paths name the same directory (lexical equality or same inode).
func sameDir(a, b string) bool {
	if filepath.Clean(a) == filepath.Clean(b) {
		return true
	}
	x, err := os.Stat(a)
	if err != nil {
		return false
	}
	y, err := os.Stat(b)
	return err == nil && os.SameFile(x, y)
}

// NoProjectEffort reports whether none of the project configs Codex may read for dir names an
// effort or a profile. Codex reads .codex/config.toml in dir and each directory above it up to
// the project's root (the nearest one holding a .git), leaving out the Codex home's own folder
// (codex-rs config/src/loader/mod.rs, discover_project_layers). Without a root Codex reads dir's
// alone; this then looks at every directory above too, which can only keep the flag more often.
// A file that cannot be read counts as naming one.
func NoProjectEffort(dir, home string) bool {
	for d := filepath.Clean(dir); ; d = filepath.Dir(d) {
		if dot := filepath.Join(d, ".codex"); !sameDir(dot, home) {
			b, err := os.ReadFile(filepath.Join(dot, "config.toml"))
			switch {
			case err == nil && (bytes.Contains(b, []byte("model_reasoning_effort")) || ProfileKey.Match(b)):
				return false
			case err != nil && !errors.Is(err, os.ErrNotExist) && !errors.Is(err, syscall.ENOTDIR):
				return false
			}
		}
		if RootMarker(d) || filepath.Dir(d) == d {
			return true
		}
	}
}
