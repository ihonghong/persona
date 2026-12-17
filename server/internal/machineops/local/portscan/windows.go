//go:build windows

package portscan

import (
	"errors"
	"fmt"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

// Port discovery on Windows: no ps, no lsof, no /proc. The process tree comes from a Toolhelp
// snapshot and the listening sockets and their owners from iphlpapi's GetExtendedTcpTable; no child
// process is started.

var (
	iphlpapi                = windows.NewLazySystemDLL("iphlpapi.dll")
	procGetExtendedTcpTable = iphlpapi.NewProc("GetExtendedTcpTable")
)

const (
	tcpTableOwnerPIDListener = 3 // TCP_TABLE_OWNER_PID_LISTENER
	afInet                   = 2
	afInet6                  = 23
	maxTCPTable              = 16 << 20
)

// WinProcs is the process table from a Toolhelp snapshot, with each process's creation time where
// this user may read it (WinProcTable uses it to drop a parent link that a reused pid would fake).
func WinProcs() (map[int]Proc, error) {
	snap, err := windows.CreateToolhelp32Snapshot(windows.TH32CS_SNAPPROCESS, 0)
	if err != nil {
		return nil, fmt.Errorf("process snapshot: %w", err)
	}
	defer windows.CloseHandle(snap)
	var entries []winEntry
	e := windows.ProcessEntry32{Size: uint32(unsafe.Sizeof(windows.ProcessEntry32{}))}
	for err = windows.Process32First(snap, &e); err == nil; err = windows.Process32Next(snap, &e) {
		entries = append(entries, winEntry{pid: int(e.ProcessID), ppid: int(e.ParentProcessID),
			name: windows.UTF16ToString(e.ExeFile[:]), start: ProcessStart(e.ProcessID)})
	}
	if !errors.Is(err, windows.ERROR_NO_MORE_FILES) {
		return nil, fmt.Errorf("process snapshot: %w", err)
	}
	return WinProcTable(entries), nil
}

// ProcessStart is a process's creation time, zero when it cannot be opened (another user's, a protected one).
func ProcessStart(pid uint32) time.Time {
	if pid == 0 {
		return time.Time{}
	}
	h, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, pid)
	if err != nil {
		return time.Time{}
	}
	defer windows.CloseHandle(h)
	var created, exited, kernel, user windows.Filetime
	if windows.GetProcessTimes(h, &created, &exited, &kernel, &user) != nil {
		return time.Time{}
	}
	return time.Unix(0, created.Nanoseconds())
}

// WinListeners are the listening TCP sockets, IPv4 and IPv6, of the processes owners has and of
// those whose environment names one of roots' panes (PaneListeners, which adds those to owners).
func WinListeners(owners map[int]string, roots map[string][]int, panesOf func(pid int) []string) ([]Listener, error) {
	var all []Listener
	for _, t := range []struct {
		af    uint32
		parse func([]byte) []Listener
	}{{afInet, ParseWinTCP4}, {afInet6, ParseWinTCP6}} {
		b, err := TCPTable(t.af)
		if err != nil {
			return nil, err
		}
		all = append(all, t.parse(b)...)
	}
	return PaneListeners(all, owners, roots, panesOf), nil
}

// TCPTable is GetExtendedTcpTable's listener table for one address family, grown until it fits (a
// socket opened between the size query and the read makes it larger).
func TCPTable(af uint32) ([]byte, error) {
	size := uint32(16 << 10)
	for {
		b := make([]byte, size)
		r, _, _ := procGetExtendedTcpTable.Call(uintptr(unsafe.Pointer(&b[0])), uintptr(unsafe.Pointer(&size)), 0,
			uintptr(af), tcpTableOwnerPIDListener, 0)
		switch windows.Errno(r) {
		case 0:
			return b[:size], nil
		case windows.ERROR_INSUFFICIENT_BUFFER:
			if size > maxTCPTable {
				return nil, fmt.Errorf("GetExtendedTcpTable: table of %d bytes", size)
			}
			size += 4 << 10
		default:
			return nil, fmt.Errorf("GetExtendedTcpTable: %w", windows.Errno(r))
		}
	}
}
