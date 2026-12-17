//go:build linux || darwin

package codextakeover

import (
	"context"
	"os"
	"os/exec"
	"runtime"
	"strconv"
	"time"

	"github.com/nwverse/persona/server/internal/agentexec/codex/codexdiscovery"
)

// ReadWriterProcess reads one writer process's environment and classifies its
// terminal attachments. Linux reads /proc/<pid>/environ; macOS falls back to
// `ps -E`, which prints the environment for the single pid. It returns the
// discovery Process (the node maps it to its connection-scoped shape).
func ReadWriterProcess(pid int) (codexdiscovery.Process, bool) {
	if pid <= 1 {
		return codexdiscovery.Process{}, false
	}
	var raw []byte
	var err error
	if runtime.GOOS == "linux" {
		raw, err = os.ReadFile("/proc/" + strconv.Itoa(pid) + "/environ")
		if err != nil || len(raw) > 1<<20 {
			return codexdiscovery.Process{}, false
		}
	} else {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		raw, err = exec.CommandContext(ctx, "ps", "-E", "-ww", "-o", "command=", "-p", strconv.Itoa(pid)).Output()
		cancel()
		if err != nil || len(raw) == 0 {
			return codexdiscovery.Process{}, false
		}
	}
	return codexdiscovery.ParseArgs(pid, []string{"codex"}, string(raw))
}
