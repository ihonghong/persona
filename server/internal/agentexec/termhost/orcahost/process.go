package orcahost

import (
	"context"
	"time"

	"github.com/nwverse/persona/server/internal/host"
)

// Process is an agent process in front in one of Orca's terminals.
type Process struct {
	pid   int
	agent string // claude | codex | traex | omp | agy
	cwd   string
	start time.Time // when it started (to the second; zero when unknown)
	birth string    // macOS process identity for a later directory lookup
}

func NewProcess(pid int, agent, cwd string, start time.Time, birth string) Process {
	return Process{pid: pid, agent: agent, cwd: cwd, start: start, birth: birth}
}

// PaneProcesses are the agent processes in front whose ORCA_PANE_KEY is the pane, claude first.
func (h *Host) PaneProcesses(ctx context.Context, pane host.PaneRef) ([]int, error) {
	procs, err := h.local.Processes(ProcessesMaxAge)
	if err != nil {
		return nil, err
	}
	var pids []int
	for _, p := range h.procsIn(procs, pane.ID) {
		pids = append(pids, p.pid)
	}
	return pids, nil
}
