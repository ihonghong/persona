package termhost

import (
	"context"
	"os"
	"strconv"
)

func OrcaShellMatchesTerminal(pid int, pane string) bool {
	env, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/environ")
	return err == nil && OrcaCloseEnvMatches(string(env), pane)
}

func OrcaCloseForeground(pid int) bool {
	stat, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat")
	return err == nil && OrcaProcInFront(string(stat))
}

func OrcaCloseCwd(_ context.Context, pid int) string {
	cwd, _ := os.Readlink("/proc/" + strconv.Itoa(pid) + "/cwd")
	return cwd
}
