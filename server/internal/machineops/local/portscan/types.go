// Package portscan enumerates the processes and listening TCP sockets of the machine this process
// runs on. It is the standalone local core behind the node's port sweep: Linux reads /proc, macOS
// uses kern.proc sysctls plus lsof/ps, and Windows uses a Toolhelp snapshot and GetExtendedTcpTable.
//
// The package has no session or node state; callers own scheduling, caching and pane attribution.
//
//persona:layer application
package portscan

// Proc is one process: its parent and its controlling terminal ("" when none).
type Proc struct {
	ppid int
	tty  string
	cmd  string
}

// NewProc builds a process value for callers outside the package.
func NewProc(ppid int, tty, cmd string) Proc { return Proc{ppid: ppid, tty: tty, cmd: cmd} }

// PPID is the parent process id.
func (p Proc) PPID() int { return p.ppid }

// TTY is the controlling terminal name ("" when none).
func (p Proc) TTY() string { return p.tty }

// Cmd is the process command name (ps comm).
func (p Proc) Cmd() string { return p.cmd }

// Listener is one listening TCP socket.
type Listener struct {
	pid  int
	port int
	addr string // what it is bound to: 127.0.0.1, 0.0.0.0, ::, ::1, a LAN address
	cmd  string
}

// PID is the owning process id.
func (l Listener) PID() int { return l.pid }

// Port is the listening TCP port.
func (l Listener) Port() int { return l.port }

// Addr is the bound address.
func (l Listener) Addr() string { return l.addr }

// Cmd is the owning process command when known.
func (l Listener) Cmd() string { return l.cmd }
