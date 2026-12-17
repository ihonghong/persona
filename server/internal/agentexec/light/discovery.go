package light

// Executable discovery for the external companion CLIs (Kiro, OpenCode). The search order mirrors each CLI's own
// conventions: an explicit *_BIN environment variable, PATH, then the installer and system directories. These are pure
// file-system searches; the node keeps the overridable package vars the supervision loops and tests use.

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
)

// FindKiroExecutable finds an installed `kiro-cli` without spawning a login shell: PERSONA_KIRO_BIN or KIRO_BIN
// (the companion's own variable), PATH, then the installer's and the usual system directories.
func FindKiroExecutable(systemDirs []string, home string) string {
	for _, envKey := range []string{"PERSONA_KIRO_BIN", "KIRO_BIN"} {
		if p := strings.TrimSpace(os.Getenv(envKey)); p != "" {
			if IsExecutableFile(p) {
				return p
			}
			if looked, err := exec.LookPath(p); err == nil {
				return looked
			}
		}
	}
	bin := "kiro-cli"
	if runtime.GOOS == "windows" {
		bin = "kiro-cli.exe"
	}
	if p, err := exec.LookPath(bin); err == nil {
		return p
	}
	candidates := []string{filepath.Join(home, ".local", "bin", bin)}
	if runtime.GOOS == "windows" {
		if local := os.Getenv("LOCALAPPDATA"); local != "" {
			candidates = append(candidates, filepath.Join(local, "Programs", "kiro-cli", bin))
		}
	}
	for _, dir := range systemDirs {
		candidates = append(candidates, filepath.Join(dir, bin))
	}
	for _, p := range candidates {
		if IsExecutableFile(p) {
			return p
		}
	}
	return ""
}

// FindOpencodeExecutable finds an installed `opencode` CLI binary without spawning a login shell.
func FindOpencodeExecutable(systemDirs []string, home string) string {
	for _, envKey := range []string{"PERSONA_OPENCODE_BIN", "OPENCODE_BIN"} {
		if p := strings.TrimSpace(os.Getenv(envKey)); p != "" {
			if IsExecutableFile(p) {
				return p
			}
			if looked, err := exec.LookPath(p); err == nil {
				return looked
			}
		}
	}
	bin := "opencode"
	if runtime.GOOS == "windows" {
		bin = "opencode.exe"
	}
	if p, err := exec.LookPath(bin); err == nil {
		return p
	}
	candidates := []string{
		filepath.Join(home, ".local", "bin", bin),
		filepath.Join(home, ".opencode", "bin", bin),
	}
	for _, dir := range systemDirs {
		candidates = append(candidates, filepath.Join(dir, bin))
	}
	candidates = append(candidates,
		filepath.Join(home, ".volta", "bin", bin),
		filepath.Join(home, ".bun", "bin", bin),
	)
	nvmDirs, _ := filepath.Glob(filepath.Join(home, ".nvm", "versions", "node", "*", "bin", bin))
	sort.Sort(sort.Reverse(sort.StringSlice(nvmDirs)))
	candidates = append(candidates, nvmDirs...)
	for _, p := range candidates {
		if IsExecutableFile(p) {
			return p
		}
	}
	return ""
}

// OtherNoReader is the notice for a pane of an agent Persona cannot read.
func OtherNoReader(agent string) string {
	return "Persona 还不能读 " + agent + " 的对话：手机上只能看终端、按键盘"
}

// OtherSessionID is the deterministic fallback row id for a terminal-only pane: the agent and pane, sanitized to the
// id alphabet and clipped to 128 runes.
func OtherSessionID(agent, paneID string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(agent + "-" + paneID) {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9', r == '-', r == '_', r == '.':
			b.WriteRune(r)
		default:
			b.WriteByte('-')
		}
	}
	id := b.String()
	if len(id) > 128 {
		id = id[:128]
	}
	return strings.TrimLeft(id, "-")
}
