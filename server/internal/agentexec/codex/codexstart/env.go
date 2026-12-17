package codexstart

import (
	"os"
	"path/filepath"
	"strings"
)

// ComposeSeedEnv builds the environment for a short-lived app-server seed
// process: the node's filtered base environment, any extra environment entries
// (whose keys are first removed from the base), and the selected CODEX_HOME.
func ComposeSeedEnv(baseEnv, extraEnv []string, home string) []string {
	env := baseEnv
	if len(extraEnv) > 0 {
		var clear []string
		for _, kv := range extraEnv {
			if k, _, ok := strings.Cut(kv, "="); ok && k != "" {
				clear = append(clear, k)
			}
		}
		env = append(withoutEnvKeys(env, clear), extraEnv...)
	}
	return append(withoutEnvKeys(env, []string{"CODEX_HOME"}), "CODEX_HOME="+home)
}

// WithAppNodeBin appends the npm launcher's node interpreter directory to
// PATH when the service has no node on PATH and the launcher is the official
// npm codex.js. It returns env unchanged when no directory is needed.
func WithAppNodeBin(env []string, cli string) []string {
	bin := AppNodeBin(cli)
	if bin == "" {
		return env
	}
	path := EnvValue(env, "PATH")
	path = AppendPathDir(path, bin)
	return append(withoutEnvKeys(env, []string{"PATH"}), "PATH="+path)
}

// EnvValue returns the value of key in an environment slice, "" when absent.
func EnvValue(env []string, key string) string {
	for _, kv := range env {
		if strings.HasPrefix(kv, key+"=") {
			return kv[len(key)+1:]
		}
	}
	return ""
}

// AppendPathDir appends dir to a PATH list unless an equivalent entry exists.
func AppendPathDir(path, dir string) string {
	list := filepath.SplitList(path)
	for _, p := range list {
		if p != "" && filepath.Clean(p) == dir {
			return path
		}
	}
	return strings.Join(append(list, dir), string(os.PathListSeparator))
}

// withoutEnvKeys clones environ dropping the named keys. A trailing "*" marks
// a prefix match, matching the node's shared environment helper.
func withoutEnvKeys(environ, keys []string) []string {
	out := make([]string, 0, len(environ))
	for _, kv := range environ {
		key, _, _ := strings.Cut(kv, "=")
		drop := false
		for _, k := range keys {
			if p, ok := strings.CutSuffix(k, "*"); ok {
				if strings.HasPrefix(key, p) {
					drop = true
					break
				}
			}
			if key == k {
				drop = true
				break
			}
		}
		if !drop {
			out = append(out, kv)
		}
	}
	return out
}
