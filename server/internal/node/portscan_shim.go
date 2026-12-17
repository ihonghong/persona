package node

import (
	"github.com/nwverse/persona/server/internal/machineops/local/portscan"
)

// The process/port enumeration cores live in machineops/local/portscan. The node root still owns the
// unexported proc/listener shapes many adapter and foreground files use, so these small converters
// keep every existing call site and test on the node types while the implementation is shared.

func toPortscanProcs(in map[int]proc) map[int]portscan.Proc {
	out := make(map[int]portscan.Proc, len(in))
	for pid, p := range in {
		out[pid] = portscan.NewProc(p.ppid, p.tty, p.cmd)
	}
	return out
}

func fromPortscanProcs(in map[int]portscan.Proc) map[int]proc {
	out := make(map[int]proc, len(in))
	for pid, p := range in {
		out[pid] = proc{ppid: p.PPID(), tty: p.TTY(), cmd: p.Cmd()}
	}
	return out
}

func fromPortscanListeners(in []portscan.Listener) []listener {
	out := make([]listener, 0, len(in))
	for _, l := range in {
		out = append(out, listener{pid: l.PID(), port: l.Port(), addr: l.Addr(), cmd: l.Cmd()})
	}
	return out
}
