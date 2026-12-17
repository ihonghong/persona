//go:build linux

package codexrewrite

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// OpenThreadIDs inspects /proc/<pid>/fd for the given PIDs and returns the set
// of Codex thread UUIDs held open under home (via rollout files or
// thread-writer-locks/<uuid>.lock). ok is true when at least one PID's fd table
// could be read.
func OpenThreadIDs(pids []int, home string) (map[string]bool, bool) {
	if len(pids) == 0 || home == "" {
		return nil, false
	}
	homes := normalizedHomesFor(home)
	var out map[string]bool
	readable := false
	for _, pid := range pids {
		if pid <= 0 {
			continue
		}
		fdDir := "/proc/" + strconv.Itoa(pid) + "/fd"
		entries, err := os.ReadDir(fdDir)
		if err != nil {
			continue
		}
		readable = true
		for _, e := range entries {
			target, err := os.Readlink(fdDir + "/" + e.Name())
			if err != nil {
				continue
			}
			target = strings.TrimSuffix(target, " (deleted)")
			if !pathWithinAny(target, homes) {
				continue
			}
			id := threadIDFromPath(target)
			if id == "" {
				continue
			}
			if out == nil {
				out = map[string]bool{}
			}
			out[id] = true
		}
	}
	return out, readable
}

func threadIDFromPath(path string) string {
	if id := RolloutID(path); id != "" {
		return id
	}
	if filepath.Base(filepath.Dir(path)) == "thread-writer-locks" {
		base := filepath.Base(path)
		if id, ok := strings.CutSuffix(base, ".lock"); ok && IsUUID(id) {
			return id
		}
	}
	return ""
}
