package codexstart

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
)

// MacCLIs lists the Codex CLI executables bundled in /Applications, preferring
// Codex's own bundle then the older ChatGPT bundle. stat is injected so tests
// need no real bundles.
func MacCLIs(stat func(string) (os.FileInfo, error)) []string {
	var paths []string
	for _, app := range []string{"/Applications/Codex.app", "/Applications/ChatGPT.app"} {
		if st, err := stat(app); err != nil || !st.IsDir() {
			continue
		}
		resources := filepath.Join(app, "Contents", "Resources")
		relative := []string{"codex", "codex-cli/bin/codex"}
		if filepath.Base(app) == "ChatGPT.app" {
			relative = []string{"codex-cli/bin/codex", "codex"}
		}
		for _, rel := range relative {
			path := filepath.Join(resources, filepath.FromSlash(rel))
			if st, err := stat(path); err == nil && !st.IsDir() && st.Mode().Perm()&0111 != 0 {
				paths = append(paths, path)
			}
		}
	}
	return paths
}

// AppNodeBin is the interpreter directory for the official npm launcher when
// the service has no node on PATH. npm links bin/codex to the script, which
// uses /usr/bin/env node rather than an absolute interpreter path.
func AppNodeBin(cli string) string {
	if runtime.GOOS == "windows" {
		return ""
	}
	if _, err := exec.LookPath("node"); err == nil {
		return ""
	}
	real, err := filepath.EvalSymlinks(cli)
	if err != nil {
		return ""
	}
	prefix, ok := strings.CutSuffix(real, "/lib/node_modules/@openai/codex/bin/codex.js")
	if !ok || !filepath.IsAbs(prefix) {
		return ""
	}
	bin := filepath.Join(prefix, "bin")
	if _, err := exec.LookPath(filepath.Join(bin, "node")); err != nil {
		return ""
	}
	return bin
}
