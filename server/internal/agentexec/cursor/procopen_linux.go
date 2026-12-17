//go:build linux

package cursor

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// findOpenPaths maps each target path (and its -wal/-shm sidecars) to a PID
// holding it open, scanning /proc.
func findOpenPaths(targets []string, excludePID int) map[string]int {
	if len(targets) == 0 {
		return nil
	}
	wanted := make(map[string]string, len(targets)*3)
	remaining := 0
	for _, raw := range targets {
		if raw == "" {
			continue
		}
		clean := filepath.Clean(raw)
		if _, exists := wanted[clean]; exists {
			continue
		}
		remaining++
		wanted[clean] = clean
		wanted[clean+"-wal"] = clean
		wanted[clean+"-shm"] = clean
	}
	if remaining == 0 {
		return nil
	}
	entries, err := os.ReadDir("/proc")
	if err != nil {
		return nil
	}
	selfPID := os.Getpid()
	found := make(map[string]int, remaining)
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		pid, err := strconv.Atoi(entry.Name())
		if err != nil || pid <= 0 || pid == selfPID || (excludePID > 0 && pid == excludePID) {
			continue
		}
		fdDir := "/proc/" + entry.Name() + "/fd"
		fds, err := os.ReadDir(fdDir)
		if err != nil {
			continue
		}
		for _, fd := range fds {
			target, err := os.Readlink(fdDir + "/" + fd.Name())
			if err != nil {
				continue
			}
			cleanTarget := strings.TrimSuffix(target, " (deleted)")
			if canonical, ok := wanted[cleanTarget]; ok {
				if _, already := found[canonical]; !already {
					found[canonical] = pid
					if len(found) == remaining {
						return found
					}
				}
			}
		}
	}
	return found
}
