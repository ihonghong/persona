//go:build linux || darwin

package local

import "syscall"

// SendProcessSignal sends the small set of process signals the machine process RPC accepts.
func SendProcessSignal(pid int, sig string) error {
	switch sig {
	case "SIGTERM":
		return syscall.Kill(pid, syscall.SIGTERM)
	case "SIGKILL":
		return syscall.Kill(pid, syscall.SIGKILL)
	default:
		return syscall.EINVAL
	}
}
