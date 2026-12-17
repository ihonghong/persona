//go:build darwin

package node

import "github.com/nwverse/persona/server/internal/machineops/local/portscan"

// darwinZombie is the kernel's state of a process that exited and was not reaped yet (sys/proc.h
// SZOMB). The canonical value lives with the portscan table cache; this alias keeps the node's
// other macOS process readers on the same constant.
const darwinZombie = portscan.DarwinZombie

// sysctlProcs is the macOS process table read in-process. The sysctl/argv cache lives in the
// standalone portscan package; the node injects its shared platform argv reader.
func sysctlProcs() (map[int]proc, error) {
	procs, err := portscan.SysctlProcs(updateProcessArgv)
	if err != nil {
		return nil, err
	}
	return fromPortscanProcs(procs), nil
}
