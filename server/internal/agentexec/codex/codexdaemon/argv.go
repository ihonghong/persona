package codexdaemon

import "strings"

// HasRemoteFlag reports whether argv attaches Codex to an app-server of its own
// (--remote), which keeps it off the shared daemon.
func HasRemoteFlag(argv []string) bool {
	for _, w := range argv {
		if w == "--remote" || strings.HasPrefix(w, "--remote=") {
			return true
		}
	}
	return false
}

// OwnProcessFlag names the launcher flag that keeps a Codex run in its own
// process instead of on the shared daemon. remote says whether argv already
// targets a private app-server (which takes precedence); flags is the set of
// config flags Codex treats as private-process switches. "" means none.
func OwnProcessFlag(argv []string, remote bool, flags []string) string {
	if remote {
		return ""
	}
	for _, w := range argv {
		flag, _, _ := strings.Cut(w, "=")
		for _, f := range flags {
			if flag == f {
				return f
			}
		}
	}
	return ""
}

// OnSharedDaemon reports whether a start with argv runs its thread on the
// shared daemon: a plain codex (argv[0] is not Persona's own binary), without a
// flag that keeps it in its own process and not on a --remote app-server.
// ownProcess is the flag OwnProcessFlag found, "" when there is none.
func OnSharedDaemon(argv []string, bin, ownProcess string, remote bool) bool {
	return len(argv) > 0 && argv[0] != bin && ownProcess == "" && !remote
}
