//go:build windows

package codexhooks

import (
	"unsafe"

	"golang.org/x/sys/windows"
)

// parentPID walks the process table to the parent of pid. cmd.exe stays between
// the hook and Codex on Windows, so the immediate parent is cmd.exe; the
// inherited-from-unique-process id is the shell Codex actually launched.
func parentPID(pid int) int {
	h, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, uint32(pid))
	if err != nil {
		return 0
	}
	defer windows.CloseHandle(h)
	var info windows.PROCESS_BASIC_INFORMATION
	if windows.NtQueryInformationProcess(h, windows.ProcessBasicInformation, unsafe.Pointer(&info),
		uint32(unsafe.Sizeof(info)), nil) != nil {
		return 0
	}
	return int(info.InheritedFromUniqueProcessId)
}
