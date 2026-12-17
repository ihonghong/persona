//go:build linux

package node

import "github.com/nwverse/persona/server/internal/machineops/local/portscan"

// procfsProcs lists processes from <root>/<pid>/stat. The implementation lives in the standalone
// portscan package; this wrapper keeps the node test and call sites on the node proc type.
func procfsProcs(root string) (map[int]proc, error) {
	procs, err := portscan.ProcfsProcs(root)
	if err != nil {
		return nil, err
	}
	return fromPortscanProcs(procs), nil
}
