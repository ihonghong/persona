//go:build windows

package node

import "github.com/nwverse/persona/server/internal/machineops/local/portscan"

// winProcs is the process table from a Toolhelp snapshot. The implementation lives in the
// standalone portscan package; this wrapper keeps the node scan and tests on the node proc type.
func winProcs() (map[int]proc, error) {
	procs, err := portscan.WinProcs()
	if err != nil {
		return nil, err
	}
	return fromPortscanProcs(procs), nil
}

// winListeners are the listening TCP sockets of the owned panes' processes.
func winListeners(owners map[int]string, roots map[string][]int, panesOf func(pid int) []string) ([]listener, error) {
	ls, err := portscan.WinListeners(owners, roots, panesOf)
	if err != nil {
		return nil, err
	}
	return fromPortscanListeners(ls), nil
}
