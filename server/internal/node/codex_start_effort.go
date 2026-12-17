package node

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/agentexec/codex/codexdiscovery"
	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/shellcmd"
)

// codexProfileKey matches a line that selects a Codex profile (`profile = "…"`, quoted or not), in any table.
var codexProfileKey = codexdiscovery.ProfileKey

// codexOwnEffort is e without an effort the Codex that argv starts in cwd already runs (codexEffortInherited).
func (n *Node) codexOwnEffort(ctx context.Context, argv, pane []string, cwd string, e modelExecution) modelExecution {
	if e.Effort != "" && n.codexEffortInherited(ctx, argv, pane, cwd, e.Effort) {
		e.Effort = ""
	}
	return e
}

// codexEffortInherited: the Codex that argv starts in cwd already runs at effort without the flag. True only when sure:
//   - argv runs codex itself (not a managed launcher), changes no home or shell lookup settings, and would join the shared
//     app-server (no own-process flag, no --remote); a bare codex is not a shell function (#4876);
//   - the codex the pane's shell finds (pane holds the engine's pane variables) is the Codex CLI, not a wrapper script
//     that may set its own CODEX_HOME or profile (codexCLIExecutable);
//   - this node's Codex home sets effort at the top level of config.toml, selects no profile and keeps Codex's own
//     project markers;
//   - no project .codex/config.toml Codex may read for cwd names an effort or a profile.
//
// Between the user's file and a -c override, Codex has only the profile and project layers; its managed layers come
// after both and apply either way (codex-rs config_layer_source.rs).
func (n *Node) codexEffortInherited(ctx context.Context, argv, pane []string, cwd, effort string) bool {
	words := argv
	for len(words) > 0 && shellcmd.AssignRe.MatchString(words[0]) {
		key, _, _ := strings.Cut(words[0], "=")
		switch key {
		case "CODEX_HOME", "HOME", "ZDOTDIR", "SHELL", "PATH", "PWD":
			// These can change which config, executable or shell startup files the pane reads.
			return false
		}
		words = words[1:]
	}
	if len(words) == 0 || filepath.Base(words[0]) != "codex" || codexOnRemote(words) || codexOwnProcess(words) != "" {
		return false
	}
	b, err := os.ReadFile(n.codexConfigPath())
	if err != nil || codexProfileKey.Match(b) || bytes.Contains(b, []byte("project_root_markers")) {
		return false
	}
	if v, _ := tomlTopLevel(string(b))["model_reasoning_effort"].(string); v != effort {
		return false
	}
	dirs := []string{cwd}
	if resolved, err := filepath.EvalSymlinks(cwd); err == nil && resolved != cwd {
		dirs = append(dirs, resolved) // Codex walks up from the directory as the shell resolved it
	}
	for _, dir := range dirs {
		if !n.noProjectEffort(dir) {
			return false
		}
	}
	if runtime.GOOS == "windows" {
		return true
	}
	exe, home, _ := n.codexStartCLI(ctx, words, pane, argv[:len(argv)-len(words)], cwd)
	return exe != "" && sameDir(home, n.codexHome())
}

// codexStartCLI resolves the native executable, home and config override under the same rc files as codex-start.
// Opaque wrappers can change provider, home or permissions before invoking the CLI.
func (n *Node) codexStartCLI(ctx context.Context, words, pane, assignments []string, cwd string) (string, string, string) {
	exe := words[0]
	home := firstNonEmpty(os.Getenv("CODEX_HOME"), n.codexHome())
	configDir := os.Getenv("CODEX_CONFIG_DIR")
	if runtime.GOOS == "windows" {
		path, err := exec.LookPath(exe)
		if err != nil {
			return "", "", ""
		}
		path, _, err = codexStartProgram(path, true, nil)
		if err != nil || !strings.EqualFold(filepath.Ext(path), ".exe") {
			return "", "", ""
		}
		return path, home, configDir
	}
	if exe == "codex" {
		// codex-start preserves a same-name shell function. Its flags are not in argv and may select another effort.
		// Otherwise its shell runs the first codex on its PATH, which the pane's rc files may change.
		ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
		defer cancel()
		shell := codexStartShellProgram()
		cmd := exec.CommandContext(ctx, shell, shellFlag(shell), `
if [ -n "${ZSH_VERSION-}" ]; then
  (( $+functions[codex] )) && exit 0
  p=$(whence -p codex) || exit 0
elif [ -n "${BASH_VERSION-}" ]; then
  builtin declare -F codex >/dev/null && exit 0
  p=$(type -P codex) || exit 0
else
  exit 0
fi
printf '\001persona-codex-unshadowed\001%s\001%s\001%s\001' "$p" "${CODEX_HOME:-$HOME/.codex}" "${CODEX_CONFIG_DIR-}"
`)
		cmd.Dir = cwd
		cmd.Env = append(append(cmd.Environ(), pane...), assignments...)
		cmd.Env = append(cmd.Env, codexStartMarker)
		killGroupOnCancel(cmd)
		out, err := cmd.Output()
		_, found, ok := bytes.Cut(out, []byte("\x01persona-codex-unshadowed\x01"))
		if err != nil || !ok {
			return "", "", ""
		}
		path, rest, ok := bytes.Cut(found, []byte("\x01"))
		if !ok {
			return "", "", ""
		}
		homeBytes, rest, ok := bytes.Cut(rest, []byte("\x01"))
		if !ok {
			return "", "", ""
		}
		configBytes, _, ok := bytes.Cut(rest, []byte("\x01"))
		if !ok {
			return "", "", ""
		}
		exe, home, configDir = string(path), string(homeBytes), string(configBytes)
	}
	if !filepath.IsAbs(exe) {
		exe = filepath.Join(cwd, exe)
	}
	if !codexCLIExecutable(exe) {
		return "", "", ""
	}
	return exe, home, configDir
}

// codexPaneEnv is what a pane of launch's engine holds before its shell reads the rc files, which may choose another
// codex by it: herdr's pane variables and the HERDR_AGENT codex-start runs with.
func codexPaneEnv(launch host.Launcher) []string {
	if _, ok := launch.(*herdrHost); !ok {
		return nil
	}
	return []string{"HERDR_ENV=1", "TERM_PROGRAM=herdr", herdrAgentEnv + "=" + herdrAgentFor(launch, "codex")}
}

// codexCLIExecutable: path is the Codex CLI itself, a native executable, or one of the official launchers
// that only exec it: npm's bin/codex.js, or the /bin/sh shim a desktop app bundles in codex-cli/bin, which execs
// ../CodexCLI.app/Contents/MacOS/codex. The pure identity check lives in codexdiscovery.
func codexCLIExecutable(path string) bool {
	return codexdiscovery.IsCLIExecutable(path)
}

// nativeExecutable: path is a regular file holding a Mach-O or ELF program.
func nativeExecutable(path string) bool {
	return codexdiscovery.IsNativeExecutable(path)
}

// noProjectEffort: none of the project configs Codex may read for dir names an effort or a profile. The pure
// directory walk lives in codexdiscovery; the node supplies this home so the Codex home folder is excluded.
func (n *Node) noProjectEffort(dir string) bool {
	return codexdiscovery.NoProjectEffort(dir, n.codexHome())
}

// codexRootMarker: dir has Codex's default project marker, a .git directory holding HEAD or a .git file (a linked
// worktree or a submodule).
func codexRootMarker(dir string) bool {
	return codexdiscovery.RootMarker(dir)
}
