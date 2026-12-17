//go:build darwin

package cursor

import (
	"context"
	"os/exec"
	"strconv"
	"strings"
)

func agyOpenFiles(ctx context.Context, pid int) ([]string, bool) {
	// Use the absolute /usr/sbin path and honor ctx: a minimal launchd PATH may
	// not contain lsof, and a hung probe must be canceled by the caller timeout.
	out, err := exec.CommandContext(ctx, "/usr/sbin/lsof", "-n", "-P", "-p", strconv.Itoa(pid), "-Fn").Output()
	if err != nil {
		return nil, false
	}
	var files []string
	for line := range strings.SplitSeq(string(out), "\n") {
		if path, ok := strings.CutPrefix(line, "n"); ok {
			files = append(files, path)
		}
	}
	return files, true
}
